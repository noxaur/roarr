package search

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
)

// fakeProwlarr serves two indexers and records the order of search terms
// per indexer. A gated indexer waits for a token before answering.
type fakeProwlarr struct {
	mu    sync.Mutex
	order map[string][]string
	calls int
	fail  bool
	gate  map[string]chan struct{}

	ixCalls, statusCalls int
	ixGate               chan struct{} // the indexer list waits for it when set
	noIndexers           bool          // the indexer list is empty
	status               string        // body of /indexerstatus, "[]" when empty
	statusFail           bool
}

func (f *fakeProwlarr) listCalls() (indexers, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ixCalls, f.statusCalls
}

func (f *fakeProwlarr) ran(ix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.order[ix])
}

func (f *fakeProwlarr) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w.Result(), nil
}

func (f *fakeProwlarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/indexer":
		f.mu.Lock()
		f.ixCalls++
		gate := f.ixGate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		if f.noIndexers {
			w.Write([]byte(`[]`))
			return
		}
		caps := `{"tvSearchParams":["q","season","ep","tvdbId"],"movieSearchParams":["q","imdbId"],"categories":[{"id":5000},{"id":2000}]}`
		w.Write([]byte(`[{"id":1,"name":"one","enable":true,"capabilities":` + caps + `},{"id":2,"name":"two","enable":true,"capabilities":` + caps + `}]`))
	case "/api/v1/indexerstatus":
		f.mu.Lock()
		f.statusCalls++
		body, fail := f.status, f.statusFail
		f.mu.Unlock()
		if fail {
			http.Error(w, "boom", 500)
			return
		}
		if body == "" {
			body = `[]`
		}
		w.Write([]byte(body))
	case "/api/v1/search":
		ix := r.URL.Query().Get("indexerIds")
		term := r.URL.Query().Get("query")
		f.mu.Lock()
		f.order[ix] = append(f.order[ix], term)
		f.calls++
		fail := f.fail
		f.mu.Unlock()
		if g := f.gate[ix]; g != nil {
			<-g
		}
		if fail {
			http.Error(w, "boom", 500)
			return
		}
		json.NewEncoder(w).Encode([]arr.SearchResult{{Title: "Show.S01E01.1080p.WEB.H264-GRP", IndexerID: 1, Indexer: "x"}})
	default:
		http.NotFound(w, r)
	}
}

