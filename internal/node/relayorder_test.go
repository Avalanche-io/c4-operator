package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// duringActsPatch, when set, runs inside the relay's patch of the acts
// annotation, after the acts were read: what a unit does while its acts
// are on their way.
var duringActsPatch func()

// relayDaemon is a daemon with a capture volume for pod u3 and its upper's
// .c4/, on a client whose patches of the acts annotation fail while
// *failActs is true.
func relayDaemon(t *testing.T) (d *Daemon, c client.Client, dot string, failActs *bool) {
	t.Helper()
	s := runtime.NewScheme()
	corev1.AddToScheme(s)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "saltmarsh", Name: "sm0140-light-v001-u3-x", UID: "u3"}}
	fail := false
	c = fake.NewClientBuilder().WithScheme(s).WithObjects(pod).WithInterceptorFuncs(interceptor.Funcs{
		Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			b, _ := patch.Data(obj)
			if fail && strings.Contains(string(b), c4v1.AnnotationUnitActs) {
				return errors.New("the API server timed out")
			}
			if duringActsPatch != nil && strings.Contains(string(b), c4v1.AnnotationUnitActs) {
				duringActsPatch()
			}
			return cl.Patch(ctx, obj, patch, opts...)
		}}).Build()
	root, pods := t.TempDir(), t.TempDir()
	d = &Daemon{Kube: c, Cfg: Config{Root: root, PodsDir: pods}}
	v := &Volume{ID: "vol-u3", Partition: "p0", Namespace: "saltmarsh", Pod: "sm0140-light-v001-u3-x", PodUID: "u3", Capture: true}
	os.MkdirAll(d.volDir(), 0o755)
	if err := d.saveVolume(v); err != nil {
		t.Fatal(err)
	}
	upper, _ := d.volumeDirs(v.Partition, v.ID)
	dot = filepath.Join(upper, ".c4")
	os.MkdirAll(dot, 0o755)
	os.MkdirAll(filepath.Join(pods, "u3", "volumes", "kubernetes.io~empty-dir", ControlVolume), 0o755)
	return d, c, dot, &fail
}

// A pass whose acts can't be relayed relays none of the unit's notes:
// c4-unit signs a control's act before it writes the control, and a note
// on the pod without its act would be booked unsigned for good. The next
// pass carries both. Before, the notes went on regardless.
func TestNotesWaitForTheirActs(t *testing.T) {
	d, c, dot, failActs := relayDaemon(t)
	acts := `[{"mediaType":"ask-1"}]`
	asks := `[{"seq":1,"to":"unit:lead","ask":"which module?"}]`
	os.WriteFile(filepath.Join(dot, "acts"), []byte(acts), 0o644)
	os.WriteFile(filepath.Join(dot, "asks"), []byte(asks), 0o644)
	relays := map[string]*spRelay{}
	*failActs = true
	d.safepointsOnce(context.Background(), relays)
	if got := annotation(t, c, c4v1.AnnotationAsks); got != "" {
		t.Fatalf("an ask was relayed in a pass whose acts were not: %q", got)
	}
	*failActs = false
	relays["u3"].steerAt = relays["u3"].steerAt.AddDate(0, 0, -1)
	d.safepointsOnce(context.Background(), relays)
	if a, n := annotation(t, c, c4v1.AnnotationUnitActs), annotation(t, c, c4v1.AnnotationAsks); a != acts || n != asks {
		t.Fatalf("the next pass: acts %q, asks %q", a, n)
	}
}

// The notes are read before the acts, so every note relayed has its act in
// the list read after it, even when the unit signs and writes between the
// two reads. Read the other way round, an ask written in between was
// relayed against an older list without its act.
func TestANoteReadIsCoveredByTheActsReadAfterIt(t *testing.T) {
	d, c, dot, _ := relayDaemon(t)
	os.WriteFile(filepath.Join(dot, "acts"), []byte(`[{"mediaType":"ask-1"}]`), 0o644)
	os.WriteFile(filepath.Join(dot, "asks"), []byte(`[{"seq":1,"to":"","ask":"one?"}]`), 0o644)
	d.betweenRelayReads = func() { // the unit signs its second ask, then writes it
		os.WriteFile(filepath.Join(dot, "acts"), []byte(`[{"mediaType":"ask-1"},{"mediaType":"ask-2"}]`), 0o644)
		os.WriteFile(filepath.Join(dot, "asks"), []byte(`[{"seq":1,"to":"","ask":"one?"},{"seq":2,"to":"","ask":"two?"}]`), 0o644)
	}
	d.safepointsOnce(context.Background(), map[string]*spRelay{})
	acts, asks := annotation(t, c, c4v1.AnnotationUnitActs), annotation(t, c, c4v1.AnnotationAsks)
	if strings.Contains(asks, "two?") && !strings.Contains(acts, "ask-2") {
		t.Fatalf("ask 2 was relayed without its act: acts %q, asks %q", acts, asks)
	}
	if !strings.Contains(asks, "one?") || !strings.Contains(acts, "ask-2") {
		t.Fatalf("the pass relayed acts %q, asks %q", acts, asks)
	}
}

