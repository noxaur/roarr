package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/seerr"
)

type handlerTransport http.HandlerFunc

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h(w, r)
	return w.Result(), nil
}

func testInbox(t *testing.T, handler handlerTransport) *App {
	old := metaCache
	metaCache = map[titleKey]titleMeta{}
	t.Cleanup(func() { metaCache = old })

	s := seerr.New("http://seerr", "k")
	s.HTTP.Transport = handler
	a := testApp(t, &Clients{Seerr: s})
	a.Library = newLibrary(a)
	return a
}

func TestRequestsLooksUpDistinctTitlesInParallel(t *testing.T) {
	var calls atomic.Int32
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/request" {
			rows := make([]seerr.Request, 60)
			for i := range rows {
				rows[i].ID, rows[i].Type, rows[i].Media.TmdbID = i+1, "tv", i%8+1
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": rows})
			return
		}
		calls.Add(1)
		time.Sleep(time.Second)
		http.Error(w, "unavailable", 503)
	})

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if _, err := a.Requests(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if n, elapsed := calls.Load(), time.Since(start); n != 8 || elapsed != time.Second {
			t.Fatalf("60 requests for 8 titles took %d lookups in %v, want 8 in one virtual second", n, elapsed)
		}
	})
}

func TestRequestsSharesMetadataPerTitle(t *testing.T) {
	var tv, movie atomic.Int32
	failTV := true
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/request" {
			fmt.Fprint(w, `{"results":[
				{"id":3,"type":"tv","status":1,"media":{"tmdbId":42,"tvdbId":101,"status":4},"requestedBy":{"displayName":"Ana"},"seasons":[{"seasonNumber":2}]},
				{"id":2,"type":"movie","status":2,"media":{"tmdbId":42}},
				{"id":1,"type":"tv","status":2,"media":{"tmdbId":42,"tvdbId":102,"status":2},"requestedBy":{"displayName":"Ben"},"seasons":[{"seasonNumber":1}]}
			]}`)
			return
		}
		// Let every cold lookup start before any can populate the cache.
		time.Sleep(time.Second)
		switch r.URL.Path {
		case "/api/v1/tv/42":
			tv.Add(1)
			if failTV {
				http.Error(w, "unavailable", 503)
				return
			}
			fmt.Fprint(w, `{"name":"Show","firstAirDate":"2020-01-01","posterPath":"https://example.com/show.jpg","voteAverage":"unknown"}`)
		case "/api/v1/movie/42":
			movie.Add(1)
			fmt.Fprint(w, `{"title":"Film","releaseDate":"2010-01-01"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	a.Library.apply([]LibraryItem{{Key: "tv:5", Kind: media.TV, ID: 5, TvdbID: 101}}, nil)

	synctest.Test(t, func(t *testing.T) {
		want := []RequestItem{
			{ID: 3, Kind: media.TV, Status: "pending", TmdbID: 42, TvdbID: 101, Available: "partial", RequestedBy: "Ana", Seasons: []int{2}, InLibrary: true, LibraryID: 5, Title: "TMDB 42"},
			{ID: 2, Kind: media.Movie, Status: "approved", TmdbID: 42, Title: "Film", Year: 2010},
			{ID: 1, Kind: media.TV, Status: "approved", TmdbID: 42, TvdbID: 102, Available: "pending", RequestedBy: "Ben", Seasons: []int{1}, Title: "TMDB 42"},
		}
		check := func(load string, wantTV, wantMovie int32) {
			t.Helper()
			got, err := a.Requests(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if n, m := tv.Swap(0), movie.Swap(0); n != wantTV || m != wantMovie {
				t.Errorf("%s: %d TV and %d movie lookups, want %d and %d", load, n, m, wantTV, wantMovie)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: got %+v, want %+v", load, got, want)
			}
		}

		check("cold", 1, 1)
		failTV = false
		for _, i := range []int{0, 2} {
			want[i].Title, want[i].Year, want[i].Poster = "Show", 2020, seerr.Poster("https://example.com/show.jpg", "w342")
		}
		check("retry", 1, 0)
		check("warm", 0, 0)

		// Only Ana's request agrees with both IDs. Ben still gets Seerr's
		// metadata even though the two rows share a TMDB ID.
		a.Library.apply([]LibraryItem{{Key: "tv:5", Kind: media.TV, ID: 5, TmdbID: 42, TvdbID: 101, Title: "Local", Year: 2019, Poster: "https://example.com/local.jpg"}}, nil)
		want[0].Title, want[0].Year, want[0].Poster = "Local", 2019, "https://example.com/local.jpg"
		want[2].InLibrary, want[2].LibraryID = true, 5
		check("mixed", 0, 0)
	})
}

func TestRequestsReuseLibraryMetadata(t *testing.T) {
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/request" {
			t.Errorf("unexpected detail lookup %s", r.URL.Path)
			return
		}
		fmt.Fprint(w, `{"results":[
			{"id":3,"type":"tv","status":1,"media":{"tmdbId":42,"tvdbId":101,"status":4},"requestedBy":{"displayName":"Ana"},"seasons":[{"seasonNumber":2}]},
			{"id":2,"type":"movie","status":2,"media":{"tmdbId":42,"status":5}},
			{"id":1,"type":"tv","status":2,"is4k":true,"media":{"tmdbId":42,"status":5,"status4k":3},"requestedBy":{"displayName":"Ben"},"seasons":[{"seasonNumber":1}]}
		]}`)
	})
	a.Library.apply([]LibraryItem{
		{Key: "tv:5", Kind: media.TV, ID: 5, TmdbID: 42, TvdbID: 101, Title: "Show", Year: 2020, Poster: "https://example.com/show.jpg"},
		{Key: "movie:6", Kind: media.Movie, ID: 6, TmdbID: 42, Title: "Film", Year: 2010, Poster: "https://example.com/film.jpg"},
	}, nil)
	want := []RequestItem{
		{ID: 3, Kind: media.TV, Status: "pending", TmdbID: 42, TvdbID: 101, Available: "partial", RequestedBy: "Ana", Seasons: []int{2}, InLibrary: true, LibraryID: 5, Title: "Show", Year: 2020, Poster: "https://example.com/show.jpg"},
		{ID: 2, Kind: media.Movie, Status: "approved", TmdbID: 42, Available: "available", InLibrary: true, LibraryID: 6, Title: "Film", Year: 2010, Poster: "https://example.com/film.jpg"},
		{ID: 1, Kind: media.TV, Status: "approved", TmdbID: 42, TvdbID: 101, Available: "processing", Is4K: true, RequestedBy: "Ben", Seasons: []int{1}, InLibrary: true, LibraryID: 5, Title: "Show", Year: 2020, Poster: "https://example.com/show.jpg"},
	}
	got, err := a.Requests(t.Context(), "")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v, want %+v", got, err, want)
	}
}

func TestRequestsRequireCompleteMatchingMetadata(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*LibraryItem)
	}{
		{"no title", func(it *LibraryItem) { it.Title = "  " }},
		{"no year", func(it *LibraryItem) { it.Year = 0 }},
		{"relative poster", func(it *LibraryItem) { it.Poster = "/MediaCover/6/poster.jpg" }},
		{"no poster", func(it *LibraryItem) { it.Poster = "" }},
		{"no TMDB", func(it *LibraryItem) { it.TmdbID = 0 }},
		{"different TMDB", func(it *LibraryItem) { it.TmdbID = 43 }},
		{"different TVDB", func(it *LibraryItem) { it.TvdbID = 102 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/request":
					fmt.Fprint(w, `{"results":[
						{"id":2,"type":"tv","media":{"tmdbId":42,"tvdbId":101}},
						{"id":1,"type":"tv","media":{"tmdbId":42,"tvdbId":101}}
					]}`)
				case "/api/v1/tv/42":
					calls.Add(1)
					fmt.Fprint(w, `{"name":"Seerr","firstAirDate":"2012-01-01","posterPath":"/remote.jpg"}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			})
			it := LibraryItem{Key: "tv:5", Kind: media.TV, ID: 5, TmdbID: 42, TvdbID: 101, Title: "Local", Year: 2020, Poster: "https://example.com/local.jpg"}
			tc.change(&it)
			a.Library.apply([]LibraryItem{it}, nil)
			got, err := a.Requests(t.Context(), "")
			if err != nil || len(got) != 2 || calls.Load() != 1 {
				t.Fatalf("got %+v, %v after %d detail calls", got, err, calls.Load())
			}
			for _, row := range got {
				if row.Title != "Seerr" || row.Year != 2012 || row.Poster != seerr.Poster("/remote.jpg", "w342") || row.TvdbID != 101 || row.LibraryID != 5 {
					t.Errorf("wrong fallback or library link: %+v", row)
				}
			}
		})
	}
}

