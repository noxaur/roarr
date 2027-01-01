package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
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

func TestLibraryColdRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sonarr := arr.NewSonarr("http://sonarr", "k")
		radarr := arr.NewRadarr("http://radarr", "k")
		l := newLibrary(testApp(t, &Clients{Sonarr: sonarr, Radarr: radarr}))
		var series, movies int
		sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			series++
			fmt.Fprint(w, `[{"id":1,"title":"Show"}]`)
		})
		radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			movies++
			if movies == 1 {
				http.Error(w, "starting", 503)
				return
			}
			fmt.Fprint(w, `[{"id":2,"title":"Movie"}]`)
		})
		go l.loop(ctx)
		synctest.Wait()
		snap, _, ch, stop := l.Subscribe()
		defer stop()
		if len(snap.Items) != 1 || snap.Items[0].Key != "tv:1" || snap.Errors["radarr"] == "" {
			t.Fatalf("initial snapshot: %+v", snap)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		select {
		case p := <-ch:
			if p.From != snap.Etag || len(p.Upsert) != 1 || p.Upsert[0].Key != "movie:2" || len(p.Remove) != 0 || len(p.Errors) != 0 {
				t.Fatalf("recovery patch: %+v", p)
			}
		default:
			t.Fatal("missing recovery patch")
		}
		time.Sleep(88 * time.Second)
		synctest.Wait()
		if series != 1 || movies != 2 {
			t.Fatalf("got %d Sonarr, %d Radarr calls before periodic refresh", series, movies)
		}
	})
}

func TestLibraryColdDiscovery(t *testing.T) {
	for _, configuredTV := range []bool{false, true} {
		t.Run(fmt.Sprintf("configuredTV=%t", configuredTV), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				cur := &Clients{Prowlarr: arr.NewProwlarr("http://prowlarr", "k")}
				sonarr := arr.NewSonarr("http://sonarr", "k")
				radarr := arr.NewRadarr("http://radarr", "k")
				if configuredTV {
					cur.Sonarr = sonarr
				}
				var series, movies int
				sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
					series++
					fmt.Fprint(w, `[{"id":1,"title":"Show"}]`)
				})
				radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
					movies++
					if movies == 1 {
						http.Error(w, "starting", http.StatusServiceUnavailable)
						return
					}
					fmt.Fprint(w, `[{"id":2,"title":"Movie"}]`)
				})
				a := testApp(t, cur)
				a.Library = newLibrary(a)
				go a.Library.loop(ctx)
				synctest.Wait()
				before, _, _, stop := a.Library.Subscribe()
				stop()
				if configuredTV != (len(before.Items) > 0) || !configuredTV && before.Etag != "" {
					t.Errorf("before discovery: %+v", before)
				}
				a.publishDiscovered(cur, &Clients{Prowlarr: cur.Prowlarr, Sonarr: sonarr, Radarr: radarr})
				time.Sleep(300 * time.Millisecond)
				synctest.Wait()
				requests := series
				time.Sleep(time.Second)
				synctest.Wait()
				after, _, _, stop := a.Library.Subscribe()
				stop()
				if series != requests || movies != 2 || len(after.Items) != 2 || len(after.Errors) != 0 {
					t.Fatalf("after discovery: Sonarr calls %d → %d, Radarr calls %d, snapshot %+v", requests, series, movies, after)
				}
			})
		})
	}
}

func TestLibraryColdBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sonarr := arr.NewSonarr("http://sonarr", "k")
		radarr := arr.NewRadarr("http://radarr", "k")
		l := newLibrary(testApp(t, &Clients{Sonarr: sonarr, Radarr: radarr}))
		movies := 0
		radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			movies++
			fmt.Fprint(w, `[]`)
		})
		start := time.Now()
		var calls []int
		sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			calls = append(calls, int(time.Since(start)/time.Second))
			http.Error(w, "starting", 503)
		})
		go l.loop(ctx)
		time.Sleep(500 * time.Millisecond)
		l.retryFailedLoad() // Download client discovery finished after the failure.
		time.Sleep(180 * time.Second)
		synctest.Wait()
		if movies != 3 {
			t.Errorf("healthy Radarr got %d calls, want initial load and two periodic refreshes", movies)
		}
		want := []int{0, 1, 3, 7, 15, 31, 63, 90, 180}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("Sonarr calls at %v seconds, want %v", calls, want)
		}
	})
}

func TestLibraryColdRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sonarr := arr.NewSonarr("http://sonarr", "k")
		radarr := arr.NewRadarr("http://radarr", "k")
		l := newLibrary(testApp(t, &Clients{Sonarr: sonarr, Radarr: radarr}))
		var series, movies int
		sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			series++
			if series == 1 {
				fmt.Fprint(w, `[]`)
				return
			}
			http.Error(w, "offline", 503)
		})
		radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			movies++
			if movies < 3 {
				http.Error(w, "starting", 503)
				return
			}
			fmt.Fprint(w, `[]`)
		})
		go l.loop(ctx)
		synctest.Wait()
		l.Refresh(ctx)
		time.Sleep(300 * time.Millisecond)
		synctest.Wait()
		during, _, _, unsubscribe := l.Subscribe()
		unsubscribe()
		if len(during.Errors) != 2 {
			t.Fatalf("refresh during backoff: %v", during.Errors)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		snap, _, _, stop := l.Subscribe()
		defer stop()
		if series != 2 || movies != 3 || len(snap.Errors) != 1 || snap.Errors["sonarr"] == "" {
			t.Fatalf("after retry: %d Sonarr, %d Radarr calls, errors %v", series, movies, snap.Errors)
		}
	})
}

func TestLibraryColdSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		old := arr.NewRadarr("http://old", "k")
		next := arr.NewRadarr("http://next", "k")
		a := testApp(t, &Clients{Radarr: old})
		a.Library = newLibrary(a)
		var before, after int
		old.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			before++
			if before == 1 {
				http.Error(w, "starting", 503)
				return
			}
			a.mu.Lock()
			a.setClientsLocked(&Clients{Radarr: next})
			a.mu.Unlock()
			a.Library.Refresh(ctx)
			fmt.Fprint(w, `[{"id":1,"title":"Old"}]`)
		})
		next.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			after++
			http.Error(w, "offline", 503)
		})
		go a.Library.loop(ctx)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		snap, _, _, stop := a.Library.Subscribe()
		defer stop()
		if before != 2 || after != 1 || len(snap.Items) != 0 || snap.Errors["radarr"] == "" {
			t.Fatalf("old calls %d, new calls %d, snapshot %+v", before, after, snap)
		}
	})
}

func TestLibraryColdStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		sonarr := arr.NewSonarr("http://sonarr", "k")
		l := newLibrary(testApp(t, &Clients{Sonarr: sonarr}))
		calls := 0
		sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			http.Error(w, "starting", 503)
		})
		go l.loop(ctx)
		synctest.Wait()
		cancel()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("got %d Sonarr calls, want only the initial load", calls)
		}
	})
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
	if !reflect.DeepEqual(last, p.Patch) {
		t.Fatalf("reconnect got %+v, want error patch %+v", last, p)
	}
	if recovery := <-next; recovery.From != last.Etag || recovery.Etag != snap.Etag || !reflect.DeepEqual(recovery.Errors, map[string]string{}) {
		t.Fatalf("recovery after reconnect = %+v", recovery)
	}
}

func TestLibraryReplayLimit(t *testing.T) {
	l := newLibrary(&App{})
	l.apply([]LibraryItem{{Key: "old"}}, nil)
	start := l.etag
	var items []LibraryItem
	for i := range 31 {
		items = append(items, LibraryItem{Key: fmt.Sprint(i)})
	}
	l.apply(items, nil)
	if len(l.last.Upsert) != 31 || len(l.last.Remove) != 1 {
		t.Fatalf("missing 32-key patch: %+v", l.last)
	}
	after := l.etag
	l.apply(items, map[string]string{"radarr": "down"})
	_, p, _, stop := l.SubscribeSince(start)
	stop()
	if p.From != "" {
		t.Fatal("replayed more than 32 changes")
	}
	l.apply([]LibraryItem{{Key: "new1"}, {Key: "new2"}}, nil)
	if !reflect.DeepEqual(l.last, Patch{}) {
		t.Fatalf("retained a patch after 33 keys changed: %+v", l.last)
	}
	l.apply(nil, nil)
	_, p, _, stop = l.SubscribeSince(after)
	stop()
	if p.From != "" {
		t.Fatal("replayed across a 33-key gap")
	}
}

