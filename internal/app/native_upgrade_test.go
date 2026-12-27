package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/seerr"
)

func TestUpgradeChecksSavedBeforeSearch(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	prev := missingPause
	missingPause = 0
	defer func() { missingPause = prev }()
	recent := time.Now().Add(-6 * 24 * time.Hour).UTC().Format(time.RFC3339)
	expired := time.Now().Add(-8 * 24 * time.Hour).UTC().Format(time.RFC3339)
	for i, movie := range []struct{ name, quality, checked string }{
		{"Ready", "1080p.WEB-DL", ""},
		{"Due", "720p.HDTV", expired},
		{"Recent", "720p.HDTV", recent},
	} {
		m := importer.Title{Kind: media.Movie, Title: movie.name, TmdbID: i + 1, Year: 2020, UpgradeAt: movie.checked}
		if err := a.Native.Store().PutTitle(m); err != nil {
			t.Fatal(err)
		}
		writeLib(t, filepath.Join(a.Native.Importer().TitleFolder(m), m.Title+"."+movie.quality+".mkv"))
	}
	path := filepath.Join(a.DataDir, "library.json")
	var searches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/search" {
			searches.Add(1)
			disk, err := importer.OpenStore(path)
			if err != nil {
				t.Error(err)
				return
			}
			titles := disk.Titles()
			if len(titles) != 3 || titles[0].UpgradeAt <= recent || titles[1].UpgradeAt <= recent || titles[2].UpgradeAt != recent {
				t.Errorf("checks at search time: %+v", titles)
			}
		}
		releasesProwlarr{}.ServeHTTP(w, r)
	}))
	defer srv.Close()
	a.clients.Prowlarr = arr.NewProwlarr(srv.URL, "k")
	a.clients.Search = search.NewEngine(a.clients.Prowlarr)
	a.Native.searchAllMissing(t.Context())
	if searches.Load() != 1 {
		t.Fatalf("got %d searches, want one upgrade", searches.Load())
	}
	for _, m := range a.Native.Store().Titles() {
		if !a.Native.claimSearch(m.Key()) {
			t.Fatalf("upgrade check left %s busy", m.Title)
		}
		a.Native.releaseSearch(m.Key())
	}

	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	a.Native = newNative(a, a.DataDir)
	a.clients.Search = search.NewEngine(a.clients.Prowlarr)
	a.Native.searchAllMissing(t.Context())
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || searches.Load() != 1 {
		t.Fatalf("recent checks repeated after restart: searches=%d err=%v", searches.Load(), err)
	}
}

func TestUpgradeChecksFlushOnCancel(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	movie := importer.Title{Kind: media.Movie, Title: "Movie", TmdbID: 1}
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 2}
	for _, title := range []importer.Title{movie, show} {
		if err := a.Native.Store().PutTitle(title); err != nil {
			t.Fatal(err)
		}
	}
	writeLib(t, filepath.Join(a.Native.Importer().TitleFolder(movie), "Movie.mkv"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel() // interrupted during the next title's metadata lookup
	}))
	defer srv.Close()
	a.clients.Seerr = seerr.New(srv.URL, "k")
	a.Native.searchAllMissing(ctx)
	disk, err := importer.OpenStore(filepath.Join(a.DataDir, "library.json"))
	if err != nil {
		t.Fatal(err)
	}
	titles := disk.Titles()
	if len(titles) != 2 || titles[0].UpgradeAt == "" || titles[1].UpgradeAt != "" {
		t.Fatalf("want only the completed check saved: %+v", titles)
	}
}

func TestUpgradeIntervalStartsWhenSearchClaimsAnEligibleTitle(t *testing.T) {
	a, fq, show := replaceApp(t)
	n := a.Native
	pause := missingPause
	missingPause = 0
	defer func() { missingPause = pause }()
	p := filepath.Join(n.Importer().TitleFolder(show), "Season 01", "Show - S01E01.mkv")
	writeLib(t, p)
	if err := n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: p, Release: "Show.S01E01.720p.HDTV-OLD"}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Monitor = []int{10001} }); err != nil {
		t.Fatal(err)
	}
	if !n.claimSearch(show.Key()) {
		t.Fatal("could not reserve show")
	}
	n.searchAllMissing(t.Context())
	n.releaseSearch(show.Key())
	if got, ok := newNative(a, a.DataDir).Store().Title(show.Key()); !ok || got.UpgradeAt != "" || fq.has(deadHash) {
		t.Fatalf("busy title, stamped %q", got.UpgradeAt)
	}
	n.searchAllMissing(t.Context())
	if got, _ := n.Store().Title(show.Key()); got.UpgradeAt == "" || !fq.has(deadHash) {
		t.Fatalf("upgrade did not run after release: %+v", got)
	}
}