func newTestEngine(t testing.TB, f *fakeProwlarr) *Engine {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	e := NewEngine(arr.NewProwlarr(srv.URL, "k"))
	t.Cleanup(e.Close)
	for _, g := range f.gate {
		t.Cleanup(func() { close(g) })
	}
	return e
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// queuedWaiters reports how many requests wait for a query queued on
// indexer 1, or -1 when it is not queued.
func queuedWaiters(e *Engine, term string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	if q := e.queues[1]; q != nil {
		for _, en := range q.pending {
			if en.j.q.Term == term {
				return waiterCount(en)
			}
		}
	}
	return -1
}

const (
	s01 = "{TvdbId:1}{Season:01}"
	s02 = "{TvdbId:1}{Season:02}"
	s03 = "{TvdbId:1}{Season:03}"
)

func seasonReq(n int) Request {
	return Request{Kind: media.TV, Title: "Show", TvdbID: 1, Seasons: []int{n}}
}

// busyEngine returns an engine whose indexer 1 is held on the season 3 query
// until the gate gets a token.
func busyEngine(t *testing.T) (*Engine, *fakeProwlarr) {
	f := &fakeProwlarr{order: map[string][]string{}, gate: map[string]chan struct{}{"1": make(chan struct{}, 8)}}
	e := newTestEngine(t, f)
	go e.Run(context.Background(), seasonReq(3), nil, func(Batch) {})
	waitFor(t, "indexer 1 to be busy", func() bool { return len(f.ran("1")) == 1 })
	return e, f
}

func TestAbandonedFocusQueryIsDropped(t *testing.T) {
	e, f := busyEngine(t)
	bg := context.Background()

	ctx, cancel := context.WithCancel(bg)
	go e.Run(ctx, seasonReq(1), nil, func(Batch) {})
	waitFor(t, "season 1 to queue", func() bool { return queuedWaiters(e, s01) == 1 })
	cancel()
	waitFor(t, "season 1 to lose its waiter", func() bool { return queuedWaiters(e, s01) == 0 })

	for i := 0; i < 3; i++ {
		f.gate["1"] <- struct{}{}
	}
	e.Run(bg, seasonReq(2), nil, func(Batch) {})
	if got, want := f.ran("1"), []string{s03, s02}; !slices.Equal(got, want) {
		t.Fatalf("indexer 1 ran %v, want %v", got, want)
	}

	// Asking for the dropped query again runs it fresh.
	var again Batch
	e.Run(bg, seasonReq(1), nil, func(b Batch) {
		if b.IndexerID == 1 {
			again = b
		}
	})
	if got, want := f.ran("1"), []string{s03, s02, s01}; !slices.Equal(got, want) {
		t.Fatalf("indexer 1 ran %v, want %v", got, want)
	}
	if again.Error != "" || again.Cached || len(again.Results) != 1 {
		t.Fatalf("re-requested season 1 = %+v, want a fresh answer", again)
	}
}

func TestQueryWithRemainingWaiterRuns(t *testing.T) {
	e, f := busyEngine(t)
	bg := context.Background()

	ctx, cancel := context.WithCancel(bg)
	go e.Run(ctx, seasonReq(1), nil, func(Batch) {})
	waitFor(t, "season 1 to queue", func() bool { return queuedWaiters(e, s01) == 1 })
	done := make(chan struct{})
	go func() {
		e.Run(bg, seasonReq(1), nil, func(Batch) {})
		close(done)
	}()
	waitFor(t, "second waiter", func() bool { return queuedWaiters(e, s01) == 2 })
	cancel()
	waitFor(t, "first waiter to leave", func() bool { return queuedWaiters(e, s01) == 1 })

	f.gate["1"] <- struct{}{}
	f.gate["1"] <- struct{}{}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("season 1 never ran for its remaining waiter")
	}
	if got, want := f.ran("1"), []string{s03, s01}; !slices.Equal(got, want) {
		t.Fatalf("indexer 1 ran %v, want %v", got, want)
	}
}

// The in-memory transport lets synctest wait for the queue to settle
// while one indexer is blocked.
func gatedEngine(t *testing.T, id string) (*Engine, *fakeProwlarr, func()) {
	gate := make(chan struct{})
	f := &fakeProwlarr{order: map[string][]string{}, gate: map[string]chan struct{}{id: gate}}
	p := arr.NewProwlarr("http://prowlarr", "k")
	p.HTTP.Transport = f
	e := NewEngine(p)
	unblock := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(e.Close)
	t.Cleanup(unblock)
	return e, f, unblock
}

func queueSearch(t *testing.T, e *Engine, ctx context.Context, req Request) {
	go func() {
		if err := e.Run(ctx, req, nil, func(Batch) {}); err != nil {
			t.Error(err)
		}
	}()
	synctest.Wait()
}

func TestFocusJumpsAheadOfPrefetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		ctx := t.Context()
		queueSearch(t, e, ctx, seasonReq(3))
		queueSearch(t, e, ctx, Request{Kind: media.TV, Title: "Show", TvdbID: 1, PrefetchSeasons: []int{1, 2}})
		queueSearch(t, e, ctx, Request{Kind: media.TV, Title: "Show", TvdbID: 1, Broad: true, BroadPriority: PShow})
		queueSearch(t, e, ctx, seasonReq(2))
		if n := queuedWaiters(e, s02); n != 2 {
			t.Errorf("season 2 has %d waiters, want a shared prefetch and focus", n)
		}
		queueSearch(t, e, ctx, seasonReq(5))
		unblock()
		synctest.Wait()
		want := []string{s03, s02, "{TvdbId:1}{Season:05}", "{TvdbId:1}", s01}
		if got := f.ran("1"); !slices.Equal(got, want) {
			t.Fatalf("indexer 1 ran %v, want %v", got, want)
		}
	})
}

