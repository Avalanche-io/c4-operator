package farmcli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/provenance/provtest"
)

// What a person is told of refused acts that name them: one proven to be
// theirs is "your act", on its own line; ones not proven are "in your
// name", counted in one line however many there are, since whoever could
// forge one entry could forge a flood. Another person's are not theirs.
func TestAPersonIsToldOfActsRefusedInTheirName(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	f := provtest.NewFarm(t, now.Add(-time.Hour))
	hud, err := provenance.NewSigner(ctx, provenance.LocalIssuer(f.CA, provenance.ComponentIdentity("hud"), 48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	refused := func(person, reason string, proven bool) refusedAct {
		t.Helper()
		target := "submitgrant:saltmarsh/" + person + "-flow"
		pred := map[string]any{"actor": person, "authenticated": "SSO proxy", "via": "hud", "authorization": "SubjectAccessReview",
			"action": "grant", "target": target, "change": map[string]any{"person": person, "tracker": "flow", "pools": []string{"render"}, "until": now.Add(time.Hour)}}
		rec, err := provenance.SignStatement(ctx, hud, provenance.PredicateControl,
			[]provenance.Subject{{Name: target, Digest: map[string]string{"sha256": strings.Repeat("0", 64)}}}, pred, now)
		if err != nil {
			t.Fatal(err)
		}
		e, err := farmbook.ControlEntry(rec, now)
		if err != nil {
			t.Fatal(err)
		}
		pe := farmbook.PageEntry{Record: rec}
		if !proven {
			e.Record, pe.Record = provtest.ID(reason+person), nil // cites a record no one has
		}
		pe.Entry, _ = json.Marshal(e)
		return refusedAct{entry: pe, reason: reason}
	}
	acts := []refusedAct{
		refused("dana", farmbook.ReasonBooked, true),
		refused("dana", farmbook.ReasonRecordGone, false),
		refused("dana", farmbook.ReasonUnverified, false),
		refused("dana", farmbook.ReasonRecordGone, false),
		refused("noor", farmbook.ReasonRecordGone, false),
	}
	got := refusedLines(f.ID, f.Roots, "dana", acts)
	if len(got) != 2 {
		t.Fatalf("dana is told %d lines, want 2: %q", len(got), got)
	}
	if !strings.HasPrefix(got[0], "your grant on submitgrant:saltmarsh/dana-flow was refused at the farm book's seal: booked") {
		t.Errorf("the proven act: %q", got[0])
	}
	if want := "3 acts in your name were refused at the farm book's seal (not proven to be yours): record-missing, unverified; if you didn't make them, tell the farm's admin"; got[1] != want {
		t.Errorf("the ones not proven:\n got %q\nwant %q", got[1], want)
	}
	if got := refusedLines(f.ID, f.Roots, "noor", acts); len(got) != 1 || !strings.HasPrefix(got[0], "1 act in your name was refused") {
		t.Errorf("noor is told %q, want the one in her name only", got)
	}
	if got := refusedLines(f.ID, f.Roots, "ivo", acts); len(got) != 0 {
		t.Errorf("ivo, named by none, is told %q", got)
	}
}
