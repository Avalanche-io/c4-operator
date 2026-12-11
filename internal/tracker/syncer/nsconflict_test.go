package syncer

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/tracker"
)

// A namespace two Projects list belongs to neither (DESIGN 6.1), so
// neither's due-time convention applies to a tracker item there: a
// date-only deadline is refused, naming both, and times read in the
// farm's zone. Before, the zone was the first Project's and the deadline
// convention the last one's.
func TestATrackerInANamespaceTwoProjectsListUsesNeithersConvention(t *testing.T) {
	sch := runtime.NewScheme()
	c4v1.AddToScheme(sch)
	due := func(name, zone string) *c4v1.Project {
		return &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.ProjectSpec{Namespaces: []string{"shared"},
			Work: &c4v1.ProjectWork{DueTime: &c4v1.DueTime{TimeZone: zone, At: "18:00"}}}}
	}
	c := fake.NewClientBuilder().WithScheme(sch).WithObjects(due("show-a", "America/Los_Angeles"), due("show-b", "Europe/London")).Build()
	s := &Syncer{Client: c, Loc: time.UTC}
	if loc := s.zone(context.Background(), "shared"); loc != time.UTC {
		t.Errorf("times in a namespace two Projects list read in %v, want the farm's zone", loc)
	}
	_, _, err := s.deadline(context.Background(), "shared", &tracker.Due{At: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), DateOnly: true}, c4v1.TrackerDeadline{})
	if err == nil || !strings.Contains(err.Error(), "show-a") || !strings.Contains(err.Error(), "show-b") {
		t.Errorf("a date-only deadline there: %v, want a refusal naming both Projects", err)
	}
}
