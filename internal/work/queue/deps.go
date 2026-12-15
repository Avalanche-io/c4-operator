package queue

import (
	"slices"
	"sort"
	"strings"
	"time"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// missingUpstreamGrace is how old a job must be before a job it waits on
// that is not there is taken for a mistake, not a race: until then it is a
// plain wait. Jobs that wait on one another are written in one go by the
// HUD, c4 farm submit and kubectl, within seconds; a Tracker writes each
// task's job when it syncs it, and its default resync is 900 s, so a
// downstream task can be written up to one resync before its upstream.
// An upstream deleted later is past the grace at once, which is right.
const missingUpstreamGrace = 15 * time.Minute

// waitCycles finds every job on a cycle of waits (WaitsOn, within its
// namespace; a name that matches no job is no edge) and, for each, the
// shortest way round: the jobs after it, in order, before it comes round
// again. A job that waits on itself has an empty way round. ring names
// each job's cycle (its strongly connected component), so an edge between
// two jobs of one ring is an edge of a cycle.
func waitCycles(jobs []c4v1.WorkJob) (round map[string][]string, ring map[string]int) {
	edges := map[string][]string{}
	keys := make([]string, 0, len(jobs))
	for i := range jobs {
		k := jobs[i].Namespace + "/" + jobs[i].Name
		keys = append(keys, k)
		edges[k] = nil
	}
	for i := range jobs {
		j := &jobs[i]
		k := j.Namespace + "/" + j.Name
		for _, w := range j.Spec.WaitsOn() {
			if up := j.Namespace + "/" + w; hasKey(edges, up) {
				edges[k] = append(edges[k], up)
			}
		}
	}
	sort.Strings(keys)

	// Tarjan's strongly connected components, once a tick: linear in jobs
	// and waits.
	index, low := map[string]int{}, map[string]int{}
	on := map[string]bool{}
	comp := map[string]int{}
	size := map[int]int{}
	var stack []string
	next, ncomp := 0, 0
	var visit func(v string)
	visit = func(v string) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		on[v] = true
		for _, w := range edges[v] {
			if _, seen := index[w]; !seen {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if on[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] != index[v] {
			return
		}
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			on[w] = false
			comp[w] = ncomp
			size[ncomp]++
			if w == v {
				break
			}
		}
		ncomp++
	}
	for _, k := range keys {
		if _, seen := index[k]; !seen {
			visit(k)
		}
	}

	round, ring = map[string][]string{}, map[string]int{}
	for _, k := range keys {
		self := slices.Contains(edges[k], k)
		if size[comp[k]] < 2 && !self {
			continue
		}
		ring[k] = comp[k]
		if self {
			round[k] = []string{}
			continue
		}
		round[k] = wayRound(k, edges, comp)
	}
	return round, ring
}

func hasKey(m map[string][]string, k string) bool {
	_, ok := m[k]
	return ok
}

// wayRound is the shortest path from k's waits back to k within its
// component: the jobs after k, in order.
func wayRound(k string, edges map[string][]string, comp map[string]int) []string {
	prev := map[string]string{k: ""}
	queue := []string{k}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, w := range edges[v] {
			if comp[w] != comp[k] {
				continue
			}
			if w == k {
				var path []string
				for x := v; x != k; x = prev[x] {
					path = append(path, x)
				}
				slices.Reverse(path)
				return path
			}
			if _, seen := prev[w]; !seen {
				prev[w] = v
				queue = append(queue, w)
			}
		}
	}
	return nil
}

// cycleWords says a job's way round its cycle: "it waits on ns/b, which
// waits on ns/c, which waits on it", or "it waits on itself".
func cycleWords(path []string) string {
	if len(path) == 0 {
		return "it waits on itself"
	}
	var b strings.Builder
	b.WriteString("it waits on " + path[0])
	for _, p := range path[1:] {
		b.WriteString(", which waits on " + p)
	}
	b.WriteString(", which waits on it")
	return b.String()
}

// jobWaits is what every job's waits make of the namespace's jobs this
// tick: the jobs on a cycle, each one's way round it, and which cycle.
type jobWaits struct {
	round map[string][]string
	ring  map[string]int
}

func waitsOf(jobs []c4v1.WorkJob) jobWaits {
	round, ring := waitCycles(jobs)
	return jobWaits{round: round, ring: ring}
}

// inRing reports whether job k is on the cycle r.
func (w jobWaits) inRing(k string, r int) bool {
	got, ok := w.ring[k]
	return ok && got == r
}
