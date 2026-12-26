package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

// countingRadarr has one library movie (id 5, tmdb 603) that belongs to a
// collection, knows tmdb 604 by lookup only, and counts requests by path.
type countingRadarr struct {
	mu    sync.Mutex
	calls map[string]int
}

func (f *countingRadarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls[r.URL.Path]++
	f.mu.Unlock()
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/api/v3/movie/5":
		send(map[string]any{"id": 5, "tmdbId": 603, "title": "The Matrix", "year": 1999, "runtime": 136, "collection": map[string]any{"tmdbId": 2344, "title": "The Matrix Collection"}})
	case "/api/v3/movie/lookup":
		send([]any{map[string]any{"tmdbId": 604, "title": "The Matrix Reloaded", "year": 2003, "runtime": 138, "collection": map[string]any{"tmdbId": 2344, "title": "The Matrix Collection"}}})
	case "/api/v3/queue":
		send(map[string]any{"totalRecords": 1, "records": []any{map[string]any{"id": 1, "movieId": 5}}})
	case "/api/v3/collection":
		send([]any{map[string]any{"tmdbId": 2344, "title": "The Matrix Collection", "movies": []any{map[string]any{"tmdbId": 603, "title": "The Matrix"}}}})
	default:
		http.Error(w, "unexpected "+r.URL.Path, 404)
	}
}

func (f *countingRadarr) got() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for k, v := range f.calls {
		out[k] = v
	}
	return out
}

