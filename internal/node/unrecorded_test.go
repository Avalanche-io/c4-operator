package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/Avalanche-io/c4"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/capture"
)

// A capture whose pod is gone (deleted past every finalizer, or never a
// unit's: a pod the queue did not make) is made, its objects stored, and
// recorded on nothing. The node says so: a Warning on its Node naming the
// pod and the output's C4 ID, the way it says a stranded upper. Before,
// the only trace was the "captured" Info line, and the capture counted as
// one like any other.
func TestACaptureWhosePodIsGoneIsSaid(t *testing.T) {
	ctx := context.Background()
	s := runtime.NewScheme()
	corev1.AddToScheme(s)
	other := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "show-a", Name: "replaced", UID: "u-new"}}
	c := uidChecked(fake.NewClientBuilder().WithScheme(s).WithObjects(other))
	d := &Daemon{Kube: c, Cfg: Config{NodeName: "n1"}}
	out := c4.Identify(strings.NewReader("the output view"))
	res := &capture.Result{Output: out, Changeset: c4.Identify(strings.NewReader("its changeset")), Added: 1}
	for _, vol := range []*Volume{
		{ID: "vol-a", Project: "show-a", Namespace: "show-a", Pod: "gone0", PodUID: "u-gone"},
		{ID: "vol-b", Project: "show-a", Namespace: "show-a", Pod: "replaced", PodUID: "u-old"},
	} {
		d.annotate(ctx, vol, res, "", nil)
		var evs corev1.EventList
		if err := c.List(ctx, &evs, client.InNamespace(metav1.NamespaceDefault)); err != nil {
			t.Fatal(err)
		}
		var said *corev1.Event
		for i := range evs.Items {
			if e := &evs.Items[i]; e.Related != nil && string(e.Related.UID) == vol.PodUID {
				said = e
			}
		}
		if said == nil || said.Reason != c4v1.ReasonCaptureUnrecorded || said.Type != corev1.EventTypeWarning || said.InvolvedObject.Name != "n1" ||
			!strings.Contains(said.Message, out.String()) || !strings.Contains(said.Message, "show-a/"+vol.Pod) {
			t.Fatalf("%s: no Warning naming the pod and its output: %+v", vol.Pod, said)
		}
	}
	var p corev1.Pod
	if err := c.Get(ctx, client.ObjectKeyFromObject(other), &p); err != nil || p.Annotations[c4v1.AnnotationOutputTree] != "" {
		t.Fatalf("the pod that took the name was written to: %v %v", p.Annotations, err)
	}
	// A capture that changed nothing, its pod gone (deleted before anything
	// in it started, its volume mounted), holds nothing: no Warning.
	empty := &Volume{ID: "vol-c", Project: "show-a", Namespace: "show-a", Pod: "never-ran", PodUID: "u-never"}
	if err := d.annotate(ctx, empty, &capture.Result{Output: out}, "", nil); err != nil {
		t.Fatalf("an empty capture for a gone pod: %v", err)
	}
	var evs corev1.EventList
	c.List(ctx, &evs, client.InNamespace(metav1.NamespaceDefault))
	for _, e := range evs.Items {
		if e.Related != nil && e.Related.UID == "u-never" {
			t.Fatalf("an empty capture was said: %s", e.Message)
		}
	}
}

// uidChecked builds a fake client that checks a patch's metadata.uid the
// way the API server does: a patch naming another uid than the object's
// is refused, 422 Invalid on the field metadata.uid ("field is immutable"),
// as measured (TestAnnotatePodNamesThePodItMeans, internal/work/queue).
// The fake client alone would write the uid.
func uidChecked(b *fake.ClientBuilder) client.Client {
	return b.WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			var body struct {
				Metadata struct {
					UID string `json:"uid"`
				} `json:"metadata"`
			}
			if data, err := patch.Data(obj); err == nil && json.Unmarshal(data, &body) == nil && body.Metadata.UID != "" {
				cur := obj.DeepCopyObject().(client.Object)
				if err := cl.Get(ctx, client.ObjectKeyFromObject(obj), cur); err == nil && string(cur.GetUID()) != body.Metadata.UID {
					return apierrors.NewInvalid(schema.GroupKind{Kind: "Pod"}, obj.GetName(),
						field.ErrorList{field.Invalid(field.NewPath("metadata", "uid"), body.Metadata.UID, "field is immutable")})
				}
			}
			return cl.Patch(ctx, obj, patch, opts...)
		}}).Build()
}
