package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/jellyfin"
)

// fakeJellyfin serves libs and records the libraries roarr adds.
func fakeJellyfin(t *testing.T, libs []jellyfin.Library) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var added []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Library/VirtualFolders" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			q := r.URL.Query()
			mu.Lock()
			added = append(added, q.Get("name")+" "+q.Get("collectionType")+" "+q.Get("paths"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(libs)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(added) }
}

func rootsApp(t *testing.T, imp config.Import, jf string) *App {
	store, err := config.Open(filepath.Join(t.TempDir(), "config"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Import = imp
		s.Jellyfin = config.Service{URL: jf, APIKey: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	return &App{Settings: store, clients: &Clients{Jellyfin: jellyfin.New(jf, "k")}}
}

// Music and audiobooks get folders next to the TV library, and Jellyfin
// libraries for them, without the user setting anything.
func TestAutoRootsNextToTheLibrary(t *testing.T) {
	media := t.TempDir()
	tv := filepath.Join(media, "tv")
	_ = os.MkdirAll(tv, 0o755)
	_ = os.MkdirAll(filepath.Join(media, "Books"), 0o755) // an existing folder is taken
	jf, added := fakeJellyfin(t, []jellyfin.Library{{Name: "Shows", CollectionType: "tvshows", Locations: []string{tv}}})
	a := rootsApp(t, config.Import{Mode: "native", TVRoot: tv}, jf.URL)
	ctx := context.Background()

	a.autoRoots(ctx)
	imp := a.Settings.Get().Import
	if imp.MusicRoot != filepath.Join(media, "music") || imp.AudiobookRoot != filepath.Join(media, "Books") || !imp.RootsChosen {
		t.Fatalf("roots: %+v", imp)
	}
	if !dirExists(imp.MusicRoot) {
		t.Fatal("the music folder was not made")
	}
	want := []string{"Music music " + imp.MusicRoot, "Audiobooks books " + imp.AudiobookRoot}
	if got := added(); !slices.Equal(got, want) {
		t.Fatalf("jellyfin libraries added: %q", got)
	}

	// A root the user clears stays cleared.
	if _, err := a.Settings.Update(func(s *config.Settings) { s.Import.MusicRoot = "" }); err != nil {
		t.Fatal(err)
	}
	a.autoRoots(ctx)
	if a.Settings.Get().Import.MusicRoot != "" || len(added()) != 2 {
		t.Fatal("a cleared root was chosen again")
	}
}

// Jellyfin's own music library is the music folder when roarr can write
// it; a Jellyfin that sees other paths than roarr gets no library.
func TestAutoRootsFromJellyfin(t *testing.T) {
	media, elsewhere := t.TempDir(), t.TempDir()
	tv := filepath.Join(media, "tv")
	_ = os.MkdirAll(tv, 0o755)
	jf, added := fakeJellyfin(t, []jellyfin.Library{
		{Name: "Shows", CollectionType: "tvshows", Locations: []string{"/data/tv"}},
		{Name: "Music", CollectionType: "music", Locations: []string{elsewhere}},
	})
	a := rootsApp(t, config.Import{TVRoot: tv}, jf.URL)
	a.autoRoots(context.Background())
	imp := a.Settings.Get().Import
	if imp.MusicRoot != elsewhere || imp.AudiobookRoot != filepath.Join(media, "audiobooks") {
		t.Fatalf("roots: %+v", imp)
	}
	if got := added(); len(got) != 0 {
		t.Fatalf("a library added at a path Jellyfin does not see: %q", got)
	}
}
