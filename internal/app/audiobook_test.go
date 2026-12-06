package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/audible"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
)

// fakeAudible lists Brandon Sanderson's books on two pages, with the
// editions a real listing has besides: another language, an abridged
// recording and a book written with someone else.
func fakeAudible(t *testing.T) *httptest.Server {
	bs := []any{map[string]any{"asin": "BS", "name": "Brandon Sanderson"}}
	book := func(asin, title, date string, series ...any) map[string]any {
		return map[string]any{"asin": asin, "title": title, "authors": bs, "release_date": date, "language": "english", "format_type": "unabridged",
			"content_type": "Product", "runtime_length_min": 1200, "narrators": []any{map[string]any{"name": "Michael Kramer"}},
			"product_images": map[string]string{"500": "https://img/" + asin + ".jpg"}, "series": series}
	}
	saga := func(seq string) map[string]any { return map[string]any{"title": "The Mistborn Saga", "sequence": seq} }
	cosmere := map[string]any{"title": "The Cosmere", "sequence": ""}
	abridged := book("A0", "The Final Empire", "2006-01-01", saga("1"))
	abridged["format_type"] = "abridged"
	spanish := book("ES1", "El imperio final", "2015-01-01", saga("1"))
	spanish["language"] = "spanish"
	wot := book("W13", "Towers of Midnight", "2010-11-02", map[string]any{"title": "The Wheel of Time", "sequence": "13"})
	preorder := book("P1", "Not Out Yet", "2999-01-01")
	wot["authors"] = []any{map[string]any{"name": "Robert Jordan"}, bs[0]}
	pages := [][]any{
		{cosmereFirst(book("M1", "The Final Empire", "2008-12-28", saga("1")), cosmere), abridged, spanish, book("M2", "The Well of Ascension", "2009-03-09", saga("2"))},
		{book("M3", "The Hero of Ages", "2008-10-14", saga("3")), book("WW1", "The Alloy of Law", "2011-11-08", map[string]any{"title": "Wax and Wayne", "sequence": "1"}, saga("4")),
			book("SA1", "The Way of Kings", "2010-08-31", map[string]any{"title": "The Stormlight Archive", "sequence": "1"}), wot, preorder},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/catalog/products" || q.Get("num_results") != "50" {
			http.NotFound(w, r)
			return
		}
		var out any
		switch {
		case q.Get("author") == "Brandon Sanderson" && q.Get("page") == "0":
			out = map[string]any{"total_results": 60, "products": pages[0]}
		case q.Get("author") == "Brandon Sanderson" && q.Get("page") == "1":
			out = map[string]any{"total_results": 60, "products": pages[1]}
		case q.Get("keywords") == "not out yet":
			out = map[string]any{"total_results": 1, "products": []any{preorder}}
		case q.Get("keywords") == "way of kings":
			out = map[string]any{"total_results": 1, "products": pages[1][2:3]}
		default:
			out = map[string]any{"total_results": 0, "products": []any{}}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// cosmereFirst lists a book's universe before its series, as Audible
// sometimes does.
func cosmereFirst(b map[string]any, universe any) map[string]any {
	b["series"] = append([]any{universe}, b["series"].([]any)...)
	return b
}

// A series pack goes from the author page to AUDIOBOOK_ROOT through roarr
// itself, one folder per book.
func TestAudiobookSeriesFromSearchToLibrary(t *testing.T) {
	dir := t.TempDir()
	dl := filepath.Join(dir, "downloads")
	pack := "Brandon Sanderson - Mistborn 1-3 [M4B]"
	files := []string{
		"Mistborn 01 - The Final Empire/The Final Empire.m4b", "Mistborn 01 - The Final Empire/cover.jpg",
		"Mistborn 02 - The Well of Ascension/The Well of Ascension.m4b",
		"Mistborn 03 - The Hero of Ages/Part 1.mp3", "Mistborn 03 - The Hero of Ages/Part 2.mp3", "info.nfo",
	}
	const hash = "fedcba9876543210fedcba9876543210fedcba98"
	fq := &fakeQBit{prio: map[string]string{}, torrent: qbit.Torrent{Hash: hash, Name: pack, State: "uploading", Progress: 1, SavePath: "/downloads/"}}
	for i, n := range files {
		p := filepath.Join(dl, pack, n)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
		fq.files = append(fq.files, qbit.File{Index: i, Name: pack + "/" + n, Size: 2, Progress: 1, Priority: 1})
	}
	qb := httptest.NewServer(fq)
	defer qb.Close()

	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Import = config.Import{Mode: "arr", AudiobookRoot: filepath.Join(dir, "books"), PathMap: "/downloads=" + dl}
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{Settings: store, DataDir: filepath.Join(dir, "config"), details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}}
	a.clients = &Clients{QBit: qbit.New(qb.URL, "admin", "x")}
	a.Native = newNative(a, filepath.Join(dir, "config"))
	a.Library = newLibrary(a)
	a.Audible = audible.New(fakeAudible(t).URL)
	ctx := context.Background()

	if pre, err := a.DiscoverAudiobooks(ctx, "not out yet"); err != nil || len(pre) != 0 {
		t.Fatalf("a pre-order offered: %+v, %v", pre, err)
	}
	found, err := a.DiscoverAudiobooks(ctx, "way of kings")
	if err != nil || len(found) != 1 || found[0].MBID != "Brandon Sanderson" || found[0].Overview != "The Way of Kings" || found[0].Work != "The Way of Kings" {
		t.Fatalf("discover: %+v, %v", found, err)
	}
	d, err := a.ArtistByMBID(ctx, media.Audiobook, "Brandon Sanderson")
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	byTitle := map[string]AlbumDetail{}
	for _, b := range d.Albums {
		titles = append(titles, b.Title)
		byTitle[b.Title] = b
	}
	// Oldest first; the Spanish edition and the pre-order left out; the
	// abridged recording folded into the unabridged one.
	want := []string{"The Hero of Ages", "The Final Empire", "The Well of Ascension", "The Way of Kings", "Towers of Midnight", "The Alloy of Law"}
	if d.InLibrary || !slices.Equal(titles, want) {
		t.Fatalf("author page: %q", titles)
	}
	if fe := byTitle["The Final Empire"]; fe.MBID != "M1" || fe.Cover != "https://img/M1.jpg" || !fe.Studio || fe.Minutes != 1200 {
		t.Fatalf("The Final Empire: %+v", fe)
	}
	if byTitle["Towers of Midnight"].Studio {
		t.Fatal("a book written with someone else counts as the author's own")
	}

	an := newAnnotator(Target{Kind: media.Audiobook, Artist: d}, release.DefaultPrefs(), noLanguages)
	seeders := 12
	ann := func(title string) Release {
		return an.annotate(arr.SearchResult{Title: title, Size: 900e6, Seeders: &seeders, Protocol: "torrent", MagnetURL: "magnet:?xt=urn:btih:" + hash}, nil)
	}
	rel := ann(pack)
	trilogy := []int{byTitle["The Hero of Ages"].ID, byTitle["The Final Empire"].ID, byTitle["The Well of Ascension"].ID}
	if rel.Rejected || rel.Kind != "series" || !slices.Equal(rel.Covers, trilogy) || rel.Book == nil || rel.Book.Format != "M4B" {
		t.Fatalf("series pack: %+v", rel)
	}
	if r := ann("The Alloy of Law by Brandon Sanderson [ENG / MP3]"); r.Rejected || !slices.Equal(r.Covers, []int{byTitle["The Alloy of Law"].ID}) {
		t.Fatalf("single book: %+v", r)
	}
	if r := ann("Wax and Wayne 1-4 - Brandon Sanderson"); !slices.Equal(r.Covers, []int{byTitle["The Alloy of Law"].ID}) {
		t.Fatalf("the other series of a book: %+v", r)
	}
	for _, title := range []string{"Patrick Rothfuss - The Name of the Wind", "Brandon Sanderson - The Final Empire (Abridged)"} {
		if r := ann(title); !r.Rejected {
			t.Fatalf("%s accepted: %+v", title, r)
		}
	}

	res, err := a.Grab(ctx, GrabRequest{Kind: media.Audiobook, MBID: d.MBID, AlbumIDs: rel.Covers, Release: rel})
	if err != nil || !res.OK || res.Via != "roarr" || res.ArtistID == 0 {
		t.Fatalf("grab: %+v, %v", res, err)
	}
	a.Native.tick(ctx)

	author := filepath.Join(dir, "books", "Brandon Sanderson")
	for _, p := range []string{"The Final Empire (2008)/The Final Empire.m4b", "The Final Empire (2008)/cover.jpg",
		"The Well of Ascension (2009)/The Well of Ascension.m4b", "The Hero of Ages (2008)/Part 1.mp3", "The Hero of Ages (2008)/Part 2.mp3"} {
		if _, err := os.Stat(filepath.Join(author, p)); err != nil {
			t.Errorf("%s not imported: %v", p, err)
		}
	}
	if jobs := a.Native.Jobs(); len(jobs) != 1 || jobs[0].State != "done" {
		t.Fatalf("job: %+v", jobs)
	}
	d, err = a.Artist(ctx, media.Audiobook, res.ArtistID)
	if err != nil {
		t.Fatal(err)
	}
	have := 0
	for _, b := range d.Albums {
		if b.HasFile {
			have++
		}
	}
	if !d.InLibrary || have != 3 {
		t.Fatalf("author page after import: %+v", d.Albums)
	}
	if items := a.Native.libraryItems(media.Audiobook); len(items) != 1 || items[0].Have != 3 || items[0].Total != 3 {
		t.Fatalf("library: %+v", items)
	}

	// Books Audible no longer lists: one with files the user put there
	// stays, one with nothing goes.
	key := importer.Title{Kind: media.Audiobook, MBID: d.MBID}.Key()
	if _, err := a.Native.store.UpdateTitle(key, func(t *importer.Title) {
		t.Albums = append(t.Albums, importer.Album{ID: 999, Title: "Elantris", Year: 2005}, importer.Album{ID: 998, Title: "Warbreaker", Year: 2009})
	}); err != nil {
		t.Fatal(err)
	}
	manual := filepath.Join(author, "Elantris (2005)", "Elantris.mp3")
	_ = os.MkdirAll(filepath.Dir(manual), 0o755)
	if err := os.WriteFile(manual, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stored, _ := a.Native.store.Title(key)
	if err := a.reloadArtist(ctx, stored); err != nil {
		t.Fatal(err)
	}
	stored, _ = a.Native.store.Title(key)
	if _, ok := stored.Album(999); !ok {
		t.Error("a book with files on disk left the library")
	}
	if _, ok := stored.Album(998); ok {
		t.Error("a book nobody has stayed")
	}
}
