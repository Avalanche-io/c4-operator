package queue

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
)

// A captured unit that exits 0 having produced nothing at all has failed
// (the maintainer, 2026-11-24: "Why would we return fine for a zero output
// task?"): an ordinary failed attempt with the reason NoOutput, retried
// within the job's budget. "Nothing at all" is no fold of the unit since
// it was released (a resumed unit's earlier attempts count), and on its
// last attempt no changeset, no file rewritten (the node's reused=0) and
// no control output (a summary, verdict, expansion, measure, checkpoint
// or branch). A unit whose node does not state every fact (no reused) is
// not judged, and a job that expects no output mounts nothing writable.

const nothingChanged = "added=0 modified=0 deleted=0 bytes=0 reused=0"

// noOutputCause reports whether j's status names a NoOutput cause for a unit.
func noOutputCause(j *c4v1.WorkJob) bool {
	for _, c := range j.Status.Causes {
		if c.Kind == "output" && c.Key == "NoOutput" {
			return true
		}
	}
	return false
}

// endCaptured ends a captured job's only running unit with ann and ticks.
func endCaptured(t *testing.T, q *Queue, now *time.Time, ns, name string, phase corev1.PodPhase, ann map[string]string) *c4v1.WorkJob {
	t.Helper()
	var p *corev1.Pod
	for _, x := range unitPods(t, ns, name) {
		if x.Status.Phase == "" || x.Status.Phase == corev1.PodPending {
			p = &x
		}
	}
	if p == nil {
		t.Fatalf("%s: no running unit: %v", name, get(t, ns, name).Status.UnitStates)
	}
	*now = now.Add(time.Minute)
	finish(t, p, phase, *now, 50*time.Second, ann)
	tick(t, q)
	tick(t, q)
	return get(t, ns, name)
}

func TestACapturedUnitThatProducedNothingFails(t *testing.T) {
	cases := []struct {
		name   string
		ann    func(st *storeurl.Sharded) map[string]string
		judged bool // fails with NoOutput
	}{
		{"wrote nothing", func(*storeurl.Sharded) map[string]string {
			return map[string]string{c4v1.AnnotationOutputTree: viewID("parent"), c4v1.AnnotationOutputChanges: nothingChanged}
		}, true},
		{"rewrote a file with the same bytes", func(*storeurl.Sharded) map[string]string {
			return map[string]string{c4v1.AnnotationOutputTree: viewID("parent"),
				c4v1.AnnotationOutputChanges: "added=0 modified=0 deleted=0 bytes=0 reused=1"}
		}, false},
		{"only removed a file", func(st *storeurl.Sharded) map[string]string {
			return map[string]string{c4v1.AnnotationOutputTree: viewID("less"), c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "gone.exr", "x"),
				c4v1.AnnotationOutputChanges: "added=0 modified=0 deleted=1 bytes=0 reused=0"}
		}, false},
		{"added a file", func(st *storeurl.Sharded) map[string]string {
			return map[string]string{c4v1.AnnotationOutputTree: viewID("more"), c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", "a frame"),
				c4v1.AnnotationOutputChanges: "added=1 modified=0 deleted=0 bytes=7 reused=0"}
		}, false},
		{"left only its summary", func(st *storeurl.Sharded) map[string]string {
			return map[string]string{c4v1.AnnotationOutputTree: viewID("parent"), c4v1.AnnotationOutputChanges: nothingChanged,
				c4v1.AnnotationOutputSummary: putDoc(t, st, "checked the plates; nothing to change")}
		}, false},
		{"from a node that does not say reused", func(*storeurl.Sharded) map[string]string {
			return map[string]string{c4v1.AnnotationOutputTree: viewID("parent"), c4v1.AnnotationOutputChanges: "added=0 modified=0 deleted=0 bytes=0"}
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ns, q, now, st := graphFarm(t)
			capturedJob(t, ns, q, now, "out1")
			j := endCaptured(t, q, now, ns, "out1", corev1.PodSucceeded, c.ann(st))
			switch {
			case c.judged && (j.Status.Units.Succeeded != 0 || !noOutputCause(j)):
				t.Fatalf("judged: succeeded %d, causes %+v", j.Status.Units.Succeeded, j.Status.Causes)
			case !c.judged && (j.Status.Phase != "Succeeded" || noOutputCause(j)):
				t.Fatalf("not judged: phase %s, causes %+v", j.Status.Phase, j.Status.Causes)
			}
		})
	}
}

