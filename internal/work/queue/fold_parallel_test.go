package queue

import (
	"runtime"
	"testing"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/work/class"
)

// graphOf is a plan whose unit i comes after the units after[i] names.
func graphOf(after [][]int) *class.Plan {
	p := &class.Plan{Units: make([]class.Unit, len(after))}
	for i, a := range after {
		p.Units[i] = class.Unit{Index: i, After: a}
	}
	return p
}

// Two units are parallel when neither is upstream of the other through
// After, taken transitively, whichever way the indices run.
func TestParallelOfAnswersByTheUnitGraph(t *testing.T) {
	for _, c := range []struct {
		name     string
		after    [][]int
		a, b     int
		parallel bool
	}{
		{"neighbours in a chain", [][]int{nil, {0}, {1}, {2}}, 2, 3, false},
		{"the ends of a chain", [][]int{nil, {0}, {1}, {2}}, 0, 3, false},
		{"two leaves of a fan", [][]int{nil, {0}, {0}, {0}}, 1, 3, true},
		{"the root of a fan and a leaf", [][]int{nil, {0}, {0}, {0}}, 0, 2, false},
		{"the two sides of a diamond", [][]int{nil, {0}, {0}, {1, 2}}, 1, 2, true},
		{"the top and bottom of a diamond", [][]int{nil, {0}, {0}, {1, 2}}, 0, 3, false},
		{"an After naming a later unit", [][]int{{2}, nil, {1}}, 1, 0, false},
		{"unrelated units", [][]int{nil, nil}, 0, 1, true},
		{"a cycle ends", [][]int{{1}, {0}, nil}, 0, 2, true},
		{"an After naming no unit is passed over", [][]int{{7}, {0}}, 1, 0, false},
	} {
		par := parallelOf(graphOf(c.after))
		if got := par(c.a, c.b); got != c.parallel {
			t.Errorf("%s: parallel(%d, %d) = %v, want %v", c.name, c.a, c.b, got, c.parallel)
		}
		if got := par(c.b, c.a); got != c.parallel {
			t.Errorf("%s: parallel(%d, %d) = %v, want %v", c.name, c.b, c.a, got, c.parallel)
		}
	}
}

// Asking about every pair of neighbours in a chain (every step of an
// iterative job writing one path), and about every pair of leaves of a
// fan (many units after one), keeps nothing between the questions: the
// heap held afterwards does not grow with the graph. Each unit's whole
// upstream set was kept before, a chain of N holding N squared over two
// entries (a gigabyte at 8,000 steps). Times are logged, not asserted.
func TestParallelOfKeepsNothingBetweenQuestions(t *testing.T) {
	for _, shape := range []string{"chain", "fan"} {
		for _, n := range []int{1000, 2000, 4000, 8000} {
			after := make([][]int, n)
			for i := 1; i < n; i++ {
				if shape == "chain" {
					after[i] = []int{i - 1}
				} else {
					after[i] = []int{0}
				}
			}
			plan := graphOf(after)
			runtime.GC()
			var before, held runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			par := parallelOf(plan)
			parallel := 0
			for k := 1; k < n-1; k++ {
				if par(k, k+1) {
					parallel++
				}
			}
			d := time.Since(start)
			runtime.GC()
			runtime.ReadMemStats(&held)
			runtime.KeepAlive(par)
			grew := int64(held.HeapAlloc) - int64(before.HeapAlloc)
			t.Logf("%s n=%d time=%.4fs heap held=%d KB parallel pairs=%d", shape, n, d.Seconds(), grew>>10, parallel)
			if want := map[string]int{"chain": 0, "fan": n - 2}[shape]; parallel != want {
				t.Errorf("%s of %d: %d parallel pairs, want %d", shape, n, parallel, want)
			}
			if grew > 4<<20 {
				t.Errorf("%s of %d: the questions left %d KB held", shape, n, grew>>10)
			}
		}
	}
}
