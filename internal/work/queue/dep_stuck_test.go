package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/work/sched"
)

// A job that can never start as written says so: on a cycle of waits at
// once, naming the way round; waiting on a name that is no job here once it
// is older than missingUpstreamGrace, and before that a plain wait that
// says what it waits for. The scheduler is given no edge of a cycle and
// none to a job that is not there, so no job's deadline is moved for
// itself. Before, every one of these read Blocked for ever with nothing
// said, and a cycle moved a's deadline for a.
func TestAJobThatCanNeverStartSaysWhy(t *testing.T) {
	type spec struct {
		name      string
		dependsOn []string
		fromJob   []string
	}
	cases := []struct {
		name string
		jobs []spec
		// want is each job's NeedsPerson message past the grace.
		want map[string]string
		// within is each job's Upstream message inside the grace (no
		// NeedsPerson then), for a name that is no job here.
		within map[string]string
	}{
		{name: "cycle through dependsOn",
			jobs: []spec{{"a", []string{"b"}, nil}, {"b", []string{"a"}, nil}},
			want: map[string]string{"a": "it waits on NS/b, which waits on it", "b": "it waits on NS/a, which waits on it"}},
		{name: "cycle through fromJob",
			jobs: []spec{{"a", nil, []string{"b"}}, {"b", nil, []string{"a"}}},
			want: map[string]string{"a": "it waits on NS/b, which waits on it", "b": "it waits on NS/a, which waits on it"}},
		{name: "a job that waits on itself",
			jobs: []spec{{"a", []string{"a"}, nil}},
			want: map[string]string{"a": "it waits on itself"}},
		{name: "a longer cycle",
			jobs: []spec{{"a", []string{"b"}, nil}, {"b", nil, []string{"c"}}, {"c", []string{"a"}, nil}},
			want: map[string]string{
				"a": "it waits on NS/b, which waits on NS/c, which waits on it",
				"b": "it waits on NS/c, which waits on NS/a, which waits on it",
				"c": "it waits on NS/a, which waits on NS/b, which waits on it"}},
		{name: "a name that is no job, through dependsOn",
			jobs:   []spec{{"a", []string{"ghost"}, nil}},
			within: map[string]string{"a": "it waits on NS/ghost, which is not a job here yet"},
			want:   map[string]string{"a": "it waits on NS/ghost, which is not a job here"}},
		{name: "a name that is no job, through fromJob",
			jobs:   []spec{{"a", nil, []string{"ghost"}}},
			within: map[string]string{"a": "it waits on NS/ghost, which is not a job here yet"},
			want:   map[string]string{"a": "it waits on NS/ghost, which is not a job here"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ns, q, now := farm(t, "cpu", 1, 4)
			// The grace reads a job's age against the queue's clock; the
			// API server stamps creation with the real one.
			*now = time.Now().UTC()
			var dec sched.Decisions
			q.Policy = func(s sched.Snapshot, st *sched.State, cfg sched.Config) sched.Decisions {
				dec = sched.Decide(s, st, cfg)
				return dec
			}
			ctx := context.Background()
			params := map[string]string{"frames": "1-2", "estimateSeconds": "600"}
			for _, s := range tc.jobs {
				j := job(ns, s.name, "render", "cpu-"+ns, params, now.Add(5*time.Hour))
				j.Spec.DependsOn = s.dependsOn
				for _, up := range s.fromJob {
					j.Spec.Inputs = append(j.Spec.Inputs, c4v1.WorkInput{FromJob: up, MountPath: "/in", ReadOnly: true})
				}
				if err := k8s.Create(ctx, j); err != nil {
					t.Fatal(err)
				}
			}
			words := func(s string) string { return strings.ReplaceAll(s, "NS", ns) }
			check := func(when string, inGrace bool) {
				t.Helper()
				for _, s := range tc.jobs {
					got := get(t, ns, s.name)
					need := meta.FindStatusCondition(got.Status.Conditions, c4v1.ConditionNeedsPerson)
					wait := meta.FindStatusCondition(got.Status.Conditions, "Upstream")
					if got.Status.Phase != "Blocked" || got.Status.Units.Blocked != 2 {
						t.Errorf("%s, %s: phase %s, units %+v, want Blocked with both units blocked", when, s.name, got.Status.Phase, got.Status.Units)
					}
					if n := len(unitPods(t, ns, s.name)); n != 0 {
						t.Errorf("%s, %s: released %d units", when, s.name, n)
					}
					d := dec.Jobs[ns+"/"+s.name]
					if d.DeadlineFor == ns+"/"+s.name {
						t.Errorf("%s, %s: the scheduler moves its deadline for itself", when, s.name)
					}
					if !d.StartAfter.IsZero() {
						t.Errorf("%s, %s: the scheduler plans its start after a job it can never follow: %+v", when, s.name, d)
					}
					if w, ok := tc.within[s.name]; ok && inGrace {
						if need != nil {
							t.Errorf("%s, %s: a person is called inside the grace: %q", when, s.name, need.Message)
						}
						if wait == nil || wait.Message != words(w) {
							t.Errorf("%s, %s: Upstream %+v, want %q", when, s.name, wait, words(w))
						}
						continue
					}
					if need == nil || need.Reason != c4v1.NeedsStuck || need.Message != words(tc.want[s.name]) {
						t.Errorf("%s, %s: NeedsPerson %+v, want Stuck: %q", when, s.name, need, words(tc.want[s.name]))
					}
					if wait != nil {
						t.Errorf("%s, %s: still says Upstream %q once stuck", when, s.name, wait.Message)
					}
				}
			}
			tick(t, q)
			tick(t, q)
			check("at once", true)
			*now = now.Add(16 * time.Minute) // past missingUpstreamGrace, 15 minutes
			tick(t, q)
			check("past the grace", false)
		})
	}
}
