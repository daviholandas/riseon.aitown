package agentrt

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestStoreRoundTripAndBounds(t *testing.T) {
	s, err := openStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdefghijklmnop"
	r := runRecord{Fingerprint: "fingerprint", Result: receipt{State: "running"}, Messages: []storedMessage{{ID: "m1", State: Sent}}}
	if err = s.save(id, r); err != nil {
		t.Fatal(err)
	}
	got, err := s.load(id)
	if err != nil || got.Fingerprint != r.Fingerprint || got.Messages[0].State != Sent {
		t.Fatalf("load: %#v %v", got, err)
	}
	path, _ := s.path(id)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode: %v %v", info, err)
	}
	r.Result.Summary = strings.Repeat("x", maxRecordBytes)
	if err = s.save(id, r); err == nil {
		t.Fatal("oversized record accepted")
	}
	got, err = s.load(id)
	if err != nil || got.Result.State != "running" {
		t.Fatalf("previous record lost: %#v %v", got, err)
	}
	if _, err = s.load("../invalid"); err == nil {
		t.Fatal("invalid id accepted")
	}
	if _, err = s.load("00000000000000000000000000"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	ids, err := s.ids()
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("ids: %v %v", ids, err)
	}
}
