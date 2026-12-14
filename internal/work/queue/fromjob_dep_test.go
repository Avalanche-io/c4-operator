package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/work/sched"
)

// A job that takes another job's output (inputs[].fromJob) waits on that
// job, as one that names it in dependsOn does: it is Blocked while the
// upstream runs, starts after it, moves the upstream's deadline, and says
// it is stuck once the upstream fails. Before, written without dependsOn,
// it read as Queued and startable, and after the upstream failed it waited
// for ever with nothing said.
func TestAFromJobIsADependency(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 4)
	ctx := context.Background()
	var dec sched.Decisions
	q.Policy = func(s sched.Snapshot, st *sched.State, cfg sched.Config) sched.Decisions {
		dec = sched.Decide(s, st, cfg)
		return dec
	}
	params := map[string]string{"frames": "1-2", "estimateSeconds": "600"}
	up := job(ns, "up", "render", "cpu-"+ns, params, now.Add(5*time.Hour))
	down := job(ns, "down", "render", "cpu-"+ns, params, now.Add(3*time.Hour))
	down.Spec.Inputs = append(down.Spec.Inputs, c4v1.WorkInput{FromJob: "up", MountPath: "/in", ReadOnly: true})
	for _, j := range []*c4v1.WorkJob{up, down} {
		if err := k8s.Create(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	tick(t, q)
	tick(t, q)
	got := get(t, ns, "down")
	if got.Status.Phase != "Blocked" || got.Status.Units.Blocked != 2 || got.Status.Units.Queued != 0 {
		t.Errorf("while its upstream runs: phase %s, units %+v, want Blocked with both units blocked", got.Status.Phase, got.Status.Units)
	}
	if d := dec.Jobs[ns+"/down"]; d.StartAfter.IsZero() {
		t.Errorf("the scheduler plans it to start now, before its upstream: %+v", d)
	}
	if d := dec.Jobs[ns+"/up"]; d.DeadlineFor != ns+"/down" {
		t.Errorf("the upstream's deadline is not moved for it: deadlineFor %q", d.DeadlineFor)
	}
	if n := len(unitPods(t, ns, "down")); n != 0 {
		t.Fatalf("it released %d units before its upstream succeeded", n)
	}
	for round := 0; round < 12 && get(t, ns, "up").Status.Phase != "Failed"; round++ {
		for _, p := range unitPods(t, ns, "up") {
			if p.Status.Phase == corev1.PodPending || p.Status.Phase == corev1.PodRunning || p.Status.Phase == "" {
				finish(t, &p, corev1.PodFailed, *now, time.Minute, nil)
			}
		}
		*now = now.Add(10 * time.Minute)
		tick(t, q)
	}
	for i := 0; i < 6; i++ {
		*now = now.Add(time.Hour)
		tick(t, q)
	}
	got = get(t, ns, "down")
	c := meta.FindStatusCondition(got.Status.Conditions, "NeedsPerson")
	if got.Status.Phase != "Blocked" || c == nil || c.Reason != "Stuck" || !strings.Contains(c.Message, ns+"/up") || !strings.Contains(c.Message, "failed") {
		t.Errorf("after its upstream failed: phase %s, NeedsPerson %+v, want Blocked and stuck on %s/up", got.Status.Phase, c, ns)
	}
}

// An upstream that succeeded with no output view leaves its dependent
// nothing to mount, ever: the dependent says it is stuck on it, and why,
// as it does for an upstream that failed. Before, it read as Queued for
// ever with nothing said, whether or not dependsOn named the upstream.
func TestAJobWhoseUpstreamLeftNoOutputSaysSo(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 4)
	ctx := context.Background()
	params := map[string]string{"frames": "1-2", "estimateSeconds": "600"}
	up := job(ns, "up", "render", "cpu-"+ns, params, now.Add(5*time.Hour))
	down := job(ns, "down", "render", "cpu-"+ns, params, now.Add(3*time.Hour))
	down.Spec.Inputs = append(down.Spec.Inputs, c4v1.WorkInput{FromJob: "up", MountPath: "/in", ReadOnly: true})
	for _, j := range []*c4v1.WorkJob{up, down} {
		if err := k8s.Create(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	tick(t, q)
	for _, p := range unitPods(t, ns, "up") {
		finish(t, &p, corev1.PodSucceeded, *now, time.Minute, nil)
	}
	for i := 0; i < 4; i++ {
		*now = now.Add(time.Hour)
		tick(t, q)
	}
	if got := get(t, ns, "up"); got.Status.Phase != "Succeeded" || got.Status.Output != nil && got.Status.Output.View != "" {
		t.Fatalf("the upstream: phase %s, output %+v, want Succeeded with no view", got.Status.Phase, got.Status.Output)
	}
	got := get(t, ns, "down")
	c := meta.FindStatusCondition(got.Status.Conditions, "NeedsPerson")
	if got.Status.Phase != "Blocked" || c == nil || c.Reason != "Stuck" || !strings.Contains(c.Message, ns+"/up") || !strings.Contains(c.Message, "no output") {
		t.Errorf("phase %s, NeedsPerson %+v, want Blocked and stuck on %s/up, which left no output", got.Status.Phase, c, ns)
	}
	if n := len(unitPods(t, ns, "down")); n != 0 {
		t.Errorf("it released %d units with nothing to mount", n)
	}
}
