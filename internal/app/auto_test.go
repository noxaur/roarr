package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/seerr"
)

func TestAutoMoviesCompleteNeedsEveryMovie(t *testing.T) {
	hit := func(tmdb int, key string) Release { return Release{Key: key, MovieID: tmdb, Score: 50} }
	// The first indexer to answer has only one movie of a three-movie collection.
	rels := []Release{hit(603, "matrix")}
	if complete(pickMovies(3, rels)) {
		t.Fatal("one of three movies has a pick: the search must go on")
	}
	rels = append(rels, hit(604, "reloaded"), Release{Key: "fake", MovieID: 605, Score: 90, Rejected: true})
	if complete(pickMovies(3, rels)) {
		t.Fatal("a rejected release is not a pick")
	}
	rels = append(rels, hit(605, "revolutions"))
	p := pickMovies(3, rels)
	if !complete(p) || p.best[605] != "revolutions" {
		t.Fatalf("every movie has a pick: %+v", p)
	}
	if !complete(pickMovies(1, []Release{hit(603, "matrix")})) {
		t.Fatal("a single movie is complete on its first acceptable release")
	}
}

// fakeQueueArr is a Sonarr and Radarr with one aired episode and one movie,
// both missing and both already in the queue.
type fakeQueueArr struct {
	queueDown atomic.Bool
}

func (f *fakeQueueArr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/api/v3/series/7":
		send(map[string]any{"id": 7, "title": "Show", "seasons": []any{map[string]any{"seasonNumber": 1}}})
	case "/api/v3/episode":
		send([]any{map[string]any{"id": 70, "seriesId": 7, "seasonNumber": 1, "episodeNumber": 1, "airDateUtc": time.Now().Add(-time.Hour)}})
	case "/api/v3/episodefile":
		send([]any{})
	case "/api/v3/movie/5":
		send(map[string]any{"id": 5, "tmdbId": 603, "title": "Movie"})
	case "/api/v3/queue":
		if f.queueDown.Load() {
			http.Error(w, "database is locked", 500)
			return
		}
		send(map[string]any{"totalRecords": 2, "records": []any{
			map[string]any{"id": 1, "seriesId": 7, "episodeId": 70},
			map[string]any{"id": 2, "movieId": 5},
		}})
	default:
		http.Error(w, "unexpected "+r.URL.Path, 404)
	}
}

// With no Prowlarr configured, an Auto that goes on to search fails with
// ErrNotConfigured; one that stops at the queue fails with errQueueUnknown.
func TestAutoRefusesWhenQueueUnknown(t *testing.T) {
	f := &fakeQueueArr{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	a.Library.items = []LibraryItem{{Kind: media.Movie, ID: 5, TmdbID: 603}}
	reqs := map[string]AutoRequest{
		"tv":    {Kind: media.TV, SeriesID: 7},
		"movie": {Kind: media.Movie, MovieTmdb: []int{603}},
	}
	for name, req := range reqs {
		f.queueDown.Store(true)
		if _, err := a.Auto(context.Background(), req); !errors.Is(err, errQueueUnknown) {
			t.Fatalf("%s, queue down: Auto went on to search for what is already queued: %v", name, err)
		}
		// The answer without a queue is not cached: Auto sees it come back.
		f.queueDown.Store(false)
		res, err := a.Auto(context.Background(), req)
		if err != nil || res.Message != "Nothing is missing." {
			t.Fatalf("%s, queue loaded: %+v, %v", name, res, err)
		}
	}
	// Named episodes are no exception: episode 70 may be downloading.
	f.queueDown.Store(true)
	if _, err := a.Auto(context.Background(), AutoRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{70}}); !errors.Is(err, errQueueUnknown) {
		t.Fatalf("named episodes, queue down: %v", err)
	}
	// The pages still load.
	if d, err := a.Series(context.Background(), 7, true); err != nil || len(d.Seasons) != 1 {
		t.Fatalf("series page with the queue down: %+v, %v", d, err)
	}
	a.forget(GrabRequest{MovieID: 5})
	if d, err := a.Movie(context.Background(), 5); err != nil || d.Queued {
		t.Fatalf("movie page with the queue down: %+v, %v", d, err)
	}
}

