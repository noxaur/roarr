package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
)

func TestLibraryExternalIDs(t *testing.T) {
	l := newLibrary(nil)
	check := func(find func(int) (LibraryItem, bool), id int, want string) {
		t.Helper()
		if it, ok := find(id); it.Key != want || ok != (want != "") {
			t.Errorf("id %d: got %q (found %v), want %q", id, it.Key, ok, want)
		}
	}
	later := LibraryItem{Key: "tv:1", Kind: media.TV, Title: "A", SortTitle: "Z", TvdbID: 42, TmdbID: 7}
	l.apply([]LibraryItem{
		later,
		{Key: "tv:2", Kind: media.TV, Title: "B", TvdbID: 42, TmdbID: 7},
		{Key: "movie:1", Kind: media.Movie, Title: "D", TmdbID: 7},
		{Key: "movie:2", Kind: media.Movie, Title: "C", TmdbID: 7},
		{Key: "tv:3", Kind: media.TV, Title: "E"},
		{Key: "movie:3", Kind: media.Movie, Title: "F"},
	}, nil)
	check(l.FindTvdb, 42, "tv:2")
	check(l.FindTmdbShow, 7, "tv:2")
	check(l.FindTmdbMovie, 7, "movie:2")
	check(l.FindTvdb, 0, "tv:3")
	check(l.FindTmdbShow, 0, "tv:3")
	check(l.FindTmdbMovie, 0, "movie:3")

	// Removing the first show moves the retained movies to new positions.
	l.apply([]LibraryItem{later}, map[string]string{"radarr": "down"})
	check(l.FindTvdb, 42, "tv:1")
	check(l.FindTmdbShow, 7, "tv:1")
	check(l.FindTmdbMovie, 7, "movie:2")
	check(l.FindTvdb, 0, "")

	l.apply(nil, nil)
	check(l.FindTvdb, 42, "")
	check(l.FindTmdbShow, 7, "")
	check(l.FindTmdbMovie, 7, "")
}

func TestLibraryRefreshBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sonarr := arr.NewSonarr("http://sonarr", "k")
		radarr := arr.NewRadarr("http://radarr", "k")
		l := newLibrary(testApp(t, &Clients{Sonarr: sonarr, Radarr: radarr}))
		var series, movies int
		var kickDuringLoad bool
		sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			series++
			if kickDuringLoad {
				kickDuringLoad = false
				l.Refresh(ctx)
			}
			fmt.Fprint(w, `[]`)
		})
		radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			movies++
			fmt.Fprint(w, `[]`)
		})
		go l.loop(ctx)
		synctest.Wait() // Initial load.

		for _, tc := range []struct {
			duringLoad bool
			want       int
		}{{false, 1}, {true, 2}} {
			series, movies = 0, 0
			kickDuringLoad = tc.duringLoad
			l.Refresh(ctx)
			time.Sleep(150 * time.Millisecond)
			l.Refresh(ctx)
			time.Sleep(time.Second)
			synctest.Wait()
			t.Logf("burst with in-flight kick=%t: %d Sonarr, %d Radarr calls", tc.duringLoad, series, movies)
			if series != tc.want || movies != tc.want {
				t.Errorf("want %d call(s) per provider", tc.want)
			}
		}
	})
}

// Subscribe captures a snapshot and registration together, so the next load
// arrives as a patch whose From is the snapshot's etag.
func TestLibrarySubscribePatchesChanges(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{
		{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A"},
		{Key: "movie:2", Kind: media.Movie, ID: 2, Title: "B"},
	}, nil)
	snap, last, ch, cancel := l.Subscribe()
	defer cancel()
	if len(snap.Items) != 2 || snap.Etag == "" || len(snap.Errors) != 0 || last.Etag != "" {
		t.Fatalf("first load: snapshot %+v, last patch %+v", snap, last)
	}

	l.apply([]LibraryItem{
		{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A2"},
		{Key: "movie:3", Kind: media.Movie, ID: 3, Title: "C"},
	}, nil)
	p := <-ch
	if p.From != snap.Etag || p.Etag == snap.Etag || p.Etag == "" {
		t.Fatalf("patch from %q to %q, want from %q to a new etag", p.From, p.Etag, snap.Etag)
	}
	if len(p.Upsert) != 2 || p.Upsert[0].Key != "tv:1" || p.Upsert[0].Title != "A2" || p.Upsert[1].Key != "movie:3" {
		t.Fatalf("upsert = %+v", p.Upsert)
	}
	if !reflect.DeepEqual(p.Remove, []string{"movie:2"}) {
		t.Fatalf("remove = %v, want [movie:2]", p.Remove)
	}
	if p.Errors == nil || len(p.Errors) != 0 {
		t.Fatalf("errors = %v, want an empty map", p.Errors)
	}

	// A load that changes nothing sends nothing.
	l.apply([]LibraryItem{
		{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A2"},
		{Key: "movie:3", Kind: media.Movie, ID: 3, Title: "C"},
	}, nil)
	select {
	case p := <-ch:
		t.Fatalf("unchanged load sent %+v", p)
	default:
	}

	cancel()
	cancel() // idempotent
	l.apply(nil, nil)
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("delivered a patch after cancellation")
		}
	default:
		t.Fatal("subscription left open")
	}
}

