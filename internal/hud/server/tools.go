package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Avalanche-io/c4"
	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
	"github.com/Avalanche-io/c4-operator/internal/authoring"
	"github.com/Avalanche-io/c4-operator/internal/egress"
	"github.com/Avalanche-io/c4-operator/internal/imageref"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
	"github.com/Avalanche-io/c4-operator/schema"
)

// Tools on the farm (DESIGN.md 10.6, Tools; the format is
// schema/README.md). Publishing a folder with a tool.yaml checks it, pins
// its images by digest into tool.lock (so the published tree's ID covers
// the exact image), records a version, and runs the tool's test as a small
// job. The version is offered (the Tool's spec moves to it) only once its
// test passes: a tool whose test fails on the farm is not published. A
// person's tool with no test is offered at once, marked untested; an
// agent's must have one. A project's tools live in its namespace, the
// farm's in the operator's. Once offered, a farm-wide tool's tree is
// copied into every project's store, and granted where a project reads
// only granted trees, because a unit mounts only what its own project's
// store holds (DESIGN 6.2).

const (
	toolFile = "tool.yaml"
	lockFile = "tool.lock"
	// LabelToolTest on a test job names the tool it tests, and
	// AnnotationToolTest the version.
	LabelToolTest      = c4v1.LabelToolTest
	AnnotationToolTest = "c4.avalanche.io/tool-test-version"
)

// resolveImage is a tool's image as the farm names it: c4/<name> (the
// farm's own images) is expanded as schema.ImageRef does, at ImageTag
// unless the short name gives a tag, and from the farm's ImageRegistry
// (none on a farm whose images are loaded onto its nodes); any other
// reference is the tool's own.
func (s *Server) resolveImage(ref string) string {
	out := schema.ImageRef(ref, orElse(s.ImageTag, "latest"))
	if out == ref || !strings.HasPrefix(out, schema.ImageRegistry) {
		return out
	}
	reg := strings.TrimSuffix(s.ImageRegistry, "/")
	if reg+"/" == schema.ImageRegistry {
		return out
	}
	rest := strings.TrimPrefix(out, schema.ImageRegistry)
	if reg == "" {
		return rest
	}
	return reg + "/" + rest
}

// pinImage pins ref by digest (tool.lock holds digests only): a digest a
// node reports for the image, else its registry's. An image loaded onto
// the nodes by tag, with no registry, has no digest to pin: the farm's
// registry, or a reference by digest, is what makes it publishable.
func (s *Server) pinImage(ctx context.Context, m *model, ref string) (string, error) {
	resolved := s.resolveImage(ref)
	if d, ok := imageref.NodeDigest(m.nodes, resolved); ok {
		return d, nil
	}
	z := s.resolver()
	if resolved != ref {
		p, err := z.Pin(ctx, resolved)
		if err != nil {
			return "", fmt.Errorf("as %s: %w", resolved, err)
		}
		return p, nil
	}
	return z.Pin(ctx, resolved)
}

func (s *Server) resolver() *imageref.Resolver {
	if s.Images != nil {
		return s.Images
	}
	plain := map[string]bool{}
	for _, h := range s.PlainRegistries {
		plain[h] = true
	}
	return &imageref.Resolver{PlainHTTP: func(host string) bool { return plain[host] || imageref.Loopback(host) }}
}

// rootWarning says an image runs as root, which fails under Pod Security
// restricted on its first write, or "" (also when its registry cannot say:
// an image loaded onto the nodes has no registry to ask).
func (s *Server) rootWarning(ctx context.Context, image string) string {
	if image == "" {
		return ""
	}
	// Best effort, and quick: a registry that does not answer at once
	// leaves the warning out rather than holding up the publish.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	user, err := s.resolver().User(ctx, image)
	if err != nil || !imageref.RunsAsRoot(user) {
		return ""
	}
	return fmt.Sprintf("%s runs as root, and the farm runs units as user 65532 (Pod Security restricted), so its first write may fail with permission denied: build it FROM c4/runtime-base, or add USER 65532 to its Dockerfile", image)
}

// readFile is a file of a view, from a store, checked as it is read: a
// tool's tool.yaml and tool.lock are its egress and its image pins.
func readFile(ctx context.Context, st *storeurl.Sharded, v *c4view.View, p string, limit int64) ([]byte, bool, error) {
	for _, f := range v.Files {
		if f.Path != p {
			continue
		}
		b, err := c4view.ReadObjectAtMost(st, f.ID, limit)
		if err != nil {
			return nil, true, fmt.Errorf("%s: %w", p, err)
		}
		return b, true, nil
	}
	return nil, false, nil
}

// storeView writes a view's records into a store.
func storeView(ctx context.Context, st *storeurl.Sharded, v *c4view.View) error {
	recs, rerr := v.Records()
	if rerr != nil {
		return rerr
	}
	for _, rec := range recs {
		if _, err := st.PutBytes(ctx, rec.Data); err != nil {
			return err
		}
	}
	return nil
}

