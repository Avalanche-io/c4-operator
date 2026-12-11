// Package project maps namespaces to Projects and opens their stores.
//
// Projects are cluster-scoped and few, so every component watches all of
// them. Store credentials live in Secrets in the operator's namespace and
// are read on demand, only by components that need them (the manager, the
// regional tier, and node daemons for Direct projects).
package project

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Avalanche-io/c4"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	"github.com/Avalanche-io/c4-operator/internal/view"
)

// NamespaceIndex is the field index of Projects by namespace.
const NamespaceIndex = "spec.namespaces"

// IndexNamespaces is the indexer function for NamespaceIndex.
func IndexNamespaces(obj client.Object) []string {
	p, ok := obj.(*c4v1.Project)
	if !ok {
		return nil
	}
	return p.Spec.Namespaces
}

// ErrNoProject means a namespace belongs to no Project.
var ErrNoProject = errors.New("namespace belongs to no Project")

// Registry answers project questions from a watch cache.
type Registry struct {
	// Cache is a client.Reader backed by an informer on Projects with the
	// NamespaceIndex field index.
	Cache client.Reader
	// Secrets reads Secrets in Namespace directly (nil for components
	// that must not hold store credentials).
	Secrets   client.Reader
	Namespace string
	// RefuseLocal refuses a project with a shard on a local path (LocalShard).
	// Every farm command sets it (manager, node, regional): a farm's store
	// is written by several processes (every node daemon of a Direct
	// project, every regional replica of a Tiered one, and the manager), and
	// a path is a c4 TreeStore, safe for one process only. The tests build
	// their own registries, in one process, and leave it off.
	RefuseLocal bool

	mu     sync.Mutex
	stores map[string]storeEntry
}

type storeEntry struct {
	key   string // project generation and secret version
	store *storeurl.Sharded
}

// ForNamespace returns the Project that lists ns.
func (r *Registry) ForNamespace(ctx context.Context, ns string) (*c4v1.Project, error) {
	var list c4v1.ProjectList
	if err := r.Cache.List(ctx, &list, client.MatchingFields{NamespaceIndex: ns}); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(list.Items))
	for _, p := range list.Items {
		names = append(names, p.Name)
	}
	if err := owner(ns, names); err != nil {
		return nil, err
	}
	return &list.Items[0], nil
}

// owner is nil when exactly one Project lists namespace ns, else why it
// belongs to none: ErrNoProject, or more than one lists it. A namespace
// belongs to at most one Project (DESIGN 6.1); one listed by several
// belongs to none of them until that is fixed, so it gives no Project's
// store, quotas or rights to anyone.
func owner(ns string, listing []string) error {
	switch len(listing) {
	case 0:
		return fmt.Errorf("%w: %s", ErrNoProject, ns)
	case 1:
		return nil
	}
	sorted := slices.Sorted(slices.Values(listing))
	return fmt.Errorf("namespace %s is listed by %d Projects (%s); a namespace belongs to at most one, and until one of them drops it, it belongs to none", ns, len(listing), strings.Join(sorted, ", "))
}

// Owners is ForNamespace for every namespace a list of Projects names:
// each namespace's owner, and for each listed by more than one, the error
// that says so. Every reader that maps namespaces to Projects uses it.
func Owners(ps []c4v1.Project) (map[string]string, map[string]error) {
	listing := map[string][]string{}
	for _, p := range ps {
		for _, ns := range p.Spec.Namespaces {
			if !slices.Contains(listing[ns], p.Name) {
				listing[ns] = append(listing[ns], p.Name)
			}
		}
	}
	own, conflict := map[string]string{}, map[string]error{}
	for ns, names := range listing {
		if err := owner(ns, names); err != nil {
			conflict[ns] = err
			continue
		}
		own[ns] = names[0]
	}
	return own, conflict
}