func TestStuckIndexerDoesNotBlockOthers(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}, gate: map[string]chan struct{}{"2": make(chan struct{})}}
	e := newTestEngine(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()
	got := make(chan Batch, 2)
	go e.Run(ctx, seasonReq(1), nil, func(b Batch) { got <- b })
	select {
	case b := <-got:
		if b.IndexerID != 1 || len(b.Results) != 1 {
			t.Fatalf("first batch = %+v, want indexer 1's results", b)
		}
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Fatalf("first results took %v with indexer 2 stuck", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("indexer 1 waited for stuck indexer 2")
	}
}

func TestCanceledRunWaitsForCallbackButNotStuckIndexer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "2")

		ctx, cancel := context.WithCancel(t.Context())
		release := make(chan struct{})
		done := make(chan struct{})
		var calls int
		go func() {
			defer close(done)
			if err := e.Run(ctx, seasonReq(1), nil, func(Batch) {
				calls++
				<-release
			}); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if calls != 1 {
			t.Errorf("got %d batches while indexer 2 was stuck, want 1", calls)
		}
		if isClosed(done) {
			t.Error("Run returned while the callback was blocked")
		}

		var got []Batch
		go func() {
			if err := e.Run(t.Context(), seasonReq(1), nil, func(b Batch) { got = append(got, b) }); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		if len(got) != 1 || got[0].IndexerID != 1 || !got[0].Cached {
			t.Errorf("immediate reconnect got %+v, want the fast cached batch", got)
		}
		close(release)
		synctest.Wait()
		if !isClosed(done) {
			t.Error("canceled Run waited for the stuck indexer")
		}
		unblock()
		synctest.Wait()
		if calls != 1 || len(got) != 2 || got[1].IndexerID != 2 || f.calls != 2 {
			t.Errorf("old stream got %d batches, reconnect got %+v, upstream calls = %d", calls, got, f.calls)
		}
	})
}

func TestCanceledRunDropsReadyBatches(t *testing.T) {
	e := newTestEngine(t, &fakeProwlarr{order: map[string][]string{}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := make(chan Batch, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := e.Run(ctx, seasonReq(1), nil, func(b Batch) {
			calls <- b
			<-ctx.Done()
		}); err != nil {
			t.Error(err)
		}
	}()
	waitFor(t, "both fetches to finish with the first callback blocked", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, en := range e.cache {
			if waiterCount(en) != 0 {
				return false
			}
		}
		return len(e.cache) == 2 && len(calls) == 1
	})
	cancel()
	<-done
	if len(calls) != 1 {
		t.Errorf("got %d batches, want only the one in progress at cancellation", len(calls))
	}
}

func TestColdIndexerListIsFetchedOnce(t *testing.T) {
	gate := make(chan struct{})
	f := &fakeProwlarr{order: map[string][]string{}, ixGate: gate}
	e := newTestEngine(t, f)
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)

	var wg sync.WaitGroup
	got := make([]int, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ix, _, _ := e.Indexers(context.Background())
			got[i] = len(ix)
		}()
	}
	// The status lookup does not wait for the indexer list.
	waitFor(t, "both lookups to start", func() bool {
		ix, st := f.listCalls()
		return ix == 1 && st == 1
	})
	release()
	wg.Wait()
	if ix, st := f.listCalls(); ix != 1 || st != 1 {
		t.Fatalf("%d indexer and %d status calls for 8 cold callers, want 1 each", ix, st)
	}
	for _, n := range got {
		if n != 2 {
			t.Fatalf("callers got %v indexers, want 2 each", got)
		}
	}
}

// expireIndexers makes the cached indexer list older than its TTL.
func expireIndexers(e *Engine) {
	e.mu.Lock()
	e.ixAt = time.Now().Add(-2 * ixTTL)
	e.mu.Unlock()
}

func indexersFresh(e *Engine) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return time.Since(e.ixAt) < ixTTL && e.ixRefresh == nil
}