// withFile is v with the file p set to data (stored), as a new view.
func withFile(ctx context.Context, st *storeurl.Sharded, v *c4view.View, p string, data []byte, write bool) (*c4view.View, error) {
	root := c4view.NewNode("")
	for _, f := range v.Files {
		if f.Path == p {
			continue
		}
		dir, name := c4view.SplitPath(f.Path)
		root.Dir(dir).Files[name] = c4view.FileEntry(name, f.Size, f.ID, f.Exec)
	}
	for _, l := range v.Symlinks {
		dir, name := c4view.SplitPath(l.Path)
		root.Dir(dir).Files[name] = c4view.SymlinkEntry(name, l.Target)
	}
	for _, d := range v.EmptyDirs() {
		root.Dir(d)
	}
	id := c4.Identify(strings.NewReader(string(data)))
	if write {
		if _, err := st.PutBytes(ctx, data); err != nil {
			return nil, err
		}
	}
	dir, name := c4view.SplitPath(p)
	root.Dir(dir).Files[name] = c4view.FileEntry(name, int64(len(data)), id, false)
	out := c4view.FromNode(root)
	if write {
		if err := storeView(ctx, st, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// subtree is the folder sub of v as a view of its own, stored.
func subtree(ctx context.Context, st *storeurl.Sharded, v *c4view.View, sub string) (*c4view.View, error) {
	prefix := strings.Trim(path.Clean("/"+sub), "/")
	if prefix != "" {
		prefix += "/"
	}
	root := c4view.NewNode("")
	n := 0
	for _, f := range v.Files {
		if rel, ok := strings.CutPrefix(f.Path, prefix); ok {
			dir, name := c4view.SplitPath(rel)
			root.Dir(dir).Files[name] = c4view.FileEntry(name, f.Size, f.ID, f.Exec)
			n++
		}
	}
	for _, l := range v.Symlinks {
		if rel, ok := strings.CutPrefix(l.Path, prefix); ok {
			dir, name := c4view.SplitPath(rel)
			root.Dir(dir).Files[name] = c4view.SymlinkEntry(name, l.Target)
			n++
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("the tool's tree has nothing under %s", sub)
	}
	out := c4view.FromNode(root)
	return out, storeView(ctx, st, out)
}

// versionNumber is N of v<N>.
func versionNumber(v string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(v, "v"))
	return n
}

func errs(in []schema.Error) []api.FieldError {
	out := make([]api.FieldError, len(in))
	for i, e := range in {
		out[i] = api.FieldError{Path: e.Path, Message: e.Message, Fix: e.Fix}
	}
	return out
}

// mayPublish is why the viewer may not publish a tool, or "": a person
// with the pipeline TD or farm admin role, or an agent acting for one,
// and to the whole farm the farm admin only. A unit never publishes,
// whatever its farm access (needs.farm: project lets it submit jobs, not
// publish tools). This is the HUD's rule, not RBAC on Tool objects, which
// the HUD writes itself, and development viewers keep to it too.
func mayPublish(v *api.Viewer, farm, everyRole bool) string {
	switch {
	case v.Unit != nil:
		return "a unit does not publish tools, whatever its farm access; a pipeline TD publishes them"
	case everyRole:
		// the farm's owner on a single-person farm
		return ""
	case farm && v.Role != "farm-admin":
		return "publishing a tool to the whole farm takes the farm admin role: the right to create tools in the operator's namespace, or a sign-in group the HUD maps to farm-admin (--hud-role-groups GROUP=farm-admin)"
	case v.Role != "pipeline-td" && v.Role != "farm-admin":
		return "publishing a tool takes the pipeline TD role: c4-project-admin in the project (c4 farm invite NAME --project P --role project-admin), or a sign-in group the HUD maps to pipeline-td"
	}
	return ""
}

// publishRole is the viewer with the role RBAC gives them for publishing,
// when their sign-in's groups give less: whoever may create tools in the
// operator's namespace is a farm admin for it, and in the project's
// namespace a pipeline TD. Development viewers keep their own roles.
func (s *Server) publishRole(r *http.Request, v *api.Viewer, projectNS string) *api.Viewer {
	if v.Unit != nil || s.DevViewers != nil || v.Role == "farm-admin" {
		return v
	}
	may := func(ns string) bool {
		return ns != "" && s.authorize(r.Context(), r, v, ns, "create", "tools", "") == nil
	}
	out := *v
	switch {
	case may(s.Namespace):
		out.Role = "farm-admin"
	case v.Role != "pipeline-td" && may(projectNS):
		out.Role = "pipeline-td"
	}
	return &out
}

// agentConfig says whether a Tool is an agent's configuration: one no
// publish made, holding a configuration, network, sidecars or farm
// access. A Tool with neither is a publish that never recorded a version.
func agentConfig(t *c4v1.Tool) bool {
	return len(t.Status.Versions) == 0 && len(t.Status.Earlier) == 0 &&
		(t.Spec.View != "" || len(t.Spec.Egress) > 0 || len(t.Spec.Sidecars) > 0 || t.Spec.C4 != "")
}

// testJobName names a version's test job by its tool, scope and tree (a
// hash of its ID), so
// a project's v1 and the farm's v1 of one tool never collide, under 50
// characters; a tree tested again gets the next free -<n>.
func (s *Server) testJobName(ctx context.Context, ns, tool, scope, view string) string {
	mid := "-test-"
	if scope == "farm" {
		mid = "-farmtest-"
	}
	sum := sha256.Sum256([]byte(view)) // a C4 ID has capitals; a name may not
	base := tool[:min(len(tool), 46-len(mid)-8)] + mid + hex.EncodeToString(sum[:4])
	name := base
	for n := 2; s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &c4v1.WorkJob{}) == nil; n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	return name
}

// handlePublishTool is POST /tools/{project}.
func (s *Server) handlePublishTool(w http.ResponseWriter, r *http.Request) {
	v := s.withViewer(w, r)
	if v == nil {
		return
	}
	m := s.current()
	if m == nil {
		fail(w, http.StatusServiceUnavailable, "the HUD is still reading the farm")
		return
	}
	var body api.ToolPublishRequest
	if err := decodeBody(r, &body); err != nil {
		failBody(w, err)
		return
	}
	project, projectNS, err := s.project(m, v, r.PathValue("project"), "")
	if err != nil || s.Stores == nil {
		fail(w, http.StatusNotFound, "no project %s", r.PathValue("project"))
		return
	}
	if why := mayPublish(s.publishRole(r, v, projectNS), body.Farm, s.everyRole(r.Context(), v)); why != "" {
		fail(w, http.StatusForbidden, "%s", why)
		return
	}
	ns, scope := projectNS, "project"
	if body.Farm {
		ns, scope = s.Namespace, "farm"
	}
	ctx := r.Context()
	st, err := s.Stores(ctx, project)
	if err != nil || st == nil {
		s.Log.Error(err, "tool publish: store", "project", project)
		fail(w, http.StatusServiceUnavailable, "%s's store cannot be reached just now; try again shortly", project)
		return
	}
	id, err := c4.Parse(body.View)
	if err != nil {
		fail(w, http.StatusBadRequest, "view %q is not a C4 ID", body.View)
		return
	}
	id = s.viewNow(ctx, st, project, id)
	tree, err := c4view.Load(ctx, id, c4view.StoreRecords(st), 16)
	if err != nil {
		fail(w, http.StatusNotFound, "%s is not a tree in %s's store: upload the folder first (c4 farm tool publish does)", id, project)
		return
	}
	refuse := func(e ...api.FieldError) {
		writeJSON(w, http.StatusUnprocessableEntity, api.ToolPublishResponse{Errors: e})
	}
	storeFail := func(err error) {
		s.Log.Error(err, "tool publish: store", "project", project)
		fail(w, http.StatusBadGateway, "%s's store failed while publishing; try again shortly", project)
	}
	doc, ok, err := readFile(ctx, st, tree, toolFile, 1<<20)
	switch {
	case err != nil:
		storeFail(err)
		return
	case !ok:
		refuse(api.FieldError{Path: "", Message: "the folder has no tool.yaml at its top",
			Fix: "publish the folder that holds tool.yaml; c4 farm tool new writes one"})
		return
	}
	tool, perr := schema.ParseTool(doc)
	if len(perr) > 0 {
		refuse(errs(perr)...)
		return
	}
	if c4v1.FarmTool(tool.Name) {
		refuse(api.FieldError{Path: "name", Message: fmt.Sprintf("%s is one of the farm's own tools; choose another name", tool.Name),
			Fix: "rename the tool in tool.yaml"})
		return
	}
	if cerr := authoring.CheckTool(tool, project, s.farmFor(ctx, m)); len(cerr) > 0 {
		refuse(errs(cerr)...)
		return
	}
	if rerr := authoring.ToolRefusals(tool); len(rerr) > 0 {
		refuse(errs(rerr)...)
		return
	}
	if names := otherNetwork(tool.Needs.Network); len(names) > 0 {
		nets, err := egress.LoadNetworks(ctx, s.Client, s.Namespace)
		var bad *egress.MalformedError
		if errors.As(err, &bad) {
			// Not something a retry mends: the farm admin fixes it.
			refuse(api.FieldError{Path: "needs.network", Message: bad.Error() + ", so no network can be checked",
				Fix: "ask a farm admin to fix it (internal/hud/API.md, Networks)"})
			return
		}
		if err != nil {
			s.Log.Error(err, "tool publish: networks")
			fail(w, http.StatusBadGateway, "the farm's networks cannot be read just now; try again shortly")
			return
		}
		if _, missing := nets.Expand(names); len(missing) > 0 {
			refuse(api.FieldError{Path: "needs.network", Message: egress.Missing(tool.Name, missing, s.Namespace),
				Fix: "declare a network this farm defines, or ask a farm admin to define it"})
			return
		}
	}
	if via(r) == "mcp" && tool.Test == nil {
		refuse(api.FieldError{Path: "test", Message: "a tool an agent publishes must have a test",
			Fix: "add test: with the tree to run it on and what it writes; a person may publish it untested"})
		return
	}
	// A release's own tool is published as the release built it, tool.lock
	// and all, and booked as released; its test still runs on the farm.
	// Any other tree is pinned here.
	release, inRelease := s.ReleaseTrees[id.String()]
	var published *c4view.View
	var lockJSON []byte
	var lock *schema.Lock
	if inRelease {
		b, ok, err := readFile(ctx, st, tree, lockFile, 1<<20)
		if err != nil {
			storeFail(err)
			return
		}
		l, lerr := schema.ParseLock(b)
		if !ok || len(lerr) > 0 {
			fail(w, http.StatusInternalServerError, "the release's %s has no readable tool.lock", tool.Name)
			return
		}
		published, lockJSON, lock = tree, b, l
	} else {
		lock = &schema.Lock{C4: "lock/1", Images: map[string]string{}}
		pin := func(at, ref string) bool {
			if ref == "" || lock.Images[ref] != "" {
				return true
			}
			p, err := s.pinImage(ctx, m, ref)
			if err != nil {
				refuse(api.FieldError{Path: at, Message: fmt.Sprintf("%s cannot be pinned to a digest: %v", ref, err),
					Fix: "push the image to a registry the farm reaches (--hud-image-registry), or name it by digest (" + ref + "@sha256:…)"})
				return false
			}
			lock.Images[ref] = p
			return true
		}
		if !pin("runs.image", tool.Runs.Image) {
			return
		}
		for i, sc := range tool.Runs.Sidecars {
			if !pin(fmt.Sprintf("runs.sidecars[%d].image", i), sc.Image) {
				return
			}
		}
		lockJSON, _ = json.MarshalIndent(lock, "", "  ")
		lockJSON = append(lockJSON, '\n')
		if published, err = withFile(ctx, st, tree, lockFile, lockJSON, !body.DryRun); err != nil {
			storeFail(err)
			return
		}
	}
	out := api.ToolPublishResponse{OK: true, Tool: tool.Name, View: published.ID.String(),
		Image: lock.Images[tool.Runs.Image], Scope: scope, Lock: lockJSON, DryRun: body.DryRun}
	if w := s.rootWarning(ctx, out.Image); w != "" {
		out.Warnings = append(out.Warnings, w)
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, out)
		return
	}

	// The Tool: one name space with agent configurations. It is made only
	// once nothing is left to refuse, so a refused publish leaves none.
	var obj c4v1.Tool
	key := types.NamespacedName{Namespace: ns, Name: tool.Name}
	err = s.Client.Get(ctx, key, &obj)
	exists := err == nil
	if err != nil && !apierrors.IsNotFound(err) {
		s.Log.Error(err, "tool publish", "tool", key.String())
		fail(w, http.StatusBadGateway, "the farm could not read %s just now; try again shortly", tool.Name)
		return
	}
	if exists && agentConfig(&obj) {
		refuse(api.FieldError{Path: "name", Message: fmt.Sprintf("%s is an agent configuration on this farm; choose another name", tool.Name),
			Fix: "rename the tool in tool.yaml"})
		return
	}

	// The version, and its test.
	ver := c4v1.ToolVersion{View: published.ID.String(), Image: out.Image, Title: tool.Title, Summary: tool.Summary,
		Kind: tool.Kind, Project: project, Release: release, By: actorOf(r, v), At: metav1.Now()}
	var req *api.SubmitRequest
	switch {
	case tool.Test == nil:
		ver.Test = c4v1.ToolTest{State: c4v1.ToolTestUntested}
	default:
		// The test: the tool's test tree, its own view, as the job's tree.
		testTree, err := subtree(ctx, st, published, tool.Test.Tree)
		if err != nil {
			refuse(api.FieldError{Path: "test.tree", Message: err.Error(), Fix: "put the test's files in that folder of the tool"})
			return
		}
		ref := authoring.ToolRef{Name: tool.Name, View: published.ID.String(), Image: out.Image, Scope: scope}
		var lerrs []authoring.Error
		req, lerrs = authoring.LowerTest(tool, ref, testTree.ID.String(), project, projectNS, s.farmFor(ctx, m).Root(project))
		if len(lerrs) > 0 {
			refuse(errs(lerrs)...)
			return
		}
		req.Project, req.Name = project, s.testJobName(ctx, projectNS, tool.Name, scope, ver.View)
		ver.Test = c4v1.ToolTest{Job: projectNS + "/" + req.Name, State: c4v1.ToolTestRunning}
	}
	if !exists {
		obj = c4v1.Tool{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: tool.Name,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "c4-hud"}}}
		if err = s.Client.Create(ctx, &obj); apierrors.IsAlreadyExists(err) {
			err = s.Client.Get(ctx, key, &obj)
		}
		if err != nil {
			s.Log.Error(err, "tool publish", "tool", key.String())
			fail(w, http.StatusBadGateway, "the farm could not record %s just now; try again shortly", tool.Name)
			return
		}
	}
	got, fresh, err := s.addVersion(ctx, key, ver)
	if err != nil {
		// A Tool this left with no version is not deleted (another
		// publish may be adding one to it): with an empty spec it is no
		// agent's configuration, and the next publish of the name uses it.
		s.Log.Error(err, "tool publish: version", "tool", key.String())
		fail(w, http.StatusBadGateway, "the farm could not record %s's version just now; try again shortly", tool.Name)
		return
	}
	out.Version, out.Release = got.Version, got.Release
	ts := testState(got.Test)
	out.Test = &ts
	if !fresh {
		// The tree is already this version: nothing new, nothing tested.
		writeJSON(w, http.StatusOK, out)
		return
	}
	if req != nil {
		_, code, err := s.createJob(r, v, m, *req, createOpts{Lowered: true,
			Labels:      map[string]string{LabelToolTest: tool.Name},
			Annotations: map[string]string{AnnotationToolTest: got.Version}})
		if err != nil {
			test := got.Test
			test.State, test.Reason = c4v1.ToolTestFailed, "the test job could not be made: "+err.Error()
			if e := s.endTest(ctx, m, key, got.Version, test); e != nil {
				s.Log.Error(e, "tool publish: test", "tool", key.String())
			}
			fail(w, code, "%s %s: the test job could not be made: %v", tool.Name, got.Version, err)
			return
		}
	}
	note := fmt.Sprintf("%s %s published (%s), image %s", tool.Name, got.Version, published.ID, out.Image)
	if got.Release != "" {
		note += ", released " + got.Release
	}
	switch got.Test.State {
	case c4v1.ToolTestRunning:
		note += ", testing in " + got.Test.Job
	case c4v1.ToolTestUntested:
		note += ", untested"
	}
	if via(r) == "mcp" {
		note += "; via MCP"
	}
	s.record(ctx, &obj, "Tool", v.User, "Published", note, bookNote{actor: actorOf(r, v), kind: "tool-publish"})
	if got.Test.State != c4v1.ToolTestRunning {
		if err := s.offer(ctx, m, key, got); err != nil {
			s.Log.Error(err, "tool publish: offer", "tool", key.String())
			fail(w, http.StatusBadGateway, "%s %s is recorded but could not be offered just now; publish it again to retry", tool.Name, got.Version)
			return
		}
	}
	writeJSON(w, http.StatusCreated, out)
}