func TestLibraryReplayFinalValues(t *testing.T) {
	l := newLibrary(&App{})
	a := LibraryItem{Key: "movie:1", Title: "A"}
	b := LibraryItem{Key: "movie:2", Title: "B"}
	l.apply([]LibraryItem{a, b}, nil)
	start := l.etag
	a.Title = "Temporary"
	l.apply([]LibraryItem{a}, nil)
	l.apply(nil, nil)
	a.Title = "Z"
	c := LibraryItem{Key: "movie:3", Title: "C"}
	l.apply([]LibraryItem{a, c}, nil)
	l.apply([]LibraryItem{a, c}, map[string]string{"sonarr": "down"})

	snap, got, next, stop := l.SubscribeSince(start)
	defer stop()
	want := Patch{From: start, Etag: snap.Etag, Upsert: []LibraryItem{c, a}, Remove: []string{b.Key}, Errors: map[string]string{"sonarr": "down"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replay = %+v, want %+v", got, want)
	}
	l.apply([]LibraryItem{a, c}, nil)
	if p := <-next; p.From != got.Etag || len(p.Errors) != 0 {
		t.Fatalf("update after replay = %+v", p)
	}
}

func TestLibraryReplayRestoredTitle(t *testing.T) {
	l := newLibrary(&App{})
	movies := []LibraryItem{{Key: "movie:5", Kind: media.Movie, Title: "A"}}
	l.apply(movies, nil)
	start := l.etag
	l.apply(nil, nil)
	l.apply(movies, nil) // Same shelf, but the restored movie can have different details.
	for i := range 2 {
		l.apply(movies, map[string]string{"sonarr": fmt.Sprint(i)})
		_, got, _, stop := l.SubscribeSince(start)
		stop()
		if got.From != "" {
			t.Errorf("after %d updates, a snapshot must clear the old title details, got %+v", i+1, got)
		}
	}
}

func TestLibraryReplayErrorOnlyChanges(t *testing.T) {
	l := newLibrary(&App{})
	l.apply(nil, nil)
	start := l.etag
	for i := range 2 {
		l.apply(nil, map[string]string{"sonarr": fmt.Sprint(i)})
	}
	snap, got, _, stop := l.SubscribeSince(start)
	stop()
	want := Patch{From: start, Etag: snap.Etag, Upsert: []LibraryItem{}, Remove: []string{}, Errors: map[string]string{"sonarr": "1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("error-only replay = %+v, want %+v", got, want)
	}
	for i := 2; i < 32; i++ {
		l.apply(nil, map[string]string{"sonarr": fmt.Sprint(i)})
	}
	_, got, _, stop = l.SubscribeSince(start)
	stop()
	if got.From != start || got.Errors["sonarr"] != "31" {
		t.Fatalf("missing 32-change replay: %+v", got)
	}
	l.apply(nil, map[string]string{"radarr": "down"})
	_, got, _, stop = l.SubscribeSince(start)
	stop()
	if got.From != "" {
		t.Fatal("error-only changes did not evict old history")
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

	for i := 0; i < buf+3; i++ {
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
	snap, last, _, stop := l.SubscribeSince(etag)
	defer stop()
	if last.From != etag || last.Etag != snap.Etag || !reflect.DeepEqual(last.Upsert, snap.Items) {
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

type libraryStream struct{ io.ReadCloser }

func (s libraryStream) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: s.ReadCloser}, nil
}

func libraryPrefix() string {
	var rows strings.Builder
	rows.WriteByte('[')
	for i := LibraryFirstBatch; i > 0; i-- {
		fmt.Fprintf(&rows, `{"id":%d,"title":"Title %03d","tmdbId":%d},`, i, i, i)
	}
	return strings.TrimSuffix(rows.String(), ",")
}

func TestLibraryColdListStreamsBeforeTheNextRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer w.Close()
		c := &Clients{Radarr: arr.NewRadarr("http://radarr", "k")}
		c.Radarr.HTTP.Transport = libraryStream{r}
		l := newLibrary(testApp(t, c))
		_, _, updates, cancel := l.Subscribe()
		defer cancel()
		go l.Load(t.Context())
		fmt.Fprint(w, libraryPrefix())
		synctest.Wait()

		snap, _, late, stop := l.Subscribe()
		defer stop()
		if snap.Etag != "" || len(snap.Items) != 0 || len(updates) != 1 || len(late) != 1 {
			t.Fatal("wanted only a preview for both subscribers while Radarr stalled")
		}
		first := <-updates
		if first.Etag != "" || len(first.Preview) != LibraryFirstBatch || first.Preview[0].ID != LibraryFirstBatch ||
			first.Preview[0].Source != c.librarySource(media.Movie) || !reflect.DeepEqual(<-late, first) {
			t.Fatalf("incorrect cold preview of %d movies", len(first.Preview))
		}
		if _, ok := l.FindTmdbMovie(1); ok {
			t.Fatal("preview reached the library index")
		}

		const tail = `,{"id":99,"title":"Another"}]`
		fmt.Fprint(w, tail)
		w.Close()
		synctest.Wait()
		p := <-updates
		if p.Etag == "" || len(p.Errors) != 0 || len(p.Upsert) != LibraryFirstBatch+1 || p.Upsert[0].ID != 99 ||
			!reflect.DeepEqual(p.Upsert[LibraryFirstBatch], first.Preview[0]) || !reflect.DeepEqual(<-late, p) {
			t.Fatalf("incorrect final patch of %d movies, errors %v", len(p.Upsert), p.Errors)
		}
		c.Radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, libraryPrefix(), tail)
		})
		l.Load(t.Context())
		if len(updates) != 0 {
			t.Fatal("ordinary refresh previewed or changed the same list")
		}
	})
}