// An error-only change still moves the etag and reaches subscribers.
func TestLibraryEtagCoversErrors(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{{Key: "tv:1", Kind: media.TV, ID: 1, Title: "A"}}, nil)
	snap, _, ch, cancel := l.Subscribe()
	defer cancel()

	// Sonarr fails: no fresh TV side, so the previous one stays.
	l.apply(nil, map[string]string{"sonarr": "down"})
	p := <-ch
	if p.Etag == snap.Etag {
		t.Fatal("an error-only change kept the etag")
	}
	if len(p.Upsert) != 0 || len(p.Remove) != 0 {
		t.Fatalf("upsert %+v remove %v, want nothing changed", p.Upsert, p.Remove)
	}
	if p.Errors["sonarr"] != "down" {
		t.Fatalf("errors = %v, want sonarr down", p.Errors)
	}
	if it, ok := l.FindTvdb(0); !ok || it.Key != "tv:1" {
		t.Fatalf("lost series on error-only refresh: %+v", it)
	}

	l.apply(nil, map[string]string{"sonarr": "down"})
	select {
	case p := <-ch:
		t.Fatalf("the same error sent %+v", p)
	default:
	}

	_, last, next, stop := l.Subscribe()
	defer stop()
	l.apply(snap.Items, nil)
	if !reflect.DeepEqual(last, p) {
		t.Fatalf("reconnect got %+v, want error patch %+v", last, p)
	}
	if recovery := <-next; recovery.From != last.Etag || recovery.Etag != snap.Etag || !reflect.DeepEqual(recovery.Errors, map[string]string{}) {
		t.Fatalf("recovery after reconnect = %+v", recovery)
	}
}

func TestLibraryRetainsOnlyTheLastSmallChange(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{{Key: "old"}}, nil)
	var items []LibraryItem
	for i := range 31 {
		items = append(items, LibraryItem{Key: fmt.Sprint(i)})
	}
	l.apply(items, nil)
	if len(l.last.Upsert) != 31 || len(l.last.Remove) != 1 {
		t.Fatalf("missing 32-key patch: %+v", l.last)
	}
	l.apply([]LibraryItem{{Key: "new1"}, {Key: "new2"}}, nil)
	if !reflect.DeepEqual(l.last, Patch{}) {
		t.Fatalf("retained a patch after 33 keys changed: %+v", l.last)
	}
}

// A subscriber that does not drain its buffer is dropped instead of blocking
// the load, and its channel closes so the client reconnects and resyncs.
func TestLibraryDropsSlowSubscriber(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{{Key: "tv:1", Kind: media.TV, ID: 1, Title: "0"}}, nil)
	_, _, ch, cancel := l.Subscribe()
	defer cancel()
	buf := cap(ch)

	for i := 0; i < buf+2; i++ {
		l.apply([]LibraryItem{{Key: "tv:1", Kind: media.TV, ID: 1, Title: fmt.Sprint(i)}}, nil)
	}

	n := 0
	var etag string
	for p := range ch {
		n++
		etag = p.Etag
	}
	if n != buf {
		t.Fatalf("read %d patches before close, want the buffer's %d", n, buf)
	}
	l.mu.RLock()
	subs := len(l.subs)
	l.mu.RUnlock()
	if subs != 0 {
		t.Fatalf("%d subscribers left after the drop", subs)
	}
	snap, last, _, stop := l.Subscribe()
	defer stop()
	if last.From != etag || last.Etag != snap.Etag {
		t.Fatalf("reconnect from %q to %q got %+v", etag, snap.Etag, last)
	}
}

func TestLibraryDiscardsPartialLists(t *testing.T) {
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr("http://sonarr", "k"), Radarr: arr.NewRadarr("http://radarr", "k")})
	l := newLibrary(a)
	body := `[{"id":1,"title":"Good","year":2000}]`
	upstream := handlerTransport(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
	a.C().Sonarr.HTTP.Transport = upstream
	a.C().Radarr.HTTP.Transport = upstream
	l.Load(t.Context())
	for _, invalid := range []string{`[{"id":1,"title":"Partial","year":"invalid"}]`, "", "  ", "null"} {
		body = invalid
		l.Load(t.Context())
		snap, _, _, cancel := l.Subscribe()
		cancel()
		if len(snap.Errors) != 2 || len(snap.Items) != 2 || snap.Items[0].Title != "Good" || snap.Items[1].Title != "Good" {
			t.Errorf("snapshot after %q: %+v", body, snap)
		}
	}
}

func TestLibraryEarlierLoadCannotRestoreRemovedTitle(t *testing.T) {
	c := arr.NewSonarr("http://sonarr", "k")
	l := newLibrary(testApp(t, &Clients{Sonarr: c}))
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	c.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			fmt.Fprint(w, `[{"id":1,"title":"Removed"}]`)
			return
		}
		fmt.Fprint(w, `[]`)
	})
	go func() { defer close(done); l.Load(t.Context()) }()
	<-started
	l.Load(t.Context())
	close(release)
	<-done
	if _, ok := l.Find("tv:1"); ok {
		t.Fatal("older response restored removed title")
	}
}

