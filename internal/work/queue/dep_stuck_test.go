package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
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
		// within: inside the grace the job is a plain wait, Blocked with
		// no NeedsPerson, for a name that is no job here.
		within bool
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
			within: true,
			want:   map[string]string{"a": "it waits on NS/ghost, which is not a job here"}},
		{name: "a name that is no job, through fromJob",
			jobs:   []spec{{"a", nil, []string{"ghost"}}},
			within: true,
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
					if tc.within && inGrace {
						if need != nil {
							t.Errorf("%s, %s: a person is called inside the grace: %q", when, s.name, need.Message)
						}
						continue
					}
					if need == nil || need.Reason != c4v1.NeedsStuck || need.Message != words(tc.want[s.name]) {
						t.Errorf("%s, %s: NeedsPerson %+v, want Stuck: %q", when, s.name, need, words(tc.want[s.name]))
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

// A job that has started had every job it waits on succeeded when it did.
// A finished upstream cleaned up afterwards is not waited on again: the
// job's remaining units are released, nobody is called, and a fromJob
// input mounts the view it was made for. Before, deleting the upstream
// left the job Blocked with its remaining units held for ever (and, with
// the stuck rule, would have called a person for a routine clean-up).
func TestACleanedUpUpstreamIsNotWaitedOnAgain(t *testing.T) {
	for _, through := range []string{"dependsOn", "fromJob"} {
		t.Run(through, func(t *testing.T) {
			ns, q, now, st := graphFarm(t)
			*now = time.Now().UTC()
			ctx := context.Background()
			params := map[string]string{"frames": "1-2", "estimateSeconds": "600"}
			up := job(ns, "up", "render", "cpu-"+ns, params, now.Add(5*time.Hour))
			down := job(ns, "down", "render", "cpu-"+ns, params, now.Add(3*time.Hour))
			down.Spec.MaxParallel = 1
			if through == "dependsOn" {
				down.Spec.DependsOn = []string{"up"}
			} else {
				down.Spec.Inputs = append(down.Spec.Inputs, c4v1.WorkInput{FromJob: "up", MountPath: "/in", ReadOnly: true})
			}
			for _, j := range []*c4v1.WorkJob{up, down} {
				if err := k8s.Create(ctx, j); err != nil {
					t.Fatal(err)
				}
			}
			tick(t, q)
			for i, f := range []string{"a.txt", "b.txt"} {
				cs := unitChangeset(t, st, c4view.EmptyID(), map[string]string{f: "from unit " + f})
				finishUnit(t, now, ns, "up", i, map[string]string{c4v1.AnnotationOutputChangeset: cs})
				tick(t, q)
			}
			for i := 0; i < 3 && get(t, ns, "up").Status.Phase != "Succeeded"; i++ {
				*now = now.Add(time.Minute)
				tick(t, q)
			}
			upj := get(t, ns, "up")
			if upj.Status.Phase != "Succeeded" || upj.Status.Output == nil {
				t.Fatalf("the upstream: phase %s, output %+v", upj.Status.Phase, upj.Status.Output)
			}
			if through == "fromJob" {
				tick(t, q)
				readyMaterialization(t, ns, fromJobName("down", "up"), upj.Status.Output.View)
			}
			tick(t, q)
			if n := len(unitPods(t, ns, "down")); n != 1 {
				t.Fatalf("down released %d units before the clean-up, want 1 (maxParallel 1)", n)
			}

			// A person cleans up the finished upstream; down's first unit
			// then finishes.
			if err := k8s.Delete(ctx, upj); err != nil {
				t.Fatal(err)
			}
			tick(t, q)
			finishUnit(t, now, ns, "down", 0, nil)
			for i := 0; i < 4; i++ {
				*now = now.Add(5 * time.Minute) // well past missingUpstreamGrace by the end
				tick(t, q)
			}
			got := get(t, ns, "down")
			if c := meta.FindStatusCondition(got.Status.Conditions, c4v1.ConditionNeedsPerson); c != nil {
				t.Errorf("a person is called after a routine clean-up: %s %q", c.Reason, c.Message)
			}
			if got.Status.Phase == "Blocked" {
				t.Errorf("down is Blocked again after its upstream was cleaned up: units %+v", got.Status.Units)
			}
			if p := podOfUnitOrNil(t, ns, "down", 1); p == nil {
				t.Errorf("down's second unit was never released: units %+v", got.Status.Units)
			}
		})
	}
}

func podOfUnitOrNil(t *testing.T, ns, job string, idx int) *corev1.Pod {
	t.Helper()
	for _, p := range unitPods(t, ns, job) {
		if unitOf(p) == idx {
			return &p
		}
	}
	return nil
}
