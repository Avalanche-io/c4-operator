package queue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A unit that must be captured is never run where nothing captures: a
// host pool (people's own machines) has no node daemon. A job none of
// whose pools can capture says so plainly and is refused at a dry run; a
// job with another pool runs there; a job whose inputs are all read-only
// still runs on the host pool.
func TestAUnitThatMustBeCapturedIsNeverRunWhereNothingCaptures(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 2)
	ctx := context.Background()
	group := ns + "-hosts"
	machine := ns + "-laptop"
	hostNodeFor(t, machine, "", map[string]string{"group": group}, map[string]string{c4v1.AnnotationNodeOwners: `["noor"]`})
	hosts := "hosts-" + ns
	hostPool(t, hosts, map[string]string{"group": group}, "noor")
	owned := func(name string, pools []string, writable bool) *c4v1.WorkJob {
		j := job(ns, name, "render", pools[0], map[string]string{"frames": "1", "estimateSeconds": "60"}, now.Add(time.Hour))
		j.Spec.Pools = pools
		j.Annotations = map[string]string{c4v1.AnnotationOwner: "noor"}
		j.Spec.Inputs = []c4v1.WorkInput{{Materialization: "out", MountPath: "/out", ReadOnly: !writable}}
		return j
	}
	tick(t, q) // the queue learns the pools

	if _, err := q.DryRun(ctx, owned("draft", []string{hosts}, true), "namespace/"+ns); !errors.Is(err, ErrInvalidJob) || !strings.Contains(err.Error(), "/out is writable") {
		t.Fatalf("a dry run of a job only a host pool could run: %v", err)
	}
	for _, j := range []*c4v1.WorkJob{owned("hostonly", []string{hosts}, true), owned("both", []string{hosts, "cpu-" + ns}, true), owned("reads", []string{hosts}, false)} {
		if err := k8s.Create(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	tick(t, q)

	if n := len(unitPods(t, ns, "hostonly")); n != 0 {
		t.Fatalf("a unit that must be captured was released on a host pool: %d pods", n)
	}
	c := meta.FindStatusCondition(get(t, ns, "hostonly").Status.Conditions, "Schedulable")
	if c == nil || c.Status != "False" || !strings.Contains(c.Message, "pool "+hosts+" runs on people's own machines") ||
		!strings.Contains(c.Message, "input /out is writable") || strings.Contains(c.Message, "owner") {
		t.Fatalf("the job does not say why plainly: %+v", c)
	}
	both := unitPods(t, ns, "both")
	if len(both) != 1 || both[0].Labels[c4v1.LabelPool] != "cpu-"+ns || both[0].Spec.NodeName == machine {
		t.Fatalf("a job with a capturing pool did not run there: %v", unitsOf(both))
	}
	reads := unitPods(t, ns, "reads")
	if len(reads) != 1 || reads[0].Spec.NodeName != machine {
		t.Fatalf("a read-only job no longer runs on the host pool: %v", unitsOf(reads))
	}
}
