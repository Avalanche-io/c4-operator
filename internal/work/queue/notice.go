package queue

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// sayOnce records a Warning event on a cluster-scoped object, once for
// each of its generations: something stored that the API now refuses on
// write, or that the manager can't act on, is said where it is met, so its
// owner hears of it whether or not anyone edits it. Each reason is its
// own notice: one object may be told two things. The memory is the
// process's; a new leader says it once more.
func (q *Queue) sayOnce(ctx context.Context, kind string, obj client.Object, reason, msg string, now time.Time) {
	key := kind + "/" + obj.GetName() + "/" + reason
	if g, ok := q.told[key]; ok && g == obj.GetGeneration() {
		return
	}
	if q.told == nil {
		q.told = map[string]int64{}
	}
	q.told[key] = obj.GetGeneration()
	q.Log.Info("notice", "kind", kind, "name", obj.GetName(), "reason", reason, "message", msg)
	if q.Client == nil {
		return
	}
	t := metav1.NewTime(now)
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: metav1.NamespaceDefault, GenerateName: obj.GetName() + ".notice-"},
		InvolvedObject: corev1.ObjectReference{APIVersion: c4v1.GroupVersion.String(), Kind: kind, Name: obj.GetName(), UID: obj.GetUID()},
		Type:           corev1.EventTypeWarning, Reason: reason, Message: msg,
		Source: corev1.EventSource{Component: "c4-queue"}, FirstTimestamp: t, LastTimestamp: t, Count: 1,
	}
	if err := q.Client.Create(ctx, ev); err != nil {
		q.Log.Error(err, "notice: event", "kind", kind, "name", obj.GetName())
	}
}

// escalationGoes is when a Project's typed spec.work.escalation is
// removed (on or after).
const escalationGoes = "2027-01-12"

// noteProjects says on each Project that still stores a typed
// spec.work.escalation that the field is refused on write and going, and
// which spec.work.policy.values keys to move its values to.
func (q *Queue) noteProjects(ctx context.Context, projects []c4v1.Project, now time.Time) {
	for i := range projects {
		p := &projects[i]
		if p.Spec.SharingGroup != "" && p.Spec.Isolation != c4v1.IsolationShared {
			q.sayOnce(ctx, "Project", p, "SharingGroupNotUsed", fmt.Sprintf("spec.sharingGroup is %q, and spec.isolation is not Shared, "+
				"so the group is not used: this project keeps a partition of its own, sharing caches and layers with no other project", p.Spec.SharingGroup), now)
		}
		if p.Spec.Work == nil || p.Spec.Work.Escalation == nil {
			continue
		}
		q.sayOnce(ctx, "Project", p, "TypedEscalation", fmt.Sprintf("spec.work.escalation is refused on write and is removed on or after %s; "+
			"until then its values are read where spec.work.policy.values does not set the key. Move them to spec.work.policy.values: "+
			"escalation.pressAfter, escalation.pressMargin, escalation.recheck.max, escalation.recheck.minInterval", escalationGoes), now)
	}
}

// notePools says on each burst Pool whose provider this manager runs no
// actuator for that its capacity requests are never provisioned: nothing
// else would, since a stored value the API now refuses (karpenter) passes
// every write that leaves it alone.
func (q *Queue) notePools(ctx context.Context, pools []c4v1.Pool, now time.Time) {
	if q.Actuators == nil {
		return
	}
	var runs []string
	for p := range q.Actuators {
		runs = append(runs, p)
	}
	sort.Strings(runs)
	for i := range pools {
		p := &pools[i]
		b := p.Spec.Burst
		if b == nil || q.Actuators[b.Provider] {
			continue
		}
		have := "none"
		if len(runs) > 0 {
			have = strings.Join(runs, ", ")
		}
		q.sayOnce(ctx, "Pool", p, "NoActuator", fmt.Sprintf("burst provider %q has no actuator in this manager (it runs: %s), "+
			"so this pool's capacity requests are never provisioned; name a provider it runs, or remove spec.burst", b.Provider, have), now)
	}
}

// strandedMsg is the message of a node's CaptureStranded event naming pod
// uid as its related object: the node kept the pod's output and can't
// capture it. The events are read at most once a tick, and only when a
// unit waiting for its capture has no error of its own to show; a message
// once read is kept while the pod is there.
func (q *Queue) strandedMsg(ctx context.Context, uid types.UID) string {
	if msg, ok := q.stranded[uid]; ok {
		return msg
	}
	if q.Events == nil || q.strandedRead {
		return ""
	}
	q.strandedRead = true
	var l corev1.EventList
	// A node's events are in the default namespace: a cluster-scoped
	// object's always are.
	if err := q.Events.List(ctx, &l, client.InNamespace(metav1.NamespaceDefault), client.MatchingFields{"reason": c4v1.ReasonCaptureStranded}); err != nil {
		q.Log.Error(err, "reading stranded captures")
		return ""
	}
	if q.stranded == nil {
		q.stranded = map[types.UID]string{}
	}
	for _, e := range l.Items {
		if e.Related != nil && e.Related.Kind == "Pod" && e.Related.UID != "" {
			q.stranded[e.Related.UID] = e.Message
		}
	}
	return q.stranded[uid]
}

// forgetStranded starts a tick: the events are read again if needed, and
// the messages of pods no longer there are dropped.
func (q *Queue) forgetStranded(pods []corev1.Pod) {
	q.strandedRead = false
	if len(q.stranded) == 0 {
		return
	}
	here := make(map[types.UID]bool, len(pods))
	for _, p := range pods {
		here[p.UID] = true
	}
	for uid := range q.stranded {
		if !here[uid] {
			delete(q.stranded, uid)
		}
	}
}