// Get returns a Project by name.
func (r *Registry) Get(ctx context.Context, name string) (*c4v1.Project, error) {
	var p c4v1.Project
	if err := r.Cache.Get(ctx, types.NamespacedName{Name: name}, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// List returns every Project.
func (r *Registry) List(ctx context.Context) ([]c4v1.Project, error) {
	var list c4v1.ProjectList
	if err := r.Cache.List(ctx, &list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// VerifiesFillsFor is VerifiesFills for the project named, and yes when the
// project can't be looked up: what a tier server asks before a fill.
func (r *Registry) VerifiesFillsFor(ctx context.Context, name string) bool {
	p, err := r.Get(ctx, name)
	return err != nil || r.VerifiesFills(ctx, p)
}

// VerifiesFills reports whether fills for p hash what they fetch. They do
// unless p says not to (spec.store.verifyFill: false), and then still do
// when p shares its partition (Shared isolation) with a project that
// verifies: projects of one partition share their fills, so a project that
// verifies must not join a fill one that doesn't started. When the
// projects can't be listed, it says yes.
func (r *Registry) VerifiesFills(ctx context.Context, p *c4v1.Project) bool {
	if p.Spec.Store.VerifiesFills() {
		return true
	}
	if p.Spec.Isolation != c4v1.IsolationShared || p.Spec.SharingGroup == "" {
		return false // a partition of its own
	}
	part := p.Partition()
	all, err := r.List(ctx)
	if err != nil {
		return true
	}
	for i := range all {
		if all[i].Partition() == part && all[i].Spec.Store.VerifiesFills() {
			return true
		}
	}
	return false
}

// Store opens (or returns the cached) sharded store of p with its
// credentials.
func (r *Registry) Store(ctx context.Context, p *c4v1.Project) (*storeurl.Sharded, error) {
	if sh, ok := LocalShard(p); ok && r.RefuseLocal {
		return nil, fmt.Errorf("project %s: %s: %w", p.Name, LocalShardProblem(sh), storeurl.ErrLocalRefused)
	}
	creds, version, err := r.credentials(ctx, p)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%d/%s", p.Generation, version)
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.stores[p.Name]; ok && e.key == key {
		return e.store, nil
	}
	specs := make([]storeurl.Spec, 0, len(p.Spec.Store.Shards))
	for _, sh := range p.Spec.Store.Shards {
		specs = append(specs, storeurl.Spec{Name: sh.Name, URL: sh.URL})
	}
	st, err := storeurl.OpenSharded(specs, creds)
	if err != nil {
		return nil, fmt.Errorf("project %s store: %w", p.Name, err)
	}
	if r.stores == nil {
		r.stores = map[string]storeEntry{}
	}
	r.stores[p.Name] = storeEntry{key: key, store: st}
	return st, nil
}

func (r *Registry) credentials(ctx context.Context, p *c4v1.Project) (storeurl.Credentials, string, error) {
	ref := p.Spec.Store.CredentialsSecretRef
	if ref == nil {
		return storeurl.Credentials{}, "", nil
	}
	if r.Secrets == nil {
		return storeurl.Credentials{}, "", fmt.Errorf("this component holds no store credentials (project %s)", p.Name)
	}
	var sec corev1.Secret
	if err := r.Secrets.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: ref.Name}, &sec); err != nil {
		return storeurl.Credentials{}, "", fmt.Errorf("project %s credentials %s/%s: %w", p.Name, r.Namespace, ref.Name, err)
	}
	return storeurl.Credentials{
		AccessKeyID:     firstKey(sec.Data, "AWS_ACCESS_KEY_ID", "access-key-id"),
		SecretAccessKey: firstKey(sec.Data, "AWS_SECRET_ACCESS_KEY", "secret-access-key"),
	}, sec.ResourceVersion, nil
}

func firstKey(data map[string][]byte, keys ...string) string {
	for _, k := range keys {
		if v, ok := data[k]; ok {
			return string(bytes.TrimSpace(v))
		}
	}
	return ""
}

// Current is the ID the view id has now in project name's store, for a
// reader given the ID from outside what it wrote (a request, a spec, a
// record's subject): an ID a c4 library change renamed resolves through
// the renames table the Project's status names (view.ResolveOld), and any
// other ID is itself. A Project with no table, or none at all, renames
// nothing. When the Project or its table cannot be read, or a line of it
// is false, it returns id and the error: the reader goes on with the ID it
// was given, and says why it could not be resolved.
func Current(ctx context.Context, c client.Reader, st view.Store, name string, id c4.ID) (c4.ID, error) {
	if c == nil || st == nil {
		return id, nil
	}
	var p c4v1.Project
	if err := c.Get(ctx, types.NamespacedName{Name: name}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return id, nil
		}
		return id, fmt.Errorf("project %s, for its renames table: %w", name, err)
	}
	if p.Status.Renames == "" {
		return id, nil
	}
	table, err := c4.Parse(p.Status.Renames)
	if err != nil {
		return id, fmt.Errorf("project %s status.renames: %w", name, err)
	}
	return view.ResolveOld(ctx, st, table, id)
}

// LocalShard returns the first of p's shards on a local path (file://, or an
// absolute path: storeurl.Local), and whether there is one.
func LocalShard(p *c4v1.Project) (c4v1.StoreShard, bool) {
	for _, sh := range p.Spec.Store.Shards {
		if storeurl.Local(sh.URL) {
			return sh, true
		}
	}
	return c4v1.StoreShard{}, false
}

// LocalShardProblem says why a farm refuses sh, a shard on a local path.
func LocalShardProblem(sh c4v1.StoreShard) string {
	return fmt.Sprintf("shard %s is the local path %s, which a farm's node daemons and regional tier refuse: a path is a store for one process (tests, the CLI commands), and a farm writes a project's store from several; give the shard a network URL (s3://, c4d://, http(s)://)", sh.Name, storeurl.Redact(sh.URL))
}
