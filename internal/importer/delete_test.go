package importer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/noxaur/roarr/internal/media"
)

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestInsideRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tv")
	outside := filepath.Join(dir, "outside")
	write(t, filepath.Join(root, "Show", "Season 01", "a.mkv"), "a")
	write(t, filepath.Join(outside, "secret.mkv"), "s")
	// A folder in the library that links to a folder outside it.
	if err := os.Symlink(outside, filepath.Join(root, "Linked")); err != nil {
		t.Fatal(err)
	}
	ok := []string{
		filepath.Join(root, "Show", "Season 01", "a.mkv"),
		filepath.Join(root, "Show", "Season 01", "gone.mkv"), // need not exist
	}
	for _, p := range ok {
		if err := InsideRoot(root, p); err != nil {
			t.Errorf("InsideRoot(%q) = %v, want nil", p, err)
		}
	}
	bad := []string{
		root, // the library folder itself
		root + "/../outside/secret.mkv",
		root + "/Show/../../outside/secret.mkv",
		root + "/Linked/../secret.mkv", // cleaning first would hide the link
		filepath.Join(outside, "secret.mkv"),
		filepath.Join(root, "Linked", "secret.mkv"), // escapes through a link
		"relative/Show/a.mkv",
		dir + "/tv-other/a.mkv", // shares the prefix, not the folder
	}
	for _, p := range bad {
		if err := InsideRoot(root, p); err == nil {
			t.Errorf("InsideRoot(%q) = nil, want an error", p)
		}
	}
	if err := InsideRoot("", filepath.Join(root, "Show", "Season 01", "a.mkv")); err == nil {
		t.Error("an empty library folder must refuse every path")
	}
}

func TestDeleteOnlyRecordedFilesInsideTheLibrary(t *testing.T) {
	dir := t.TempDir()
	tvRoot, movieRoot := filepath.Join(dir, "tv"), filepath.Join(dir, "movies")
	outside := filepath.Join(dir, "downloads")
	st, _ := OpenStore(filepath.Join(dir, "library.json"))
	im := New(Config{TVRoot: tvRoot, MovieRoot: movieRoot}, st, nil)
	show := Title{Kind: media.TV, Title: "Show", Year: 2020, TmdbID: 1}

	season := filepath.Join(tvRoot, "Show (2020)", "Season 01")
	e1 := filepath.Join(season, "Show - S01E01.mkv")
	e1sub := filepath.Join(season, "Show - S01E01.en.srt")
	e1hand := filepath.Join(season, "Show - S01E01.de.srt") // added by hand
	e2 := filepath.Join(season, "Show - S01E02.mkv")        // placed by hand
	secret := filepath.Join(outside, "Show.S01E03.mkv")
	escape := tvRoot + "/../downloads/Show.S01E03.mkv"
	linked := filepath.Join(tvRoot, "Linked", "Show.S01E03.mkv")
	wrongRoot := filepath.Join(movieRoot, "Other (2000)", "Other (2000).mkv")
	for _, p := range []string{e1, e1sub, e1hand, e2, secret, wrongRoot} {
		write(t, p, "x")
	}
	if err := os.Symlink(outside, filepath.Join(tvRoot, "Linked")); err != nil {
		t.Fatal(err)
	}
	put := func(p string, subs ...string) {
		if err := st.Put(FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: p, Subtitles: subs, Size: 1, Hash: "h1"}); err != nil {
			t.Fatal(err)
		}
	}
	put(e1, e1sub, secret) // a recorded subtitle outside the library stays too
	put(escape)
	put(linked)
	put(wrongRoot) // a TV record that points into the movie folder

	res, err := im.Delete([]string{e1, e2, escape, linked, wrongRoot, secret})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Deleted) != 1 || res.Deleted[0].Path != e1 {
		t.Fatalf("deleted %+v, refused %v", res.Deleted, res.Refused)
	}
	if exists(e1) || exists(e1sub) {
		t.Fatal("recorded video or its recorded subtitle is still there")
	}
	for _, p := range []string{e1hand, e2, secret, wrongRoot} {
		if !exists(p) {
			t.Errorf("%s was deleted", p)
		}
	}
	for _, p := range []string{e2, escape, linked, wrongRoot, secret} {
		if res.Refused[p] == "" {
			t.Errorf("%s not reported as refused: %v", p, res.Refused)
		}
	}
	if _, ok := st.Record(e1); ok {
		t.Error("the record of the deleted file stays")
	}
	if _, ok := st.Record(escape); !ok {
		t.Error("a refused record was forgotten")
	}
	// The season folder still holds files: it stays.
	if !exists(season) {
		t.Fatal("a folder that is not empty was removed")
	}
}

func TestDeletePrunesEmptyFoldersUpToTheRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "movies")
	st, _ := OpenStore("")
	im := New(Config{MovieRoot: root}, st, nil)
	m := Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9}
	p := filepath.Join(root, "Film (2001)", "Film (2001).mkv")
	write(t, p, "film")
	_ = st.Put(FileRecord{TitleKey: m.Key(), Path: p, Size: 4})
	res, err := im.Delete([]string{p, p})
	if err != nil || len(res.Deleted) != 1 || res.Deleted[0].Path != p || !res.Removed[p] {
		t.Fatalf("%+v, %v", res, err)
	}
	if exists(filepath.Dir(p)) {
		t.Error("the empty movie folder stays")
	}
	if !exists(root) {
		t.Fatal("the library folder itself was removed")
	}
	// A record whose file is already gone is forgotten without an error.
	_ = st.Put(FileRecord{TitleKey: m.Key(), Path: p})
	if res, err := im.Delete([]string{p}); err != nil || len(res.Deleted) != 1 || len(res.Refused) != 0 || len(res.Removed) != 0 {
		t.Fatalf("missing file: %+v, %v", res, err)
	}
}

func TestDeleteKeepsRecordWhenRemovalFails(t *testing.T) {
	im, _, _ := newImporter(t)
	show := filepath.Join(im.cfg.TVRoot, "Show (2020)")
	if err := os.MkdirAll(show, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := im.store.Put(FileRecord{TitleKey: "tv:tmdb:1", Path: show}); err != nil {
		t.Fatal(err)
	}
	res, err := im.Delete([]string{show})
	if err != nil || len(res.Deleted) != 0 || res.Refused[show] == "" || !exists(show) {
		t.Fatalf("a folder record must not be deleted: %+v, %v", res, err)
	}
	reopened, err := OpenStore(im.store.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Record(show); !ok {
		t.Fatal("lost record for the refused folder")
	}
}

func TestInsideRootReportsMissingFolders(t *testing.T) {
	root := t.TempDir()
	err := InsideRoot(root, filepath.Join(root, "No Show", "Season 01", "x.mkv"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v, want a not-exist error", err)
	}
}

func TestStorePutTitleKeepsManagementFields(t *testing.T) {
	st, _ := OpenStore("")
	tl := Title{Kind: media.TV, Title: "Show", TmdbID: 1, Poster: "p1"}
	_ = st.PutTitle(tl)
	_, _ = st.UpdateTitle(tl.Key(), func(x *Title) { x.Unmonitored, x.Monitor, x.Added = true, []int{10001}, "2020-01-01" })
	_ = st.PutTitle(Title{Kind: media.TV, Title: "Show 2", TmdbID: 1})
	got, _ := st.Title(tl.Key())
	if got.Title != "Show 2" || !got.Unmonitored || len(got.Monitor) != 1 || got.Added != "2020-01-01" || got.Poster != "p1" {
		t.Fatalf("%+v", got)
	}
}
