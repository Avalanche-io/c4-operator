package main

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

// The report names each wrongful refusal's act and whom it names, proven
// or not by the record it carries, and counts what stands and what could
// not be judged; with nothing wrongful it says none was found, which is
// not none.
func TestTheRefusalReportSaysWhoseActAndWhatItCouldNotJudge(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	f := provtest.NewFarm(t, now.Add(-time.Hour))
	hud, err := provenance.NewSigner(ctx, provenance.LocalIssuer(f.CA, provenance.ComponentIdentity("hud"), 48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	target := "submitgrant:saltmarsh/dana-flow"
	pred := map[string]any{"actor": "dana", "authenticated": "SSO proxy", "via": "hud", "authorization": "SubjectAccessReview",
		"action": "grant", "target": target, "change": map[string]any{"person": "dana", "tracker": "flow", "pools": []string{"render"}, "until": now.Add(time.Hour)}}
	rec, err := provenance.SignStatement(ctx, hud, provenance.PredicateControl, []provenance.Subject{{Name: target, Digest: map[string]string{"sha256": strings.Repeat("0", 64)}}}, pred, now)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := farmbook.ControlEntry(rec, now)
	entry, _ := json.Marshal(e)
	rep := &farmbook.RefusalReport{
		Wrongful: []farmbook.Wrongful{
			{Submission: "c4proven", Reason: farmbook.ReasonRecordGone, Segment: 3, Entry: entry, Record: rec},
			{Submission: "c4missing", Reason: farmbook.ReasonMissing, Segment: 4, Entry: entry},
		},
		Rightful: 2, Unjudged: 1,
	}
	got := strings.Split(strings.TrimSuffix(refusalReport(f.ID, f.Roots, rep), "\n"), "\n")
	want := []string{
		"wrongful  record-missing  segment 3  c4proven  grant on submitgrant:saltmarsh/dana-flow  names dana (proven)",
		"wrongful  missing  segment 4  c4missing  grant on submitgrant:saltmarsh/dana-flow  names dana (not proven)",
		"2 wrongful (the store holds the object now: ask for each act again), 2 standing (the object is still absent), 1 not judged (refused as rejected, or the entry is gone)",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if r := refusalReport(f.ID, f.Roots, &farmbook.RefusalReport{Unjudged: 3}); !strings.Contains(r, "0 wrongful") || !strings.Contains(r, "3 not judged") || !strings.Contains(r, "none found, which is not the same as none") {
		t.Errorf("an empty report: %q", r)
	}
}

// A forged entry's act, subject and names are whatever its writer wrote,
// and the report prints them on an administrator's terminal: nothing in
// them a terminal acts on gets through, and the names stay marked not
// proven.
func TestTheRefusalReportPrintsNothingATerminalActsOn(t *testing.T) {
	forged, _ := json.Marshal(map[string]any{"kind": farmbook.KindControl, "act": "grant\x1b[2J\x1b]52;c;cGF5bG9hZA==\x07", "subject": "submitgrant:x/‮flow",
		"by": "dana\x1b[31m", "person": "dana\x07", "record": "c4nothing", "order": "pending"})
	f := provtest.NewFarm(t, time.Now().Add(-time.Hour))
	out := refusalReport(f.ID, f.Roots, &farmbook.RefusalReport{Wrongful: []farmbook.Wrongful{{Submission: "c4forged", Reason: farmbook.ReasonMissing, Segment: 1, Entry: forged}}})
	for _, bad := range []string{"\x1b", "\x07", "‮"} {
		if strings.Contains(out, bad) {
			t.Errorf("the report carries %q to the terminal: %q", bad, out)
		}
	}
	if !strings.Contains(out, "(not proven)") || !strings.Contains(out, "grant") {
		t.Errorf("the report: %q, want the act's printable part, not proven", out)
	}
}
