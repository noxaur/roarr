package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
)

func TestAutoEpisodeOptionsMatchGrabOrder(t *testing.T) {
	a := testApp(t, &Clients{})
	s := newSession()
	hd := release.Parse("Show.S01E01.1080p.WEB-DL")
	s.merge(Release{Key: "blocked", Score: 120, Rejected: true, Covers: []int{1}, Info: hd})
	s.merge(Release{Key: "below", Score: 110, Covers: []int{1}, Info: release.Parse("Show.S01E01.720p.WEB-DL")})
	// A pack with one extra and the single tie on value for episode 1.
	s.merge(Release{Key: "pack", Score: 100, Covers: []int{1, 2}, Info: hd})
	s.merge(Release{Key: "single", Score: 65, Covers: []int{1}, Info: hd})

	var opts []release.Option
	for _, upgrade := range []bool{false, true} {
		opts = a.episodeOptions(s, upgrade, opts)
		want := options(a.cutoff(AutoRequest{Upgrade: upgrade}, s.All()))
		if !reflect.DeepEqual(opts, want) {
			t.Fatalf("upgrade=%t: got %+v, want %+v", upgrade, opts, want)
		}
	}
	plan := release.PlanEpisodes([]int{1}, opts)
	if len(plan.Picks) != 1 || plan.Picks[0].Key != "pack" {
		t.Fatalf("upgrade plan: %+v", plan)
	}
}

func TestAutoEpisodeOptionsRefreshAfterMerge(t *testing.T) {
	a := testApp(t, &Clients{})
	s := newSession()
	s.merge(Release{Key: "single", Score: 50, Rejected: true, Indexer: "first", Indexers: []string{"first"}, Covers: []int{1}})
	opts := a.episodeOptions(s, false, nil)
	s.merge(Release{Key: "single", Score: 80, Indexer: "second", DownloadURL: "new", Covers: []int{1}})
	if len(opts) != 1 || !opts[0].Rejected || opts[0].Score != 50 {
		t.Fatalf("merge changed previous options: %+v", opts)
	}
	opts = a.episodeOptions(s, false, opts)
	if len(opts) != 1 || opts[0].Rejected || opts[0].Score != 80 {
		t.Fatalf("new options: %+v", opts)
	}
	res := s.grabPlan(t.Context(), media.TV, []int{1}, s.All(), 0, func(r Release, ids []int) (GrabResult, error) {
		if r.DownloadURL != "new" || r.Indexer != "second" || !slices.Equal(r.Indexers, []string{"first", "second"}) {
			t.Fatalf("grab lost merged metadata: %+v", r)
		}
		return GrabResult{OK: true}, nil
	})
	if len(res.Grabs) != 1 {
		t.Fatalf("grab result: %+v", res)
	}
}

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