// addVersion records ver as the tool's next version, v<N> numbered in the
// same write so two publishes at once cannot both be v5. A tree that is
// already a version is that version, returned with fresh false; one whose
// test failed is tested again, as the same version (from Earlier, as a new
// one). Versions past MaxToolVersions move to Earlier with how their tests
// ended, failed ones too, so a failed tree stays refused by its ID (retire,
// which keeps a version whose test is running); past MaxEarlierVersions
// the oldest go, and no longer resolve.
func (s *Server) addVersion(ctx context.Context, key types.NamespacedName, ver c4v1.ToolVersion) (c4v1.ToolVersion, bool, error) {
	for try := 0; ; try++ {
		var obj c4v1.Tool
		if err := s.Client.Get(ctx, key, &obj); err != nil {
			return ver, false, err
		}
		for i, e := range obj.Status.Earlier {
			if e.View != ver.View {
				continue
			}
			if e.State != c4v1.ToolTestFailed {
				return earlierVersion(e), false, nil
			}
			obj.Status.Earlier = slices.Delete(obj.Status.Earlier, i, i+1)
			break
		}
		got, again, n := ver, false, 0
		for i := range obj.Status.Versions {
			x := &obj.Status.Versions[i]
			n = max(n, versionNumber(x.Version))
			if x.View != ver.View {
				continue
			}
			if x.Test.State != c4v1.ToolTestFailed {
				return *x, false, nil
			}
			x.Test, x.By, x.At = ver.Test, ver.By, ver.At
			got, again = *x, true
		}
		if !again {
			got.Version = fmt.Sprintf("v%d", n+1)
			obj.Status.Versions = append(obj.Status.Versions, got)
			obj.Status.Versions, obj.Status.Earlier = retire(obj.Status.Versions, obj.Status.Earlier)
		}
		err := s.Client.Status().Update(ctx, &obj)
		if err == nil {
			return got, true, nil
		}
		if !apierrors.IsConflict(err) || try > 4 {
			return got, false, err
		}
	}
}

