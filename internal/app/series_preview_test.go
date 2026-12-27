package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

func previewApp(t *testing.T, mode string, handler http.HandlerFunc) *App {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	var a *App
	if mode == "arr" {
		a = testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")})
		a.Library = newLibrary(a)
		a.Native = newNative(a, t.TempDir())
	} else {
		a, _, _ = nativeLibraryApp(t)
	}
	a.clients.Seerr = seerr.New(srv.URL, "k")
	return a
}

func TestSeriesByTvdbReusesResolvedPreview(t *testing.T) {
	for _, mode := range []string{"native", "arr"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			a := previewApp(t, mode, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch r.URL.Path {
				case "/api/v1/tv/123":
					fmt.Fprint(w, `{"id":123,"name":"Show","externalIds":{"tvdbId":456},"seasons":[{"seasonNumber":1,"episodeCount":1}]}`)
				case "/api/v1/tv/123/season/1":
					fmt.Fprint(w, `{"episodes":[{"seasonNumber":1,"episodeNumber":1,"airDate":"2021-01-01"}]}`)
				case "/api/v3/series/lookup":
					fmt.Fprint(w, `[{"title":"Show","tvdbId":456,"seasons":[{"seasonNumber":1}]}]`)
				case "/api/v3/series":
					fmt.Fprint(w, `[{"id":7,"tvdbId":456}]`)
				case "/api/v3/series/7":
					fmt.Fprint(w, `{"id":7,"tvdbId":456}`)
				case "/api/v3/episode", "/api/v3/episodefile":
					fmt.Fprint(w, `[]`)
				case "/api/v3/queue":
					fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			})
			load := func(tvdb, tmdb int, want int32) *SeriesDetail {
				t.Helper()
				d, err := a.SeriesByTvdb(t.Context(), tvdb, tmdb)
				if err != nil || d.TvdbID != 456 || d.TmdbID != 123 || !d.Synthetic || !episode(d, 1, 1).Aired {
					t.Fatalf("preview = %+v, %v", d, err)
				}
				if n := calls.Swap(0); n != want {
					t.Fatalf("preview (%d, %d) made %d metadata calls, want %d", tvdb, tmdb, n, want)
				}
				return d
			}
			page := load(0, 123, 2)
			load(page.TvdbID, page.TmdbID, 0)
			load(0, 123, 0)
			for k, d := range a.details {
				d.at = d.at.Add(-10 * time.Minute)
				a.details[k] = d
			}
			load(456, 123, 2)
			load(0, 123, 2)
			a.Native.forgetShows()
			load(456, 123, 2)
			load(0, 123, 2)

			if mode == "arr" {
				a.Library.Load(t.Context())
			} else {
				// A native grab is visible before the library snapshot catches up.
				if err := a.Native.Store().PutTitle(importer.Title{Kind: media.TV, Title: "Tracked", TmdbID: 123, TvdbID: 456}); err != nil {
					t.Fatal(err)
				}
			}
			d, err := a.SeriesByTvdb(t.Context(), 456, 123)
			if err != nil || !d.InLibrary || d.Synthetic || d.ID == 0 {
				t.Fatalf("tracked show = %+v, %v", d, err)
			}
		})
	}
}

func TestSeriesByTvdbRequiresMatchingPreviewIDs(t *testing.T) {
	for _, tc := range []struct {
		name                                         string
		seerrTmdb, seerrTvdb, sonarrTmdb, sonarrTvdb int
	}{
		{"Seerr returned another show", 124, 456, 123, 456},
		{"Sonarr returned another TVDB id", 123, 456, 123, 457},
		{"Sonarr returned another TMDB id", 123, 456, 124, 456},
		{"Sonarr omitted TVDB", 123, 456, 123, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lookups atomic.Int32
			a := previewApp(t, "arr", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/tv/123":
					fmt.Fprintf(w, `{"id":%d,"externalIds":{"tvdbId":%d}}`, tc.seerrTmdb, tc.seerrTvdb)
				case "/api/v3/series/lookup":
					if lookups.Add(1) == 1 {
						fmt.Fprintf(w, `[{"tvdbId":%d,"tmdbId":%d}]`, tc.sonarrTvdb, tc.sonarrTmdb)
					} else {
						fmt.Fprint(w, `[{"tvdbId":456,"tmdbId":123,"title":"Fresh"}]`)
					}
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			})
			if _, err := a.SeriesByTvdb(t.Context(), 0, 123); err != nil {
				t.Fatal(err)
			}
			d, err := a.SeriesByTvdb(t.Context(), 456, 123)
			if err != nil || d.Title != "Fresh" {
				t.Fatalf("explicit lookup = %+v, %v", d, err)
			}
		})
	}
}