func TestAutoMoviePicksMatchGrabAfterMerge(t *testing.T) {
	a := testApp(t, &Clients{})
	s := newSession()
	hd := release.Parse("Movie.2024.1080p.WEB-DL")
	s.merge(Release{Key: "blocked", MovieID: 1, Score: 120, Rejected: true, Info: hd})
	s.merge(Release{Key: "below", MovieID: 1, Score: 110, Info: release.Parse("Movie.2024.720p.WEB-DL")})
	s.merge(Release{Key: "backup", MovieID: 1, Score: 90, Info: hd})
	s.merge(Release{Key: "winner", MovieID: 1, Score: 100, Info: hd})
	s.merge(Release{Key: "zero", MovieID: 2, Info: hd})
	s.merge(Release{Key: "unknown", Score: 100, Info: hd})

	check := func(upgrade bool) moviePicks {
		t.Helper()
		got := a.liveMoviePicks(s, 2, upgrade)
		want := pickMovies(2, a.cutoff(AutoRequest{Upgrade: upgrade}, s.All()))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("upgrade=%t: got %+v, want %+v", upgrade, got, want)
		}
		return got
	}
	check(false)
	before := check(true)
	s.merge(Release{Key: "winner", MovieID: 1, Score: 105, Seeders: 1, Info: hd})
	if !reflect.DeepEqual(before, check(true)) {
		t.Fatal("a score change alone reset the stable decision")
	}
	s.merge(Release{Key: "winner", MovieID: 2, Score: 105, Seeders: 2, Info: hd})
	after := check(true)
	if complete(before) || before.best[1] != "winner" || !complete(after) || after.best[1] != "backup" {
		t.Fatalf("before %+v, after %+v", before, after)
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
	a.Library.apply([]LibraryItem{{Key: "movie:5", Kind: media.Movie, ID: 5, TmdbID: 603}}, nil)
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
	if d, err := a.Series(context.Background(), 7, true); err != nil || len(d.Seasons) != 1 {
		t.Fatalf("series page with the queue down: %+v, %v", d, err)
	}
	a.forget(GrabRequest{MovieID: 5})
	if d, err := a.Movie(context.Background(), 5); err != nil || d.Queued {
		t.Fatalf("movie page with the queue down: %+v, %v", d, err)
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

func TestAutoRecoversLostAddBeforePickingAnotherHash(t *testing.T) {
	for _, mode := range []string{"cancelled", "gateway", "late listing", "never accepted", "failed save"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var adds atomic.Int32
			var offline atomic.Bool
			accepted := mode != "never accepted"
			confirmed := accepted && mode != "late listing"
			q := &swarmQBit{torrents: map[string]qbit.Torrent{}, files: map[string][]qbit.File{deadHash: {}}, state: "metaDL"}
			client := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/add":
					if adds.Add(1) == 1 {
						if accepted {
							q.ServeHTTP(httptest.NewRecorder(), r)
						}
						if mode == "cancelled" {
							cancel()
							<-r.Context().Done()
						}
						offline.Store(mode == "late listing")
						http.Error(w, "lost response", http.StatusGatewayTimeout)
						return
					}
				case "/api/v2/torrents/info":
					if offline.Load() {
						http.Error(w, "offline", http.StatusServiceUnavailable)
						return
					}
				}
				q.ServeHTTP(w, r)
			})
			a := nativeTestApp(t, dir, client)
			if mode == "failed save" {
				if err := os.Mkdir(a.Native.path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 5, Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
			if err := a.Native.Store().PutTitle(show); err != nil {
				t.Fatal(err)
			}
			first := arr.SearchResult{Title: "Show.S01E01.1080p.WEB-DL-A", IndexerID: 1, Protocol: "torrent", Seeders: ptr(50), Size: 2 << 30, MagnetURL: "magnet:?xt=urn:btih:" + deadHash}
			other := arr.SearchResult{Title: "Show.S01E01.720p.WEB-DL-B", IndexerID: 1, Protocol: "torrent", Seeders: ptr(10), Size: 1 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash}
			setSearchResults(t, a, first, other)
			req := AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}}
			result, err := a.Auto(ctx, req)
			if err != nil || q.has(deadHash) != accepted || len(result.Grabs) != 1 || len(result.Missing) != 0 {
				t.Fatalf("first auto: %+v %v", result, err)
			}
			if gr := result.Grabs[0].Result; gr.Retryable || gr.OK != confirmed || gr.Unconfirmed != (!confirmed || mode == "failed save") {
				t.Fatalf("first result: %+v", gr)
			}
			a = nativeTestApp(t, dir, client)
			setSearchResults(t, a, other)
			n := a.Native
			monitored := func() bool { return len(n.stillMonitored(media.TV, req.SeriesID, req.EpisodeIDs)) > 0 }
			next, err := a.Auto(t.Context(), req)
			if err != nil || len(next.Grabs) != 0 || adds.Load() != 1 || q.has(goodHash) || monitored() != confirmed {
				t.Fatalf("after reload: %+v %v, jobs %+v, adds %d", next, err, n.Jobs(), adds.Load())
			}
			if mode == "failed save" {
				if err := os.Remove(n.path); err != nil {
					t.Fatal(err)
				}
				n.tick(t.Context())
				n.Remove(deadHash)
				if jobs := newNative(a, a.DataDir).Jobs(); len(jobs) != 0 {
					t.Fatalf("removed job came back after recovery: %+v", jobs)
				}
			}
			if confirmed {
				return
			}
			n.started = time.Now().Add(-11 * time.Minute)
			n.jobs[deadHash].Created = n.started
			n.tick(t.Context())
			if accepted {
				if n.jobs[deadHash].final() {
					t.Fatal("failed lookup treated as absence")
				}
				offline.Store(false)
				n.tick(t.Context())
			}
			n = newNative(a, a.DataDir)
			if j := n.jobs[deadHash]; j.Seen != accepted || j.final() == accepted || j.Bad || monitored() != accepted {
				t.Fatalf("after lookup: %+v", j)
			}
			if !accepted {
				a.Native = n
				if next, err := a.Auto(t.Context(), req); err != nil || !q.has(goodHash) || adds.Load() != 2 || len(a.Blocklist().List()) != 0 {
					t.Fatalf("could not retry unaccepted add: %+v %v", next, err)
				}
			}
		})
	}
}

