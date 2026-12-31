package importer

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func checkStoreFiles(t *testing.T, s *Store, key string, want ...FileRecord) {
	t.Helper()
	if got := s.Files(key); !reflect.DeepEqual(got, want) {
		t.Fatalf("Files(%q) = %+v, want %+v", key, got, want)
	}
}

func TestStoreFilesByTitle(t *testing.T) {
	im, dir, _ := newImporter(t)
	s := im.Store()
	show := showTitle(3)
	a := FileRecord{TitleKey: show.Key(), Path: filepath.Join(dir, "a.mkv"), Season: 1, Episodes: []int{1, 2}}
	b := FileRecord{TitleKey: show.Key(), Path: filepath.Join(dir, "b.mkv"), Season: 1, Episodes: []int{3}}
	other := FileRecord{TitleKey: "tv:tmdb:7", Path: a.Path, Season: 2, Episodes: []int{2}}
	if err := s.Put(a); err != nil {
		t.Fatal(err)
	}
	if err := s.Adopt([]Title{show}, []FileRecord{b, other, b}); err != nil {
		t.Fatal(err)
	}
	checkStoreFiles(t, s, show.Key(), a, b)
	checkStoreFiles(t, s, other.TitleKey)
	if err := s.RemoveTitle(show.Key()); err != nil {
		t.Fatal(err)
	}
	checkStoreFiles(t, s, show.Key(), a, b)
	s, err := OpenStore(s.path)
	if err != nil {
		t.Fatal(err)
	}
	checkStoreFiles(t, s, show.Key(), a, b)
	if got := s.ForEpisode(show.Key(), 1, 2); !reflect.DeepEqual(got, []FileRecord{a}) {
		t.Fatalf("reopened multi-episode record = %+v", got)
	}
	write(t, a.Path, "video")
	if !s.HasEpisode(show.Key(), 1, 2) {
		t.Fatal("missed newly created video")
	}
	if err := os.Remove(a.Path); err != nil {
		t.Fatal(err)
	}
	if s.HasEpisode(show.Key(), 1, 2) {
		t.Fatal("still reporting removed video")
	}
	if err := s.Put(other); err != nil {
		t.Fatal(err)
	}
	checkStoreFiles(t, s, show.Key(), b)
	checkStoreFiles(t, s, other.TitleKey, other)
	checkStoreFiles(t, s, "", other, b)
	if s.ForEpisode(show.Key(), 1, 2) != nil || s.ForEpisode(other.TitleKey, 1, 2) != nil {
		t.Fatal("old episode assignment survived a change of owner")
	}
	if err := s.replaceVideo(a, []string{a.Path, b.Path}); err != nil {
		t.Fatal(err)
	}
	checkStoreFiles(t, s, show.Key(), a)
	checkStoreFiles(t, s, other.TitleKey)
	if err := s.Forget(a.Path, b.Path); err != nil {
		t.Fatal(err)
	}
	checkStoreFiles(t, s, show.Key())
	checkStoreFiles(t, s, "")
}

func TestStoreFilesAfterFailedSave(t *testing.T) {
	im, _, _ := newImporter(t)
	s := im.Store()
	show := showTitle(2)
	old := FileRecord{TitleKey: show.Key(), Path: "old.mkv", Season: 1, Episodes: []int{1}}
	next := FileRecord{TitleKey: "tv:tmdb:7", Path: "next.mkv", Season: 1, Episodes: []int{2}}
	if err := s.Put(old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	checkRollback := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected save failure")
		}
		checkStoreFiles(t, s, "", old)
		checkStoreFiles(t, s, old.TitleKey, old)
		checkStoreFiles(t, s, next.TitleKey)
	}
	checkRollback(s.Adopt([]Title{show}, []FileRecord{next}))
	checkRollback(s.replaceVideo(next, []string{old.Path, old.Path}))
	checkRollback(s.Forget(old.Path))

	// Put keeps its in-memory change on error, including when restoring
	// ownership after a delete failed.
	next.Path = old.Path
	if err := s.Put(next); err == nil {
		t.Fatal("expected save failure")
	}
	checkStoreFiles(t, s, "", next)
	checkStoreFiles(t, s, old.TitleKey)
	checkStoreFiles(t, s, next.TitleKey, next)
}

func BenchmarkStoreFiles(b *testing.B) {
	s, err := OpenStore("")
	if err != nil {
		b.Fatal(err)
	}
	var files []FileRecord
	for id := 1; id <= 1000; id++ {
		files = append(files, FileRecord{TitleKey: fmt.Sprintf("movie:tmdb:%d", id), Path: fmt.Sprintf("/movies/Film %d/Film %d.mkv", id, id)})
	}
	for id := 1; id <= 250; id++ {
		key := fmt.Sprintf("tv:tmdb:%d", id)
		for i := range 100 {
			season, ep := i/20+1, i%20+1
			files = append(files, FileRecord{TitleKey: key, Season: season, Episodes: []int{ep},
				Path: fmt.Sprintf("/tv/Show %d/Season %02d/Show %d - S%02dE%02d.mkv", id, season, id, season, ep)})
		}
	}
	if err := s.Put(files...); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name, key string
		want      int
	}{
		{"missing", "movie:tmdb:1001", 0},
		{"movie", "movie:tmdb:1", 1},
		{"show", "tv:tmdb:1", 100},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if got := len(s.Files(tc.key)); got != tc.want {
					b.Fatalf("got %d files, want %d", got, tc.want)
				}
			}
		})
	}
	b.Run("episode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if got := len(s.ForEpisode("tv:tmdb:1", 3, 10)); got != 1 {
				b.Fatalf("got %d files, want 1", got)
			}
		}
	})
}
