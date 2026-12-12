package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ReasonCaptureStranded is the reason of the event a node raises for a
// volume whose output it kept and could not capture; the queue reads it.
const ReasonCaptureStranded = "CaptureStranded"

// The events this process has raised for stranded volumes, by volume and
// message, so each is created once and then refreshed (its count and last
// time, by patch) at most every strandEvery while the volume stays
// stranded: an Event expires (an hour by default), and the signal must
// outlive a manager that is down or slow.
var (
	strandMu    sync.Mutex
	strandSaid  = map[string]*strandEvent{}
	strandEvery = 10 * time.Minute
	strandNow   = time.Now
)

type strandEvent struct {
	name  string
	at    time.Time
	count int32
}

// uppersOf lists the upper directories this node keeps for volume id, in
// any partition. Only a volume's record knows its partition, so without one
// they are found by looking.
func (d *Daemon) uppersOf(id string) []string {
	m, _ := filepath.Glob(filepath.Join(d.Cfg.Root, "p", "*", "vols", safeName(id), "upper"))
	return m
}

// uppersHolding is uppersOf, those holding anything: any entry at all (a
// file, a folder the pod made, a whiteout of something it deleted), or a
// directory that can't be read, which can't be told empty.
func (d *Daemon) uppersHolding(id string) []string {
	var out []string
	for _, u := range d.uppersOf(id) {
		ents, err := os.ReadDir(u)
		if err != nil || len(ents) > 0 {
			out = append(out, u)
		}
	}
	return out
}

// podUIDOf is the pod's UID in kubelet's target path
// (/var/lib/kubelet/pods/<uid>/volumes/...), or "" when it has none.
func podUIDOf(target string) string {
	_, rest, ok := strings.Cut(target, "/pods/")
	if !ok {
		return ""
	}
	uid, _, _ := strings.Cut(rest, "/")
	return uid
}

// stranded is Unpublish's answer for a volume whose output it can't
// capture and won't abandon: nothing is moved or deleted, the error is
// answered (kubelet tries again, and the pod stays), and it is said on
// the node for the person who will read it: which volume of which pod,
// why, where the output is kept, and that nothing was captured.
func (d *Daemon) stranded(ctx context.Context, id, target, why string, uppers []string) error {
	uid := podUIDOf(target)
	pod := "pod UID " + uid
	if uid == "" {
		pod = "an unknown pod (target " + target + ")"
	}
	kept := "no upper was found"
	if len(uppers) > 0 {
		kept = "it is kept, untouched, at " + strings.Join(uppers, " and ")
	}
	msg := fmt.Sprintf("on node %s, volume %s of %s: %s, so nothing was captured; %s. Copy it out from the node to keep it.",
		d.Cfg.NodeName, id, pod, why, kept)
	d.Log.Info("capture stranded", "volume", id, "target", target, "message", msg)
	d.sayStranded(ctx, id, uid, msg)
	return errors.New(msg)
}

// sayStranded raises the CaptureStranded event: on this node
// (involvedObject), in the operator's namespace, naming the pod by UID as
// its related object, which is where the queue looks for it. Raised once,
// then refreshed at most every strandEvery; an event gone (expired) is
// raised again.
func (d *Daemon) sayStranded(ctx context.Context, id, podUID, msg string) {
	if d.Kube == nil || d.Cfg.NodeName == "" {
		return
	}
	strandMu.Lock()
	defer strandMu.Unlock()
	key := id + "\x00" + msg
	now := strandNow()
	s := strandSaid[key]
	if s != nil && now.Sub(s.at) < strandEvery {
		return
	}
	t := metav1.NewTime(now)
	if s != nil {
		patch := fmt.Sprintf(`{"count":%d,"lastTimestamp":%q}`, s.count+1, t.UTC().Format(time.RFC3339))
		ev := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Namespace: d.Cfg.Namespace, Name: s.name}}
		err := d.Kube.Patch(ctx, ev, client.RawPatch(types.MergePatchType, []byte(patch)))
		if err == nil {
			s.at, s.count = now, s.count+1
			return
		}
		if !apierrors.IsNotFound(err) {
			d.Log.Error(err, "refreshing the stranded event", "volume", id)
			return
		}
	}
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: d.Cfg.Namespace, GenerateName: d.Cfg.NodeName + ".stranded-"},
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Node", Name: d.Cfg.NodeName},
		Type:           corev1.EventTypeWarning, Reason: ReasonCaptureStranded, Message: msg,
		Source: corev1.EventSource{Component: "c4-node", Host: d.Cfg.NodeName}, FirstTimestamp: t, LastTimestamp: t, Count: 1,
	}
	if podUID != "" {
		ev.Related = &corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", UID: types.UID(podUID)}
	}
	if err := d.Kube.Create(ctx, ev); err != nil {
		d.Log.Error(err, "the stranded event", "volume", id)
		return
	}
	strandSaid[key] = &strandEvent{name: ev.Name, at: now, count: 1}
}
