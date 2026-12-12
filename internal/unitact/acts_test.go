package unitact

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/provenance/provtest"
)

func signingUnit(t *testing.T) Unit {
	t.Helper()
	now := time.Now()
	farm := provtest.NewFarm(t, now)
	env := map[string]string{"C4_NAMESPACE": "show", "C4_JOB": "sh010", "C4_JOB_UID": "j1", "C4_POD": "sh010-u0", "C4_POD_UID": "p1",
		"C4_SPEC": "spec", "C4_OWNER": "dana"}
	return Unit{Getenv: func(k string) string { return env[k] }, Now: func() time.Time { return now },
		Issue: func(ctx context.Context, pub ed25519.PublicKey) ([]*x509.Certificate, error) {
			leaf, err := farm.CA.Issue(pub, provenance.UnitIdentity("show", "sh010", "0", "j1", 1), time.Hour, now)
			return []*x509.Certificate{leaf}, err
		}}
}

// The unit's list of signed acts is the record of what it signed. A list
// that is there and won't be read (cut short by a power loss, say, or
// unreadable) is refused, naming the file, and nothing is changed: no act
// is signed over it, and it is never renamed, truncated or started again.
// Before, a list the unit could not read at all was taken for none and
// written over, losing the acts in it. A good list still appends.
func TestAnActsListThatWontReadIsRefusedAndKept(t *testing.T) {
	u := signingUnit(t)
	out := t.TempDir()
	for i := 1; i <= 2; i++ {
		n, err := u.Sign(out, "ask", map[string]any{"seq": i})
		if err != nil || n != i {
			t.Fatalf("signing act %d: %d, %v", i, n, err)
		}
	}
	path := filepath.Join(out, ".c4", "acts")
	good, _ := os.ReadFile(path)
	var acts []json.RawMessage
	if json.Unmarshal(good, &acts) != nil || len(acts) != 2 {
		t.Fatalf("the list after two acts: %s", good)
	}

	refused := func(name string, bad []byte, mode os.FileMode) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, ".c4", "acts")
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, bad, 0o644); err != nil {
				t.Fatal(err)
			}
			os.Chmod(p, mode)
			_, err := u.Sign(dir, "ask", map[string]any{"seq": 3})
			os.Chmod(p, 0o644)
			if err == nil || !strings.Contains(err.Error(), p) || !strings.Contains(err.Error(), "could not be read") || !strings.Contains(err.Error(), "nothing was changed") {
				t.Fatalf("signing over it: %v", err)
			}
			if now, _ := os.ReadFile(p); !bytes.Equal(now, bad) {
				t.Fatalf("the list was changed: %q, was %q", now, bad)
			}
		})
	}
	refused("empty", []byte{}, 0o644)
	refused("cut short mid-entry", good[:len(good)/2], 0o644)
	if os.Getuid() != 0 {
		refused("unreadable", good, 0o000)
	}
}