func TestAutoUsesSavedWatchJobWhileSonarrQueueIsEmpty(t *testing.T) {
	q := &swarmQBit{torrents: map[string]qbit.Torrent{}, state: "metaDL"}
	var adds atomic.Int32
	a := sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/downloadclient", "/api/v3/episodefile":
			w.Write([]byte("[]"))
		case "/api/v3/queue":
			w.Write([]byte(`{"totalRecords":0,"records":[]}`))
		case "/api/v2/torrents/add":
			adds.Add(1)
			q.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(w, "lost response", http.StatusGatewayTimeout)
		default:
			q.ServeHTTP(w, r)
		}
	})
	pack := arr.SearchResult{Title: "Show.S01-S02.1080p.WEB-DL-A", IndexerID: 1, Protocol: "torrent", Seeders: ptr(50), Size: 6 << 30, MagnetURL: "magnet:?xt=urn:btih:" + deadHash}
	setSearchResults(t, a, pack)
	req := AutoRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{70, 72}}
	if res, err := a.Auto(t.Context(), req); err != nil || len(res.Grabs) > 0 || adds.Load() != 0 {
		t.Fatalf("grabbed an unrequested episode: %+v %v", res, err)
	}
	req.EpisodeIDs = []int{70, 71, 72}
	if res, err := a.Auto(t.Context(), req); err != nil || len(res.Grabs) != 1 || !q.has(deadHash) || !res.Grabs[0].Result.WatchFirst {
		t.Fatalf("first auto: %+v %v", res, err)
	}
	a.Watch = newWatchFirst(a, filepath.Dir(a.Watch.path))
	pack.Title, pack.MagnetURL = "Show.S01-S02.1080p.WEB-DL-B", "magnet:?xt=urn:btih:"+goodHash
	setSearchResults(t, a, pack)
	if res, err := a.Auto(t.Context(), req); err != nil || len(res.Grabs) != 0 || adds.Load() != 1 || q.has(goodHash) {
		t.Fatalf("second auto: %+v %v, jobs %+v", res, err, a.Watch.Jobs())
	}
}

func TestAutoSummaryCountsOnlyConfirmedGrabs(t *testing.T) {
	unknown := AutoGrab{Result: GrabResult{OK: true, Unconfirmed: true, Message: "Check Sonarr Activity."}}
	grabs := []AutoGrab{unknown}
	if msg := summarize(AutoResult{Grabs: grabs}); strings.Contains(msg, "Grabbed") || !strings.Contains(strings.ToLower(msg), "unconfirmed") || !strings.Contains(msg, "Sonarr Activity") {
		t.Errorf("only unconfirmed: %s", msg)
	}
	grabs = append(grabs, AutoGrab{Result: GrabResult{OK: true}}, unknown)
	if msg := summarize(AutoResult{Grabs: grabs}); !strings.Contains(msg, "Grabbed 1") || !strings.Contains(msg, "2 unconfirmed") || strings.Count(msg, "Sonarr Activity") != 1 {
		t.Errorf("mixed: %s", msg)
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

func TestGrabPlanReplansOverlapsAfterUncertainSubmission(t *testing.T) {
	for _, tc := range []struct {
		name     string
		first    GrabResult
		err      error
		wantNext string
	}{
		{"lost response", GrabResult{}, errors.New("gateway timeout"), "single"},
		{"history unavailable", GrabResult{OK: true, Unconfirmed: true}, nil, "single"},
		{"confirmed", GrabResult{OK: true}, nil, "pack"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rels := []Release{
				{Key: "first", Score: 99, Covers: []int{1}},
				{Key: "pack", Score: 60, Covers: []int{1, 2}},
				{Key: "single", Score: 40, Covers: []int{2}},
			}
			var got []string
			res := newSession().grabPlan(t.Context(), media.TV, []int{1, 2}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
				got = append(got, r.Key)
				if r.Key == "first" {
					return tc.first, tc.err
				}
				return GrabResult{OK: true}, nil
			})
			if !slices.Equal(got, []string{"first", tc.wantNext}) || slices.Contains(res.Missing, 2) {
				t.Fatalf("attempts %v, missing %v", got, res.Missing)
			}
		})
	}
}