func TestSeriesByTvdbRetriesMissingSeasonAfterDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"offline", http.StatusServiceUnavailable, "offline"},
		{"incomplete", http.StatusOK, `{"episodes":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seasons atomic.Int32
			a := previewApp(t, "native", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/tv/123":
					fmt.Fprint(w, `{"id":123,"externalIds":{"tvdbId":456},"seasons":[{"seasonNumber":1,"episodeCount":1,"airDate":"2021-01-01"}]}`)
				case "/api/v1/tv/123/season/1":
					if seasons.Add(1) == 1 {
						w.WriteHeader(tc.status)
						fmt.Fprint(w, tc.body)
						return
					}
					fmt.Fprint(w, `{"episodes":[{"episodeNumber":1,"name":"Pilot","airDate":"2021-01-01"}]}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			})

			page, err := a.SeriesByTvdb(t.Context(), 0, 123)
			if err != nil || page.TvdbID != 456 || episode(page, 1, 1).Aired {
				t.Fatalf("preview without season data = %+v, %v", page, err)
			}
			for range 2 {
				d, err := a.SeriesByTvdb(t.Context(), page.TvdbID, page.TmdbID)
				if err != nil {
					t.Fatal(err)
				}
				if e := episode(d, 1, 1); !e.Aired || e.Title != "Pilot" || seasons.Load() != 2 {
					t.Fatalf("after recovery got %+v, season requests = %d, want aired Pilot and 2 requests", e, seasons.Load())
				}
			}
		})
	}
}

func TestSeriesByTvdbLeavesAnnouncedEpisodesUnaired(t *testing.T) {
	a := previewApp(t, "arr", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/tv/123":
			fmt.Fprint(w, `{"id":123,"lastEpisodeToAir":{"seasonNumber":2,"episodeNumber":1},"seasons":[
 {"seasonNumber":1,"episodeCount":2},{"seasonNumber":2,"episodeCount":3},
 {"seasonNumber":3,"episodeCount":1},{"seasonNumber":4,"episodeCount":1},{"seasonNumber":0,"episodeCount":1,"airDate":"2099-01-01"}]}`)
		case "/api/v3/series/lookup":
			fmt.Fprint(w, `[{"title":"Show","tvdbId":456,"seasons":[{"seasonNumber":1},{"seasonNumber":2},{"seasonNumber":3},{"seasonNumber":0}]}]`)
		default:
			t.Errorf("unexpected lookup %s", r.URL)
		}
	})
	d, err := a.SeriesByTvdb(t.Context(), 456, 123)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Seasons) != 4 {
		t.Fatalf("seasons %+v", d.Seasons)
	}
	for _, tc := range []struct {
		season, number int
		aired          bool
	}{{1, 2, true}, {2, 1, true}, {2, 2, false}, {3, 1, false}, {0, 1, false}} {
		e := episode(d, tc.season, tc.number)
		if e.ID != SyntheticID(tc.season, tc.number) || e.Aired != tc.aired {
			t.Errorf("S%dE%d want aired=%v, got %+v", tc.season, tc.number, tc.aired, e)
		}
	}
}

func TestSeriesByTvdbFuturePremiereWithoutLastEpisode(t *testing.T) {
	a := previewApp(t, "arr", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/tv/123":
			fmt.Fprint(w, `{"id":123,"firstAirDate":"2099-01-01","seasons":[{"seasonNumber":1}]}`)
		case "/api/v3/series/lookup":
			fmt.Fprint(w, `[{"title":"Show","tvdbId":456,"seasons":[{"seasonNumber":1,"statistics":{"totalEpisodeCount":2}}]}]`)
		default:
			t.Errorf("unexpected lookup %s", r.URL)
		}
	})
	d, err := a.SeriesByTvdb(t.Context(), 456, 123)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Seasons) != 1 || len(d.Seasons[0].Episodes) != 2 || episode(d, 1, 1).Aired || episode(d, 1, 2).Aired {
		t.Fatalf("seasons %+v", d.Seasons)
	}
}
