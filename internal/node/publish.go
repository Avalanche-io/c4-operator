package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Avalanche-io/c4"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/capture"
	"github.com/Avalanche-io/c4-operator/internal/durable"
	"github.com/Avalanche-io/c4-operator/internal/layer"
	"github.com/Avalanche-io/c4-operator/internal/metrics"
	"github.com/Avalanche-io/c4-operator/internal/overlay"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	"github.com/Avalanche-io/c4-operator/internal/view"
)

// Volume is what the daemon remembers about a published volume, between
// NodePublishVolume and NodeUnpublishVolume (which carries only the
// volume ID and target path).
type Volume struct {
	ID              string    `json:"id"`
	Target          string    `json:"target"`
	Project         string    `json:"project"`
	Partition       string    `json:"partition"`
	Namespace       string    `json:"namespace"`
	Pod             string    `json:"pod"`
	PodUID          string    `json:"podUID"`
	Materialization string    `json:"materialization"`
	View            string    `json:"view"`
	Layers          []string  `json:"layers"`
	Capture         bool      `json:"capture"`
	ReadOnly        bool      `json:"readOnly"`
	Class           string    `json:"class,omitempty"`
	Published       time.Time `json:"published"`
	// Detached says the volume's mount was busy when it was unmounted and
	// was only detached: something may still write its upper, so capture
	// copies its files and never links them. Kept across kubelet's retries,
	// and across a publish of the same volume again (upperMayBeWritten).
	Detached bool `json:"detached,omitempty"`
	// CaptureError is the last failed capture's error, kept across
	// kubelet's retries so the pod's egress note says it until a capture
	// succeeds (the record goes then).
	CaptureError string `json:"captureError,omitempty"`
}

// egress is the egress note for a capture done bytes of of in: progress,
// with the last failed capture's error until one succeeds.
func (v *Volume) egress(done, of int64) Egress {
	return Egress{Bytes: done, Of: of, Error: v.CaptureError}
}

// PublishRequest is a NodePublishVolume call.
type PublishRequest struct {
	VolumeID string
	Target   string
	ReadOnly bool
	Context  map[string]string
	Secrets  map[string]string
}

func (d *Daemon) volumePath(id string) string {
	return filepath.Join(d.volDir(), safeName(id)+".json")
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, s)
}

func (d *Daemon) loadVolume(id string) (*Volume, error) {
	data, err := os.ReadFile(d.volumePath(id))
	if err != nil {
		return nil, err
	}
	var v Volume
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// saveVolume writes v's record durably: through core's durable writer (a
// temp file of its own beside the record, synced, then renamed over it),
// then a sync of the directory, which makes the rename durable. A record
// is reported saved only once a power loss can't leave it short: the
// record is what an unpublish finds the pod's upper by.
func (d *Daemon) saveVolume(v *Volume) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return durable.WriteFile(d.volumePath(v.ID), data, 0o600, d.syncDir)
}

// recordAndMount records vol, then mounts it: the record comes first, so
// an unpublish after a crash between the two still finds and cleans it,
// and a record that can't be saved fails the publish before any mount.
func (d *Daemon) recordAndMount(vol *Volume, lowers []string, upper, work string) error {
	if err := d.saveVolume(vol); err != nil {
		return err
	}
	mount := d.mount
	if mount == nil {
		mount = overlay.Mount
	}
	return mount(vol.Target, lowers, upper, work)
}

// Volumes lists the published volumes.
func (d *Daemon) Volumes() []*Volume {
	matches, _ := filepath.Glob(filepath.Join(d.volDir(), "*.json"))
	var out []*Volume
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		var v Volume
		if json.Unmarshal(data, &v) == nil {
			out = append(out, &v)
		}
	}
	return out
}

func (d *Daemon) volumeDirs(part, id string) (upper, work string) {
	base := filepath.Join(d.Cfg.Root, "p", part, "vols", safeName(id))
	return filepath.Join(base, "upper"), filepath.Join(base, "work")
}