func TestLibraryColdNativePreview(t *testing.T) {
	for _, tc := range []struct {
		local, remote media.Kind
		count         int
		drop          bool
	}{
		{media.Movie, media.TV, LibraryFirstBatch + 1, false},
		{media.TV, media.Movie, 1, true},
	} {
		t.Run(string(tc.local), func(t *testing.T) {
			a, _, dir := nativeLibraryApp(t)
			if tc.remote == media.TV {
				a.clients.Sonarr = arr.NewSonarr("http://sonarr", "k")
			} else {
				a.clients.Radarr = arr.NewRadarr("http://radarr", "k")
			}
			titles := []importer.Title{{Kind: tc.remote, Title: "Managed by Arr", TmdbID: 2}, {Kind: tc.local, Title: "No ID"}}
			for i := 1; i <= tc.count; i++ {
				titles = append(titles, importer.Title{Kind: tc.local, Title: fmt.Sprint("Local ", i), TmdbID: i})
			}
			first := titles[2]
			file := importer.FileRecord{TitleKey: first.Key(), Path: filepath.Join(dir, "video.mkv"), Size: 5, Season: 1, Episodes: []int{1}}
			if err := a.Native.Store().Adopt(titles, []importer.FileRecord{file}); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				r, w := io.Pipe()
				defer w.Close()
				remote := a.C().Arr(tc.remote)
				remote.HTTP.Transport = libraryStream{r}
				l := a.Library
				_, _, updates, cancel := l.Subscribe()
				defer cancel()
				go l.Load(t.Context())
				synctest.Wait()
				snap, _, late, stop := l.Subscribe()
				defer stop()
				if len(updates) != 1 || len(late) != 1 || snap.Etag != "" || len(snap.Items) != 0 {
					t.Fatal("wanted a native preview while Arr was stalled")
				}
				p := <-updates
				if len(p.Preview) != min(tc.count, LibraryFirstBatch) || p.Etag != "" || !reflect.DeepEqual(p, <-late) {
					t.Fatalf("unexpected native preview of %d titles", len(p.Preview))
				}
				for _, it := range p.Preview {
					if it.Kind != tc.local || it.Source != "roarr" || it.ID == 0 {
						t.Fatalf("wrong native title: %+v", it)
					}
				}
				row := p.Preview[0]
				if _, ok := l.Find(row.Key); ok || row.ID != 1 || row.Have != 1 || row.Total != 1 || row.SizeOnDisk != 5 {
					t.Fatalf("invalid or prematurely indexed preview: %+v", row)
				}

				if _, err := a.Native.Store().UpdateTitle(first.Key(), func(x *importer.Title) { x.Unmonitored = true }); err != nil {
					t.Fatal(err)
				}
				fmt.Fprint(w, libraryPrefix(), ",")
				synctest.Wait()
				if len(updates) != 0 {
					t.Fatal("Arr replaced the native preview before the list finished")
				}
				want := tc.count
				if tc.drop {
					w.CloseWithError(io.ErrUnexpectedEOF)
				} else {
					fmt.Fprint(w, `{"id":99}]`)
					w.Close()
					want += LibraryFirstBatch + 1
				}
				synctest.Wait()
				if len(updates) != 1 {
					t.Fatalf("wanted one final patch, got %d updates", len(updates))
				}
				final := <-updates
				if final.Etag == "" || len(final.Upsert) != want || (final.Errors[remote.Service] != "") != tc.drop || !reflect.DeepEqual(final, <-late) {
					t.Fatalf("final patch of %d rows, errors %v", len(final.Upsert), final.Errors)
				}
				if it, ok := l.Find(row.Key); !ok || it.Monitored || it.Have != 0 || it.SizeOnDisk != 0 {
					t.Fatalf("final title missed the edit or kept the absent file: %+v", it)
				}
			})
		})
	}
}