func TestGrabPlanProtectsUncertainPackExtras(t *testing.T) {
	rels := []Release{
		{Key: "first", Score: 99, Covers: []int{1, 3}},
		{Key: "overlap", Score: 60, Covers: []int{2, 3}},
	}
	res := newSession().grabPlan(t.Context(), media.TV, []int{1, 2}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
		if r.Key != "first" {
			t.Fatalf("grabbed %q after a lost response for the same extra episode", r.Key)
		}
		return GrabResult{}, errors.New("lost response")
	})
	if !slices.Equal(res.Missing, []int{1, 2}) {
		t.Fatalf("missing %v", res.Missing)
	}
}

func TestAutoChoosesOnlyRequestedSeason(t *testing.T) {
	a, q, show := replaceApp(t)
	show.Episodes = append(show.Episodes,
		importer.Episode{Season: 1, Number: 2, AirDate: "2020-01-08"},
		importer.Episode{Season: 2, Number: 1, AirDate: "2021-01-01"},
	)
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	setSearchResults(t, a,
		arr.SearchResult{Title: "Show.S01-S02.1080p.WEB-DL-A", IndexerID: 1, Protocol: "torrent", Seeders: ptr(200), Size: 6 << 30, MagnetURL: "magnet:?xt=urn:btih:" + deadHash},
		arr.SearchResult{Title: "Show.S01.720p.WEB-DL-B", IndexerID: 1, Protocol: "torrent", Seeders: ptr(10), Size: 2 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash},
	)
	res, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show), Seasons: []int{1}})
	if err != nil || len(res.Grabs) != 1 || len(res.Missing) != 0 || !q.has(goodHash) || q.has(deadHash) {
		t.Fatalf("wanted only the S01 pack: %+v %v", res, err)
	}
}

func TestAutoSkipsNamedQueuedEpisodesWithoutExpandingSelection(t *testing.T) {
	a, q, show := replaceApp(t)
	show.Episodes = append(show.Episodes, importer.Episode{Season: 1, Number: 2, AirDate: "2020-03-04"})
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	a.Native.Track(NativeJob{Hash: "active", TitleKey: show.Key(), Kind: media.TV, Wanted: [][2]int{{1, 1}}})
	req := AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}}
	res, err := a.Auto(t.Context(), req)
	if err != nil || res.Message != "Nothing is missing." || len(a.Native.Jobs()) != 1 {
		t.Fatalf("queued episode: %+v %v", res, err)
	}
	setSearchResults(t, a, arr.SearchResult{Title: "Show.S01.720p.WEB-DL-GRP", IndexerID: 1, Protocol: "torrent", Seeders: ptr(10), Size: 1 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash})
	q.files[goodHash] = []qbit.File{
		{Index: 0, Name: "Show.S01E01.mkv", Priority: 1},
		{Index: 1, Name: "Show.S01E02.mkv", Priority: 1},
	}
	req.EpisodeIDs = []int{10001, 10002}
	res, err = a.Auto(t.Context(), req)
	if err != nil || len(res.Grabs) != 1 || len(res.Missing) != 0 || !q.has(goodHash) {
		t.Fatalf("remaining unmonitored selection: %+v %v", res, err)
	}
	a.Native.tick(t.Context())
	job := a.Native.jobs[goodHash]
	if !reflect.DeepEqual(job.Wanted, [][2]int{{1, 2}}) || len(job.Files) != 2 || !job.Files[0].Skipped || job.Files[1].Skipped {
		t.Fatalf("pack picked up queued episode: %+v", job)
	}
}