// retire moves the oldest versions past MaxToolVersions to Earlier, with
// how their tests ended. A version whose test is still running stays
// where its result will be recorded, so for a while there may be more;
// past MaxEarlierVersions the oldest earlier ones go.
func retire(versions []c4v1.ToolVersion, earlier []c4v1.ToolVersionRef) ([]c4v1.ToolVersion, []c4v1.ToolVersionRef) {
	over := len(versions) - c4v1.MaxToolVersions
	if over <= 0 {
		return versions, earlier
	}
	kept := versions[:0:0]
	for _, x := range versions {
		if over > 0 && x.Test.State != c4v1.ToolTestRunning {
			earlier = append(earlier, c4v1.ToolVersionRef{Version: x.Version, View: x.View, Image: x.Image, State: x.Test.State, Release: x.Release})
			over--
			continue
		}
		kept = append(kept, x)
	}
	if e := len(earlier) - c4v1.MaxEarlierVersions; e > 0 {
		earlier = earlier[e:]
	}
	return kept, earlier
}

// earlierVersion is an Earlier entry as a version.
func earlierVersion(e c4v1.ToolVersionRef) c4v1.ToolVersion {
	state := e.State
	if state == "" {
		// Written before State was: only offered versions were kept,
		// marked when untested.
		state = c4v1.ToolTestOK
		if e.Untested {
			state = c4v1.ToolTestUntested
		}
	}
	return c4v1.ToolVersion{Version: e.Version, View: e.View, Image: e.Image, Release: e.Release, Test: c4v1.ToolTest{State: state}}
}

// toolSpec is the Tool spec a version declares: its tree, what its units
// reach on the network, its sidecars (images as tool.lock pins them) and
// its farm access, and nothing it does not declare, so a version never
// inherits another's or an agent configuration's. The network is the
// rules of the networks it names as the farm defines them (c4-networks);
// its licences are the licence servers, which go with the pools a job's
// licences name. A tool job's units take their network from their job,
// which names the version's networks (WorkJobSpec.Tool); this is the
// version in use's, for anyone reading the Tool.
func (s *Server) toolSpec(t *schema.Tool, lock *schema.Lock, view string, nets egress.Networks) c4v1.ToolSpec {
	spec := c4v1.ToolSpec{View: view, C4: t.Needs.Farm}
	spec.Egress, _ = nets.Expand(otherNetwork(t.Needs.Network))
	for _, sc := range t.Runs.Sidecars {
		img := sc.Image
		if p := lock.Images[sc.Image]; p != "" {
			img = p
		}
		spec.Sidecars = append(spec.Sidecars, c4v1.ToolSidecar{Name: sc.Name, Image: img, Args: sc.Args, Env: sc.Env, Port: int32(sc.Port)})
	}
	return spec
}

// offer makes a version the one in use: the Tool's spec, every field set
// from the version, and the status fields a listing shows. A farm-wide
// version is then copied and granted into every project.
func (s *Server) offer(ctx context.Context, m *model, key types.NamespacedName, ver c4v1.ToolVersion) error {
	tt, err := s.readPublished(ctx, ver.Project, ver.View)
	if err != nil {
		return err
	}
	var obj c4v1.Tool
	if err := s.Client.Get(ctx, key, &obj); err != nil {
		return err
	}
	if versionNumber(obj.Status.Version) > versionNumber(ver.Version) {
		return nil // a later version is offered already
	}
	nets, err := egress.LoadNetworks(ctx, s.Client, s.Namespace)
	if err != nil {
		return err
	}
	if spec := s.toolSpec(tt.tool, tt.lock, ver.View, nets); !equality.Semantic.DeepEqual(obj.Spec, spec) {
		patch := client.MergeFrom(obj.DeepCopy())
		obj.Spec = spec
		if err := s.Client.Patch(ctx, &obj, patch); err != nil {
			return err
		}
	}
	if obj.Status.Version != ver.Version {
		patch := client.MergeFrom(obj.DeepCopy())
		obj.Status.Version, obj.Status.Title, obj.Status.Summary, obj.Status.Kind, obj.Status.Image =
			ver.Version, ver.Title, ver.Summary, ver.Kind, ver.Image
		if err := s.Client.Status().Patch(ctx, &obj, patch); err != nil {
			return err
		}
		note := fmt.Sprintf("%s %s offered (%s)", obj.Name, ver.Version, ver.View)
		if ver.Test.State == c4v1.ToolTestUntested {
			note += ", untested"
		}
		s.record(ctx, &obj, "Tool", "c4-hud", "Offered", note, bookNote{actor: "c4-hud", kind: "tool-offer"})
	}
	if key.Namespace == s.Namespace && m != nil {
		// What is not copied now, the HUD's loop copies (reconcileFarmTools).
		if err := s.spreadTool(ctx, m, ver); err != nil {
			s.Log.Error(err, "farm tool", "tool", obj.Name, "version", ver.Version)
		}
	}
	return nil
}

