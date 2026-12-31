package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/httpx"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

func TestDiscover(t *testing.T) {
	const (
		primary = `{"results":[
			{"id":2,"mediaType":"movie","title":"Solar","voteAverage":8,"mediaInfo":{"status":2}},
			{"id":3,"mediaType":"tv","name":"Solar stories","posterPath":"/sun.jpg","firstAirDate":"2019-05-02","mediaInfo":{"tvdbId":101}}
		]}`
		show  = `[{"title":"Solar stories","tvdbId":101}]`
		movie = `[{"title":"Solar","tmdbId":2}]`
		down  = "unavailable"
		ms    = time.Millisecond
	)
	ranked := []DiscoverItem{
		{Kind: media.Movie, Title: "Solar", TmdbID: 2, Rating: 8, Requested: true},
		{Kind: media.TV, Title: "Solar stories", Year: 2019, Poster: "https://image.tmdb.org/t/p/w342/sun.jpg", TmdbID: 3, TvdbID: 101, InLibrary: true, LibraryID: 7},
	}
	fallback := []DiscoverItem{
		{Kind: media.TV, Title: "Solar stories", TvdbID: 101, InLibrary: true, LibraryID: 7},
		{Kind: media.Movie, Title: "Solar", TmdbID: 2},
	}
	type counts struct{ seerr, sonarr, radarr, canceled int32 }
	for _, tc := range []struct {
		name                  string
		seerrDelay            time.Duration
		seerr, sonarr, radarr string
		want                  []DiscoverItem
		elapsed               time.Duration
		requests              counts
	}{
		{"healthy", 290 * ms, primary, show, movie, ranked, 290 * ms, counts{1, 0, 0, 0}},
		{"empty Seerr result", 100 * ms, `{"results":[]}`, show, movie, nil, 100 * ms, counts{1, 0, 0, 0}},
		{"only Seerr", time.Second, primary, "", "", ranked, time.Second, counts{1, 0, 0, 0}},
		{"Seerr wins after lookups start", 400 * ms, primary, show, movie, ranked, 400 * ms, counts{1, 1, 1, 2}},
		{"stalled Seerr", 30 * time.Second, primary, show, movie, fallback, 425 * ms, counts{1, 1, 1, 1}},
		{"early failure", 10 * ms, down, show, movie, fallback, 85 * ms, counts{1, 1, 1, 0}},
		{"failure during lookups", 400 * ms, down, show, movie, fallback, 425 * ms, counts{1, 1, 1, 0}},
		{"empty fallback", time.Second, primary, "[]", "[]", ranked, time.Second, counts{1, 1, 1, 0}},
		{"both failed", time.Second, primary, down, down, ranked, time.Second, counts{1, 1, 1, 0}},
		{"Radarr failed", time.Second, primary, show, down, ranked, time.Second, counts{1, 1, 1, 0}},
		{"Sonarr failed", time.Second, primary, down, movie, ranked, time.Second, counts{1, 1, 1, 0}},
		{"late failure keeps partial results", time.Second, down, show, down, fallback[:1], time.Second, counts{1, 1, 1, 0}},
		{"deadline keeps partial results", 30 * time.Second, primary, show, down, fallback[:1], 15 * time.Second, counts{1, 1, 1, 1}},
		{"one empty lookup is still healthy", 30 * time.Second, primary, "[]", movie, fallback[1:], 425 * ms, counts{1, 1, 1, 1}},
		{"only Sonarr", time.Second, primary, show, "", ranked, time.Second, counts{1, 0, 0, 0}},
		{"only Radarr after failure", time.Second, down, "", movie, fallback[1:], 1075 * ms, counts{1, 0, 1, 0}},
		{"no Seerr", 0, "", show, movie, fallback, 75 * ms, counts{0, 1, 1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var seerrCalls, sonarrCalls, radarrCalls, canceled atomic.Int32
				handler := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					delay, body := 75*ms, tc.seerr
					switch r.URL.Path {
					case "/api/v1/search":
						seerrCalls.Add(1)
						delay = tc.seerrDelay
					case "/api/v3/series/lookup":
						sonarrCalls.Add(1)
						body = tc.sonarr
					case "/api/v3/movie/lookup":
						radarrCalls.Add(1)
						body = tc.radarr
					default:
						t.Errorf("unexpected request %s", r.URL)
					}
					select {
					case <-r.Context().Done():
						canceled.Add(1)
					case <-time.After(delay):
						if body == down {
							http.Error(w, body, http.StatusServiceUnavailable)
						} else {
							fmt.Fprint(w, body)
						}
					}
				})
				c := &Clients{}
				if tc.seerr != "" {
					c.Seerr = seerr.New("http://seerr", "k")
					c.Seerr.HTTP.Transport = handler
				}
				if tc.sonarr != "" {
					c.Sonarr = arr.NewSonarr("http://sonarr", "k")
					c.Sonarr.HTTP.Transport = handler
				}
				if tc.radarr != "" {
					c.Radarr = arr.NewRadarr("http://radarr", "k")
					c.Radarr.HTTP.Transport = handler
				}
				a := testApp(t, c)
				a.Library = newLibrary(a)
				a.Library.apply([]LibraryItem{{Key: "tv:7", Kind: media.TV, ID: 7, TvdbID: 101}}, nil)
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				start := time.Now()
				got, err := a.Discover(ctx, "Solar")
				synctest.Wait()
				if err != nil || !slices.Equal(got, tc.want) || time.Since(start) != tc.elapsed {
					t.Errorf("got %+v, %v in %v, want %+v in %v", got, err, time.Since(start), tc.want, tc.elapsed)
				}
				gotCalls := counts{seerrCalls.Load(), sonarrCalls.Load(), radarrCalls.Load(), canceled.Load()}
				if gotCalls != tc.requests {
					t.Errorf("requests = %+v, want %+v", gotCalls, tc.requests)
				}
			})
		})
	}
}

func TestDiscoverInterrupted(t *testing.T) {
	for _, mode := range []string{"dropped Seerr", "no hits and an upstream error", "caller canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var calls, stopped atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "caller canceled" {
					if calls.Add(1) == 3 {
						cancel()
					}
					<-r.Context().Done()
					stopped.Add(1)
					return
				}
				switch r.URL.Path {
				case "/api/v1/search":
					panic(http.ErrAbortHandler)
				case "/api/v3/series/lookup":
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
				case "/api/v3/movie/lookup":
					if mode == "no hits and an upstream error" {
						fmt.Fprint(w, `[]`)
					} else {
						fmt.Fprint(w, `[{"tmdbId":2}]`)
					}
				}
			}))
			a := testApp(t, &Clients{Seerr: seerr.New(srv.URL, "k"), Radarr: arr.NewRadarr(srv.URL, "k"), Sonarr: arr.NewSonarr(srv.URL, "k")})
			a.Library = newLibrary(a)
			got, err := a.Discover(ctx, "Solar")
			srv.Close()
			switch mode {
			case "dropped Seerr":
				if err != nil || len(got) != 1 || got[0].TmdbID != 2 {
					t.Fatalf("got %+v, %v", got, err)
				}
			case "no hits and an upstream error":
				var upstream *httpx.Error
				if !errors.As(err, &upstream) || upstream.Service != "sonarr" || upstream.Status != http.StatusServiceUnavailable {
					t.Fatalf("lost upstream error: %v", err)
				}
			case "caller canceled":
				if !errors.Is(err, context.Canceled) || stopped.Load() != 3 {
					t.Fatalf("got %v, %d requests stopped", err, stopped.Load())
				}
			}
		})
	}
}