func TestAutoSubmitsRepeatedMovieOnlyOnce(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	if err := a.Native.Store().PutTitle(importer.Title{Kind: media.Movie, Title: "Movie", Year: 2024, TmdbID: 65}); err != nil {
		t.Fatal(err)
	}
	setSearchResults(t, a, arr.SearchResult{Title: "Movie.2024.1080p.WEB-DL-GRP", TmdbID: 65, IndexerID: 1, Protocol: "torrent", Seeders: ptr(10), Size: 3 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash})
	var adds atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/add":
			adds.Add(1)
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			w.Write([]byte(`[{"hash":"` + goodHash + `"}]`))
		}
	}))
	defer srv.Close()
	a.clients.QBit = qbit.New(srv.URL, "", "")
	res, err := a.Auto(t.Context(), AutoRequest{Kind: media.Movie, MovieTmdb: []int{65, 65}})
	if err != nil || len(res.Grabs) != 1 || !res.Grabs[0].Result.OK || adds.Load() != 1 {
		t.Fatalf("movie grabs: %+v %v, adds %d", res, err, adds.Load())
	}
}

func TestAutoBreaksScoreTiesConsistently(t *testing.T) {
	a := testApp(t, &Clients{})
	s := newSession()
	for _, key := range []string{"c", "b", "a"} {
		s.merge(Release{Key: key, Score: 90, MovieID: 5, Covers: []int{1}})
	}
	for range 10 {
		if got := pickMovies(1, s.All()).best[5]; got != "a" {
			t.Fatalf("movie pick: %s", got)
		}
		if got := a.liveMoviePicks(s, 1, false).best[5]; got != "a" {
			t.Fatalf("live movie pick: %s", got)
		}
		if got := a.episodeOptions(s, false, nil); len(got) != 3 || got[0].Key != "a" {
			t.Fatalf("episode order: %+v", got)
		}
	}
}

func TestAutoOnlyGetsMonitoredMissingEpisodesWhenRequested(t *testing.T) {
	a, q, show := replaceApp(t)
	show.Added, show.Monitor = "2022-01-01", []int{10011}
	for i := 2; i <= 11; i++ {
		show.Episodes = append(show.Episodes, importer.Episode{Season: 1, Number: i, AirDate: "2020-03-04"})
	}
	if _, err := a.Native.Store().UpdateTitle(show.Key(), func(t *importer.Title) { *t = show }); err != nil {
		t.Fatal(err)
	}
	a.Library.Load(t.Context())
	if item, ok := a.Library.Find("tv:5"); !ok || item.Total-item.Have != 1 {
		t.Fatalf("library count: %+v", item)
	}
	setSearchResults(t, a,
		arr.SearchResult{Title: "Show.S01.1080p.WEB-DL-GRP", IndexerID: 1, Protocol: "torrent", Seeders: ptr(50), Size: 20 << 30, MagnetURL: "magnet:?xt=urn:btih:" + deadHash},
		arr.SearchResult{Title: "Show.S01E11.720p.WEB-DL-GRP", IndexerID: 1, Protocol: "torrent", Seeders: ptr(10), Size: 1 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash},
	)
	var req AutoRequest
	if err := json.Unmarshal([]byte(`{"kind":"tv","seriesId":5,"missingOnly":true}`), &req); err != nil {
		t.Fatal(err)
	}
	res, err := a.Auto(t.Context(), req)
	after, _ := a.Native.Store().Title(show.Key())
	if err != nil || len(res.Grabs) != 1 || res.Grabs[0].Fills != 1 || !q.has(goodHash) || q.has(deadHash) || !slices.Equal(after.Monitor, []int{10011}) {
		t.Fatalf("grab: %+v %v, monitored %v", res, err, after.Monitor)
	}
}