// spreadTool copies an offered farm-wide version's tree into every
// project's store, and grants it in projects that read only granted
// trees. What is done is remembered, so the HUD's loop can run it for
// projects made later at little cost. One project that fails (a store it
// can't reach, or a grant the API server refuses) does not stop the rest:
// it is tried again on the next pass, and every project's error comes
// back joined.
func (s *Server) spreadTool(ctx context.Context, m *model, ver c4v1.ToolVersion) error {
	from, err := s.Stores(ctx, ver.Project)
	if err != nil || from == nil {
		return fmt.Errorf("project %s: no store: %v", ver.Project, err)
	}
	id, err := c4.Parse(ver.View)
	if err != nil {
		return err
	}
	var v *c4view.View
	load := func() (*c4view.View, error) {
		if v != nil {
			return v, nil
		}
		loaded, err := c4view.Load(ctx, id, c4view.StoreRecords(from), 16)
		if err != nil {
			return nil, err
		}
		v = loaded
		return v, nil
	}
	var errs []error
	for _, p := range m.projects {
		if s.spreadDone(p.Name, ver.View) {
			continue
		}
		if err := s.spreadToolTo(ctx, &p, ver, from, load); err != nil {
			errs = append(errs, err)
			continue
		}
		s.markSpread(p.Name, ver.View)
	}
	return errors.Join(errs...)
}

// spreadToolTo copies a farm-wide version's tree into one project's store
// and grants it there if the project reads only granted trees.
func (s *Server) spreadToolTo(ctx context.Context, p *c4v1.Project, ver c4v1.ToolVersion, from *storeurl.Sharded, load func() (*c4view.View, error)) error {
	to, err := s.Stores(ctx, p.Name)
	if err != nil || to == nil {
		return fmt.Errorf("project %s: no store: %v", p.Name, err)
	}
	if to != from {
		v, err := load()
		if err != nil {
			return err
		}
		for _, f := range v.Files {
			if _, err := to.Head(ctx, f.ID); err == nil {
				continue
			}
			// hashed as it streams: bytes that are not f.ID's are never
			// stored under it in another project's store
			if err := to.Copy(ctx, from, f.ID, f.Size); err != nil {
				return fmt.Errorf("project %s: %s: %v", p.Name, f.Path, err)
			}
		}
		if err := storeView(ctx, to, v); err != nil {
			return fmt.Errorf("project %s: %v", p.Name, err)
		}
	}
	// Where the project's workloads read only granted trees (scope
	// Grants, or any grant listed: Project.Restricted, the rule the
	// materialization controller applies), the tool must be granted.
	if !p.Restricted() || granted(p.Spec.Grants, ver.View) {
		return nil
	}
	err = s.editGrants(ctx, p.Name, func(cur *c4v1.Project) bool {
		if granted(cur.Spec.Grants, ver.View) {
			return false
		}
		cur.Spec.Grants = append(cur.Spec.Grants, c4v1.Grant{Tree: ver.View})
		return true
	})
	if err != nil {
		if apierrors.IsInvalid(err) {
			s.sayGrantRefused(ctx, p, ver, err)
		}
		return fmt.Errorf("project %s: granting the tool: %v", p.Name, err)
	}
	return nil
}

// sayGrantRefused says on a Project, once for each of its generations,
// that the API server refused the grant of a farm tool there, with the
// API's own message: a stored Project that a rule added since breaks is
// refused at its next change to its spec, and the HUD's grant is such a
// change. It is marked said only once its Event is made, so one that
// fails is tried again on the next pass. The memory is the process's; a
// new HUD says it again. The Event
// is in default, as an Event about a cluster-scoped object must be.
func (s *Server) sayGrantRefused(ctx context.Context, p *c4v1.Project, ver c4v1.ToolVersion, refused error) {
	if s.Kube == nil {
		return
	}
	key := p.Name + " " + ver.View
	s.toolMu.Lock()
	g, ok := s.grantRefusedSaid[key]
	s.toolMu.Unlock()
	if ok && g == p.Generation {
		return
	}
	now := metav1.Now()
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{GenerateName: p.Name + ".tool-grant-", Namespace: metav1.NamespaceDefault},
		InvolvedObject: corev1.ObjectReference{APIVersion: c4v1.GroupVersion.String(), Kind: "Project", Name: p.Name, UID: p.UID},
		Type:           corev1.EventTypeWarning, Reason: "ToolGrantRefused",
		Message: fmt.Sprintf("the farm tool's version %s (tree %s) could not be granted here: the API server refuses a change to this project's spec: %v",
			ver.Version, ver.View, refused),
		Source: corev1.EventSource{Component: "c4-hud"}, FirstTimestamp: now, LastTimestamp: now, Count: 1,
	}
	if _, err := s.Kube.CoreV1().Events(metav1.NamespaceDefault).Create(ctx, ev, metav1.CreateOptions{}); err != nil {
		// not marked said: the next pass tries again
		s.Log.Error(err, "tool grant refused: event", "project", p.Name)
		return
	}
	s.toolMu.Lock()
	if s.grantRefusedSaid == nil {
		s.grantRefusedSaid = map[string]int64{}
	}
	s.grantRefusedSaid[key] = p.Generation
	s.toolMu.Unlock()
}

func granted(gs []c4v1.Grant, tree string) bool {
	for _, g := range gs {
		if g.Tree == tree && len(g.Paths) == 0 {
			return true
		}
	}
	return false
}

func (s *Server) spreadDone(project, view string) bool {
	s.toolMu.Lock()
	defer s.toolMu.Unlock()
	return s.spread[project+" "+view]
}

func (s *Server) unmarkSpread(project, view string) {
	s.toolMu.Lock()
	defer s.toolMu.Unlock()
	delete(s.spread, project+" "+view)
}

func (s *Server) markSpread(project, view string) {
	s.toolMu.Lock()
	defer s.toolMu.Unlock()
	if s.spread == nil {
		s.spread = map[string]bool{}
	}
	s.spread[project+" "+view] = true
}

// reconcileFarmTools keeps farm-wide tools where they belong, from the
// HUD's loop: every offered version in every project, the projects made
// since included, and the grants of versions no longer offered taken
// back where no job uses them.
func (s *Server) reconcileFarmTools(ctx context.Context, m *model) {
	if s.Client == nil || s.Stores == nil || m == nil {
		return
	}
	var l c4v1.ToolList
	if err := s.Client.List(ctx, &l, client.InNamespace(s.Namespace)); err != nil {
		return
	}
	offered, old := map[string]bool{}, map[string]bool{}
	for _, t := range l.Items {
		for _, x := range t.Status.Versions {
			if x.Version != t.Status.Version {
				old[x.View] = true
				continue
			}
			offered[x.View] = true
			if err := s.spreadTool(ctx, m, x); err != nil {
				s.Log.V(1).Info("farm tool", "tool", t.Name, "version", x.Version, "error", err.Error())
			}
		}
		for _, e := range t.Status.Earlier {
			old[e.View] = true
		}
	}
	for _, p := range m.projects {
		// Only under scope Grants, not wherever grants are listed: under
		// scope Store a project reads only granted trees just while it
		// lists one, so a prune that took its last grant would open its
		// whole store. Granting a tool (spreadTool) reads Restricted:
		// adding a grant never widens anything.
		if p.Spec.Scope != c4v1.ScopeGrants {
			continue
		}
		used := map[string]bool{}
		for _, j := range m.jobs {
			if j.project != p.Name {
				continue
			}
			for _, in := range j.job.Spec.Inputs {
				used[in.Materialization] = true
			}
		}
		drop := func(g c4v1.Grant) bool {
			return old[g.Tree] && !offered[g.Tree] && len(g.Paths) == 0 && !used[inputMaterialization(g.Tree)]
		}
		if !slices.ContainsFunc(p.Spec.Grants, drop) {
			continue
		}
		var dropped []string
		err := s.editGrants(ctx, p.Name, func(cur *c4v1.Project) bool {
			dropped = dropped[:0]
			for _, g := range cur.Spec.Grants {
				if drop(g) {
					dropped = append(dropped, g.Tree)
				}
			}
			cur.Spec.Grants = slices.DeleteFunc(cur.Spec.Grants, drop)
			return len(dropped) > 0
		})
		if err != nil {
			s.Log.V(1).Info("farm tool grants", "project", p.Name, "error", err.Error())
			continue
		}
		for _, tree := range dropped {
			s.unmarkSpread(p.Name, tree)
		}
	}
}

