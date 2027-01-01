package importer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/noxaur/roarr/internal/media"
)

func upgradeStore(t *testing.T, path string, titles ...Title) *Store {
	t.Helper()
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range titles {
		if err := s.PutTitle(title); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestUpgradeChecksRetryFailedSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "library.json")
	m := Title{Kind: media.Movie, TmdbID: 1, UpgradeAt: "invalid"}
	s := upgradeStore(t, path, m)
	if err := os.Mkdir(path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	checked, due := s.BeginUpgradeCheck(m.Key(), m.UpgradeAt)
	if !due || checked.UpgradeAt == m.UpgradeAt || s.FlushUpgradeChecks() == nil {
		t.Fatal("expected a due check and a failed save")
	}
	if got, _ := upgradeStore(t, path).Title(m.Key()); got.UpgradeAt != m.UpgradeAt {
		t.Fatal("failed save changed the library")
	}
	if _, due := s.BeginUpgradeCheck(m.Key(), m.UpgradeAt); due {
		t.Fatal("repeated the check after a write failure")
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := s.FlushUpgradeChecks(); err != nil {
		t.Fatal(err)
	}
	if got, _ := upgradeStore(t, path).Title(m.Key()); got.UpgradeAt != checked.UpgradeAt {
		t.Fatal("retry lost the original check time")
	}
}

func TestUpgradeChecksKeepInterveningChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "library.json")
	keep := Title{Kind: media.TV, TmdbID: 1}
	remove := Title{Kind: media.TV, TmdbID: 2}
	s := upgradeStore(t, path, keep, remove)
	for _, title := range s.Titles() {
		if _, due := s.BeginUpgradeCheck(title.Key(), title.UpgradeAt); !due {
			t.Fatal("check was not due")
		}
	}
	for _, title := range upgradeStore(t, path).Titles() {
		if title.UpgradeAt != "" {
			t.Fatal("a check rewrote the library before the batch was saved")
		}
	}
	if _, err := s.UpdateTitle(keep.Key(), func(x *Title) {
		x.Unmonitored = true
		x.Poster = "new"
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveTitle(remove.Key()); err != nil {
		t.Fatal(err)
	}
	if _, due := s.BeginUpgradeCheck(remove.Key(), remove.UpgradeAt); due {
		t.Fatal("checked a deleted title")
	}
	if err := os.Mkdir(path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.FlushUpgradeChecks(); err != nil {
		t.Fatal("rewrote checks that the edits already saved", err)
	}
	titles := upgradeStore(t, path).Titles()
	if len(titles) != 1 || titles[0].Key() != keep.Key() || !titles[0].Unmonitored || titles[0].Poster != "new" || titles[0].UpgradeAt == "" {
		t.Fatalf("lost edits or restored a deleted title: %+v", titles)
	}
}