func TestExpiredIndexerListIsServedWhileRefreshing(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}}
	e := newTestEngine(t, f)
	bg := context.Background()
	if _, _, err := e.Indexers(bg); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	f.mu.Lock()
	f.ixGate = gate
	f.mu.Unlock()
	expireIndexers(e)

	for i := 0; i < 2; i++ {
		done := make(chan int)
		go func() {
			ix, _, _ := e.Indexers(bg)
			done <- len(ix)
		}()
		select {
		case n := <-done:
			if n != 2 {
				t.Fatalf("stale list has %d indexers, want 2", n)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("an expired list waited for the slow refresh")
		}
	}
	waitFor(t, "the refresh to start", func() bool { ix, _ := f.listCalls(); return ix == 2 })
	release()
	waitFor(t, "the refresh to land", func() bool { return indexersFresh(e) })
	if ix, st := f.listCalls(); ix != 2 || st != 2 {
		t.Fatalf("%d indexer and %d status calls, want one refresh (2 each)", ix, st)
	}
}

func TestFailedStatusLookupKeepsDisabledSet(t *testing.T) {
	till := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	f := &fakeProwlarr{order: map[string][]string{}, status: `[{"indexerId":2,"disabledTill":"` + till + `"}]`}
	e := newTestEngine(t, f)
	bg := context.Background()
	if _, dis, _ := e.Indexers(bg); len(dis) != 1 || dis[2].IsZero() {
		t.Fatalf("disabled = %v, want indexer 2", dis)
	}

	f.mu.Lock()
	f.statusFail = true
	f.mu.Unlock()
	e.mu.Lock()
	e.disabled = map[int]time.Time{1: time.Now().Add(-time.Minute), 2: e.disabled[2]}
	e.mu.Unlock()
	expireIndexers(e)
	e.Indexers(bg)
	waitFor(t, "the refresh to land", func() bool { return indexersFresh(e) })

	// Indexer 2 stays disabled; indexer 1's ban ran out, so it is not kept.
	if _, dis, _ := e.Indexers(bg); len(dis) != 1 || dis[2].IsZero() {
		t.Fatalf("disabled after a failed status lookup = %v, want indexer 2", dis)
	}
}

// BenchmarkRunCached is the hot path of a repeat search: a warm indexer list
// and every query answered from the cache.
func BenchmarkRunCached(b *testing.B) {
	e := newTestEngine(b, &fakeProwlarr{order: map[string][]string{}})
	req := Request{Kind: media.TV, Title: "Show", TvdbID: 1, Broad: true, Seasons: []int{1}, PrefetchSeasons: []int{2, 3, 4, 5, 6}}
	run := func() { e.Run(context.Background(), req, nil, func(Batch) {}) }
	run()
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

func checkBatches(t *testing.T, e *Engine, req Request, cached, failed bool) {
	t.Helper()
	wantResults := 1
	if failed {
		wantResults = 0
	}
	var ids []int
	err := e.Run(t.Context(), req, nil, func(b Batch) {
		ids = append(ids, b.IndexerID)
		if b.Cached != cached || (b.Error != "") != failed || len(b.Results) != wantResults {
			t.Errorf("expected cached=%t failed=%t, got %+v", cached, failed, b)
		}
	})
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []int{1, 2}) {
		t.Fatalf("expected both indexers, got %v, err %v", ids, err)
	}
}

func TestIdenticalQueriesShareOneCall(t *testing.T) {
	e, f := busyEngine(t)
	req := seasonReq(1)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { e.Run(context.Background(), req, nil, func(Batch) {}) })
	}
	waitFor(t, "all callers to join", func() bool { return queuedWaiters(e, s01) == 5 })
	f.gate["1"] <- struct{}{}
	f.gate["1"] <- struct{}{}
	wg.Wait()
	checkBatches(t, e, req, true, false)
	for _, ix := range []string{"1", "2"} {
		got := slices.DeleteFunc(f.ran(ix), func(term string) bool { return term == s03 })
		if !slices.Equal(got, []string{s01}) {
			t.Fatalf("indexer %s: expected one season 1 query, got %v", ix, got)
		}
	}
}

