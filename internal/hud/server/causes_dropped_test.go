package server

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// Status keeps a job's newest causes and counts the rest; the console is
// told both, so a list that was cut does not read as complete.
func TestTheConsoleIsToldHowManyCausesWereDropped(t *testing.T) {
	j := &c4v1.WorkJob{ObjectMeta: metav1.ObjectMeta{Namespace: "show-a", Name: "render"}}
	j.Status.Causes = []c4v1.WorkCause{{Kind: "exit", Key: "137", Title: "killed", Units: "0", Count: 1}}
	j.Status.CausesDropped = 7
	s := &Server{}
	aj := s.jobSummary(&model{}, &jobRec{job: *j, key: "show-a/render", project: "show-a"})
	if len(aj.Causes) != 1 || aj.CausesDropped != 7 {
		t.Fatalf("causes %d, dropped %d; want 1 and 7", len(aj.Causes), aj.CausesDropped)
	}
}