func TestLibraryColdPreviewLeavesWithNativeMode(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	if err := a.Native.Store().PutTitle(importer.Title{Kind: media.Movie, TmdbID: 1, Title: "Native"}); err != nil {
		t.Fatal(err)
	}
	a.Settings.Subscribe(a.rebuild)
	if _, err := a.Settings.Update(func(s *config.Settings) {
		s.Sonarr = config.Service{URL: "http://sonarr", APIKey: "k"}
	}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer w.Close()
		a.C().Sonarr.HTTP.Transport = libraryStream{r}
		l := a.Library
		_, _, updates, stop := l.Subscribe()
		defer stop()
		go l.Load(t.Context())
		synctest.Wait()
		if len(updates) != 1 || len((<-updates).Preview) != 1 {
			t.Fatal("missing native movie preview")
		}
		if _, err := a.Settings.Update(func(s *config.Settings) { s.Import.Mode = "arr" }); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		_, _, late, cancel := l.Subscribe()
		defer cancel()
		if len(updates) != 1 || !reflect.DeepEqual((<-updates).Preview, []LibraryItem{}) || len(late) != 0 {
			t.Error("native preview remained visible after disabling native imports")
		}
		fmt.Fprint(w, libraryPrefix(), `,{"id":99}]`)
		w.Close()
		synctest.Wait()
		if len(updates) != 0 || len(late) != 0 {
			t.Error("old load published after the mode change")
		}
	})
}

func TestLibraryColdNativePreviewWithdrawnOnDiscovery(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	if err := a.Native.Store().PutTitle(importer.Title{Kind: media.Movie, TmdbID: 1, Title: "Native"}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		c := a.C()
		c.Sonarr = arr.NewSonarr("http://sonarr", "k")
		release := make(chan struct{})
		c.Sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			<-release
			fmt.Fprint(w, libraryPrefix(), `,{"id":99}]`)
		})
		l := a.Library
		_, _, updates, stop := l.Subscribe()
		defer stop()
		go l.Load(t.Context())
		synctest.Wait()
		if len(updates) != 1 || len((<-updates).Preview) != 1 {
			t.Fatal("missing native preview")
		}
		a.publishDiscovered(c, &Clients{Sonarr: c.Sonarr, Radarr: arr.NewRadarr("http://radarr", "k")})
		close(release)
		synctest.Wait()
		snap, _, late, cancel := l.Subscribe()
		defer cancel()
		if len(updates) != 1 || !reflect.DeepEqual((<-updates).Preview, []LibraryItem{}) || len(late) != 0 || snap.Etag != "" {
			t.Fatal("old preview or final list survived Radarr discovery")
		}
	})
}

