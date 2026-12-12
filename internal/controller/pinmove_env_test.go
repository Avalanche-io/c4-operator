package controller

import (
	"context"
	"crypto/x509"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/project"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
)

// pinMove is a pin-move test's own API server, where no reconciler runs
// unless the test starts one.
//
// The pin-move tests write a Materialization's status as the operator
// before the pin moved left it (plantView), and the migration must read
// that status. While a reconciler runs, any reconcile queued by a Project
// event resolves the Materialization again and writes the view's new ID
// over the plant, before or after the test checks it: the test then fails
// on timing alone ("the planted view does not hold", or a dry run with no
// "rematerialize"), seen on CI and in 3 to 6 of 90 runs locally. Here the
// test runs the reconcilers only while it needs them, and stops them
// before it plants, so nothing corrects what it simulates.
type pinMove struct {
	api
	cfg *rest.Config
}

// pinMoveEnv starts the test's API server, with the operator's namespace
// made, and stops it when the test ends.
func pinMoveEnv(t *testing.T) *pinMove {
	t.Helper()
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { env.Stop() })
	c, err := client.New(cfg, client.Options{Scheme: pinMoveScheme()})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "c4-system"}}); err != nil {
		t.Fatal(err)
	}
	return &pinMove{api: api{c}, cfg: cfg}
}

func pinMoveScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	c4v1.AddToScheme(s)
	return s
}

// controllers runs the manager's Project and Materialization reconcilers
// against the test's server until the returned stop is called; stop
// returns once they have stopped, so no reconcile runs after it.
func (pm *pinMove) controllers(t *testing.T) (stop func()) {
	t.Helper()
	mgr, err := ctrl.NewManager(pm.cfg, ctrl.Options{
		Scheme:     pinMoveScheme(),
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Client:     client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &c4v1.Project{}, project.NamespaceIndex, project.IndexNamespaces); err != nil {
		t.Fatal(err)
	}
	reg := &project.Registry{Cache: mgr.GetClient(), Secrets: mgr.GetAPIReader(), Namespace: "c4-system"}
	if err := (&ProjectReconciler{Client: mgr.GetClient(), Projects: reg}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	signer, err := provenance.NewSigner(context.Background(), provenance.LocalIssuer(farmCA, provenance.ComponentIdentity("controller"), time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(farmCA.Cert)
	if err := (&MaterializationReconciler{Client: mgr.GetClient(), Projects: reg, Retry: time.Second,
		Signer: signer, Roots: roots}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := mgr.Start(ctx); err != nil {
			t.Error(err)
		}
	}()
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		t.Fatal("the reconcilers' cache never synced")
	}
	stopped := false
	stop = func() {
		if !stopped {
			stopped = true
			cancel()
			<-done
		}
	}
	t.Cleanup(stop)
	return stop
}

// cached is a client reading through a cache of the test's server, with
// the Project namespace index the registry needs, and no reconciler: what
// a reconciler built by the test itself reads through.
func (pm *pinMove) cached(t *testing.T) client.Client {
	t.Helper()
	mgr, err := ctrl.NewManager(pm.cfg, ctrl.Options{
		Scheme:  pinMoveScheme(),
		Metrics: metricsserver.Options{BindAddress: "0"},
		Client:  client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &c4v1.Project{}, project.NamespaceIndex, project.IndexNamespaces); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mgr.Start(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		t.Fatal("the cache never synced")
	}
	return mgr.GetClient()
}