// Publish authenticates the pod, makes its view's layers present, and
// mounts the view at the target path.
func (d *Daemon) Publish(ctx context.Context, req PublishRequest) (err error) {
	start := time.Now()
	outcome, project, class := "failed", "", req.Context[c4v1.VolumeAttrClass]
	defer func() {
		metrics.NodePublish.WithLabelValues(project, class, outcome).Observe(time.Since(start).Seconds())
	}()

	if v, err := d.loadVolume(req.VolumeID); err == nil {
		if mounted, _ := overlay.IsMounted(v.Target); mounted && v.Target == req.Target {
			outcome, project = "warm", v.Project
			return nil
		}
	}

	ns := req.Context["csi.storage.k8s.io/pod.namespace"]
	podName := req.Context["csi.storage.k8s.io/pod.name"]
	podUID := req.Context["csi.storage.k8s.io/pod.uid"]
	if d.Reviewer != nil {
		id, err := d.Reviewer.VerifyPod(ctx, req.Context, req.Secrets)
		if err != nil {
			return fmt.Errorf("pod identity: %w", err)
		}
		ns, podName, podUID = id.Namespace, id.PodName, id.PodUID
	}
	if req.Context["csi.storage.k8s.io/ephemeral"] != "true" {
		return errors.New("only inline ephemeral volumes are supported")
	}
	name := req.Context[c4v1.VolumeAttrMaterialization]
	if name == "" {
		return errors.New("volume attribute materialization is required")
	}
	p, err := d.Projects.ForNamespace(ctx, ns)
	if err != nil {
		return err
	}
	project = p.Name
	mat, err := d.materialization(ctx, ns, name)
	if err != nil {
		return fmt.Errorf("materialization %s/%s: %w", ns, name, err)
	}
	if mat.Status.Phase != c4v1.PhaseReady || mat.Status.ObservedGeneration != mat.Generation || mat.Status.ViewID == "" {
		return fmt.Errorf("materialization %s/%s is not ready (phase %q)", ns, name, mat.Status.Phase)
	}
	if mat.Status.Project != "" && mat.Status.Project != p.Name {
		return fmt.Errorf("materialization %s/%s was resolved for project %s, not %s", ns, name, mat.Status.Project, p.Name)
	}
	// A Project change (a revoked grant, new shards) re-resolves its
	// Materializations; until that lands, the old resolution is not used.
	if mat.Status.ProjectGeneration != p.Generation {
		return fmt.Errorf("materialization %s/%s was resolved under project %s generation %d, now %d; re-resolving",
			ns, name, p.Name, mat.Status.ProjectGeneration, p.Generation)
	}
	target, err := c4.Parse(mat.Status.ViewID)
	if err != nil {
		return err
	}
	pc, err := d.projectCtx(ctx, p)
	if err != nil {
		return err
	}

	// the pod shows as preparing while its inputs arrive
	pctx, preflightDone := d.preflightNote(ctx, ns, podName, podUID)
	defer preflightDone()
	st, how, err := d.ensureStack(pctx, pc, target, mat)
	if err != nil {
		return err
	}
	vol := &Volume{
		ID: req.VolumeID, Target: req.Target, Project: p.Name, Partition: pc.part,
		Namespace: ns, Pod: podName, PodUID: podUID, Materialization: name, View: target.String(),
		Layers: st.Layers, ReadOnly: req.ReadOnly, Class: class, Published: time.Now(),
		Capture: !req.ReadOnly && req.Context[c4v1.VolumeAttrCapture] != "false",
	}
	// Published again, the volume takes over the upper its earlier record
	// names, and this record replaces that one. What the earlier one knew
	// about the upper is carried over, or it would be lost here.
	vol.Detached = d.upperMayBeWritten(vol.ID, vol.Partition)
	var upper, work string
	if !req.ReadOnly {
		upper, work = d.volumeDirs(pc.part, req.VolumeID)
		for _, dir := range []string{upper, work} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		// The merged root takes the upper's mode: writable by any
		// container user, like an emptyDir.
		if err := os.Chmod(upper, layer.DirMode); err != nil {
			return err
		}
	}
	if err := d.recordAndMount(vol, pc.layers.Dirs(st), upper, work); err != nil {
		return err
	}
	pc.layers.Touch(st)
	d.rememberView(pc, mat, target)
	metrics.NodeMounts.WithLabelValues(p.Name).Inc()
	metrics.NodeMaterialized.WithLabelValues(p.Name).Add(float64(mat.Status.Bytes))
	outcome = how
	d.Log.Info("published", "pod", ns+"/"+podName, "materialization", name, "view", target.String(),
		"layers", len(st.Layers), "outcome", how, "seconds", time.Since(start).Seconds())
	return nil
}

