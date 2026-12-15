package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
)

// The system store says an absent object is absent to both its readers:
// the people's index and the farm book, which refuses an entry only when
// its store says absent, never for a read that failed.
func TestTheSystemStoreSaysAbsentToBothReaders(t *testing.T) {
	st, err := storeurl.OpenSharded([]storeurl.Spec{{Name: "s0", URL: t.TempDir()}}, storeurl.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	s := shardStore{st}
	for _, id := range []string{c4.Identify(strings.NewReader("an object no one stored")).String(), "not a C4 ID"} {
		_, err := s.Get(context.Background(), id)
		if !errors.Is(err, people.ErrNotFound) || !errors.Is(err, farmbook.ErrNotFound) {
			t.Errorf("%.16s absent: %v, want it absent to both the people's index and the farm book", id, err)
		}
	}
}