func TestFailuresAreRememberedBriefly(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}, fail: true}
	e := newTestEngine(t, f)
	req := Request{Kind: media.Movie, Title: "Film", ImdbID: "tt1"}
	checkBatches(t, e, req, false, true)
	checkBatches(t, e, req, true, true)
	if f.calls != 2 {
		t.Fatalf("cached errors made %d upstream calls, want 2 total", f.calls)
	}
	f.mu.Lock()
	f.fail = false
	f.mu.Unlock()
	req.RetryErrors = true
	checkBatches(t, e, req, false, false)
	checkBatches(t, e, req, true, false)
	if f.calls != 4 {
		t.Fatalf("explicit retry should refresh only failures, got %d calls", f.calls)
	}
}

func TestEmptyIndexerListIsCached(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}, noIndexers: true}
	e := newTestEngine(t, f)
	for i := 0; i < 3; i++ {
		if ix, _, err := e.Indexers(context.Background()); err != nil || len(ix) != 0 {
			t.Fatalf("indexers %v, %v", ix, err)
		}
	}
	if ix, _ := f.listCalls(); ix != 1 {
		t.Fatalf("%d indexer list calls for three searches, want 1", ix)
	}
}

func TestFeedWaitsBehindSearchesAndIsNotCached(t *testing.T) {
	e, f := busyEngine(t)
	ctx := context.Background()
	feed := make(chan []Batch, 1)
	go func() {
		b, err := e.Feed(ctx, "tv")
		if err != nil {
			t.Error(err)
		}
		feed <- b
	}()
	waitFor(t, "the feed to be queued", func() bool { return queuedWaiters(e, "") == 1 })
	// A season the user clicks while the feed waits runs first.
	go e.Run(ctx, seasonReq(1), nil, func(Batch) {})
	waitFor(t, "the season query to be queued", func() bool { return queuedWaiters(e, s01) == 1 })
	f.gate["1"] <- struct{}{}
	f.gate["1"] <- struct{}{}
	f.gate["1"] <- struct{}{}
	b := <-feed
	if len(b) != 2 || len(b[0].Results) != 1 {
		t.Fatalf("feed batches: %+v", b)
	}
	if got := f.ran("1"); !slices.Equal(got, []string{s03, s01, ""}) {
		t.Fatalf("indexer 1 order: %q", got)
	}
	// A second poll asks again.
	f.gate["1"] <- struct{}{}
	if _, err := e.Feed(ctx, "tv"); err != nil {
		t.Fatal(err)
	}
	if got := f.ran("2"); len(slices.DeleteFunc(slices.Clone(got), func(s string) bool { return s != "" })) != 2 {
		t.Fatalf("indexer 2 must be asked for its feed on each poll: %q", got)
	}
}

func TestForgetDropsOneIndexersAnswers(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}}
	e := newTestEngine(t, f)
	ctx := context.Background()
	e.Run(ctx, seasonReq(1), nil, func(Batch) {})
	e.Forget(1)
	e.Run(ctx, seasonReq(1), nil, func(Batch) {})
	if len(f.ran("1")) != 2 || len(f.ran("2")) != 1 {
		t.Fatalf("after Forget(1): one=%q two=%q", f.ran("1"), f.ran("2"))
	}
}

func TestForgetDetachesQueriesInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		ctx := t.Context()
		queueSearch(t, e, ctx, seasonReq(3))
		queueSearch(t, e, ctx, seasonReq(1))
		if !slices.Equal(f.ran("1"), []string{s03}) || queuedWaiters(e, s01) != 1 {
			t.Fatal("expected season 3 in flight and season 1 queued")
		}
		e.Forget(1)
		queueSearch(t, e, ctx, seasonReq(3))
		queueSearch(t, e, ctx, seasonReq(1))
		unblock()
		synctest.Wait()
		if got := f.ran("1"); !slices.Equal(got, []string{s03, s01, s03, s01}) {
			t.Fatalf("indexer 1 calls: %v", got)
		}
		if got := f.ran("2"); !slices.Equal(got, []string{s03, s01}) {
			t.Fatalf("indexer 2 calls: %v", got)
		}
	})
}

