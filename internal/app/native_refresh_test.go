package app

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

func refreshLibrary(t *testing.T, count int) (*App, string) {
	t.Helper()
	a, _, _ := nativeLibraryApp(t)
	shows := make([]importer.Title, count)
	for i := range shows {
		shows[i] = importer.Title{Kind: media.TV, TmdbID: 100 + i, Episodes: []importer.Episode{{Season: 1, Number: 1, Title: "Stored"}}}
	}
	if err := a.Native.store.Adopt(shows, nil); err != nil {
		t.Fatal(err)
	}
	a.clients.Seerr = seerr.New("http://seerr", "k")
	a.clients.Seerr.HTTP.Timeout = 0 // only the refresh context bounds a stalled lookup
	a.clients.Seerr.HTTP.Transport = handlerTransport(serveShow)
	return a, filepath.Join(a.DataDir, "library.json")
}

func serveShow(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.URL.Path, "/season/") {
		w.Write([]byte(`{"episodes":[{"episodeNumber":1,"name":"Updated"}]}`))
		return
	}
	w.Write([]byte(`{"seasons":[{"seasonNumber":1}]}`))
}

func savedLibrary(t *testing.T, path string) *importer.Store {
	t.Helper()
	s, err := importer.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRefreshShowsCheckpointsAndFlushesOnCancel(t *testing.T) {
	a, path := refreshLibrary(t, 35)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/tv/130":
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			case "/api/v1/tv/131":
				memory, _ := a.Native.store.Title("tv:tmdb:100")
				disk, _ := savedLibrary(t, path).Title(memory.Key())
				if memory.MetaAt == "" || disk.MetaAt != "" {
					t.Fatalf("before checkpoint, memory=%q disk=%q", memory.MetaAt, disk.MetaAt)
				}
			case "/api/v1/tv/132":
				if got, _ := savedLibrary(t, path).Title("tv:tmdb:131"); got.MetaAt == "" {
					t.Fatal("first batch still unsaved")
				}
			case "/api/v1/tv/133":
				cancel()
				http.Error(w, "interrupted", http.StatusServiceUnavailable)
				return
			}
			serveShow(w, r)
		})
		a.Native.refreshShows(ctx)
		for _, show := range savedLibrary(t, path).Titles() {
			if (show.MetaAt != "") != (show.TmdbID < 133 && show.TmdbID != 130) {
				t.Fatalf("wrong progress saved on cancellation: %+v", show)
			}
		}
	})
}

func TestRefreshShowsRetriesFailedSaveWithoutRefetching(t *testing.T) {
	a, path := refreshLibrary(t, 1)
	if err := os.Mkdir(path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		a.Native.refreshShows(t.Context())
		got, _ := a.Native.store.Title("tv:tmdb:100")
		old, _ := savedLibrary(t, path).Title(got.Key())
		if got.MetaAt == "" || old.MetaAt != "" {
			t.Fatalf("after failed save, memory=%q disk=%q", got.MetaAt, old.MetaAt)
		}
		if err := os.Remove(path + ".tmp"); err != nil {
			t.Fatal(err)
		}
		a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected retry of %s", r.URL.Path)
		})
		a.Native.refreshShows(t.Context())
		if disk, _ := savedLibrary(t, path).Title(got.Key()); disk.MetaAt != got.MetaAt || disk.Episodes[0].Title != "Updated" {
			t.Fatalf("retry lost refreshed episodes: %+v", disk)
		}
	})
}

func TestRefreshShowsKeepsForegroundChanges(t *testing.T) {
	a, path := refreshLibrary(t, 5)
	s := a.Native.store
	synctest.Test(t, func(t *testing.T) {
		manual := false
		a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/tv/101":
				if !manual {
					manual = true
					show, _ := s.Title("tv:tmdb:101")
					a.nativeSeriesMeta(t.Context(), show, true)
					manual = false
					saved := savedLibrary(t, path).Titles()
					if saved[0].MetaAt == "" || saved[1].Episodes[0].Title != "Manual" {
						t.Fatal("foreground refresh did not save both changes immediately")
					}
				}
			case "/api/v1/tv/101/season/1":
				if manual {
					w.Write([]byte(`{"episodes":[{"episodeNumber":1,"name":"Manual"}]}`))
					return
				}
			case "/api/v1/tv/102":
				for _, key := range []string{"tv:tmdb:100", "tv:tmdb:102"} {
					if err := s.RemoveTitle(key); err != nil {
						t.Fatal(err)
					}
				}
			case "/api/v1/tv/103":
				if len(savedLibrary(t, path).Titles()) != 3 {
					t.Fatal("deleted title survived or returned")
				}
				if _, err := s.UpdateTitle("tv:tmdb:103", func(x *importer.Title) {
					monitorEpisodes(x, []int{10001}, false)
				}); err != nil {
					t.Fatal(err)
				}
				if show, _ := savedLibrary(t, path).Title("tv:tmdb:103"); len(show.Ignore) != 1 {
					t.Fatal("monitoring edit was deferred")
				}
			case "/api/v1/tv/104":
				if err := s.Put(importer.FileRecord{TitleKey: "tv:tmdb:103", Path: "episode.mkv"}); err != nil {
					t.Fatal(err)
				}
				disk := savedLibrary(t, path)
				if show, _ := disk.Title("tv:tmdb:103"); disk.FileCount() != 1 || show.MetaAt == "" || len(show.Ignore) != 1 {
					t.Fatal("import did not save current metadata and monitoring")
				}
			}
			serveShow(w, r)
		})
		a.Native.refreshShows(t.Context())
		disk := savedLibrary(t, path)
		shows := disk.Titles()
		if len(shows) != 3 || shows[0].TmdbID != 101 || shows[0].Episodes[0].Title != "Manual" ||
			len(shows[1].Ignore) != 1 || shows[2].MetaAt == "" || disk.FileCount() != 1 {
			t.Fatalf("background refresh overwrote newer changes: %+v", shows)
		}
	})
}

