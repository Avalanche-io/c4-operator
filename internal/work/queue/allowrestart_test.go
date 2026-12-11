package queue

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// An allow-node request is carried out once. A node a person allowed
// back, which then failed enough units to be kept off the job again,
// stays off across a leader restart. Before, which requests had been
// carried out lived only in memory, so a restart carried out every
// request again and took the node off the blacklist.
func TestAnAllowedNodeBlacklistedAgainStaysOffAfterARestart(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 4)
	ctx := context.Background()
	j := job(ns, "sh060", "render", "cpu-"+ns, map[string]string{"frames": "1-6", "chunk": "1"}, now.Add(4*time.Hour))
	j.Spec.Retries = ptr.To[int32](3)
	j.Spec.NodeErrorLimit = 2
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	var nodes corev1.NodeList
	if err := k8s.List(ctx, &nodes, client.MatchingLabels{"pool": ns + "-cpu"}); err != nil || len(nodes.Items) != 1 {
		t.Fatalf("nodes %v %v", err, nodes.Items)
	}
	w := nodes.Items[0].Name
	fail := func(units ...int) {
		for _, u := range units {
			p := podOfUnit(t, ns, "sh060", u)
			bind(t, p, w)
			failWith(t, p, *now, 1, "Error", "")
		}
		tick(t, q)
		tick(t, q)
	}
	blacklisted := func() bool { return slices.Contains(get(t, ns, "sh060").Status.Blacklist, w) }

	fail(0, 1)
	if !blacklisted() {
		t.Fatal("two failures on the node did not keep it off the job")
	}
	// A person allows it back.
	*now = now.Add(time.Minute)
	req, _ := json.Marshal([]c4v1.WorkAllowNodeRequest{{Token: strconv.FormatInt(now.UnixNano(), 36), Node: w, Actor: "dana"}})
	got := get(t, ns, "sh060")
	got.Annotations = map[string]string{c4v1.AnnotationAllowNodes: string(req)}
	if err := k8s.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	tick(t, q)
	if blacklisted() {
		t.Fatal("the allow-node request did not take the node off")
	}
	// It fails two more units, whichever run now: off again.
	*now = now.Add(time.Minute)
	var again []int
	for _, p := range unitPods(t, ns, "sh060") {
		if p.Status.Phase != corev1.PodFailed && p.Status.Phase != corev1.PodSucceeded && len(again) < 2 {
			u, _ := strconv.Atoi(p.Labels[c4v1.LabelUnit])
			again = append(again, u)
		}
	}
	if len(again) < 2 {
		t.Fatalf("fewer than two units run after the node was allowed back: %v", again)
	}
	fail(again...)
	if !blacklisted() {
		t.Fatal("two more failures did not keep it off again")
	}
	// A leader restart: a queue with no memory of the job.
	q2 := newQueueFrom(q)
	tick(t, q2)
	tick(t, q2)
	if !blacklisted() {
		t.Fatalf("after a restart the old allow-node request took %s off the job again", w)
	}
}