func TestAutoMovieCollection(t *testing.T) {
	var queues, collections atomic.Int32
	var queueDown atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie/5", "/api/v3/movie/6":
			id := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			fmt.Fprintf(w, `{"id":%s,"tmdbId":60%s,"title":"Film %s","hasFile":%t,"collection":{"tmdbId":7}}`, id, id, id, id == "6")
		case "/api/v3/queue":
			queues.Add(1)
			if queueDown.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"records":[{"movieId":5}]}`)
		case "/api/v3/movie/lookup":
			id := strings.TrimPrefix(r.URL.Query().Get("term"), "tmdb:")
			fmt.Fprintf(w, `[{"tmdbId":%s,"title":"Film %s","collection":{"tmdbId":7}}]`, id, id)
		case "/api/v3/collection":
			collections.Add(1)
			fmt.Fprint(w, "[]")
		case "/api/v1/collection/7":
			collections.Add(1)
			fmt.Fprint(w, `{"parts":[{"id":605},{"id":606}]}`)
		default:
			releasesProwlarr{}.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	p := arr.NewProwlarr(srv.URL, "k")
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k"), Seerr: seerr.New(srv.URL, "k"), Prowlarr: p, Search: search.NewEngine(p)})
	defer a.C().Search.Close()
	a.Library = newLibrary(a)
	a.Library.apply([]LibraryItem{
		{Kind: media.Movie, ID: 5, TmdbID: 605, Key: "movie:5"},
		{Kind: media.Movie, ID: 6, TmdbID: 606, Key: "movie:6"},
	}, nil)
	ctx := t.Context()
	// Search targets omit the queue. Auto must still see that 605 is queued.
	if _, err := a.MovieTarget(ctx, 605); err != nil {
		t.Fatal(err)
	}
	req := AutoRequest{Kind: media.Movie, MovieTmdb: []int{608, 605, 606, 603}}
	queueDown.Store(true)
	if _, err := a.Auto(ctx, req); !errors.Is(err, errQueueUnknown) || queues.Swap(0) != 1 {
		t.Fatalf("queue unavailable: %v", err)
	}
	queueDown.Store(false)
	for _, want := range [][]int{{608, 603}, {608, 606, 603}} {
		res, err := a.Auto(ctx, req)
		if q := queues.Swap(0); err != nil || !slices.Equal(res.Missing, want) || q != 1 || collections.Load() != 0 {
			t.Fatalf("upgrade=%v: %+v, %v, queues=%d, collections=%d", req.Upgrade, res, err, q, collections.Load())
		}
		req.Upgrade = true
	}
	// An Auto lookup must never leave a movie page without its collection.
	for range 2 {
		d, err := a.MovieByTmdb(ctx, 605)
		if err != nil || !d.Queued || d.Collection == nil || len(d.Collection.Movies) != 2 {
			t.Fatalf("movie page: %+v, %v", d, err)
		}
	}
	if queues.Load() != 1 || collections.Load() != 2 {
		t.Fatalf("two page loads: queues=%d, collections=%d", queues.Load(), collections.Load())
	}
}

func TestAutoMovieTargetsBoundedAndOrdered(t *testing.T) {
	var active atomic.Int32
	last := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := active.Add(1); n > 4 {
			t.Errorf("%d concurrent lookups", n)
		}
		defer active.Add(-1)
		id := strings.TrimPrefix(r.URL.Query().Get("term"), "tmdb:")
		switch id {
		case "64": // A slow first lookup must not block the rest.
			select {
			case <-last:
			case <-r.Context().Done():
				return
			}
		case "1":
			close(last)
		}
		fmt.Fprintf(w, `[{"tmdbId":%s}]`, id)
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ids := make([]int, 64)
	for i := range ids {
		ids[i] = len(ids) - i
	}
	movies, err := a.autoMovieTargets(ctx, AutoRequest{Kind: media.Movie, MovieTmdb: ids})
	if err != nil || len(movies) != len(ids) {
		t.Fatalf("got %d movies, %v", len(movies), err)
	}
	for i, m := range movies {
		if m.TmdbID != ids[i] {
			t.Fatalf("movie %d = %d, want %d", i, m.TmdbID, ids[i])
		}
	}
}

func TestAutoMovieLookupInterrupted(t *testing.T) {
	for _, mode := range []string{"connection dropped", "caller canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v3/movie/lookup" {
					t.Errorf("unexpected request with an incomplete selection: %s", r.URL)
					return
				}
				switch calls.Add(1) {
				case 1:
					w.Header().Set("Connection", "close")
					fmt.Fprint(w, `[{"tmdbId":101,"title":"Found"}]`)
				case 2, 3, 4:
					<-r.Context().Done()
				default:
					if mode == "connection dropped" {
						panic(http.ErrAbortHandler)
					}
					cancel()
				}
			}))
			defer srv.Close()
			p := arr.NewProwlarr(srv.URL, "k")
			a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k"), Search: search.NewEngine(p)})
			defer a.C().Search.Close()
			a.Library = newLibrary(a)
			req := AutoRequest{Kind: media.Movie, MovieTmdb: []int{101, 102, 103, 104, 105, 106, 107, 108}}
			res, err := a.Auto(ctx, req)
			if err == nil || errors.Is(err, context.Canceled) != (mode == "caller canceled") || ctx.Err() == context.DeadlineExceeded || len(res.Grabs) != 0 || calls.Load() != 5 {
				t.Fatalf("calls=%d: %+v, %v", calls.Load(), res, err)
			}
		})
	}
}

func TestAutoSeerrCollection(t *testing.T) {
	var collections atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/movie/1", "/api/v1/movie/2":
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/movie/")
			fmt.Fprintf(w, `{"id":%s,"title":"Film %s","collection":{"id":7}}`, id, id)
		case "/api/v1/collection/7":
			collections.Add(1)
			fmt.Fprint(w, `{"parts":[{"id":1},{"id":2}]}`)
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	defer srv.Close()
	a, _, _ := nativeLibraryApp(t)
	a.clients.Seerr = seerr.New(srv.URL, "k")
	if err := a.Native.Store().PutTitle(importer.Title{Kind: media.Movie, TmdbID: 1, Title: "Film 1"}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	req := AutoRequest{Kind: media.Movie, MovieTmdb: []int{1, 2}}
	targets, err := a.autoMovieTargets(ctx, req)
	if err != nil || len(targets) != 2 || !targets[0].InLibrary || targets[1].InLibrary {
		t.Fatalf("expected a tracked movie and a preview: %+v, %v", targets, err)
	}
	for _, m := range targets {
		if _, err := a.MovieTarget(ctx, m.TmdbID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.nativeMovie(ctx, GrabRequest{MovieID: m.ID, TmdbID: m.TmdbID}); err != nil {
			t.Fatal(err)
		}
	}
	if collections.Load() != 0 {
		t.Fatalf("loaded the collection %d times without a movie page", collections.Load())
	}
	for _, id := range req.MovieTmdb {
		d, err := a.MovieByTmdb(ctx, id)
		if err != nil || d.Collection == nil || d.InLibrary != (id == 1) {
			t.Fatalf("movie page: %+v, %v", d, err)
		}
	}
}

func TestGrabPlanRetriesOnlyMissingMovies(t *testing.T) {
	rels := []Release{
		{Key: "first", MovieID: 1, Score: 100},
		{Key: "bad", MovieID: 2, Score: 90},
		{Key: "blocked", MovieID: 2, Score: 80, Rejected: true},
		{Key: "next", MovieID: 2, Score: 5},
	}
	var got []string
	res := newSession().grabPlan(t.Context(), media.Movie, []int{1, 2, 3}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
		got = append(got, r.Key)
		return GrabResult{OK: r.Key != "bad", Retryable: r.Key == "bad"}, nil
	})
	if !slices.Equal(got, []string{"first", "bad", "next"}) || !slices.Equal(res.Missing, []int{3}) {
		t.Fatalf("attempts %v, missing %v", got, res.Missing)
	}
}

func TestGrabPlanRetryLimit(t *testing.T) {
	var rels []Release
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		rels = append(rels, Release{Key: key, Title: key, Score: 100, Covers: []int{1}})
	}
	res := newSession().grabPlan(t.Context(), media.TV, []int{1}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
		return GrabResult{Retryable: true, Message: "dead link"}, nil
	})
	if len(res.Grabs) != 4 || !slices.Equal(res.Missing, []int{1}) {
		t.Fatalf("%+v", res)
	}
}

func TestFailedLinkReplansNativeGrab(t *testing.T) {
	a, fq, show := replaceApp(t)
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	rels := []Release{
		{Key: "bad", Title: "Show.S01E01.1080p", Score: 100, Covers: []int{10001}, DownloadURL: dead.URL},
		{Key: "good", Title: "Show.S01E01.720p", Score: 90, Covers: []int{10001}, MagnetURL: "magnet:?xt=urn:btih:" + goodHash},
	}
	res := newSession().grabPlan(t.Context(), media.TV, []int{10001}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
		return a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: ids, Release: r})
	})
	if len(res.Grabs) != 2 || !res.Grabs[0].Result.Retryable || !res.Grabs[1].Result.OK || len(res.Missing) != 0 || !fq.has(goodHash) || len(a.Blocklist().List()) != 0 {
		t.Fatalf("replacement: %+v", res)
	}
}

func TestAutoReplacesQBitConflict(t *testing.T) {
	a, fq, show := replaceApp(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/add" && magnetHash(r.FormValue("urls")) == deadHash {
			http.Error(w, "Conflict", http.StatusConflict)
			return
		}
		fq.ServeHTTP(w, r)
	}))
	defer srv.Close()
	a.clients.QBit = qbit.New(srv.URL, "", "")
	res, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}})
	if err != nil || len(res.Grabs) != 2 || !res.Grabs[0].Result.Retryable || !res.Grabs[1].Result.OK || len(res.Missing) != 0 || !fq.has(goodHash) || fq.has(deadHash) {
		t.Fatalf("auto: %+v, %v", res, err)
	}
}

func TestRetryAvoidsPackOverlappingUnknownGrab(t *testing.T) {
	rels := []Release{
		{Key: "a", Score: 100, Covers: []int{1}},
		{Key: "b", Score: 100, Covers: []int{2}},
		{Key: "pack", Score: 80, Covers: []int{1, 2}},
		{Key: "single", Score: 40, Covers: []int{2}},
	}
	var got []string
	res := newSession().grabPlan(t.Context(), media.TV, []int{1, 2}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
		got = append(got, r.Key)
		switch r.Key {
		case "a":
			return GrabResult{}, errors.New("lost response")
		case "b":
			return GrabResult{Retryable: true}, nil
		}
		return GrabResult{OK: true}, nil
	})
	if !slices.Equal(got, []string{"a", "b", "single"}) || !slices.Equal(res.Missing, []int{1}) {
		t.Fatalf("attempts %v, missing %v", got, res.Missing)
	}
}

func TestAutoTracksLateTorrentInsteadOfGrabbingTwice(t *testing.T) {
	defer func(old time.Duration) { qbitListWait = old }(qbitListWait)
	qbitListWait = 0
	a, fq, show := replaceApp(t)
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/info" && polls.Add(1) == 1 {
			_, _ = w.Write([]byte("[]"))
			return
		}
		fq.ServeHTTP(w, r)
	}))
	defer srv.Close()
	a.clients.QBit = qbit.New(srv.URL, "", "")
	res, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}})
	a.Native.tick(t.Context())
	jobs := a.Native.Jobs()
	if err != nil || len(res.Grabs) != 1 || len(jobs) != 1 || !jobs[0].Seen || jobs[0].Hash != deadHash || fq.has(goodHash) {
		t.Fatalf("auto: %+v, %v, jobs %+v", res, err, jobs)
	}
}

func TestAutoNoPick(t *testing.T) {
	s := Session{indexerErrors: map[int]bool{4: true, 8: true}}
	for _, tc := range []struct {
		kind     media.Kind
		rel      Release
		rejected int
		message  string
	}{
		{media.TV, Release{Match: true, Rejected: true, Covers: []int{8}}, 0, "No automatic pick. 2 indexers reported errors."},
		{media.TV, Release{Match: true, Rejected: true, Covers: []int{7}}, 1, "1 matching release was rejected."},
		{media.Movie, Release{Match: false, Rejected: true, MovieID: 7}, 0, "No automatic pick. 2 indexers reported errors."},
		{media.Movie, Release{Match: true, Rejected: true, MovieID: 7}, 1, "1 matching release was rejected."},
	} {
		res := s.grabPlan(t.Context(), tc.kind, []int{7}, []Release{tc.rel}, 0, nil)
		if res.Rejected != tc.rejected || res.IndexerErrors != 2 || res.Message != tc.message {
			t.Errorf("for %+v got %+v", tc.rel, res)
		}
	}
}