// A safe point that opens a wait is a control too: c4-unit signs the wait
// before it writes the safe point, so it reaches the pod only in a pass
// whose acts relay held, and the next pass carries both. Before, it went
// on regardless, and the queue booked its wait relayed, unsigned.
func TestASafepointWaitsForItsActs(t *testing.T) {
	d, c, dot, failActs := relayDaemon(t)
	os.WriteFile(filepath.Join(dot, "acts"), []byte(`[{"mediaType":"wait-1"}]`), 0o644)
	os.WriteFile(filepath.Join(dot, "safepoint"), []byte("seq 1\nat 2026-12-12T10:00:00Z\nwait {\"server\":\"person:owner\",\"ask\":\"merge it?\"}\n"), 0o644)
	relays := map[string]*spRelay{}
	*failActs = true
	d.safepointsOnce(context.Background(), relays)
	if got := annotation(t, c, c4v1.AnnotationSafepoint); got != "" {
		t.Fatalf("a safe point was relayed in a pass whose acts were not: %q", got)
	}
	*failActs = false
	d.safepointsOnce(context.Background(), relays)
	if a, sp := annotation(t, c, c4v1.AnnotationUnitActs), annotation(t, c, c4v1.AnnotationSafepoint); !strings.Contains(a, "wait-1") || !strings.Contains(sp, "merge it?") {
		t.Fatalf("the next pass: acts %q, safepoint %q", a, sp)
	}
}

// The safe point is read with the notes, before the acts, so a wait the
// unit signs and opens while its acts are on their way is not relayed
// against the list read before it. Read the other way round (after the
// acts relay, as before), the second wait reached the pod without its act.
func TestASafepointReadIsCoveredByTheActsReadAfterIt(t *testing.T) {
	d, c, dot, _ := relayDaemon(t)
	os.WriteFile(filepath.Join(dot, "acts"), []byte(`[{"mediaType":"wait-1"}]`), 0o644)
	os.WriteFile(filepath.Join(dot, "safepoint"), []byte("seq 1\nat 2026-12-12T10:00:00Z\nwait {\"server\":\"person:owner\",\"ask\":\"one?\"}\n"), 0o644)
	duringActsPatch = func() { // the unit signs its second wait, then writes the safe point that opens it
		os.WriteFile(filepath.Join(dot, "acts"), []byte(`[{"mediaType":"wait-1"},{"mediaType":"wait-2"}]`), 0o644)
		os.WriteFile(filepath.Join(dot, "safepoint"), []byte("seq 2\nat 2026-12-12T10:01:00Z\nwait {\"server\":\"person:owner\",\"ask\":\"two?\"}\n"), 0o644)
		duringActsPatch = nil
	}
	t.Cleanup(func() { duringActsPatch = nil })
	d.safepointsOnce(context.Background(), map[string]*spRelay{})
	acts, sp := annotation(t, c, c4v1.AnnotationUnitActs), annotation(t, c, c4v1.AnnotationSafepoint)
	if strings.Contains(sp, "two?") && !strings.Contains(acts, "wait-2") {
		t.Fatalf("the second wait was relayed without its act: acts %q, safepoint %q", acts, sp)
	}
}

// Only a safe point that opens a wait is a control. A plain checkpoint is
// relayed whatever the acts relay did, as it always was: a farm whose acts
// relay keeps failing (its admission policies not re-applied) still shows
// its units' checkpoints.
func TestACheckpointGoesWhateverTheActsRelayDid(t *testing.T) {
	d, c, dot, failActs := relayDaemon(t)
	os.WriteFile(filepath.Join(dot, "acts"), []byte(`[{"mediaType":"ask-1"}]`), 0o644)
	os.WriteFile(filepath.Join(dot, "safepoint"), []byte("seq 1\nat 2026-12-12T10:00:00Z\ncheckpoint s#3:c4abc\n"), 0o644)
	*failActs = true
	d.safepointsOnce(context.Background(), map[string]*spRelay{})
	if got := annotation(t, c, c4v1.AnnotationSafepoint); !strings.Contains(got, `"seq":1`) {
		t.Fatalf("a plain checkpoint was held back in a pass whose acts were not relayed: %q", got)
	}
}