// editGrants changes a project's grants as edit says, on the project read
// from the API server and written with its resourceVersion: a grant
// someone changed meanwhile (a person, another manager's HUD) is never
// written over, since the list is replaced whole. On a conflict it reads
// again and edits that. edit reports whether it changed anything.
func (s *Server) editGrants(ctx context.Context, name string, edit func(*c4v1.Project) bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur c4v1.Project
		if err := s.reader().Get(ctx, types.NamespacedName{Name: name}, &cur); err != nil {
			return err
		}
		patch := client.MergeFromWithOptions(cur.DeepCopy(), client.MergeFromWithOptimisticLock{})
		if !edit(&cur) {
			return nil
		}
		return s.Client.Patch(ctx, &cur, patch)
	})
}

// projectTools are the Tools a project may use: its namespace's (scope
// project) and the farm's (scope farm), a project's shadowing a farm one
// of the same name. Only published tools (a version in use) count;
// agent configurations have none.
func (s *Server) projectTools(ctx context.Context, m *model, project string) (map[string]c4v1.Tool, map[string]string, error) {
	ns := m.homeNamespace(project)
	out, scope := map[string]c4v1.Tool{}, map[string]string{}
	for _, x := range []struct{ ns, scope string }{{s.Namespace, "farm"}, {ns, "project"}} {
		if x.ns == "" {
			continue
		}
		var l c4v1.ToolList
		if err := s.Client.List(ctx, &l, client.InNamespace(x.ns)); err != nil {
			return nil, nil, err
		}
		for _, t := range l.Items {
			if len(t.Status.Versions) == 0 {
				continue
			}
			out[t.Name], scope[t.Name] = t, x.scope
		}
	}
	return out, scope, nil
}