func TestRequestsLocalShowWithoutTVDB(t *testing.T) {
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/request" {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"results":[{"id":3,"type":"tv","media":{"tmdbId":42,"tvdbId":101}}]}`)
	})
	a.Library.apply([]LibraryItem{{Key: "tv:5", Kind: media.TV, ID: 5, TmdbID: 42, Title: "Show", Year: 2020, Poster: "https://example.com/show.jpg"}}, nil)
	got, err := a.Requests(t.Context(), "")
	if err != nil || len(got) != 1 || got[0].Title != "Show" || got[0].TvdbID != 101 || got[0].LibraryID != 5 {
		t.Fatalf("TMDB match without local TVDB ID: %+v, %v", got, err)
	}
}

func TestRequestsIgnoreZeroMovieID(t *testing.T) {
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/request" {
			fmt.Fprint(w, `{"results":[{"id":1,"type":"movie","media":{"tmdbId":0}}]}`)
			return
		}
		http.Error(w, "unknown", 404)
	})
	a.Library.apply([]LibraryItem{{Key: "movie:6", Kind: media.Movie, ID: 6, Title: "Unrelated", Year: 2010, Poster: "https://example.com/film.jpg"}}, nil)
	got, err := a.Requests(t.Context(), "")
	if err != nil || len(got) != 1 || got[0].InLibrary || got[0].Title != "TMDB 0" {
		t.Fatalf("zero TMDB ID: %+v, %v", got, err)
	}
}