func (l *Library) apply(items []LibraryItem, errs map[string]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.applyLocked(items, errs)
}

func TestLibrarySwitchDropsOldDetailsAndInFlightLoads(t *testing.T) {
	old := arr.NewRadarr("http://old", "key")
	a := testApp(t, &Clients{Radarr: old})
	a.Library = newLibrary(a)
	a.Library.apply([]LibraryItem{{Kind: media.Movie, ID: 5, Key: "movie:5", TmdbID: 101}, {Kind: media.TV, ID: 3, Key: "tv:3", TvdbID: 303}}, nil)
	var loads sync.WaitGroup
	started, release := make(chan struct{}, 2), make(chan struct{})
	old.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie/5":
			fmt.Fprint(w, `{"id":5,"tmdbId":101}`)
		case "/api/v3/movie":
			started <- struct{}{}
			<-release
			fmt.Fprint(w, `[{"id":5,"tmdbId":101}]`)
		case "/api/v3/movie/6":
			started <- struct{}{}
			<-release
			fmt.Fprint(w, `{"id":6,"tmdbId":102}`)
		case "/api/v3/queue":
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	check := func(id, tmdb int) {
		t.Helper()
		d, err := a.Movie(t.Context(), id)
		if err != nil || d.TmdbID != tmdb {
			t.Errorf("movie %d: got %+v, %v, want TMDB %d", id, d, err, tmdb)
		}
	}
	check(5, 101)
	loads.Go(func() { check(6, 102) })
	loads.Go(func() { a.Library.Load(t.Context()) })
	<-started
	<-started
	cfg := a.Settings.Get()
	cfg.Radarr.URL = fakeArr(t, map[string]string{
		"/api/v3/movie/5": `{"id":5,"tmdbId":201}`,
		"/api/v3/movie/6": `{"id":6,"tmdbId":202}`,
		"/api/v3/queue":   `{"totalRecords":0,"records":[]}`,
	})
	a.rebuild(cfg)
	close(release)
	loads.Wait()
	if _, ok := a.Library.FindTmdbMovie(101); ok {
		t.Error("old movie ID available on replacement Radarr")
	}
	if _, ok := a.Library.FindTvdb(303); !ok {
		t.Error("unrelated show evicted")
	}
	check(5, 201)
	check(6, 202)
	a.Library.Load(t.Context())
	if _, ok := a.Library.Find("movie:5"); ok {
		t.Error("failed refresh resurrected title from another server")
	}
}

func TestLibrarySourceChangeWaitsForFirstLoad(t *testing.T) {
	a := testApp(t, &Clients{})
	a.Library = newLibrary(a)
	cfg := a.Settings.Get()
	cfg.Radarr.URL = fakeArr(t, map[string]string{"/api/v3/movie": `[{"id":5}]`})
	a.rebuild(cfg)
	snap, _, ch, cancel := a.Library.Subscribe()
	defer cancel()
	if snap.Etag != "" {
		t.Errorf("published a library before the first load: %+v", snap)
	}
	a.Library.Load(t.Context())
	select {
	case p := <-ch:
		if p.From != "" || len(p.Upsert) != 1 || p.Upsert[0].ID != 5 {
			t.Fatalf("first patch: %+v", p)
		}
	default:
		t.Fatal("missing first patch")
	}
}

func TestLibrarySwitchRejectsPreviousSeries(t *testing.T) {
	sonarr := arr.NewSonarr("http://old", "key")
	a := testApp(t, &Clients{Sonarr: sonarr})
	a.Library = newLibrary(a)
	sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series/3":
			fmt.Fprint(w, `{"id":3,"tvdbId":123}`)
		case "/api/v3/queue":
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		default:
			fmt.Fprint(w, "[]")
		}
	})
	d, err := a.Series(t.Context(), 3, false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := a.Settings.Get()
	cfg.Sonarr.URL = fakeArr(t, map[string]string{"/api/v3/episode": "[]"})
	a.rebuild(cfg)
	if _, err := a.SeriesEpisodes(t.Context(), 3, EpisodeAction{Source: d.Source, Action: "delete", EpisodeIDs: []int{1}}); err != ErrLibraryChanged {
		t.Fatalf("episode delete from old page: %v", err)
	}
	if err := a.RemoveTitle(t.Context(), media.TV, 3, DeleteOptions{Source: d.Source, DeleteFiles: true}); err != ErrLibraryChanged {
		t.Fatalf("show removal from old page: %v", err)
	}
}

func TestLibraryRatings(t *testing.T) {
	var show arr.Series
	var movie arr.Movie
	if err := json.Unmarshal([]byte(`{"ratings":{"value":8.3}}`), &show); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"ratings":{"tmdb":{"value":7.9}}}`), &movie); err != nil {
		t.Fatal(err)
	}
	if seriesItem(show).Rating != 8.3 || movieItem(movie).Rating != 7.9 {
		t.Fatal("library dropped the title rating")
	}
}
