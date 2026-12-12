package syncer

import (
	"testing"

	"github.com/Avalanche-io/c4-operator/hud/api"
)

// A job whose spend is incomplete (a model unit's usage could not be read
// from some time on) is summarized with that said beside the number,
// which is written as before; a job whose spend is complete is summarized
// as it was.
func TestAnIncompleteSpendIsCarriedBesideTheNumber(t *testing.T) {
	note := "the token spend is at least what is shown: the usage of 1 model unit(s) could not be read from some time on"
	inc := Summarize(&api.Job{Spend: &api.Spend{TokenCost: 1.5, ModelSlotCost: 0.25, Incomplete: note}}, "", false)
	if inc.Spend != 1.75 || inc.SpendIncomplete != note {
		t.Fatalf("an incomplete spend: %v, %q", inc.Spend, inc.SpendIncomplete)
	}
	whole := Summarize(&api.Job{Spend: &api.Spend{TokenCost: 1.5, ModelSlotCost: 0.25}}, "", false)
	if whole.Spend != 1.75 || whole.SpendIncomplete != "" {
		t.Fatalf("a complete spend: %v, %q", whole.Spend, whole.SpendIncomplete)
	}
	if none := Summarize(&api.Job{}, "", false); none.Spend != 0 || none.SpendIncomplete != "" {
		t.Fatalf("no spend: %+v", none)
	}
}