func TestFeedReturnsWhatCameInWhenCut(t *testing.T) {
	e, _ := busyEngine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	b, err := e.Feed(ctx, "tv")
	if err == nil || len(b) != 1 || b[0].IndexerID != 2 {
		t.Fatalf("feed on cut: %+v %v", b, err)
	}
}

func TestRefocusDuringShowPrefetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		show := Request{Kind: media.TV, Title: "Show", TvdbID: 1, Broad: true, PrefetchSeasons: []int{1, 2, 3}}
		var plans []IndexerPlan
		batches := make(chan Batch, 12)
		start := func(ctx context.Context, req Request) {
			go func() {
				err := e.Run(ctx, req, func(p []IndexerPlan) { plans = append(plans, p...) }, func(b Batch) { batches <- b })
				if err != nil {
					t.Error(err)
				}
			}()
			synctest.Wait()
		}

		start(t.Context(), show)
		prev, cancel := context.WithCancel(t.Context())
		focus := seasonReq(2)
		focus.PromoteSeasons = true
		start(prev, focus)
		if n := queuedWaiters(e, s02); n != 2 {
			t.Fatalf("selected season has %d waiters, want show and focus", n)
		}
		cancel()
		synctest.Wait()
		if n := queuedWaiters(e, s02); n != 1 {
			t.Fatalf("previous season has %d waiters, want only show", n)
		}

		focus.Seasons = []int{3}
		focus.Episodes = []EpQuery{{Season: 3, Episode: 4}}
		start(t.Context(), focus)
		if len(batches) != 5 {
			t.Fatalf("fast indexer delivered %d batches while the other was stuck", len(batches))
		}
		unblock()
		synctest.Wait()
		if len(plans) != 4 || plans[0].Queries != 4 || plans[1].Queries != 4 || plans[2].Queries != 1 || plans[3].Queries != 1 || len(batches) != 10 {
			t.Fatalf("plans %+v, %d batches", plans, len(batches))
		}
		if got, want := f.ran("1"), []string{"{TvdbId:1}", s03 + "{Episode:04}", s03, s01, s02}; !slices.Equal(got, want) {
			t.Errorf("refocused indexer ran %v, want %v", got, want)
		}
		if got, want := f.ran("2"), []string{"{TvdbId:1}", s01, s02, s03, s03 + "{Episode:04}"}; !slices.Equal(got, want) {
			t.Errorf("fast indexer ran %v, want %v", got, want)
		}
	})
}

func TestSeasonPromotionOnlyJoinsPendingWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		show := Request{Kind: media.TV, Title: "Show", TvdbID: 1, Broad: true, PrefetchSeasons: []int{1, 2}}
		queueSearch(t, e, t.Context(), show)
		e.Forget(1)
		focus := seasonReq(2)
		focus.PromoteSeasons = true
		focus.Seasons = append(focus.Seasons, 3) // absent from the show plan
		go func() {
			err := e.Run(t.Context(), focus, func(p []IndexerPlan) {
				if len(p) != 0 {
					t.Errorf("promotions added queries: %+v", p)
				}
			}, func(b Batch) { t.Errorf("replayed a show batch: %+v", b) })
			if err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		unblock()
		synctest.Wait()
		if got, want := f.ran("1"), []string{"{TvdbId:1}", s02, s01}; !slices.Equal(got, want) {
			t.Errorf("promoted order %v, want %v", got, want)
		}
		if got, want := f.ran("2"), []string{"{TvdbId:1}", s01, s02}; !slices.Equal(got, want) {
			t.Errorf("cached order %v, want %v", got, want)
		}
	})
}