func TestRequestsLibrarySourceChange(t *testing.T) {
	var a *App
	var details atomic.Int32
	a = testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/request":
			fmt.Fprint(w, `{"results":[{"id":2,"type":"movie","media":{"tmdbId":42}},{"id":1,"type":"movie","media":{"tmdbId":43}}]}`)
		case "/api/v1/movie/43":
			a.mu.Lock()
			a.setClientsLocked(&Clients{Seerr: a.clients.Seerr, Radarr: arr.NewRadarr("http://replacement", "k")})
			a.mu.Unlock()
			fmt.Fprint(w, `{"title":"Other"}`)
		case "/api/v1/movie/42":
			details.Add(1)
			fmt.Fprint(w, `{"title":"Seerr"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	it := LibraryItem{Key: "movie:6", Kind: media.Movie, ID: 6, TmdbID: 42, Title: "Original", Year: 2010, Poster: "https://example.com/film.jpg"}
	a.Library.apply([]LibraryItem{it}, nil)
	check := func(title string, inLibrary bool) {
		t.Helper()
		got, err := a.Requests(t.Context(), "")
		if err != nil || len(got) != 2 || got[0].Title != title || got[0].InLibrary != inLibrary || details.Load() != 1 {
			t.Fatalf("want %q, inLibrary=%t, got %+v, %v after %d lookups", title, inLibrary, got, err, details.Load())
		}
	}
	check("Seerr", false)
	it.Title = "Replacement"
	a.Library.apply([]LibraryItem{it}, nil)
	check("Replacement", true)
	a.Library.apply(nil, nil)
	check("Seerr", false)
}

func TestSeerrPassRetriesFailedAutoFetch(t *testing.T) {
	var lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/request":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{
				map[string]any{"id": 11, "status": 2, "type": "movie", "createdAt": time.Now(), "media": map[string]any{"tmdbId": 603, "status": 3}},
			}})
		case "/api/v3/movie/lookup":
			// Radarr is down for the first pass, then knows the movie is on disk.
			if lookups.Add(1) == 1 {
				http.Error(w, "starting up", 503)
				return
			}
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"tmdbId": 603, "title": "The Matrix", "hasFile": true}})
		default:
			http.Error(w, "unexpected "+r.URL.Path, 404)
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	s := seerr.New(srv.URL, "k")
	handled := map[int]time.Time{}

	if a.seerrPass(context.Background(), s, handled) || len(handled) != 0 {
		t.Fatalf("a failed auto-fetch must stay unhandled: %v", handled)
	}
	if !a.seerrPass(context.Background(), s, handled) || handled[11].IsZero() {
		t.Fatalf("the second pass must fetch the request again and mark it handled: %v", handled)
	}
	if a.seerrPass(context.Background(), s, handled) || lookups.Load() != 2 {
		t.Fatalf("a handled request must not be fetched a third time: %d lookups", lookups.Load())
	}
}

func TestSeerrPassRecentApprovals(t *testing.T) {
	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour)
	handled := map[int]time.Time{}
	for i := 1; i <= 30; i++ {
		handled[i] = now
	}
	var movies, episodes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/request":
			q := r.URL.Query()
			if q.Get("filter") != "approved" || q.Get("sort") != "modified" || q.Get("take") != "30" {
				t.Errorf("approval query %v", q)
			}
			switch q.Get("skip") {
			case "0":
				var rows []any
				for i := 1; i <= 30; i++ {
					rows = append(rows, map[string]any{"id": i, "status": 2, "createdAt": now})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"results": rows})
			case "30":
				fmt.Fprintf(w, `{"results":[
					{"id":31,"type":"movie","status":2,"createdAt":%[1]q,"updatedAt":%[2]q,"media":{"tmdbId":6,"status":3}},
					{"id":32,"type":"tv","status":2,"createdAt":%[2]q,"media":{"tvdbId":7,"status":4},"seasons":[{"seasonNumber":2}]},
					{"id":33,"type":"tv","status":2,"createdAt":%[2]q,"media":{"tvdbId":7,"status":4}},
					{"id":34,"type":"movie","status":2,"createdAt":%[2]q,"media":{"tmdbId":8,"status":5}},
					{"id":35,"type":"movie","status":2,"createdAt":%[1]q,"media":{"tmdbId":9,"status":3}}
				]}`, old.Format(time.RFC3339), now.Format(time.RFC3339))
			default:
				t.Errorf("unexpected page %s", r.URL)
			}
		case "/api/v3/movie/lookup":
			movies.Add(1)
			fmt.Fprint(w, `[{"tmdbId":6,"title":"Film","hasFile":true}]`)
		case "/api/v3/series/lookup":
			fmt.Fprint(w, `[{"tvdbId":7,"title":"Series","seasons":[
				{"seasonNumber":1,"statistics":{"totalEpisodeCount":2}},
				{"seasonNumber":2,"statistics":{"totalEpisodeCount":1}}]}]`)
		case "/api/v1/search":
			switch query := r.URL.Query().Get("query"); query {
			case "{TvdbId:7}{Season:02}{Episode:01}":
				episodes.Add(1)
			case "{TvdbId:7}{Season:02}":
			default:
				t.Errorf("unexpected search %q", query)
			}
			fmt.Fprint(w, "[]")
		default:
			releasesProwlarr{}.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	p := arr.NewProwlarr(srv.URL, "k")
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), Radarr: arr.NewRadarr(srv.URL, "k"), Search: search.NewEngine(p)})
	defer a.C().Search.Close()
	a.Native = newNative(a, t.TempDir())
	a.Library = newLibrary(a)
	a.seerrPass(t.Context(), seerr.New(srv.URL, "k"), handled)
	if len(handled) != 32 || handled[31].IsZero() || handled[32].IsZero() || movies.Load() != 1 || episodes.Load() != 1 {
		t.Fatalf("handled %d, movie lookups %d, S02E01 searches %d", len(handled), movies.Load(), episodes.Load())
	}
}

func TestSeerrPassRetriesUnansweredSearch(t *testing.T) {
	for _, scenario := range []string{"offline", "disabled", "mixed"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var queries atomic.Int32
				handle := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v1/request":
						fmt.Fprintf(w, `{"results":[{"id":22,"type":"movie","status":2,"createdAt":%q,"media":{"tmdbId":603,"status":3}}]}`, time.Now().Format(time.RFC3339))
					case "/api/v3/movie/lookup":
						fmt.Fprint(w, `[{"tmdbId":603,"title":"The Matrix","year":1999}]`)
					case "/api/v1/indexer":
						fmt.Fprint(w, `[{"id":1,"enable":true},{"id":2,"enable":true}]`)
					case "/api/v1/indexerstatus":
						if scenario == "disabled" {
							until := time.Now().Add(time.Hour).Format(time.RFC3339)
							fmt.Fprintf(w, `[{"indexerId":1,"disabledTill":%[1]q},{"indexerId":2,"disabledTill":%[1]q}]`, until)
						} else {
							fmt.Fprint(w, "[]")
						}
					case "/api/v1/search":
						if queries.Add(1) <= 2 && (scenario != "mixed" || r.URL.Query().Get("indexerIds") == "1") {
							http.Error(w, "offline", 503)
							return
						}
						fmt.Fprint(w, "[]")
					}
				})
				a := testInbox(t, handle)
				c := a.C()
				c.Radarr, c.Prowlarr = arr.NewRadarr("http://radarr", "k"), arr.NewProwlarr("http://prowlarr", "k")
				c.Radarr.HTTP.Transport, c.Prowlarr.HTTP.Transport = handle, handle
				c.Search = search.NewEngine(c.Prowlarr)
				defer c.Search.Close()
				handled := map[int]time.Time{}
				a.seerrPass(t.Context(), c.Seerr, handled)
				if _, done := handled[22]; done != (scenario == "mixed") {
					t.Fatalf("handled after %s: %v", scenario, handled)
				}
				if scenario == "offline" {
					time.Sleep(91 * time.Second)
					a.seerrPass(t.Context(), c.Seerr, handled)
					if handled[22].IsZero() || queries.Load() != 4 {
						t.Fatalf("retry after outage: %v, %d queries", handled, queries.Load())
					}
				}
			})
		})
	}
}

func TestRequestsKeep4KEditionSeparate(t *testing.T) {
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/request" {
			fmt.Fprintf(w, `{"results":[
				{"id":1,"type":"movie","status":2,"is4k":true,"createdAt":%q,"media":{"tmdbId":603,"status":5,"status4k":3}},
				{"id":2,"type":"movie","status":2,"is4k":true,"createdAt":%q,"media":{"tmdbId":604,"status":3,"status4k":5}}
			]}`, time.Now().Format(time.RFC3339), time.Now().Format(time.RFC3339))
			return
		}
		fmt.Fprint(w, `{"title":"Movie"}`)
	})
	rows, err := a.Requests(t.Context(), "approved")
	data, _ := json.Marshal(rows)
	if err != nil || len(rows) != 2 || strings.Count(string(data), `"is4k":true`) != 2 || rows[0].Available != "processing" || rows[1].Available != "available" {
		t.Errorf("edition availability: %+v, %v", rows, err)
	}
	radarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("4K edition sent to the regular library: %s", r.URL)
	}))
	defer radarr.Close()
	a.clients.Radarr = arr.NewRadarr(radarr.URL, "k")
	a.seerrPass(t.Context(), a.clients.Seerr, map[int]time.Time{})
}
