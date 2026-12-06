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

// fakeJellyfin serves libs and records the libraries roarr adds. The first
// failAdds adds fail, as a busy Jellyfin does.
func fakeJellyfin(t *testing.T, libs []jellyfin.Library, failAdds int) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var added []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Library/VirtualFolders" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost {
			if failAdds > 0 {
				failAdds--
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var body struct {
				LibraryOptions struct{ PathInfos []struct{ Path string } }
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			q := r.URL.Query()
			for _, p := range body.LibraryOptions.PathInfos {
				added = append(added, q.Get("name")+" "+q.Get("collectionType")+" "+p.Path)
				libs = append(libs, jellyfin.Library{Name: q.Get("name"), CollectionType: q.Get("collectionType"), Locations: []string{p.Path}})
			}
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
	jf, added := fakeJellyfin(t, []jellyfin.Library{{Name: "Shows", CollectionType: "tvshows", Locations: []string{tv}}}, 1)
	a := rootsApp(t, config.Import{Mode: "native", TVRoot: tv}, jf.URL)
	ctx := context.Background()

	// The first library add fails: that kind waits for the next try.
	if a.chooseRoots(ctx) || a.Settings.Get().Import.MusicRoot != "" {
		t.Fatalf("music chosen without its Jellyfin library: %+v", a.Settings.Get().Import)
	}
	a.autoRoots(ctx)
	imp := a.Settings.Get().Import
	if imp.MusicRoot != filepath.Join(media, "music") || imp.AudiobookRoot != filepath.Join(media, "Books") || len(imp.RootsChosen) != 2 {
		t.Fatalf("roots: %+v", imp)
	}
	if !dirExists(imp.MusicRoot) {
		t.Fatal("the music folder was not made")
	}
	want := []string{"Audiobooks books " + imp.AudiobookRoot, "Music music " + imp.MusicRoot}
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
		{Name: "Music", CollectionType: "music", Locations: []string{"/unmounted", elsewhere}},
	}, 0)
	a := rootsApp(t, config.Import{}, jf.URL)
	ctx := context.Background()
	// With no TV or movie folder yet, only music has a place.
	a.autoRoots(ctx)
	if imp := a.Settings.Get().Import; imp.MusicRoot != elsewhere || imp.AudiobookRoot != "" {
		t.Fatalf("roots: %+v", imp)
	}
	if _, err := a.Settings.Update(func(s *config.Settings) { s.Import.TVRoot = tv }); err != nil {
		t.Fatal(err)
	}
	a.autoRoots(ctx)
	imp := a.Settings.Get().Import
	if imp.MusicRoot != elsewhere || imp.AudiobookRoot != filepath.Join(media, "audiobooks") {
		t.Fatalf("roots: %+v", imp)
	}
	if got := added(); len(got) != 0 {
		t.Fatalf("a library added at a path Jellyfin does not see: %q", got)
	}
}

// A root the user set is theirs: clearing it turns that kind off.
func TestAutoRootsKeepsAClearedUserRoot(t *testing.T) {
	media := t.TempDir()
	tv, music := filepath.Join(media, "tv"), filepath.Join(media, "Songs")
	_ = os.MkdirAll(tv, 0o755)
	_ = os.MkdirAll(music, 0o755)
	a := rootsApp(t, config.Import{TVRoot: tv, MusicRoot: music, AudiobookRoot: filepath.Join(media, "audiobooks")}, "")
	a.clients = &Clients{}
	ctx := context.Background()
	a.autoRoots(ctx)
	if _, err := a.Settings.Update(func(s *config.Settings) { s.Import.MusicRoot = "" }); err != nil {
		t.Fatal(err)
	}
	a.autoRoots(ctx)
	if imp := a.Settings.Get().Import; imp.MusicRoot != "" {
		t.Fatalf("a cleared root came back: %+v", imp)
	}
}

// Saving a root must not cut off a running search: a settings change that
// leaves Prowlarr and search as they were keeps the engine.
func TestRebuildKeepsTheSearchEngine(t *testing.T) {
	a := rootsApp(t, config.Import{}, "")
	s := a.Settings.Get()
	s.Prowlarr = config.Service{URL: "http://prowlarr", APIKey: "k"}
	a.rebuild(s)
	before := a.C().Search
	s.Import.MusicRoot = "/media/music"
	a.rebuild(s)
	if a.C().Search != before {
		t.Fatal("a root change replaced the search engine")
	}
	s.Behaviour.IndexerTimeout++
	a.rebuild(s)
	if a.C().Search == before {
		t.Fatal("a new indexer timeout kept the old engine")
	}
}

// A Jellyfin that cannot see the folder (it mounts only the TV and movie
// folders) refuses the library; the folder is still roarr's.
func TestAutoRootsWhenJellyfinRefusesTheFolder(t *testing.T) {
	media := t.TempDir()
	tv := filepath.Join(media, "tv")
	_ = os.MkdirAll(tv, 0o755)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			http.Error(w, "The path does not exist.", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]jellyfin.Library{{Name: "Shows", CollectionType: "tvshows", Locations: []string{tv}}})
	}))
	t.Cleanup(srv.Close)
	a := rootsApp(t, config.Import{TVRoot: tv}, srv.URL)
	a.autoRoots(context.Background())
	if imp := a.Settings.Get().Import; imp.MusicRoot != filepath.Join(media, "music") || imp.AudiobookRoot != filepath.Join(media, "audiobooks") {
		t.Fatalf("roots: %+v", imp)
	}
}