func TestShowPlanCanBePromotedBeforeCallbackReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		hold := make(chan struct{})
		show := Request{Kind: media.TV, TvdbID: 1, Broad: true, PrefetchSeasons: []int{1, 2}}
		go e.Run(t.Context(), show, func([]IndexerPlan) { <-hold }, func(Batch) {})
		synctest.Wait()
		focus := seasonReq(2)
		focus.PromoteSeasons = true
		queueSearch(t, e, t.Context(), focus)
		close(hold)
		unblock()
		synctest.Wait()
		if got, want := f.ran("1"), []string{"{TvdbId:1}", s02, s01}; !slices.Equal(got, want) {
			t.Fatalf("order %v, want %v", got, want)
		}
	})
}

func TestPromotionDoesNotOwnAnAbandonedQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		ctx, cancel := context.WithCancel(t.Context())
		queueSearch(t, e, ctx, Request{Kind: media.TV, TvdbID: 1, Broad: true, PrefetchSeasons: []int{1}})
		focus := seasonReq(1)
		focus.PromoteSeasons = true
		queueSearch(t, e, t.Context(), focus)
		cancel()
		synctest.Wait()
		unblock()
		synctest.Wait()
		if got := f.ran("1"); len(got) != 1 {
			t.Fatalf("abandoned queries ran: %v", got)
		}
	})
}

func TestEpisodeAfterFailedPrefetchRetriesExpiredSeason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		unblock()
		f.fail = true
		queueSearch(t, e, t.Context(), seasonReq(1))
		time.Sleep(errTTL + time.Second)
		f.fail = false
		req := seasonReq(1)
		req.Episodes = []EpQuery{{Season: 1, Episode: 1}}
		req.PromoteSeasons = true
		var got []Batch
		err := e.Run(t.Context(), req, func(p []IndexerPlan) {
			if len(p) != 2 || p[0].Queries != 2 || p[1].Queries != 2 {
				t.Errorf("retry plan %v", p)
			}
		}, func(b Batch) { got = append(got, b) })
		if err != nil || len(got) != 4 {
			t.Errorf("retry got %d batches, err %v", len(got), err)
		}
	})
}

func TestNewEpisodePrecedesQueuedAnimeAliases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		show := Request{Kind: media.TV, TvdbID: 1, Anime: true, BroadPriority: PFocus, Title: "Show", Aliases: []string{"Alias"}, Broad: true, PrefetchSeasons: []int{1}}
		queueSearch(t, e, t.Context(), show)
		focus := seasonReq(1)
		focus.Anime = true
		focus.PromoteSeasons = true
		focus.Episodes = []EpQuery{{Season: 1, Episode: 1}}
		queueSearch(t, e, t.Context(), focus)
		unblock()
		synctest.Wait()
		if got := f.ran("1"); len(got) != 5 || got[1] != s01+"{Episode:01}" {
			t.Fatalf("order %v", got)
		}
	})
}

func TestFocusFirstOnIdleIndexer(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}}
	e := newTestEngine(t, f)
	req := seasonReq(1)
	req.Episodes = []EpQuery{{Season: 1, Episode: 4}}
	req.Broad, req.BroadPriority = true, PShow
	req.PrefetchSeasons = []int{3, 2}
	if err := e.Run(t.Context(), req, nil, func(Batch) {}); err != nil {
		t.Fatal(err)
	}
	want := []string{s01 + "{Episode:04}", s01, "{TvdbId:1}", s03, s02}
	for _, id := range []string{"1", "2"} {
		if got := f.ran(id); !slices.Equal(got, want) {
			t.Errorf("idle indexer %s ran %v, want %v", id, got, want)
		}
	}
}

func TestCancelFocusRestoresPrefetchPriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, f, unblock := gatedEngine(t, "1")
		queueSearch(t, e, t.Context(), seasonReq(3))
		queueSearch(t, e, t.Context(), Request{Kind: media.TV, Title: "Show", TvdbID: 1, PrefetchSeasons: []int{2}})
		ctx, cancel := context.WithCancel(t.Context())
		queueSearch(t, e, ctx, seasonReq(2))
		cancel()
		synctest.Wait()
		queueSearch(t, e, t.Context(), seasonReq(1))
		unblock()
		synctest.Wait()
		if got := f.ran("1"); !slices.Equal(got, []string{s03, s01, s02}) {
			t.Fatalf("order after cancel %v", got)
		}
	})
}