// ensureStack makes the layers of a view present, once per (partition,
// view) no matter how many publishes ask: the work runs detached from the
// caller, so kubelet's retry after a timeout joins it.
func (d *Daemon) ensureStack(ctx context.Context, pc *projectCtx, target c4.ID, mat *c4v1.Materialization) (*layer.Stack, string, error) {
	if st, ok := pc.layers.Stack(target); ok {
		return st, "warm", nil
	}
	type result struct {
		st  *layer.Stack
		how string
	}
	ch := d.stacks.DoChan(pc.part+"/"+target.String(), func() (any, error) {
		bctx, cancel := context.WithTimeout(context.Background(), d.Cfg.PublishTimeout)
		defer cancel()
		st, how, err := d.buildStack(bctx, pc, target, d.baseCandidates(pc, mat, target))
		return result{st, how}, err
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return nil, "", r.Err
		}
		res := r.Val.(result)
		return res.st, res.how, nil
	case <-ctx.Done():
		return nil, "", fmt.Errorf("view %s is still being prepared; kubelet will retry: %w", target, ctx.Err())
	}
}

// baseCandidates lists views this node may already hold that are likely
// close to target: the Materialization's changeset chain, newest first,
// and the view this node last built for the same Materialization.
func (d *Daemon) baseCandidates(pc *projectCtx, mat *c4v1.Materialization, target c4.ID) []c4.ID {
	var out []c4.ID
	seen := map[c4.ID]bool{target: true}
	add := func(s string) {
		id, err := c4.Parse(s)
		if err != nil || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for i := len(mat.Status.Layers) - 1; i >= 0; i-- {
		add(mat.Status.Layers[i])
	}
	if b, err := os.ReadFile(d.lastViewPath(pc, mat)); err == nil {
		add(strings.TrimSpace(string(b)))
	}
	return out
}

func (d *Daemon) lastViewPath(pc *projectCtx, mat *c4v1.Materialization) string {
	return filepath.Join(pc.cache.Dir(), "stacks", "mat-"+safeName(mat.Namespace+"."+mat.Name))
}

func (d *Daemon) rememberView(pc *projectCtx, mat *c4v1.Materialization, v c4.ID) {
	os.WriteFile(d.lastViewPath(pc, mat), []byte(v.String()), 0o600)
}

// buildStack stacks one delta on a stack this node holds when the change
// is small, and otherwise builds the view as one full layer.
func (d *Daemon) buildStack(ctx context.Context, pc *projectCtx, target c4.ID, bases []c4.ID) (*layer.Stack, string, error) {
	rs := d.records(pc)
	for _, b := range bases {
		base, ok := pc.layers.Stack(b)
		if !ok || len(base.Layers) >= layer.MaxDepth {
			continue
		}
		changes, stats, err := view.Diff(ctx, b, target, rs)
		if err != nil {
			return nil, "", err
		}
		if stats.Adds+stats.Removes+stats.Opaques > max(64, base.Files/2) {
			continue
		}
		var objs []view.Object
		files := base.Files
		for _, c := range changes {
			switch {
			case c.Op == view.OpRemove:
				files--
			case c.Entry != nil && !c.Entry.IsDir() && !view.IsLink(c.Entry):
				objs = append(objs, view.Object{ID: c.Entry.C4ID, Size: c.Entry.Size, Exec: view.IsExec(c.Entry)})
				files++
			}
		}
		if err := d.ensureObjects(ctx, pc, objs); err != nil {
			return nil, "", err
		}
		meta, err := pc.layers.BuildDelta(b, target, changes)
		if err != nil {
			return nil, "", err
		}
		metrics.NodeLayerBuilds.WithLabelValues(pc.p.Name, "delta").Inc()
		metrics.NodeLayerFiles.WithLabelValues("delta").Add(float64(meta.Entries))
		st := &layer.Stack{View: target.String(), Layers: append([]string{meta.Key}, base.Layers...), Base: base.Base, Files: files, Built: time.Now()}
		return st, "delta", pc.layers.SaveStack(st)
	}

	v, err := view.Load(ctx, target, rs, 32)
	if err != nil {
		return nil, "", err
	}
	if err := d.ensureObjects(ctx, pc, v.Objects()); err != nil {
		return nil, "", err
	}
	meta, err := pc.layers.BuildFull(v)
	if err != nil {
		return nil, "", err
	}
	metrics.NodeLayerBuilds.WithLabelValues(pc.p.Name, "full").Inc()
	metrics.NodeLayerFiles.WithLabelValues("full").Add(float64(meta.Entries))
	st := &layer.Stack{View: target.String(), Layers: []string{meta.Key}, Base: target.String(), Files: len(v.Files), Built: time.Now()}
	return st, "cold", pc.layers.SaveStack(st)
}

// Unpublish unmounts a volume, captures what its pod wrote, records the
// result on the pod, and removes the volume's private directories. The
// volume is not released until its outputs are stored.
func (d *Daemon) Unpublish(ctx context.Context, volumeID, target string) error {
	vol, err := d.loadVolume(volumeID)
	if errors.Is(err, os.ErrNotExist) {
		// No record, but an upper that holds anything is a pod's output:
		// kept and said, never unmounted over and answered done. An empty
		// one has nothing to lose.
		if held := d.uppersHolding(volumeID); len(held) > 0 {
			return d.stranded(ctx, volumeID, target, "the node has no record of it, and its upper holds what the pod wrote", held)
		}
		if err := overlay.Unmount(target); err != nil {
			return err
		}
		os.Remove(target)
		return nil
	}
	if err != nil {
		// The record is there and won't read: what it would say (the
		// upper's partition, the view it was taken over) can't be known,
		// so nothing is guessed, captured, moved or deleted.
		return d.stranded(ctx, volumeID, target, fmt.Sprintf("the node's record of it (%s) could not be read (%v)", d.volumePath(volumeID), err), d.uppersOf(volumeID))
	}
	if err := d.unmountVolume(vol); err != nil {
		return err
	}
	metrics.NodeMounts.WithLabelValues(vol.Project).Dec()
	if vol.Capture {
		if err := d.capture(ctx, vol); err != nil {
			return err
		}
	}
	upper, _ := d.volumeDirs(vol.Partition, vol.ID)
	os.RemoveAll(filepath.Dir(upper))
	os.Remove(d.volumePath(vol.ID))
	os.Remove(vol.Target)
	return nil
}

// unmountVolume unmounts the volume's overlay and settles vol.Detached, in
// memory and on disk: false only when this call knows nothing can write
// the upper any more.
//
// Whether the mount was busy, and so only detached, is saved before the
// unmount is tried: were the daemon to die between a detach and the save,
// a retry would find nothing mounted and take a still-writable upper for a
// dead one. Saved first, the worst a crash, or a volume that was never
// mounted, leaves is an upper copied that could have been linked.
func (d *Daemon) unmountVolume(vol *Volume) error {
	marked := !vol.Detached
	if marked {
		vol.Detached = true
		if err := d.saveVolume(vol); err != nil {
			return err
		}
	}
	clean, _, err := d.unmountBusy(vol.Target)
	if err != nil {
		return err
	}
	// Cleared only by the call that set it and then unmounted outright:
	// a call that finds nothing mounted knows nothing about the upper.
	if marked && clean {
		vol.Detached = false
		if err := d.saveVolume(vol); err != nil {
			return err
		}
	}
	return nil
}

// unmountBusy is overlay.UnmountBusy, or what a test puts in its place.
func (d *Daemon) unmountBusy(target string) (clean, busy bool, err error) {
	if d.unmount != nil {
		return d.unmount(target)
	}
	return overlay.UnmountBusy(target)
}

// upperMayBeWritten reports whether the upper a volume is about to be
// published on may still be written by an earlier mount of it: the record
// the new one replaces is marked detached and names the same upper (the
// same volume in the same partition), or is there and cannot be read, in
// which case nothing is known and the upper is not taken for dead.
//
// Publish mounts all the same and keeps the mark. It does not refuse: the
// daemon cannot see when a detached mount finally goes, so a refusal would
// hold the pod on a condition that may never be seen to clear, and what
// the mark costs is a copy at capture instead of a link. Mounting is not
// changed here, and the kernel does not stop it: overlays are mounted with
// index=off (overlay_linux.go), under which a second mount on an upper
// still in use is allowed and what the two then see of each other is
// undefined (read from the kernel's documentation, not measured). The mark
// then stays for the life of the record: unmountVolume clears only a mark
// it set itself, since the earlier mount may outlive this one.
func (d *Daemon) upperMayBeWritten(id, partition string) bool {
	prev, err := d.loadVolume(id)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	return prev.Detached && prev.Partition == partition
}

// consumable reports whether a capture may link the volume's upper into
// the cache: only when its mount is known to be gone, so nothing can write
// the files after they are linked.
func (v *Volume) consumable() bool { return !v.Detached }

// capture runs once per volume, detached from kubelet's call.
func (d *Daemon) capture(ctx context.Context, vol *Volume) error {
	ch := d.captures.DoChan(vol.ID, func() (any, error) {
		bctx, cancel := context.WithTimeout(context.Background(), d.Cfg.PublishTimeout)
		defer cancel()
		err := d.runCapture(bctx, vol)
		if err != nil {
			// Noted here, not by the waiting call: kubelet's call may have
			// given up on a slow capture before it failed.
			d.noteCaptureFailed(vol, err)
		}
		return nil, err
	})
	select {
	case r := <-ch:
		return r.Err
	case <-ctx.Done():
		return fmt.Errorf("capture of %s is still running; kubelet will retry: %w", vol.ID, ctx.Err())
	}
}

// noteCaptureFailed writes a failed capture's error into the pod's egress
// note, and saves it with the volume so the next try's progress keeps
// saying it. Kubelet tries the unpublish, and so the capture, again; the
// queue waits for the capture report meanwhile, and the note is how a
// capture that keeps failing is seen.
func (d *Daemon) noteCaptureFailed(vol *Volume, err error) {
	vol.CaptureError = err.Error()
	d.saveVolume(vol) // a lost save only costs the note on the next try
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.note(vol.Namespace, vol.Pod, vol.PodUID, c4v1.AnnotationEgress).set(ctx, vol.egress(0, 0), true)
}

func (d *Daemon) runCapture(ctx context.Context, vol *Volume) error {
	start := time.Now()
	p, err := d.Projects.Get(ctx, vol.Project)
	if err != nil {
		return err
	}
	pc, err := d.projectCtx(ctx, p)
	if err != nil {
		return err
	}
	parent, err := c4.Parse(vol.View)
	if err != nil {
		return err
	}
	upper, _ := d.volumeDirs(vol.Partition, vol.ID)
	// the finished pod shows its output still moving while capture uploads
	egress := d.note(vol.Namespace, vol.Pod, vol.PodUID, c4v1.AnnotationEgress)
	res, err := capture.Run(ctx, capture.Input{
		Project: p.Name, Parent: parent, Upper: upper,
		Cache: pc.cache, Records: d.records(pc), Sink: d.sink(pc), Workers: 8,
		// Unpublish unmounted the overlay, and removes the upper once this
		// succeeds: its files may be linked into the cache. Unless the
		// mount was busy and only detached: then something can still
		// write the upper, and its files are copied.
		Consume:  vol.consumable(),
		Progress: func(done, of int64) { egress.set(ctx, vol.egress(done, of), false) },
	})
	if err != nil {
		metrics.NodeCapture.WithLabelValues(p.Name, "error").Inc()
		return fmt.Errorf("capture %s/%s: %w", vol.Namespace, vol.Pod, err)
	}
	metrics.NodeCaptureSec.WithLabelValues(p.Name).Observe(time.Since(start).Seconds())
	if !res.Changeset.IsNil() {
		metrics.NodeCaptureObj.WithLabelValues(p.Name, "added").Add(float64(res.Added))
		metrics.NodeCaptureObj.WithLabelValues(p.Name, "modified").Add(float64(res.Modified))
		metrics.NodeCaptureObj.WithLabelValues(p.Name, "deleted").Add(float64(res.Deleted))
		metrics.NodeCaptureB.WithLabelValues(p.Name).Add(float64(res.Bytes))
	}
	metrics.NodeCaptureObj.WithLabelValues(p.Name, "reused").Add(float64(res.Reused))
	_, changeset, _ := res.AnnotationValues()
	d.Log.Info("captured", "pod", vol.Namespace+"/"+vol.Pod, "output", res.Output.String(),
		"changeset", changeset, "added", res.Added, "modified", res.Modified, "deleted", res.Deleted,
		"uploaded", res.Uploaded, "reused", res.Reused, "seconds", time.Since(start).Seconds())
	docs, err := storeControlDocs(ctx, d.sink(pc), p.Name, upper)
	if err != nil {
		return fmt.Errorf("capture %s/%s: %w", vol.Namespace, vol.Pod, err)
	}
	record := ""
	if d.Cfg.Signer != nil && !res.Changeset.IsNil() {
		id, err := d.signRecord(ctx, pc, vol, res, start)
		if err != nil {
			// A capture without its record is still a capture; the gap is
			// visible (no output-provenance annotation) and counted.
			metrics.NodeRecords.WithLabelValues(p.Name, "error").Inc()
			d.Log.Error(err, "task record", "pod", vol.Namespace+"/"+vol.Pod)
		} else {
			metrics.NodeRecords.WithLabelValues(p.Name, "signed").Inc()
			record = id.String()
		}
	}
	// Counted once it is recorded on its pod: a capture with no pod to
	// take it is done, and counted as unrecorded.
	switch err := d.annotate(ctx, vol, res, record, docs); {
	case errors.Is(err, errPodGone):
		metrics.NodeCapture.WithLabelValues(p.Name, "unrecorded").Inc()
		return nil
	case err != nil:
		return err
	case res.Changeset.IsNil():
		metrics.NodeCapture.WithLabelValues(p.Name, "empty").Inc()
	default:
		metrics.NodeCapture.WithLabelValues(p.Name, "changeset").Inc()
	}
	return nil
}

// annotate records a capture on its pod. Which annotations the node
// daemon may change, and only on pods bound to its own node, is its
// admission policy's to say (config/policy/node-writes.yaml).
func (d *Daemon) annotate(ctx context.Context, vol *Volume, res *capture.Result, record string, docs map[string]string) error {
	var pod corev1.Pod
	err := d.Kube.Get(ctx, types.NamespacedName{Namespace: vol.Namespace, Name: vol.Pod}, &pod)
	if apierrors.IsNotFound(err) || err == nil && string(pod.UID) != vol.PodUID {
		return d.unrecorded(ctx, vol, res, record)
	}
	if err != nil {
		return err
	}
	tree, changeset, changes := res.AnnotationValues()
	moved, _ := json.Marshal(Egress{Bytes: res.Bytes, Of: res.Bytes})
	ann := map[string]string{
		c4v1.AnnotationOutputTree:      tree,
		c4v1.AnnotationOutputChangeset: changeset,
		c4v1.AnnotationOutputChanges:   changes,
		// sealed with the output tree in one write: done, nothing moving
		c4v1.AnnotationEgress: string(moved),
	}
	if record != "" {
		ann[c4v1.AnnotationOutputProvenance] = record
	}
	for k, id := range docs {
		ann[k] = id
	}
	patch := map[string]any{"metadata": map[string]any{"annotations": ann}}
	data, _ := json.Marshal(patch)
	err = d.Kube.Patch(ctx, &pod, client.RawPatch(types.MergePatchType, data))
	if apierrors.IsNotFound(err) {
		return d.unrecorded(ctx, vol, res, record)
	}
	return err
}

// errPodGone is annotate's answer when the pod a capture that changed
// something was for is gone: the capture is made and its objects stored,
// and it is recorded on nothing. The capture is done (kubelet is not asked to try it again);
// it is counted as unrecorded, not as a capture.
var errPodGone = errors.New("the pod the capture was for is gone")

// unrecorded says that a capture found no pod to record on: a Warning on
// the node's Node, naming the pod and the output's C4 ID (and its
// changeset and task record), so what was captured can still be found
// where a stranded upper is said. A capture that changed nothing (a pod
// deleted before anything in it started, its volume mounted) holds
// nothing to find: it is logged and counted as empty, with no Warning.
func (d *Daemon) unrecorded(ctx context.Context, vol *Volume, res *capture.Result, record string) error {
	if res.Changeset.IsNil() {
		d.Log.Info("capture of nothing, pod gone", "pod", vol.Namespace+"/"+vol.Pod, "uid", vol.PodUID)
		return nil
	}
	_, changeset, _ := res.AnnotationValues()
	msg := fmt.Sprintf("captured pod %s/%s (uid %s) as output %s", vol.Namespace, vol.Pod, vol.PodUID, res.Output)
	msg += ", changeset " + changeset
	if record != "" {
		msg += ", task record " + record
	}
	msg += fmt.Sprintf(", but the pod was gone, so the capture is recorded on nothing; its objects are in project %s's store", vol.Project)
	d.Log.Info("capture unrecorded", "pod", vol.Namespace+"/"+vol.Pod, "uid", vol.PodUID, "output", res.Output.String())
	if d.Kube == nil || d.Cfg.NodeName == "" {
		return errPodGone
	}
	t := metav1.NewTime(time.Now())
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: metav1.NamespaceDefault, GenerateName: d.Cfg.NodeName + ".unrecorded-"},
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Node", Name: d.Cfg.NodeName},
		Related:        &corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: vol.Namespace, Name: vol.Pod, UID: types.UID(vol.PodUID)},
		Type:           corev1.EventTypeWarning, Reason: c4v1.ReasonCaptureUnrecorded, Message: msg,
		Source: corev1.EventSource{Component: "c4-node", Host: d.Cfg.NodeName}, FirstTimestamp: t, LastTimestamp: t, Count: 1,
	}
	if err := d.Kube.Create(ctx, ev); err != nil {
		d.Log.Error(err, "the unrecorded-capture event", "pod", vol.Namespace+"/"+vol.Pod)
	}
	return errPodGone
}

// captureSink is capture.Sink.
type captureSink = capture.Sink

// directSink writes a Direct project's captures to its store. The node
// computed every ID, and the store checks each as it writes it.
type directSink struct{ st *storeurl.Sharded }

func (s directSink) PutFile(ctx context.Context, _ string, id c4.ID, path string) error {
	if _, err := s.st.Head(ctx, id); err == nil {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return s.st.Put(ctx, id, f, info.Size())
}

func (s directSink) PutBytes(ctx context.Context, _ string, id c4.ID, data []byte) error {
	if _, err := s.st.Head(ctx, id); err == nil {
		return nil
	}
	return s.st.Put(ctx, id, strings.NewReader(string(data)), int64(len(data)))
}