func TestLibraryFailedStreamWithdrawsPreviewWhileOtherSideLoads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Clients{Sonarr: arr.NewSonarr("http://sonarr", "k"), Radarr: arr.NewRadarr("http://radarr", "k")}
		shows, sonarr := io.Pipe()
		movies, radarr := io.Pipe()
		defer sonarr.Close()
		defer radarr.Close()
		c.Sonarr.HTTP.Transport = libraryStream{shows}
		c.Radarr.HTTP.Transport = libraryStream{movies}
		l := newLibrary(testApp(t, c))
		_, _, updates, cancel := l.Subscribe()
		defer cancel()
		go l.Load(t.Context())
		fmt.Fprint(sonarr, libraryPrefix(), ",")
		synctest.Wait()
		if len(updates) != 1 || len((<-updates).Preview) != LibraryFirstBatch {
			t.Fatal("missing early Sonarr preview")
		}
		sonarr.CloseWithError(io.ErrUnexpectedEOF)
		synctest.Wait()
		snap, _, late, stop := l.Subscribe()
		defer stop()
		if len(updates) != 1 || !reflect.DeepEqual((<-updates).Preview, []LibraryItem{}) ||
			snap.Etag != "" || len(snap.Items) != 0 || len(late) != 0 {
			t.Fatal("failed Sonarr preview remained visible or reached a snapshot")
		}

		fmt.Fprint(radarr, libraryPrefix(), ",")
		synctest.Wait()
		if len(updates) != 1 || len((<-updates).Preview) != LibraryFirstBatch {
			t.Fatal("the failed stream blocked Radarr's preview")
		}
		fmt.Fprint(radarr, `{"id":99}]`)
		radarr.Close()
		synctest.Wait()
		p := <-updates
		if len(p.Upsert) != LibraryFirstBatch+1 || p.Errors["sonarr"] == "" || p.Errors["radarr"] != "" {
			t.Fatalf("final patch has %d rows, errors %v", len(p.Upsert), p.Errors)
		}
		if _, ok := l.Find("tv:1"); ok {
			t.Fatal("partial Sonarr rows became authoritative")
		}
	})
}

func TestLibraryColdPreviewFollowsSourceChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Clients{Sonarr: arr.NewSonarr("http://sonarr", "k"), Radarr: arr.NewRadarr("http://radarr", "k")}
		l := newLibrary(testApp(t, c))
		release := make(chan struct{})
		c.Sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			<-release
			fmt.Fprint(w, libraryPrefix(), `,{"id":99}]`)
		})
		c.Radarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[{"id":5,"tmdbId":42}]`)
		})
		go l.Load(t.Context())
		synctest.Wait()

		snap, last, updates, cancel := l.Subscribe()
		defer cancel()
		if snap.Etag != "" || len(snap.Items) != 0 || last.Etag != "" || len(updates) != 1 {
			t.Fatal("expected only a preview before Sonarr answered")
		}
		preview := (<-updates).Preview
		if len(preview) != 1 || preview[0].Key != "movie:5" || preview[0].Source != c.librarySource(media.Movie) {
			t.Fatalf("wrong Radarr preview: %+v", preview)
		}
		if _, ok := l.FindTmdbMovie(42); ok {
			t.Fatal("preview reached the authoritative index")
		}
		l.changeSources(c, &Clients{Sonarr: c.Sonarr, Radarr: arr.NewRadarr("http://new", "k")})
		if len(updates) != 1 || !reflect.DeepEqual((<-updates).Preview, []LibraryItem{}) {
			t.Fatal("stale preview was not withdrawn")
		}
		close(release)
		synctest.Wait()
		snap, _, late, stop := l.Subscribe()
		defer stop()
		if snap.Etag != "" || len(updates) != 0 || len(late) != 0 {
			t.Fatal("the old load published after a source change")
		}
	})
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

func TestLibraryPreviewReplacesFailedStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Clients{Sonarr: arr.NewSonarr("http://sonarr", "k"), Radarr: arr.NewRadarr("http://radarr", "k")}
		shows, sonarr := io.Pipe()
		movies, radarr := io.Pipe()
		defer sonarr.Close()
		defer radarr.Close()
		c.Sonarr.HTTP.Transport = libraryStream{shows}
		c.Radarr.HTTP.Transport = libraryStream{movies}
		l := newLibrary(testApp(t, c))
		_, _, updates, cancel := l.Subscribe()
		defer cancel()
		go l.Load(t.Context())

		fmt.Fprint(sonarr, libraryPrefix(), ",")
		synctest.Wait()
		if got := len(updates); got != 1 {
			t.Fatalf("wanted one Sonarr preview, got %d", got)
		}
		<-updates

		fmt.Fprint(radarr, libraryPrefix(), ",")
		synctest.Wait()
		sonarr.CloseWithError(io.ErrUnexpectedEOF)
		synctest.Wait()

		withdrawn := <-updates
		if withdrawn.Preview == nil || len(withdrawn.Preview) != 0 {
			t.Fatal("wanted withdrawal of the failed Sonarr preview")
		}
		select {
		case next := <-updates:
			if len(next.Preview) != LibraryFirstBatch || next.Preview[0].Kind != media.Movie {
				t.Fatalf("wrong replacement preview of %d items", len(next.Preview))
			}
		default:
			t.Error("shelf is blank although the still-pending Radarr stream already decoded 64 movies")
		}
	})
}