func TestGetMissingSkipsQueuedEpisodesAndIncludesMonitoredSpecials(t *testing.T) {
	a, q, show := replaceApp(t)
	show.Monitor = []int{10001, 1, 2}
	show.Episodes = append(show.Episodes,
		importer.Episode{Season: 0, Number: 1, AirDate: "2020-01-01"},
		importer.Episode{Season: 0, Number: 2, AirDate: "2999-01-01"})
	if _, err := a.Native.Store().UpdateTitle(show.Key(), func(t *importer.Title) { *t = show }); err != nil {
		t.Fatal(err)
	}
	if err := a.Native.Track(NativeJob{Hash: "active", TitleKey: show.Key(), Kind: media.TV, Wanted: [][2]int{{1, 1}}}); err != nil {
		t.Fatal(err)
	}
	setSearchResults(t, a, arr.SearchResult{Title: "Show.S00E01.720p.WEB-DL-GRP", IndexerID: 1, Protocol: "torrent", Seeders: ptr(10), Size: 1 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash})
	var req AutoRequest
	if err := json.Unmarshal([]byte(`{"kind":"tv","seriesId":5,"missingOnly":true}`), &req); err != nil {
		t.Fatal(err)
	}
	res, err := a.Auto(t.Context(), req)
	if err != nil || len(res.Grabs) != 1 || res.Grabs[0].Fills != 1 || len(res.Missing) != 0 || !q.has(goodHash) {
		t.Fatalf("special: %+v, %v", res, err)
	}
}

func TestGrabPlanPackAssignments(t *testing.T) {
	one := Release{Key: "one", Score: 100, Covers: []int{1}}
	pack := Release{Key: "pack", Score: 80, Covers: []int{1, 2}}
	for _, tc := range []struct {
		name    string
		wanted  []int
		rels    []Release
		refused string
		want    []release.Pick
		missing []int
	}{
		{
			"split fallback", []int{1, 2, 3}, []Release{
				one,
				{Key: "bad", Score: 90, Covers: []int{2, 3}},
				{Key: "two", Score: 75, Covers: []int{2}},
				{Key: "overlap", Score: 60, Covers: []int{2, 3}},
				{Key: "three", Score: 40, Covers: []int{3}},
			}, "bad",
			[]release.Pick{{Key: "one", Fills: []int{1}}, {Key: "bad", Fills: []int{2, 3}}, {Key: "two", Fills: []int{2}}, {Key: "three", Fills: []int{3}}}, nil,
		},
		{
			"shared unrequested episode", []int{1, 3}, []Release{
				pack,
				{Key: "bad", Score: 60, Covers: []int{3}},
				{Key: "overlap", Score: 75, Covers: []int{2, 3}},
				{Key: "three", Score: 40, Covers: []int{3}},
			}, "bad",
			[]release.Pick{{Key: "bad", Fills: []int{3}}, {Key: "pack", Fills: []int{1}}, {Key: "three", Fills: []int{3}}}, nil,
		},
		{
			"unassigned episode needs a replacement", []int{1, 2}, []Release{
				one, pack, {Key: "other", Score: 55, Covers: []int{1}},
			}, "one",
			[]release.Pick{{Key: "one", Fills: []int{1}}, {Key: "pack", Fills: []int{2}}, {Key: "other", Fills: []int{1}}}, nil,
		},
		{
			"unassigned episode still missing", []int{1, 2}, []Release{one, pack}, "one",
			[]release.Pick{{Key: "one", Fills: []int{1}}, {Key: "pack", Fills: []int{2}}}, []int{1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []release.Pick
			res := newSession().grabPlan(t.Context(), media.TV, tc.wanted, tc.rels, 0, func(r Release, ids []int) (GrabResult, error) {
				got = append(got, release.Pick{Key: r.Key, Fills: ids})
				return GrabResult{OK: r.Key != tc.refused, Retryable: r.Key == tc.refused}, nil
			})
			if !reflect.DeepEqual(got, tc.want) || !slices.Equal(res.Missing, tc.missing) {
				t.Fatalf("submitted %+v, missing %v", got, res.Missing)
			}
		})
	}
}

