package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
)

// A job submitted with an input from another job is stored as written:
// its spec holds the fromJob and no dependsOn the person didn't write
// (their signed act covers the request, never a line the HUD added). It
// waits on that job all the same, since a fromJob is a dependency
// (WorkJobSpec.WaitsOn, #114): the console's API lists the upstream as
// something it waits on. Before, the HUD copied each fromJob into the
// stored spec's dependsOn.
func TestASubmittedFromJobIsStoredAsWritten(t *testing.T) {
	s := submitFarm(t)
	s.DryRun = func(context.Context, *c4v1.WorkJob, string) (api.SubmitEstimate, error) {
		return api.SubmitEstimate{}, nil
	}
	spec, _ := json.Marshal(c4v1.WorkJobSpec{Class: "render", Params: map[string]string{"frames": "1001-1048"},
		Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "unit", Image: "c4-job-hydra"}}}}})
	req := api.SubmitRequest{Project: "show-a", Type: "render", Stage: "light", Shot: "sm0140", Spec: spec,
		Inputs: []api.SubmitInput{{FromJob: "sm0140-plate-v001", MountPath: "/in", ReadOnly: true}}}
	var out api.SubmitResponse
	if code := call(t, s, http.MethodPost, "/api/v1/jobs?as=artist", req, &out); code != http.StatusCreated {
		t.Fatalf("submit: %d %+v", code, out)
	}
	var j c4v1.WorkJob
	if err := s.Client.Get(context.Background(), client.ObjectKey{Namespace: out.Namespace, Name: out.Name}, &j); err != nil {
		t.Fatal(err)
	}
	if len(j.Spec.DependsOn) != 0 {
		t.Errorf("the stored spec holds dependsOn %v, which the request didn't", j.Spec.DependsOn)
	}
	if len(j.Spec.Inputs) != 1 || j.Spec.Inputs[0].FromJob != "sm0140-plate-v001" {
		t.Errorf("the stored inputs %+v, want the fromJob as written", j.Spec.Inputs)
	}
	if got := j.Spec.WaitsOn(); !slices.Equal(got, []string{"sm0140-plate-v001"}) {
		t.Errorf("it waits on %v, want its upstream", got)
	}
	// The console's API builds each job's summary as the snapshot does.
	aj := s.jobSummary(&model{}, &jobRec{job: j, key: out.Namespace + "/" + out.Name, project: "show-a"})
	if !slices.Contains(aj.DependsOn, out.Namespace+"/sm0140-plate-v001") {
		t.Errorf("the console's API lists it waiting on %v, want its upstream", aj.DependsOn)
	}
}
