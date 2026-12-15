package capture

import (
	"testing"

	"github.com/Avalanche-io/c4"
	"strings"
)

// The changes string says reused with the counts: with no changeset it is
// what tells a unit that rewrote its output (with the bytes it had) from
// one that wrote nothing.
func TestTheChangesStringSaysReused(t *testing.T) {
	parent := c4.Identify(strings.NewReader("parent"))
	_, _, none := (&Result{Output: parent}).AnnotationValues()
	_, _, same := (&Result{Output: parent, Reused: 2}).AnnotationValues()
	_, _, some := (&Result{Output: parent, Changeset: c4.Identify(strings.NewReader("cs")), Added: 1, Bytes: 3}).AnnotationValues()
	if none != "added=0 modified=0 deleted=0 bytes=0 reused=0" || same != "added=0 modified=0 deleted=0 bytes=0 reused=2" ||
		some != "added=1 modified=0 deleted=0 bytes=3 reused=0" {
		t.Fatalf("changes: %q, %q, %q", none, same, some)
	}
}