func TestRefreshShowsContinuesAfterStalledAndDroppedLookups(t *testing.T) {
	a, path := refreshLibrary(t, 4)
	synctest.Test(t, func(t *testing.T) {
		a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/tv/101":
				<-r.Context().Done()
				http.Error(w, "timeout", http.StatusGatewayTimeout)
			case "/api/v1/tv/102/season/1":
				w.Write([]byte(`{"episodes":[`))
			default:
				serveShow(w, r)
			}
		})
		start := time.Now()
		a.Native.refreshShows(t.Context())
		if elapsed := time.Since(start); elapsed != time.Minute+4*missingPause {
			t.Fatalf("unexpected pacing after timeout: %v", elapsed)
		}
		for _, show := range savedLibrary(t, path).Titles() {
			updated := show.TmdbID == 100 || show.TmdbID == 103
			if (show.MetaAt != "") != updated || (show.Episodes[0].Title == "Updated") != updated {
				t.Fatalf("unexpected stored show: %+v", show)
			}
		}
	})
}

func TestIdleMissingPassLeavesRefreshPending(t *testing.T) {
	a, path := refreshLibrary(t, 1)
	s := a.Native.store
	show := s.Titles()[0]
	if _, err := s.UpdateTitle(show.Key(), func(x *importer.Title) {
		x.UpgradeAt = time.Now().UTC().Format(time.RFC3339)
	}); err != nil {
		t.Fatal(err)
	}
	s.RefreshEpisodes(show, func(x *importer.Title) {
		x.MetaAt = time.Now().UTC().Format(time.RFC3339)
	})
	a.Native.searchAllMissing(t.Context())
	if savedLibrary(t, path).Titles()[0].MetaAt != "" {
		t.Fatal("idle missing pass saved a partial refresh batch")
	}
}

func TestShutdownWaitsForEpisodeCheckpoint(t *testing.T) {
	a, path := refreshLibrary(t, 2)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, release := make(chan struct{}), make(chan struct{})
		a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/tv/101" {
				close(started)
				<-release
				http.Error(w, "interrupted", http.StatusServiceUnavailable)
				return
			}
			serveShow(w, r)
		})
		a.Verify = &Verification{}
		a.startTranscode(ctx)
		a.air.Go(func() { a.Native.airLoop(ctx) })
		<-started
		cancel()
		a.Transcode.Wait()
		done := make(chan struct{})
		go func() {
			a.Wait()
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Error("shutdown returned before the refresh loop could save")
		default:
		}
		close(release)
		<-done
		if savedLibrary(t, path).Titles()[0].MetaAt == "" {
			t.Fatal("graceful shutdown lost the first refresh")
		}
	})
}

func TestRefreshShowsRetriesFailedBatchAtShutdown(t *testing.T) {
	a, path := refreshLibrary(t, 2)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		a.Verify = &Verification{}
		a.startTranscode(ctx)
		a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/tv/101" {
				if err := os.Mkdir(path+".tmp", 0o755); err != nil {
					t.Fatal(err)
				}
			}
			serveShow(w, r)
		})
		a.Native.refreshShows(ctx)
		if savedLibrary(t, path).Titles()[0].MetaAt != "" {
			t.Fatal("failed batch replaced the library")
		}
		if err := os.Remove(path + ".tmp"); err != nil {
			t.Fatal(err)
		}
		cancel()
		a.Wait()
		for _, show := range savedLibrary(t, path).Titles() {
			if show.MetaAt == "" || show.Episodes[0].Title != "Updated" {
				t.Fatalf("shutdown lost the refresh for %d after storage recovered", show.TmdbID)
			}
		}
	})
}