func TestGrabPlanSkippedPackDoesNotUseLastAttempt(t *testing.T) {
	rels := []Release{
		{Key: "first", Score: 100, Covers: []int{2, 3}},
		{Key: "second", Score: 99, Covers: []int{2, 3}},
		{Key: "third", Score: 98, Covers: []int{2, 3}},
		{Key: "two", Score: 75, Covers: []int{2}},
		{Key: "overlap", Score: 60, Covers: []int{2, 3}},
		{Key: "three", Score: 40, Covers: []int{3}},
	}
	var calls []string
	res := newSession().grabPlan(t.Context(), media.TV, []int{2, 3}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
		calls = append(calls, r.Key)
		return GrabResult{OK: len(calls) > 3, Retryable: len(calls) <= 3}, nil
	})
	if !slices.Equal(calls, []string{"first", "second", "third", "two", "three"}) || len(res.Missing) != 0 {
		t.Fatalf("submitted %v, missing %v", calls, res.Missing)
	}
}

func TestAutoSkipsActiveReplacementAndDirectWatchAssignments(t *testing.T) {
	a, _, show := replaceApp(t)
	writeLib(t, filepath.Join(a.Native.Importer().TitleFolder(show), "Season 01", "Show.S01E01.mkv"))
	a.Native.Track(NativeJob{Hash: "active", TitleKey: show.Key(), Kind: media.TV, Wanted: [][2]int{{1, 1}}})
	d, err := a.Series(t.Context(), NativeID(show), true)
	if err != nil || !episode(d, 1, 1).HasFile || !episode(d, 1, 1).Queued {
		t.Fatalf("replacement not queued: %+v %v", d, err)
	}
	sonarr := sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/queue":
			w.Write([]byte(`{"totalRecords":0,"records":[]}`))
		case "/api/v3/episodefile":
			w.Write([]byte("[]"))
		default:
			http.NotFound(w, r)
		}
	})
	sonarr.Watch.Track(WatchJob{Hash: goodHash, SeriesID: 7, Wanted: []int{70}, Covers: []int{70, 71}})
	d, err = sonarr.Series(t.Context(), 7, true)
	if err != nil || !episode(d, 1, 1).Queued || episode(d, 1, 2).Queued {
		t.Fatalf("wrong watch assignments: %+v %v", d, err)
	}
	for app, req := range map[*App]AutoRequest{
		a:      {Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}},
		sonarr: {Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{70}},
	} {
		res, err := app.Auto(t.Context(), req)
		if err != nil || res.Message != "Nothing is missing." || len(res.Grabs) != 0 {
			t.Fatalf("repeated auto: %+v, %v", res, err)
		}
	}
}

func TestQueuedAssignmentsExpirePerImportedEpisode(t *testing.T) {
	a, _, show := replaceApp(t)
	j := &NativeJob{TitleKey: show.Key(), Kind: media.TV, Wanted: [][2]int{{1, 1}, {1, 2}},
		Files: []NativeFile{
			{Imported: true, Placement: importer.Placement{Season: 1, Episodes: []int{1}}},
			{Placement: importer.Placement{Season: 1, Episodes: []int{2}}},
		}}
	a.Native.jobs["pack"] = j
	if got := a.Native.queued(show.Key()); !reflect.DeepEqual(got, map[[2]int]bool{{1, 2}: true}) {
		t.Errorf("queued native assignments: %v", got)
	}
	a.Native.jobs["replacement"] = &NativeJob{TitleKey: show.Key(), Kind: media.TV, Wanted: [][2]int{{1, 1}}}
	if got := a.Native.queued(show.Key()); !got[[2]int{1, 1}] {
		t.Errorf("missing active replacement: %v", got)
	}
	watch := &WatchFirst{jobs: map[string]*WatchJob{
		goodHash: {SeriesID: 7, Wanted: []int{70, 71}, Files: []WatchFile{{EpisodeIDs: []int{70}, Imported: true}}},
	}}
	queued := map[int]bool{}
	watch.addQueued(7, queued)
	if !reflect.DeepEqual(queued, map[int]bool{71: true}) {
		t.Errorf("queued watch assignments: %v", queued)
	}
}
