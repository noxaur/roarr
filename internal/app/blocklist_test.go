package app

import (
	"errors"
	"os"
	"testing"
)

func TestBlocklistReindexesSharedAndReplacedNames(t *testing.T) {
	dir := t.TempDir()
	b := openBlocklist(dir)
	b.Add(Blocked{Hash: "a", Release: "Show.S01", Reason: "first"})
	b.Add(Blocked{Hash: "b", Release: "Show S01", Reason: "second"})
	if err := b.Remove("b"); err != nil {
		t.Fatal(err)
	}
	for _, list := range []*Blocklist{b, openBlocklist(dir)} {
		if e, ok := list.Match("Show S01", ""); !ok || e.Reason != "first" {
			t.Errorf("surviving entry: %+v, %v", e, ok)
		}
	}
	b.Add(Blocked{Hash: "a", Release: "New.Name", Reason: "replacement"})
	if _, ok := b.Match("Show S01", ""); ok {
		t.Error("old name still blocked after hash replacement")
	}
	if err := b.Remove("a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Match("Show S01", ""); ok {
		t.Error("old name still blocked on empty list")
	}
}

func TestBlocklistRemovalRequiresSuccessfulSave(t *testing.T) {
	dir := t.TempDir()
	b := openBlocklist(dir)
	b.Add(Blocked{Hash: "a", Release: "Show.S01"})
	tmp := b.path + ".tmp"
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove("a"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("failed write returned %v", err)
	}
	for _, list := range []*Blocklist{b, openBlocklist(dir)} {
		if _, ok := list.Match("Show S01", ""); !ok {
			t.Error("failed write unblocked the release")
		}
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := b.Remove("a"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(openBlocklist(dir).List()) != 0 || !errors.Is(b.Remove("a"), ErrNotFound) {
		t.Error("saved removal should leave no entry")
	}
}
