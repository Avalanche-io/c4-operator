package queue

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
)

// A decision is its signed record: two decisions of one kind for one unit
// within one second are two decisions, and both reach the book. Keyed by
// unit, kind and the second, the second one was taken for the first and
// never written, and the preemption count recomputed from the book could
// then differ from status's (preemptcount.go).
func TestTwoDecisionsInOneSecondBothReachTheBook(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	first := c4v1.WorkDecision{Unit: 0, At: at, Kind: "yield", Reason: "reclaim-nominal", Record: idOf("record one").String()}
	second := c4v1.WorkDecision{Unit: 0, At: at, Kind: "yield", Reason: "restore-feasibility", Record: idOf("record two").String()}
	decisions := func(ts []api.Transition) []api.Transition {
		var out []api.Transition
		for _, x := range ts {
			if x.Kind == "decision" {
				out = append(out, x)
			}
		}
		return out
	}
	// Both new in one status.
	got := decisions(transitions("ns/job", "p", &c4v1.WorkJobStatus{}, &c4v1.WorkJobStatus{Decisions: []c4v1.WorkDecision{first, second}}, at.Time))
	if len(got) != 2 || got[0].Record != first.Record || got[1].Record != second.Record {
		t.Fatalf("two decisions in one second: the book has %d (%+v), want both", len(got), got)
	}
	if got[0].Key == got[1].Key {
		t.Errorf("the two decisions share one key: %s", got[0].Key)
	}
	// The second after the first was already in status.
	got = decisions(transitions("ns/job", "p", &c4v1.WorkJobStatus{Decisions: []c4v1.WorkDecision{first}},
		&c4v1.WorkJobStatus{Decisions: []c4v1.WorkDecision{first, second}}, at.Time))
	if len(got) != 1 || got[0].Record != second.Record {
		t.Fatalf("a second decision in the same second as one already written: the book has %+v, want the second alone", got)
	}
	// Seen again, nothing.
	if got := decisions(transitions("ns/job", "p", &c4v1.WorkJobStatus{Decisions: []c4v1.WorkDecision{first, second}},
		&c4v1.WorkJobStatus{Decisions: []c4v1.WorkDecision{first, second}}, at.Time)); len(got) != 0 {
		t.Fatalf("decisions already in the book are written again: %+v", got)
	}
}