// toolRefs are a project's published tools at the versions in use
// (authoring.Farm's Tools).
func (s *Server) toolRefs(ctx context.Context, m *model, project string) []authoring.ToolRef {
	tools, scope, err := s.projectTools(ctx, m, project)
	if err != nil {
		return nil
	}
	var out []authoring.ToolRef
	for name, t := range tools {
		if t.Status.Version == "" {
			continue
		}
		out = append(out, authoring.ToolRef{Name: name, Version: t.Status.Version, View: t.Spec.View, Image: t.Status.Image, Scope: scope[name]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// findVersion is a Tool's version v<N>, or the version whose tree is a C4
// ID, from its versions or the earlier ones; nil when it has none.
func findVersion(t *c4v1.Tool, version string) *c4v1.ToolVersion {
	byView := strings.HasPrefix(version, "c4")
	for i := range t.Status.Versions {
		if x := &t.Status.Versions[i]; x.Version == version || (byView && x.View == version) {
			return x
		}
	}
	for _, e := range t.Status.Earlier {
		if e.Version == version || (byView && e.View == version) {
			x := earlierVersion(e)
			return &x
		}
	}
	return nil
}

// offered says whether a version may run: its test passed, or it is a
// person's tool offered untested.
func offered(ver *c4v1.ToolVersion) bool {
	return ver.Test.State == c4v1.ToolTestOK || ver.Test.State == c4v1.ToolTestUntested
}

// toolAt is a published tool at a version, read from its tree in the
// project's store (authoring.Farm's Tool): "" for the one in use, or v<N>
// or a tree's C4 ID for any version offered, the earlier ones too, so a
// job that ran one can run it again. Only a tree that was a version of
// the tool resolves, and only one that passed its test or was offered
// untested: a tree with the tool's name that was never published, or
// whose test failed, is refused.
func (s *Server) toolAt(ctx context.Context, m *model, project, name, version string) (*schema.Tool, authoring.ToolRef, error) {
	tools, scope, err := s.projectTools(ctx, m, project)
	if err != nil {
		return nil, authoring.ToolRef{}, err
	}
	t, ok := tools[name]
	if !ok {
		return nil, authoring.ToolRef{}, fmt.Errorf("%w: %s in %s", authoring.ErrNoTool, name, project)
	}
	if version == "" {
		if t.Status.Version == "" {
			return nil, authoring.ToolRef{}, fmt.Errorf("%w: %s has no version offered in %s yet", authoring.ErrNoTool, name, project)
		}
		version = t.Status.Version
	}
	ver := findVersion(&t, version)
	if ver == nil {
		return nil, authoring.ToolRef{}, fmt.Errorf("%w: %s has no %s in %s", authoring.ErrNoTool, name, version, project)
	}
	if !offered(ver) {
		return nil, authoring.ToolRef{}, fmt.Errorf("%w: %s %s is not offered (its test is %s)", authoring.ErrNoTool, name, ver.Version, ver.Test.State)
	}
	ref := authoring.ToolRef{Name: name, Version: ver.Version, View: ver.View, Image: ver.Image, Scope: scope[name]}
	tt, err := s.readPublished(ctx, project, ver.View)
	if err != nil {
		return nil, ref, err
	}
	return tt.tool, ref, nil
}

// toolTree is a published tree as read: its tool.yaml, parsed and as
// written, and its tool.lock.
type toolTree struct {
	tool *schema.Tool
	doc  []byte
	lock *schema.Lock
}

// readPublished reads a published tree from a project's store.
func (s *Server) readPublished(ctx context.Context, project, view string) (*toolTree, error) {
	if s.Stores == nil {
		return nil, errors.New("the farm has no stores")
	}
	st, err := s.Stores(ctx, project)
	if err != nil || st == nil {
		return nil, fmt.Errorf("%s's store cannot be reached just now", project)
	}
	id, err := c4.Parse(view)
	if err != nil {
		return nil, fmt.Errorf("%q is not a C4 ID", view)
	}
	id = s.viewNow(ctx, st, project, id)
	tree, err := c4view.Load(ctx, id, c4view.StoreRecords(st), 16)
	if err != nil {
		return nil, fmt.Errorf("%s's store does not hold the tree %s", project, view)
	}
	doc, ok, err := readFile(ctx, st, tree, toolFile, 1<<20)
	if err != nil || !ok {
		return nil, fmt.Errorf("the tree %s has no readable %s", view, toolFile)
	}
	tool, perr := schema.ParseTool(doc)
	if len(perr) > 0 {
		return nil, fmt.Errorf("the tree %s: %s", view, perr[0].Message)
	}
	out := &toolTree{tool: tool, doc: doc, lock: &schema.Lock{}}
	if b, ok, err := readFile(ctx, st, tree, lockFile, 1<<20); err == nil && ok {
		if l, lerr := schema.ParseLock(b); len(lerr) == 0 {
			out.lock = l
		}
	}
	return out, nil
}

// readTool is the tool.yaml of a published tree in a project's store.
func (s *Server) readTool(ctx context.Context, project, view string) (*schema.Tool, error) {
	tt, err := s.readPublished(ctx, project, view)
	if err != nil {
		return nil, err
	}
	return tt.tool, nil
}

// handleTools is GET /tools/{project}.
func (s *Server) handleTools(w http.ResponseWriter, r *http.Request) {
	v := s.withViewer(w, r)
	if v == nil {
		return
	}
	m := s.current()
	project := r.PathValue("project")
	if m == nil || !v.Sees(project) {
		fail(w, http.StatusNotFound, "no project %s", project)
		return
	}
	tools, scope, err := s.projectTools(r.Context(), m, project)
	if err != nil {
		s.Log.Error(err, "tools", "project", project)
		fail(w, http.StatusBadGateway, "the farm's tools cannot be read just now; try again shortly")
		return
	}
	out := api.ToolListResponse{Tools: []api.ToolSummary{}}
	for name, t := range tools {
		if t.Status.Version == "" {
			continue // nothing offered yet
		}
		out.Tools = append(out.Tools, summary(t, scope[name]))
	}
	sort.Slice(out.Tools, func(i, j int) bool { return out.Tools[i].Name < out.Tools[j].Name })
	writeJSON(w, http.StatusOK, out)
}

func summary(t c4v1.Tool, scope string) api.ToolSummary {
	out := api.ToolSummary{Name: t.Name, Title: t.Status.Title, Summary: t.Status.Summary, Kind: t.Status.Kind,
		Version: t.Status.Version, View: t.Spec.View, Image: t.Status.Image, Scope: scope}
	if ver := findVersion(&t, t.Status.Version); ver != nil {
		out.Untested = ver.Test.State == c4v1.ToolTestUntested
	}
	return out
}

func testState(t c4v1.ToolTest) api.ToolTestState {
	return api.ToolTestState{Job: t.Job, State: t.State, Seconds: t.Seconds, Reason: t.Reason}
}

// handleTool is GET /tools/{project}/{tool}[?version=v<N>|c4…].
func (s *Server) handleTool(w http.ResponseWriter, r *http.Request) {
	v := s.withViewer(w, r)
	if v == nil {
		return
	}
	m := s.current()
	project, name := r.PathValue("project"), r.PathValue("tool")
	if m == nil || !v.Sees(project) {
		fail(w, http.StatusNotFound, "no project %s", project)
		return
	}
	ctx := r.Context()
	tools, scope, err := s.projectTools(ctx, m, project)
	if err != nil {
		s.Log.Error(err, "tools", "project", project)
		fail(w, http.StatusBadGateway, "the farm's tools cannot be read just now; try again shortly")
		return
	}
	t, ok := tools[name]
	if !ok {
		fail(w, http.StatusNotFound, "no tool %s in %s", name, project)
		return
	}
	version := r.URL.Query().Get("version")
	if version == "" {
		version = t.Status.Version
	}
	ver := findVersion(&t, version)
	if ver == nil {
		fail(w, http.StatusNotFound, "tool %s has no version %s", name, orElse(version, "offered yet"))
		return
	}
	out := api.ToolDetail{ToolSummary: summary(t, scope[name])}
	out.Version, out.View, out.Image = ver.Version, ver.View, ver.Image
	if ver.Title != "" || ver.Kind != "" {
		out.Title, out.Summary, out.Kind = ver.Title, ver.Summary, ver.Kind
	}
	out.Untested = ver.Test.State == c4v1.ToolTestUntested
	ts := testState(ver.Test)
	out.Test = &ts
	for _, x := range t.Status.Versions {
		out.Versions = append(out.Versions, api.ToolVersionInfo{Version: x.Version, View: x.View, Image: x.Image, By: x.By,
			At: x.At.UTC().Format(time.RFC3339), Test: testState(x.Test)})
	}
	for _, e := range t.Status.Earlier {
		x := earlierVersion(e)
		out.Earlier = append(out.Earlier, api.ToolVersionInfo{Version: x.Version, View: x.View, Image: x.Image, Test: testState(x.Test)})
	}
	tt, err := s.readPublished(ctx, project, ver.View)
	if err != nil {
		fail(w, http.StatusBadGateway, "%s %s: %v", name, ver.Version, err)
		return
	}
	tool := tt.tool
	if out.Kind == "" {
		out.Title, out.Summary, out.Kind = tool.Title, tool.Summary, tool.Kind
	}
	out.Tool, _ = schema.ToJSON(tt.doc)
	out.Params, _ = json.Marshal(tool.Params)
	out.ParamSchema = paramSchema(tool.Params)
	if tool.Frames != nil {
		out.Frames, _ = json.Marshal(tool.Frames)
	}
	if b, _ := json.Marshal(tool.Needs); string(b) != "{}" {
		out.Needs = b
	}
	writeJSON(w, http.StatusOK, out)
}

// rangeExpr is an OpenJD RANGE_EXPR as a pattern: frames and ranges with
// an optional step, comma-separated (1-100, 1001-1100:5,1200).
const rangeExpr = `^\s*-?[0-9]+(\s*-\s*-?[0-9]+(\s*:\s*-?[0-9]+)?)?(\s*,\s*-?[0-9]+(\s*-\s*-?[0-9]+(\s*:\s*-?[0-9]+)?)?)*\s*$`

// paramSchema is the JSON Schema of a submission's `with` for a tool's
// params, in Open Job Description's types. A param is required when it
// has no default (a from fills a form, not a submission); x-show and
// x-from carry the tool's show and from for a form to draw.
func paramSchema(params []schema.Param) map[string]any {
	props := map[string]any{}
	var required []string
	for i := range params {
		p := &params[i]
		s := map[string]any{}
		switch p.Type {
		case "INT":
			s["type"] = "integer"
		case "FLOAT":
			s["type"] = "number"
		case "BOOL":
			s["type"] = "boolean"
		case "RANGE_EXPR":
			s["type"], s["pattern"] = "string", rangeExpr
		case "LIST[STRING]", "LIST[PATH]":
			s["type"], s["items"] = "array", map[string]any{"type": "string"}
		case "LIST[INT]":
			s["type"], s["items"] = "array", map[string]any{"type": "integer"}
		case "LIST[FLOAT]":
			s["type"], s["items"] = "array", map[string]any{"type": "number"}
		default: // STRING, PATH
			s["type"] = "string"
		}
		if p.Description != "" {
			s["description"] = p.Description
		}
		if p.Default != nil {
			s["default"] = p.Default
		}
		if len(p.AllowedValues) > 0 {
			s["enum"] = p.AllowedValues
		}
		if p.MinValue != nil {
			s["minimum"] = *p.MinValue
		}
		if p.MaxValue != nil {
			s["maximum"] = *p.MaxValue
		}
		if p.MinLength != nil {
			s["minLength"] = *p.MinLength
		}
		if p.MaxLength != nil {
			s["maxLength"] = *p.MaxLength
		}
		if p.Show != "" {
			s["x-show"] = p.Show
		}
		if p.From != "" {
			s["x-from"] = p.From
		}
		props[p.Name] = s
		// A range the job's frames fill (from shot.frames or
		// scene.frames) is not asked for; any other parameter with no
		// default is, even one a front end finds (from scene.selection),
		// as the farm's check says.
		if p.Required() && !(p.Type == "RANGE_EXPR" && (p.From == "shot.frames" || p.From == "scene.frames")) {
			required = append(required, p.Name)
		}
	}
	out := map[string]any{"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "object",
		"properties": props, "additionalProperties": false}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// handleSchema is GET /schema/{format}: the submit/1, tool/1, lock/1 and
// card/1 JSON Schemas, the act/v1 and device/v1 records', and the farm
// book's segments' (book/v1).
func (s *Server) handleSchema(w http.ResponseWriter, r *http.Request) {
	var b []byte
	switch r.PathValue("format") {
	case "submit":
		b = schema.SubmitSchema()
	case "tool":
		b = schema.ToolSchema()
	case "lock":
		b = schema.LockSchema()
	case "card":
		b = schema.CardSchema()
	case "act":
		b = schema.ActSchema()
	case "device":
		b = schema.DeviceSchema()
	case "request":
		b = schema.RequestSchema()
	case "book":
		b = schema.BookSchema()
	default:
		fail(w, http.StatusNotFound, "no schema %s: there are submit, tool, lock, card, act, device, request and book", r.PathValue("format"))
		return
	}
	w.Header().Set("Content-Type", "application/schema+json")
	w.Write(b)
}

// settleToolTests ends the tests of published versions whose jobs have
// finished: a test passes when its job succeeded and every path its
// expect lists is in the job's output, and the version is then offered.
// Run from the HUD's loop; every replica may, and an update is safe to
// repeat.
func (s *Server) settleToolTests(ctx context.Context, m *model) {
	if s.Client == nil || m == nil {
		return
	}
	var l c4v1.ToolList
	if err := s.Client.List(ctx, &l); err != nil {
		return
	}
	for _, t := range l.Items {
		for _, ver := range t.Status.Versions {
			if ver.Test.State != c4v1.ToolTestRunning || ver.Test.Job == "" {
				continue
			}
			test, done := s.testOutcome(ctx, m, t, ver)
			if !done {
				continue
			}
			if err := s.endTest(ctx, m, types.NamespacedName{Namespace: t.Namespace, Name: t.Name}, ver.Version, test); err != nil {
				s.Log.Error(err, "tool test", "tool", t.Namespace+"/"+t.Name, "version", ver.Version)
			}
		}
	}
}

// testOutcome is how a version's test job went, once it has finished.
func (s *Server) testOutcome(ctx context.Context, m *model, t c4v1.Tool, ver c4v1.ToolVersion) (c4v1.ToolTest, bool) {
	test := ver.Test
	ns, name, _ := strings.Cut(test.Job, "/")
	var job c4v1.WorkJob
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &job); err != nil {
		if apierrors.IsNotFound(err) {
			test.State, test.Reason = c4v1.ToolTestFailed, "the test job was deleted before it finished"
			return test, true
		}
		return test, false
	}
	end := time.Now()
	if job.Status.Finished != nil {
		end = job.Status.Finished.Time
	}
	test.Seconds = int64(end.Sub(job.CreationTimestamp.Time).Seconds())
	switch job.Status.Phase {
	case "Succeeded":
	case "Failed":
		test.State, test.Reason = c4v1.ToolTestFailed, "the test job failed"
		if c := failedReason(&job); c != "" {
			test.Reason += ": " + c
		}
		return test, true
	default:
		return ver.Test, false
	}
	project := orElse(ver.Project, m.nsProject[ns])
	tool, err := s.readTool(ctx, project, ver.View)
	if err != nil {
		test.State, test.Reason = c4v1.ToolTestFailed, err.Error()
		return test, true
	}
	if tool.Test == nil || len(tool.Test.Expect) == 0 {
		test.State = c4v1.ToolTestOK
		return test, true
	}
	if job.Status.Output == nil || job.Status.Output.View == "" {
		test.State, test.Reason = c4v1.ToolTestFailed, "the test job succeeded without an output"
		return test, true
	}
	st, err := s.Stores(ctx, m.nsProject[ns])
	if err != nil || st == nil {
		return ver.Test, false
	}
	oid, err := c4.Parse(job.Status.Output.View)
	if err != nil {
		test.State, test.Reason = c4v1.ToolTestFailed, "the test job's output is not a view"
		return test, true
	}
	out, err := c4view.Load(ctx, s.viewNow(ctx, st, m.nsProject[ns], oid), c4view.StoreRecords(st), 16)
	if err != nil {
		return ver.Test, false
	}
	have := map[string]bool{}
	for _, f := range out.Files {
		have[f.Path] = true
	}
	var missing []string
	for _, p := range tool.Test.Expect {
		if !have[strings.TrimPrefix(path.Clean("/"+p), "/")] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		test.State, test.Reason = c4v1.ToolTestFailed, "the test did not write "+strings.Join(missing, ", ")
		return test, true
	}
	test.State = c4v1.ToolTestOK
	return test, true
}

// failedReason is what a failed job's conditions say.
func failedReason(j *c4v1.WorkJob) string {
	for _, c := range j.Status.Conditions {
		if c.Status == metav1.ConditionTrue && c.Message != "" && (c.Type == "NeedsPerson" || c.Type == "Failed") {
			return c.Message
		}
	}
	return ""
}

// endTest records a version's test result in its status and the book,
// and offers the version when it passed.
func (s *Server) endTest(ctx context.Context, m *model, key types.NamespacedName, version string, test c4v1.ToolTest) error {
	var ver c4v1.ToolVersion
	var obj c4v1.Tool
	for try := 0; ; try++ {
		if err := s.Client.Get(ctx, key, &obj); err != nil {
			return err
		}
		found := false
		for i := range obj.Status.Versions {
			if obj.Status.Versions[i].Version == version && obj.Status.Versions[i].Test.State == c4v1.ToolTestRunning {
				obj.Status.Versions[i].Test = test
				ver, found = obj.Status.Versions[i], true
			}
		}
		if !found {
			return nil // another replica ended it
		}
		err := s.Client.Status().Update(ctx, &obj)
		if err == nil {
			break
		}
		if !apierrors.IsConflict(err) || try > 4 {
			return err
		}
	}
	note := fmt.Sprintf("%s %s passed its test (%s)", key.Name, version, test.Job)
	reason := "TestPassed"
	if test.State != c4v1.ToolTestOK {
		note = fmt.Sprintf("%s %s failed its test (%s): %s", key.Name, version, orElse(test.Job, "no job"), test.Reason)
		reason = "TestFailed"
	}
	s.record(ctx, &obj, "Tool", "c4-hud", reason, note, bookNote{actor: "c4-hud", kind: "tool-test"})
	if test.State != c4v1.ToolTestOK {
		return nil
	}
	return s.offer(ctx, m, key, ver)
}

// orElse is s, or d when s is empty.
func orElse(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// otherNetwork is what a needs.network names besides the licence servers.
func otherNetwork(names []string) []string {
	var out []string
	for _, n := range names {
		if n != "licences" {
			out = append(out, n)
		}
	}
	return out
}