func TestEngineClosedDuringPlan(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}}
	e := newTestEngine(t, f)
	e.Run(t.Context(), seasonReq(1), nil, func(Batch) {})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := e.Run(ctx, seasonReq(2), func([]IndexerPlan) { e.Close() }, func(Batch) { t.Error("response from closed engine") })
	if err != context.Canceled || ctx.Err() != nil {
		t.Fatalf("closed engine returned %v, caller %v", err, ctx.Err())
	}
	if _, err := e.Feed(ctx, media.TV); err != context.Canceled {
		t.Errorf("feed after close: %v", err)
	}
}

func TestEngineCloseReleasesSearchAndFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, _, _ := gatedEngine(t, "1")
		var runErr, feedErr error
		var ids []int
		var feed []Batch
		go func() {
			runErr = e.Run(t.Context(), seasonReq(1), nil, func(b Batch) { ids = append(ids, b.IndexerID) })
		}()
		synctest.Wait()
		go func() { feed, feedErr = e.Feed(t.Context(), media.TV) }()
		synctest.Wait()
		e.Close()
		synctest.Wait()
		if runErr != context.Canceled || !slices.Equal(ids, []int{2}) {
			t.Errorf("search on close returned %v, %v", ids, runErr)
		}
		if feedErr != context.Canceled || len(feed) != 1 || feed[0].IndexerID != 2 || len(feed[0].Results) != 1 {
			t.Errorf("feed on close returned %+v, %v", feed, feedErr)
		}
	})
}

func TestCachedBatchUsesCurrentIndexerName(t *testing.T) {
	e := newTestEngine(t, &fakeProwlarr{order: map[string][]string{}})
	checkBatches(t, e, seasonReq(1), false, false)
	e.mu.Lock()
	e.ix = slices.Clone(e.ix)
	e.ix[0].Name = "renamed"
	e.mu.Unlock()
	var got Batch
	err := e.Run(t.Context(), seasonReq(1), nil, func(b Batch) {
		if b.IndexerID == 1 {
			got = b
		}
	})
	if err != nil || !got.Cached || got.Indexer != "renamed" {
		t.Fatalf("batch after rename = %+v, %v", got, err)
	}
}

func TestCachedDisableTimeExpires(t *testing.T) {
	f := &fakeProwlarr{order: map[string][]string{}}
	e := newTestEngine(t, f)
	if _, _, err := e.Indexers(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	e.disabled = map[int]time.Time{1: time.Now().Add(-time.Second), 2: time.Now().Add(time.Minute)}
	e.mu.Unlock()
	var ids []int
	err := e.Run(t.Context(), seasonReq(1), func(plan []IndexerPlan) {
		if len(plan) != 2 || plan[0].Queries != 1 || plan[0].Disabled != "" || plan[1].Disabled == "" {
			t.Errorf("plan %v", plan)
		}
	}, func(b Batch) { ids = append(ids, b.IndexerID) })
	if err != nil || !slices.Equal(ids, []int{1}) {
		t.Errorf("batches %v: %v", ids, err)
	}
	feeds, err := e.Feed(t.Context(), media.TV)
	if err != nil || len(feeds) != 1 || feeds[0].IndexerID != 1 {
		t.Errorf("feeds %v: %v", feeds, err)
	}
}

func TestDrainedQueueReleasesResults(t *testing.T) {
	e := newTestEngine(t, &fakeProwlarr{order: map[string][]string{}})
	e.TTL = 0
	checkBatches(t, e, seasonReq(1), false, false)
	e.Sweep()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.cache) != 0 || len(e.queues) != 2 {
		t.Fatalf("after sweep: %d cached, %d queues", len(e.cache), len(e.queues))
	}
	for _, q := range e.queues {
		for _, item := range q.pending[:cap(q.pending)] {
			if item != nil {
				t.Fatal("drained queue retained an entry")
			}
		}
	}
}

func waiterCount(en *entry) int {
	total := 0
	for _, n := range en.waiters {
		total += n
	}
	for _, n := range en.boosts {
		total += n
	}
	return total
}
