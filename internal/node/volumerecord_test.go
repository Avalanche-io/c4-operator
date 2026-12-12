package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

const strandTarget = "/var/lib/kubelet/pods/uid-7/volumes/kubernetes.io~csi/out/mount"

func strandDaemon(t *testing.T) (*Daemon, func() []corev1.Event) {
	t.Helper()
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	kc := fake.NewClientBuilder().WithScheme(s).Build()
	d := &Daemon{Cfg: Config{Root: t.TempDir(), NodeName: "w1", Namespace: "c4-system"}, Kube: kc, Log: logr.Discard()}
	if err := os.MkdirAll(d.volDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return d, func() []corev1.Event {
		var l corev1.EventList
		if err := kc.List(context.Background(), &l); err != nil {
			t.Fatal(err)
		}
		return l.Items
	}
}

// upperWith makes volume id's upper in partition part, with what is in it.
func upperWith(t *testing.T, d *Daemon, part, id string, fill func(upper string)) string {
	t.Helper()
	upper, _ := d.volumeDirs(part, id)
	if err := os.MkdirAll(upper, 0o755); err != nil {
		t.Fatal(err)
	}
	if fill != nil {
		fill(upper)
	}
	return upper
}

// A volume whose record won't read keeps everything: Unpublish moves and
// deletes nothing, answers an error (kubelet tries again, and the pod
// stays), and says on the node, once, which volume of which pod, what
// could not be read, where the output is kept, and that nothing was
// captured. Before, it answered the parse error on every retry and said
// nothing anywhere a person looks.
func TestAnUnreadableRecordStrandsNothingAndSaysSo(t *testing.T) {
	d, events := strandDaemon(t)
	rec := d.volumePath("vol-1")
	if err := os.WriteFile(rec, []byte{}, 0o600); err != nil { // what a power loss left
		t.Fatal(err)
	}
	upper := upperWith(t, d, "show", "vol-1", func(u string) { os.WriteFile(filepath.Join(u, "frame.exr"), []byte("out"), 0o644) })

	for i := 0; i < 2; i++ {
		err := d.Unpublish(context.Background(), "vol-1", strandTarget)
		if err == nil || !strings.Contains(err.Error(), upper) {
			t.Fatalf("Unpublish: %v, want an error naming the upper", err)
		}
	}
	if b, err := os.ReadFile(rec); err != nil || len(b) != 0 {
		t.Errorf("the record was touched: %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(upper, "frame.exr")); err != nil || string(b) != "out" {
		t.Errorf("the output was touched: %q, %v", b, err)
	}
	evs := events()
	if len(evs) != 1 {
		t.Fatalf("%d events after two tries, want one", len(evs))
	}
	e := evs[0]
	if e.Namespace != "default" || e.InvolvedObject.Kind != "Node" || e.InvolvedObject.Name != "w1" || e.Reason != c4v1.ReasonCaptureStranded ||
		e.Type != corev1.EventTypeWarning || e.Related == nil || e.Related.Kind != "Pod" || e.Related.UID != "uid-7" {
		t.Fatalf("the event: %+v", e)
	}
	for _, want := range []string{"w1", "vol-1", "uid-7", rec, upper, "nothing was captured"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("the message lacks %q: %s", want, e.Message)
		}
	}
}

// With no record at all, an upper that holds anything (a file, a folder
// the pod made, a whiteout of something it deleted) is the pod's output,
// and is kept and said the same way; Unpublish does not unmount and answer
// success over it. An empty upper has nothing to lose and goes as before.
func TestARecordlessVolumeWithOutputIsNotAbandoned(t *testing.T) {
	cases := map[string]func(t *testing.T, u string){
		"a file":       func(t *testing.T, u string) { os.WriteFile(filepath.Join(u, "a.txt"), []byte("a"), 0o644) },
		"empty folder": func(t *testing.T, u string) { os.Mkdir(filepath.Join(u, "made"), 0o755) },
		// A whiteout is a character device 0/0, which takes privilege to
		// make; where the test has none it makes a FIFO, another special
		// file. The rule is any entry at all, whatever its kind.
		"a whiteout": func(t *testing.T, u string) {
			if err := syscall.Mknod(filepath.Join(u, "gone.txt"), syscall.S_IFCHR, 0); err != nil {
				t.Logf("no whiteout here (%v): a FIFO stands in", err)
				if err := syscall.Mkfifo(filepath.Join(u, "gone.txt"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		},
	}
	for name, fill := range cases {
		t.Run(name, func(t *testing.T) {
			d, events := strandDaemon(t)
			upper := upperWith(t, d, "show", "vol-2", func(u string) { fill(t, u) })
			err := d.Unpublish(context.Background(), "vol-2", strandTarget)
			if err == nil || !strings.Contains(err.Error(), upper) {
				t.Fatalf("Unpublish: %v, want an error naming the upper", err)
			}
			if ents, _ := os.ReadDir(upper); len(ents) != 1 {
				t.Errorf("the upper holds %d entries, want its one", len(ents))
			}
			if evs := events(); len(evs) != 1 || evs[0].Reason != "CaptureStranded" || !strings.Contains(evs[0].Message, "no record") {
				t.Errorf("events: %+v", evs)
			}
		})
	}
	t.Run("empty upper", func(t *testing.T) {
		d, events := strandDaemon(t)
		upperWith(t, d, "show", "vol-3", nil)
		err := d.Unpublish(context.Background(), "vol-3", strandTarget)
		if err != nil && strings.Contains(err.Error(), "nothing was captured") {
			t.Fatalf("an empty upper was reported stranded: %v", err)
		}
		if evs := events(); len(evs) != 0 {
			t.Errorf("events for an empty upper: %+v", evs)
		}
	})
}

// The event outlives kubelet's retries and its own expiry: while the
// volume stays stranded, a retry after strandEvery refreshes it (its count
// and last time), and once it is gone (expired) the next one raises it
// again, so a manager that was down or slow still finds it.
func TestAStrandedEventIsRefreshedAndRaisedAgain(t *testing.T) {
	d, events := strandDaemon(t)
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	was := strandNow
	t.Cleanup(func() { strandNow = was })
	strandNow = func() time.Time { return now }
	rec := d.volumePath("vol-4")
	os.WriteFile(rec, []byte("{"), 0o600)
	upperWith(t, d, "show", "vol-4", func(u string) { os.WriteFile(filepath.Join(u, "a"), []byte("a"), 0o644) })
	try := func() { d.Unpublish(context.Background(), "vol-4", strandTarget) }

	try()
	now = now.Add(time.Minute)
	try() // within strandEvery: nothing more
	if evs := events(); len(evs) != 1 || evs[0].Count != 1 {
		t.Fatalf("after two tries a minute apart: %+v", evs)
	}
	now = now.Add(strandEvery)
	try()
	evs := events()
	if len(evs) != 1 || evs[0].Count != 2 {
		t.Fatalf("after strandEvery: %d events, count %d; want one, refreshed to 2", len(evs), evs[0].Count)
	}
	if err := d.Kube.Delete(context.Background(), &evs[0]); err != nil { // it expired
		t.Fatal(err)
	}
	now = now.Add(strandEvery)
	try()
	if evs := events(); len(evs) != 1 || evs[0].Count != 1 || evs[0].Related == nil || evs[0].Related.UID != "uid-7" {
		t.Fatalf("after it expired: %+v", evs)
	}
}