// A job that expects no output mounts its inputs read-only: its units are
// not captured, so not judged.
func TestAReadOnlyJobIsNotJudged(t *testing.T) {
	ns, q, now, _ := graphFarm(t)
	j := job(ns, "check", "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "60"}, now.Add(time.Hour))
	j.Spec.Inputs = []c4v1.WorkInput{{Materialization: "plates", MountPath: "/plates", ReadOnly: true}}
	if err := k8s.Create(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	if got := endCaptured(t, q, now, ns, "check", corev1.PodSucceeded, nil); got.Status.Phase != "Succeeded" || noOutputCause(got) {
		t.Fatalf("a read-only job: phase %s, causes %+v", got.Status.Phase, got.Status.Causes)
	}
}

// The NoOutput attempt is an ordinary failed attempt: retried within the
// job's budget, and a retry that produces something succeeds.
func TestANoOutputAttemptIsRetried(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	capturedJob(t, ns, q, now, "retry")
	if j := endCaptured(t, q, now, ns, "retry", corev1.PodSucceeded,
		map[string]string{c4v1.AnnotationOutputTree: viewID("parent"), c4v1.AnnotationOutputChanges: nothingChanged}); !noOutputCause(j) {
		t.Fatalf("first attempt: causes %+v", j.Status.Causes)
	}
	*now = now.Add(time.Hour)
	tick(t, q)
	j := endCaptured(t, q, now, ns, "retry", corev1.PodSucceeded, map[string]string{c4v1.AnnotationOutputTree: viewID("more"),
		c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", "a frame"), c4v1.AnnotationOutputChanges: "added=1 modified=0 deleted=0 bytes=7 reused=0"})
	if j.Status.Phase != "Succeeded" || j.Status.Attempts == "" {
		t.Fatalf("the retry: phase %s, attempts %q", j.Status.Phase, j.Status.Attempts)
	}
}

// A plain retry is judged on its own: a failed attempt's changeset is not
// folded, so the attempt after it has no earlier fold to count.
func TestARetryIsJudgedOnItsOwn(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	capturedJob(t, ns, q, now, "own")
	endCaptured(t, q, now, ns, "own", corev1.PodFailed, map[string]string{c4v1.AnnotationOutputTree: viewID("more"),
		c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", "half a frame"), c4v1.AnnotationOutputChanges: "added=1 modified=0 deleted=0 bytes=12 reused=0"})
	*now = now.Add(time.Hour)
	tick(t, q)
	j := endCaptured(t, q, now, ns, "own", corev1.PodSucceeded,
		map[string]string{c4v1.AnnotationOutputTree: viewID("parent"), c4v1.AnnotationOutputChanges: nothingChanged})
	if j.Status.Units.Succeeded != 0 || !noOutputCause(j) {
		t.Fatalf("after a failed attempt that wrote, an empty one: succeeded %d, causes %+v", j.Status.Units.Succeeded, j.Status.Causes)
	}
}

// A requeue starts the count over: the unit's folds before it are the work
// asked for again, so an attempt after it that produced nothing fails.
func TestARequeueStartsTheCountOver(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	capturedJob(t, ns, q, now, "again")
	first := endCaptured(t, q, now, ns, "again", corev1.PodSucceeded, map[string]string{c4v1.AnnotationOutputTree: viewID("more"),
		c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", "a frame"), c4v1.AnnotationOutputChanges: "added=1 modified=0 deleted=0 bytes=7 reused=0"})
	if first.Status.Phase != "Succeeded" {
		t.Fatalf("first run: %s", first.Status.Phase)
	}
	annotate(t, first, c4v1.AnnotationRequeue, "r1:0")
	tick(t, q)
	j := endCaptured(t, q, now, ns, "again", corev1.PodSucceeded,
		map[string]string{c4v1.AnnotationOutputTree: viewID("more"), c4v1.AnnotationOutputChanges: nothingChanged})
	if j.Status.Units.Succeeded != 0 || !noOutputCause(j) {
		t.Fatalf("requeued, then nothing: succeeded %d, causes %+v", j.Status.Units.Succeeded, j.Status.Causes)
	}
}

// resumedJob runs an ml unit's first attempt to a yield with ann, makes the
// resume view ready, and releases the next attempt.
func resumedJob(t *testing.T, name string, ann func(st *storeurl.Sharded) map[string]string) (string, *Queue, *time.Time) {
	t.Helper()
	ns, q, now := farm(t, "gpu", 1, 2)
	st, err := storeurl.OpenSharded([]storeurl.Spec{{Name: "s0", URL: t.TempDir()}}, storeurl.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	q.Stores = func(context.Context, string) (*storeurl.Sharded, error) { return st, nil }
	ctx := context.Background()
	j := job(ns, name, "ml", "gpu-"+ns, map[string]string{"ranks": "2", "steps": "100"}, now.Add(24*time.Hour))
	j.Spec.Inputs = []c4v1.WorkInput{{Materialization: "data", MountPath: "/data"}}
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	a := ann(st)
	a[c4v1.AnnotationYield] = "reclaim-nominal"
	endCaptured(t, q, now, ns, name, corev1.PodSucceeded, a)
	var m c4v1.Materialization
	if err := k8s.Get(ctx, types.NamespacedName{Namespace: ns, Name: name + "-resume-u0"}, &m); err != nil {
		t.Fatal(err)
	}
	m.Status.Phase, m.Status.ObservedGeneration, m.Status.ViewID = c4v1.PhaseReady, m.Generation, a[c4v1.AnnotationOutputTree]
	if err := k8s.Status().Update(ctx, &m); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	return ns, q, now
}

// A unit is judged on everything it produced since it was released: one
// that wrote its checkpoint, yielded, resumed and added nothing more did
// its work, and succeeds.
func TestAResumedUnitIsJudgedOnAllItsAttempts(t *testing.T) {
	ns, q, now := resumedJob(t, "resumed", func(st *storeurl.Sharded) map[string]string {
		return map[string]string{c4v1.AnnotationOutputTree: viewID("step 50"), c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "ckpt/50.pt", "weights"),
			c4v1.AnnotationOutputChanges: "added=1 modified=0 deleted=0 bytes=7 reused=0"}
	})
	j := endCaptured(t, q, now, ns, "resumed", corev1.PodSucceeded,
		map[string]string{c4v1.AnnotationOutputTree: viewID("step 50"), c4v1.AnnotationOutputChanges: nothingChanged})
	if j.Status.Phase != "Succeeded" || noOutputCause(j) {
		t.Fatalf("a resumed unit whose first attempt wrote: phase %s, causes %+v", j.Status.Phase, j.Status.Causes)
	}
}

// KNOWN CASE the rule gets wrong, left so (no new stored fact): an attempt
// that only rewrote files with the same bytes (no changeset, so no fold),
// then yielded, then a resumed attempt that added nothing. Only the last
// attempt's reused is known, so the unit fails, though it did produce
// output. It fails loudly and a retry within the budget rewrites and
// passes. A change that covers it flips this test.
func TestKnownCaseARewriteOnlyYieldThenNothingFails(t *testing.T) {
	ns, q, now := resumedJob(t, "rewrote", func(*storeurl.Sharded) map[string]string {
		return map[string]string{c4v1.AnnotationOutputTree: viewID("same"), c4v1.AnnotationOutputChanges: "added=0 modified=0 deleted=0 bytes=0 reused=3"}
	})
	j := endCaptured(t, q, now, ns, "rewrote", corev1.PodSucceeded,
		map[string]string{c4v1.AnnotationOutputTree: viewID("same"), c4v1.AnnotationOutputChanges: nothingChanged})
	if j.Status.Units.Succeeded != 0 || !noOutputCause(j) {
		t.Fatalf("the known case is no longer failed (covered now? flip this test): succeeded %d, causes %+v", j.Status.Units.Succeeded, j.Status.Causes)
	}
}
