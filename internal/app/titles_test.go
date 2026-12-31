package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/search"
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
		if r.URL.Query().Get("movieIds") != "5" {
			http.Error(w, "expected the library movie id", http.StatusBadRequest)
			return
		}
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
	return maps.Clone(f.calls)
}

func movieCacheApp(t *testing.T) (*App, *countingRadarr) {
	t.Helper()
	f := &countingRadarr{calls: map[string]int{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	a.Library.apply([]LibraryItem{{Key: "movie:5", Kind: media.Movie, ID: 5, TmdbID: 603}}, nil)
	return a, f
}

func TestMovieTargetSkipsQueueAndCollection(t *testing.T) {
	a, f := movieCacheApp(t)
	ctx := t.Context()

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

func TestMovieTargetSkipsSeerrCollection(t *testing.T) {
	for _, tc := range []struct {
		name          string
		tracked, down bool
		runtime       int
	}{
		{"preview", false, false, 136},
		{"native", true, false, 136},
		{"native with Seerr down", true, true, 0},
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
			if tc.tracked {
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
					!reflect.DeepEqual(m.Aliases, want.Aliases) || m.Runtime != tc.runtime || m.InLibrary != tc.tracked || m.Collection != nil {
					t.Fatalf("target = %+v, %v", m, err)
				}
				if got, cols := movies.Swap(0), collections.Swap(0); got != calls || cols != 0 {
					t.Fatalf("search %d made %d movie and %d collection calls, want %d and 0", i+1, got, cols, calls)
				}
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

func TestMovieDetailIsCachedUntilAGrab(t *testing.T) {
	a, f := movieCacheApp(t)
	ctx := t.Context()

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

func titleQueueApp(t *testing.T, queue http.HandlerFunc) *App {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/", &fakeQueueArr{})
	mux.Handle("/api/v3/queue", queue)
	mux.HandleFunc("/api/v3/episode", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"id":70,"seasonNumber":1,"episodeNumber":1},{"id":71,"seasonNumber":1,"episodeNumber":2},
			{"id":72,"seasonNumber":1,"episodeNumber":3},{"id":73,"seasonNumber":1,"episodeNumber":4}]`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), Radarr: arr.NewRadarr(srv.URL, "k")})
}

func TestSeriesQueueIncludesPacksAndPendingReleases(t *testing.T) {
	a := titleQueueApp(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("seriesIds") != "7" || q.Get("includeUnknownSeriesItems") != "true" || q.Get("pageSize") != "250" {
			t.Errorf("unexpected queue request %s", r.URL)
		}
		switch q.Get("page") {
		case "1":
			fmt.Fprint(w, `{"totalRecords":3,"records":[
				{"seriesId":7,"episodeId":70,"downloadId":"pack","status":"downloading"},
				{"seriesId":7,"episodeId":71,"downloadId":"pack","status":"downloading"}]}`)
		case "2":
			fmt.Fprint(w, `{"totalRecords":3,"records":[{"seriesId":7,"episodeId":72,"status":"delay"}]}`)
		default:
			t.Errorf("unexpected queue page %s", r.URL)
		}
	})
	d, err := a.Series(t.Context(), 7, true)
	if err != nil || d.queueErr != nil || len(d.Seasons) != 1 || len(d.Seasons[0].Episodes) != 4 {
		t.Fatalf("series = %+v, %v", d, err)
	}
	for _, e := range d.Seasons[0].Episodes {
		if want := e.ID != 73; e.Queued != want {
			t.Errorf("episode %d queued = %v, want %v", e.ID, e.Queued, want)
		}
	}
}

func TestMovieQueueWhenRadarrIgnoresFilter(t *testing.T) {
	for _, lastID := range []int{5, 6} {
		a := titleQueueApp(t, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("movieIds") != "5" || q.Get("includeUnknownMovieItems") != "true" {
				t.Errorf("unexpected queue request %s", r.URL)
			}
			if q.Get("page") == "1" {
				fmt.Fprint(w, `{"totalRecords":2,"records":[{"movieId":4}]}`)
				return
			}
			fmt.Fprintf(w, `{"totalRecords":2,"records":[{"movieId":%d,"status":"delay"}]}`, lastID)
		})
		d, err := a.Movie(t.Context(), 5)
		want := lastID == 5
		if err != nil || d.queueErr != nil || d.Queued != want {
			t.Fatalf("movie = %+v, %v, want queued = %v", d, err, want)
		}
	}
}

func TestAutoRefusesIncompleteQueue(t *testing.T) {
	for name, page := range map[string]string{
		"empty response":   "",
		"dropped response": `{"totalRecords":2,"records":[`,
		"missing page":     `{"totalRecords":2,"records":[]}`,
		"page limit":       `{"totalRecords":5001,"records":[{"seriesId":8,"episodeId":80}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			a := titleQueueApp(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "1" {
					fmt.Fprint(w, `{"totalRecords":2,"records":[{"seriesId":8,"episodeId":80}]}`)
					return
				}
				fmt.Fprint(w, page)
			})
			req := AutoRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{70}}
			if _, err := a.Auto(t.Context(), req); !errors.Is(err, errQueueUnknown) {
				t.Fatalf("Auto with an incomplete queue: %v", err)
			}
		})
	}
}

func TestTitleQueueKeepsKnownRowsAtPageLimit(t *testing.T) {
	a := titleQueueApp(t, func(w http.ResponseWriter, r *http.Request) {
		// An older server ignores the filter and returns more than 20 pages.
		records := make([]arr.QueueRecord, 250)
		if r.URL.Query().Get("page") == "1" {
			records[0] = arr.QueueRecord{SeriesID: 7, EpisodeID: 70, MovieID: 5}
		}
		json.NewEncoder(w).Encode(map[string]any{"totalRecords": 5001, "records": records})
	})
	d, err := a.Movie(t.Context(), 5)
	if err != nil || d.queueErr == nil || !d.Queued {
		t.Errorf("movie lost the known queue entry or the incomplete queue error: %+v, %v", d, err)
	}
	s, err := a.Series(t.Context(), 7, true)
	if err != nil || s.queueErr == nil || !s.Seasons[0].Episodes[0].Queued {
		t.Errorf("series lost the known queue entry or the incomplete queue error: %+v, %v", s, err)
	}
}

func TestSonarrQueueIncludesLinkedNativeShow(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	upstream := fakeArr(t, map[string]string{
		"/api/v3/series/7":    `{"id":7,"tmdbId":33,"tvdbId":800,"title":"Show"}`,
		"/api/v3/episode":     `[{"id":1,"seasonNumber":1,"episodeNumber":2},{"id":2,"seasonNumber":2,"episodeNumber":2},{"id":3,"seasonNumber":2,"episodeNumber":3}]`,
		"/api/v3/episodefile": "[]",
		"/api/v3/queue":       `{"totalRecords":1,"records":[{"seriesId":7,"episodeId":3}]}`,
	})
	a.clients.Sonarr = arr.NewSonarr(upstream, "k")
	show := importer.Title{Kind: media.TV, TvdbID: 800, LinkedTmdbID: 33}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	if err := a.Native.Track(NativeJob{Hash: goodHash, Kind: media.TV, TitleKey: show.Key(), ArrID: 7, Wanted: [][2]int{{1, 2}}}); err != nil {
		t.Fatal(err)
	}
	tv, err := a.Series(t.Context(), 7, true)
	if err != nil {
		t.Fatal(err)
	}
	if !episode(tv, 1, 2).Queued || episode(tv, 2, 2).ID != 2 || episode(tv, 2, 2).Queued || !episode(tv, 2, 3).Queued {
		t.Errorf("episodes %+v", tv.Seasons)
	}
}

func TestReplaceCachedMixedMovie(t *testing.T) {
	q := &swarmQBit{torrents: map[string]qbit.Torrent{}, state: "downloading"}
	a := nativeTestApp(t, t.TempDir(), q)
	const movie = `{"id":5,"tmdbId":603,"title":"The Matrix","year":1999}`
	up := fakeArr(t, map[string]string{"/api/v3/movie/5": movie, "/api/v3/queue": `{"totalRecords":0,"records":[]}`})
	a.clients.Radarr = arr.NewRadarr(up, "k")
	pr := httptest.NewServer(releasesProwlarr{results: []arr.SearchResult{
		{Title: "The.Matrix.1999.1080p.WEB-DL-GOOD", IndexerID: 1, Indexer: "one", Protocol: "torrent", Seeders: ptr(40), Size: 2 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash},
	}})
	t.Cleanup(pr.Close)
	p := arr.NewProwlarr(pr.URL, "k")
	a.clients.Prowlarr, a.clients.Search = p, search.NewEngine(p)
	t.Cleanup(a.clients.Search.Close)
	a.Library.apply([]LibraryItem{{Key: "movie:5", Kind: media.Movie, ID: 5, TmdbID: 603}}, nil)
	ctx := t.Context()
	res, err := a.Grab(ctx, GrabRequest{Kind: media.Movie, TmdbID: 603,
		Release: Release{Title: "The.Matrix.1999.720p.WEB-DL-DEAD", Protocol: "torrent", MagnetURL: "magnet:?xt=urn:btih:" + deadHash},
	})
	if err != nil || !res.OK || res.MovieID != 5 || !q.has(deadHash) {
		t.Fatalf("first grab: %+v, %v", res, err)
	}
	m, err := a.Movie(ctx, 5)
	if err != nil || !m.Queued {
		t.Errorf("queued before replacement: %+v %v", m, err)
	}
	targets, err := a.autoMovieTargets(ctx, AutoRequest{Kind: media.Movie, MovieTmdb: []int{603}})
	if err != nil || len(targets) != 0 {
		t.Errorf("duplicate target: %+v %v", targets, err)
	}
	r, err := a.Native.Replace(ctx, deadHash, "rejected", false)
	if err != nil || q.has(deadHash) || !q.has(goodHash) {
		t.Fatalf("replacement: %+v %v", r, err)
	}
}

func TestMixedFileWarnings(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	up := fakeArr(t, map[string]string{
		"/api/v3/series/7":    `{"id":7,"tvdbId":800,"path":"/tv/Show"}`,
		"/api/v3/episode":     `[{"id":1,"episodeNumber":1,"seasonNumber":1,"hasFile":true,"episodeFileId":11},{"id":2,"episodeNumber":2,"seasonNumber":1,"hasFile":true,"episodeFileId":12}]`,
		"/api/v3/episodefile": `[{"id":11,"relativePath":"Season 1/one.mkv"},{"id":12,"relativePath":"two.mkv"}]`,
		"/api/v3/movie/5":     `{"id":5,"tmdbId":603,"hasFile":true,"path":"D:/Movies","movieFile":{"id":11,"path":"D:/Movies/Film.mkv"}}`,
		"/api/v3/queue":       `{"totalRecords":0,"records":[]}`,
	})
	a.clients.Sonarr, a.clients.Radarr = arr.NewSonarr(up, "k"), arr.NewRadarr(up, "k")
	if _, err := a.Settings.Update(func(s *config.Settings) { s.Verify.PathMap = "/tv=/local,D:/Movies=/movies" }); err != nil {
		t.Fatal(err)
	}
	show := importer.Title{Kind: media.TV, TvdbID: 800}
	movie := importer.Title{Kind: media.Movie, TmdbID: 603}
	other := importer.Title{Kind: media.TV, TvdbID: 801}
	for _, title := range []importer.Title{show, movie, other} {
		if err := a.Native.store.PutTitle(title); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Native.store.Put(
		importer.FileRecord{TitleKey: show.Key(), Path: "/local/Show/Season 1/one.mkv", Hash: "pack"},
		importer.FileRecord{TitleKey: other.Key(), Path: "/local/Show/two.mkv", Hash: "other"},
		importer.FileRecord{TitleKey: movie.Key(), Path: "/movies/Film.mkv", Hash: "movie"},
	); err != nil {
		t.Fatal(err)
	}
	d, err := a.Series(t.Context(), 7, true)
	if err != nil {
		t.Fatal(err)
	}
	first, second := episode(d, 1, 1).File, episode(d, 1, 2).File
	if first == nil || first.DownloadID != "pack" || second == nil || second.DownloadID != "" {
		t.Fatalf("Sonarr file ownership: %+v, %+v", first, second)
	}
	m, err := a.Movie(t.Context(), 5)
	if err != nil || m.File == nil || m.File.DownloadID != "movie" {
		t.Fatalf("Radarr file ownership: %+v, %v", m, err)
	}
}

func TestSeriesTargetAndPageShareOnlyCompleteDetails(t *testing.T) {
	var series, files, queue atomic.Int32
	a := previewApp(t, "arr", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series/7":
			series.Add(1)
			fmt.Fprint(w, `{"id":7,"tvdbId":456,"title":"Show","runtime":43}`)
		case "/api/v3/episode":
			fmt.Fprint(w, `[{"id":42,"seasonNumber":1,"episodeNumber":1,"absoluteEpisodeNumber":7,"hasFile":true,"episodeFileId":8}]`)
		case "/api/v3/episodefile":
			files.Add(1)
			fmt.Fprint(w, `[{"id":8,"relativePath":"Show.mkv"}]`)
		case "/api/v3/queue":
			queue.Add(1)
			fmt.Fprint(w, `{"totalRecords":1,"records":[{"seriesId":7,"episodeId":42}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	a.Library.apply([]LibraryItem{{Key: "tv:7", Kind: media.TV, ID: 7, TvdbID: 456}}, nil)
	ctx := t.Context()
	target, err := a.SeriesTarget(ctx, 0, 456, 0)
	if err != nil {
		t.Fatal(err)
	}
	e := episode(target, 1, 1)
	if e.ID != 42 || !e.HasFile || e.Absolute != 7 || target.Runtime != 43 || files.Load() != 0 || queue.Load() != 0 {
		t.Fatalf("search episode %+v, runtime %d, file/queue calls %d/%d", e, target.Runtime, files.Load(), queue.Load())
	}
	page, err := a.Series(ctx, 7, false)
	if err != nil {
		t.Fatal(err)
	}
	e = episode(page, 1, 1)
	if !e.Queued || e.File == nil || e.File.Path != "Show.mkv" {
		t.Fatalf("page reused incomplete metadata: %+v", e)
	}
	if d, err := a.SeriesTarget(ctx, 7, 0, 0); err != nil || d != page || series.Load() != 2 {
		t.Fatalf("search did not reuse full details: %v, %d reads", err, series.Load())
	}
	// Complete a cold search read that missed the cache before the page loaded.
	if _, err := a.sonarrSeries(ctx, 7, seriesSearch); err != nil {
		t.Fatal(err)
	}
	if d, err := a.Series(ctx, 7, false); err != nil || d != page {
		t.Fatalf("late search replaced a complete page: %v", err)
	}
	a.forget(GrabRequest{SeriesID: 7})
	if _, err := a.SeriesTarget(ctx, 7, 0, 0); err != nil || series.Load() != 4 {
		t.Fatalf("search after invalidation: %v, %d reads", err, series.Load())
	}
}

func TestDiscoverRatingsWithoutSeerr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series/lookup":
			fmt.Fprint(w, `[{"title":"Dune","tvdbId":9,"ratings":{"value":7.1}},{"title":"Dune 2","tvdbId":11}]`)
		case "/api/v3/movie/lookup":
			fmt.Fprint(w, `[{"title":"Dune","tmdbId":9,"ratings":{"tmdb":{"value":8.2}}},{"title":"Dune 2","tmdbId":11,"ratings":{}}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	got, err := a.Discover(t.Context(), "Dune")
	if err != nil || len(got) != 4 {
		t.Fatalf("discover = %+v, %v", got, err)
	}
	if got[0].Rating != 7.1 || got[1].Rating != 8.2 || got[2].Rating != 0 || got[3].Rating != 0 {
		t.Fatalf("wrong or invented ratings: %+v", got)
	}
}