func TestMovieTargetSkipsQueueAndCollection(t *testing.T) {
	f := &countingRadarr{calls: map[string]int{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	a.Library.items = []LibraryItem{{Kind: media.Movie, ID: 5, TmdbID: 603}}
	ctx := context.Background()

	// A collection page searches each movie, twice here.
	for range 2 {
		for tmdb, title := range map[int]string{603: "The Matrix", 604: "The Matrix Reloaded"} {
			m, err := a.MovieTarget(ctx, tmdb)
			if err != nil || m.Title != title || m.TmdbID != tmdb || m.Runtime == 0 {
				t.Fatalf("target %d = %+v, %v", tmdb, m, err)
			}
		}
	}
	if want := map[string]int{"/api/v3/movie/5": 1, "/api/v3/movie/lookup": 1}; !reflect.DeepEqual(f.got(), want) {
		t.Fatalf("search targets asked Radarr for %v, want %v", f.got(), want)
	}
}

func TestMovieTargetAndNativeGrabSkipSeerrCollection(t *testing.T) {
	for _, tc := range []struct {
		name            string
		movieID, tmdbID int
		down            bool
		runtime         int
	}{
		{"preview", 0, 603, false, 136},
		{"native", 603, 0, false, 136},
		{"native ID takes precedence", 603, 604, false, 136},
		{"native with Seerr down", 603, 0, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var movies, collections atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/movie/603":
					movies.Add(1)
					if tc.down {
						http.Error(w, "offline", http.StatusServiceUnavailable)
						return
					}
					_, _ = w.Write([]byte(`{"id":603,"title":"The Matrix","originalTitle":"Matrix","releaseDate":"1999-03-31","externalIds":{"imdbId":"tt0133093"},"runtime":136,"collection":{"id":2344}}`))
				case "/api/v1/collection/2344":
					collections.Add(1)
					_, _ = w.Write([]byte(`{"id":2344,"parts":[{"id":604,"title":"The Matrix Reloaded"}]}`))
				default:
					t.Errorf("unexpected Seerr request %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			a, _, _ := nativeLibraryApp(t)
			a.clients.Seerr = seerr.New(srv.URL, "k")
			want := importer.Title{Kind: media.Movie, TmdbID: 603, Title: "The Matrix", Year: 1999, ImdbID: "tt0133093", Aliases: []string{"Matrix"}}
			tracked := tc.movieID != 0
			if tracked {
				want.Title, want.Year, want.ImdbID, want.Aliases = "Stored", 2000, "tt1234567", []string{"Alias"}
				if err := a.Native.Store().PutTitle(want); err != nil {
					t.Fatal(err)
				}
				if !tc.down { // The fallback also works before the library list catches up.
					a.Library.Load(t.Context())
				}
			}
			for i, calls := range []int32{1, 0} {
				m, err := a.MovieTarget(t.Context(), 603)
				if err != nil || m.Title != want.Title || m.Year != want.Year || m.TmdbID != 603 || m.ImdbID != want.ImdbID ||
					!reflect.DeepEqual(m.Aliases, want.Aliases) || m.Runtime != tc.runtime || m.InLibrary != tracked || m.Collection != nil {
					t.Fatalf("target = %+v, %v", m, err)
				}
				if got, cols := movies.Swap(0), collections.Swap(0); got != calls || cols != 0 {
					t.Fatalf("search %d made %d movie and %d collection calls, want %d and 0", i+1, got, cols, calls)
				}
			}
			g := GrabRequest{Kind: media.Movie, MovieID: tc.movieID, TmdbID: tc.tmdbID}
			target, err := a.nativeTarget(t.Context(), g)
			if err != nil || !reflect.DeepEqual(target.Title, want) || target.Href != "/movie/603" {
				t.Fatalf("native grab target = %+v, %v", target, err)
			}
			if got, cols := movies.Swap(0), collections.Swap(0); got != 1 || cols != 0 {
				t.Fatalf("native grab made %d movie and %d collection calls, want 1 and 0", got, cols)
			}
			if tc.down {
				return
			}
			for range 2 {
				d, err := a.MovieByTmdb(t.Context(), 603)
				if err != nil || d.Collection == nil || len(d.Collection.Movies) != 1 || d.Collection.Movies[0].TmdbID != 604 {
					t.Fatalf("detail = %+v, %v", d, err)
				}
				if got, cols := movies.Swap(0), collections.Swap(0); got != 1 || cols != 1 {
					t.Fatalf("detail made %d movie and %d collection calls, want 1 each", got, cols)
				}
			}
		})
	}
}

func TestAutoMoviesChecksFreshAvailabilityWithoutCollection(t *testing.T) {
	for _, state := range []string{"queued", "on disk"} {
		t.Run(state, func(t *testing.T) {
			a, _, _ := nativeLibraryApp(t)
			a.clients.Seerr = seerr.New("http://seerr", "k")
			a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/movie/603" {
					t.Errorf("unexpected Seerr request %s", r.URL.Path)
				}
				_, _ = w.Write([]byte(`{"id":603,"collection":{"id":2344}}`))
			})
			m := importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 603}
			if err := a.Native.Store().PutTitle(m); err != nil {
				t.Fatal(err)
			}
			a.Library.Load(t.Context())
			if d, err := a.MovieTarget(t.Context(), 603); err != nil || d.Queued || d.HasFile {
				t.Fatalf("initial search target = %+v, %v", d, err)
			}
			if state == "queued" {
				a.Native.Track(NativeJob{Hash: "active", Kind: media.Movie, TitleKey: m.Key()})
			} else {
				writeLib(t, filepath.Join(a.Native.Importer().TitleFolder(m), "Film.mkv"))
			}
			res, err := a.Auto(t.Context(), AutoRequest{Kind: media.Movie, MovieTmdb: []int{603}})
			if err != nil || len(res.Grabs) != 0 || res.Message != "Nothing is missing." {
				t.Fatalf("auto = %+v, %v", res, err)
			}
		})
	}
}

func TestMovieDetailIsCachedUntilAGrab(t *testing.T) {
	f := &countingRadarr{calls: map[string]int{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	a.Library.items = []LibraryItem{{Kind: media.Movie, ID: 5, TmdbID: 603}}
	ctx := context.Background()

	for range 2 {
		d, err := a.Movie(ctx, 5)
		if err != nil || !d.Queued || d.Collection == nil {
			t.Fatalf("movie = %+v, %v", d, err)
		}
	}
	once := map[string]int{"/api/v3/movie/5": 1, "/api/v3/queue": 1, "/api/v3/collection": 1}
	if !reflect.DeepEqual(f.got(), once) {
		t.Fatalf("two page loads asked Radarr for %v, want %v", f.got(), once)
	}
	// A grab changes the queue: the next page load must ask again.
	a.forget(GrabRequest{Kind: media.Movie, MovieID: 5})
	if _, err := a.Movie(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := f.got()["/api/v3/queue"]; got != 2 {
		t.Fatalf("after a grab the queue was loaded %d times, want 2", got)
	}
}
