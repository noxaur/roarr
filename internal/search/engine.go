// Package search fans a request out to every Prowlarr indexer in parallel
// and hands results back the moment each indexer answers.
//
// Prowlarr rate-limits each indexer (one request at a time, ~2s apart), so
// firing every query at once only builds an invisible queue inside Prowlarr.
// Instead roarr keeps its own queue per indexer and orders it: the exact
// scope the user is looking at first, then the show-wide query, then
// prefetching of other seasons. Results are cached per (indexer, query) and
// identical queries share one upstream call, so a page that opens warms the
// cache for whatever the user clicks next.
package search

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
)

// Priority orders queries waiting for the same indexer (lower runs first).
type Priority int

const (
	PSelection Priority = iota // new selection while a show is already open
	PFocus                     // initial scope
	PPack                      // season fallback for exact episode searches
	PShow                      // show-wide context (complete packs, broad hits)
	PPrefetch                  // seasons the user may click next
	PFeed                      // RSS sync: never ahead of anything a person waits for
)

type Request struct {
	Kind    media.Kind
	Title   string   // canonical title
	Aliases []string // alternate / scene titles (anime romaji, etc.)
	Year    int
	TvdbID  int
	TmdbID  int
	ImdbID  string
	Anime   bool

	RetryErrors     bool
	Broad           bool     // title/id-level query (complete packs, movies)
	BroadPriority   Priority // priority of the broad query
	Seasons         []int    // focus seasons
	PromoteSeasons  bool     // the open show already streams regular seasons
	PrefetchSeasons []int    // other seasons, fetched in the background
	Episodes        []EpQuery
}

// EpQuery is an episode-level query.
type EpQuery struct {
	Season, Episode, Absolute int
}

// Batch is one indexer answering one query.
type Batch struct {
	IndexerID int                `json:"indexerId"`
	Indexer   string             `json:"indexer"`
	Label     string             `json:"label"`
	MS        int                `json:"ms"`
	Cached    bool               `json:"cached"`
	Error     string             `json:"error,omitempty"`
	Results   []arr.SearchResult `json:"-"`
}

// IndexerPlan tells the client which indexers will be queried.
type IndexerPlan struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Queries  int    `json:"queries"`
	Disabled string `json:"disabled,omitempty"`
}

type Engine struct {
	Prowlarr *arr.Prowlarr
	Timeout  time.Duration // hard per-query budget
	TTL      time.Duration // result cache lifetime

	ctx    context.Context
	cancel context.CancelFunc

	mu        sync.Mutex
	cache     map[string]*entry
	queues    map[int]*queue
	ixAt      time.Time
	ix        []arr.Indexer
	disabled  map[int]time.Time
	ixRefresh *ixRefresh // in flight, shared by every caller
}

type ixRefresh struct {
	done     chan struct{}
	ix       []arr.Indexer
	disabled map[int]time.Time
	err      error
}

type entry struct {
	j       job
	done    chan struct{}
	at      time.Time
	results []arr.SearchResult
	err     error
	ms      int
	waiters [PFeed + 1]int // active callers by priority, guarded by Engine.mu
	boosts  [PPack + 1]int // only affect ordering while somebody wants the result
}

func (en *entry) priority() Priority {
	priority := PFeed + 1
	for p, n := range en.waiters {
		if n > 0 {
			priority = Priority(p)
			break
		}
	}
	if priority <= PFeed {
		for p, n := range en.boosts {
			if n > 0 {
				return min(priority, Priority(p))
			}
		}
	}
	return priority
}

type queue struct {
	pending []*entry
	wake    chan struct{}
}

// errTTL is how long a failed query is remembered before it is retried.
const errTTL = 90 * time.Second

// ixTTL is how long the indexer list is used before it is refreshed.
const ixTTL = 3 * time.Minute

// NewEngine returns an engine with defaults.
func NewEngine(p *arr.Prowlarr) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{Prowlarr: p, Timeout: 30 * time.Second, TTL: 20 * time.Minute, ctx: ctx, cancel: cancel,
		cache: map[string]*entry{}, queues: map[int]*queue{}}
}

// Close stops the per-indexer workers.
func (e *Engine) Close() { e.cancel() }

// Indexers returns enabled indexers and the ones Prowlarr has disabled for
// now. A list older than ixTTL is still returned at once and refreshed in the
// background, so only the first search ever waits for Prowlarr here.
func (e *Engine) Indexers(ctx context.Context) ([]arr.Indexer, map[int]time.Time, error) {
	e.mu.Lock()
	if err := e.ctx.Err(); err != nil {
		e.mu.Unlock()
		return nil, nil, err
	}
	ix, dis, r := e.ix, e.disabled, e.ixRefresh
	if r == nil && (ix == nil || time.Since(e.ixAt) >= ixTTL) {
		r = &ixRefresh{done: make(chan struct{})}
		e.ixRefresh = r
		go e.refreshIndexers(r)
	}
	e.mu.Unlock()
	if ix != nil {
		return ix, dis, nil
	}
	select {
	case <-r.done:
		return r.ix, r.disabled, r.err
	case <-e.ctx.Done():
		return nil, nil, e.ctx.Err()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func (e *Engine) refreshIndexers(r *ixRefresh) {
	ctx, cancel := context.WithTimeout(e.ctx, e.Timeout)
	defer cancel()
	var dis map[int]time.Time
	var disErr error
	disDone := make(chan struct{})
	go func() {
		dis, disErr = e.Prowlarr.DisabledIndexers(ctx)
		close(disDone)
	}()
	all, err := e.Prowlarr.AllIndexers(ctx)
	if err != nil {
		cancel()
	}
	<-disDone
	on := []arr.Indexer{} // nil means not loaded yet
	for _, i := range all {
		if i.Enable {
			on = append(on, i)
		}
	}
	sort.Slice(on, func(a, b int) bool {
		return on[a].Priority < on[b].Priority || on[a].Priority == on[b].Priority && on[a].ID < on[b].ID
	})

	e.mu.Lock()
	if err == nil && disErr != nil {
		// Keep what was known rather than treating every indexer as healthy.
		slog.Debug("indexer status lookup failed", "err", disErr)
		dis = map[int]time.Time{}
		for id, until := range e.disabled {
			if until.After(time.Now()) {
				dis[id] = until
			}
		}
	}
	if err == nil {
		e.ix, e.disabled, e.ixAt = on, dis, time.Now()
		r.ix, r.disabled = on, dis
	}
	r.err = err
	e.ixRefresh = nil
	e.mu.Unlock()
	close(r.done)
}

type job struct {
	ix      arr.Indexer
	q       arr.Query
	label   string
	prio    Priority
	promote bool
}

// plan builds the per-indexer queries for a request.
func (e *Engine) plan(req Request, indexers []arr.Indexer) []job {
	var jobs []job
	cats := req.Kind.Categories()
	for _, ix := range indexers {
		if !ix.Carries(cats) {
			continue
		}
		switch req.Kind {
		case media.Movie:
			q := arr.Query{IndexerID: ix.ID, Type: "movie", Categories: cats, Limit: limit(ix)}
			switch {
			case req.ImdbID != "" && ix.MovieParam("imdbId"):
				q.Term = fmt.Sprintf("{ImdbId:%s}", req.ImdbID)
			case req.TmdbID != 0 && ix.MovieParam("tmdbId"):
				q.Term = fmt.Sprintf("{TmdbId:%d}", req.TmdbID)
			default:
				q.Type = "search"
				q.Term = cleanQuery(req.Title)
				if req.Year > 0 {
					q.Term += " " + fmt.Sprint(req.Year)
				}
			}
			jobs = append(jobs, job{ix: ix, q: q, label: "movie", prio: PFocus})
		case media.TV:
			jobs = append(jobs, tvJobs(req, ix, cats)...)
		}
	}
	return jobs
}

// tvJobs builds one indexer's queries for a show.
func tvJobs(req Request, ix arr.Indexer, cats []int) []job {
	var jobs []job
	if req.Anime {
		cats = append(cats[:len(cats):len(cats)], 5070)
	}
	byID := ""
	switch {
	case req.TvdbID != 0 && ix.TVParam("tvdbId"):
		byID = fmt.Sprintf("{TvdbId:%d}", req.TvdbID)
	case req.ImdbID != "" && ix.TVParam("imdbId"):
		byID = fmt.Sprintf("{ImdbId:%s}", req.ImdbID)
	}
	titles := []string{req.Title}
	if req.Anime {
		// Fansub trackers name things by romaji title; query the first
		// distinct alias as well.
		for _, a := range req.Aliases {
			if !strings.EqualFold(cleanQuery(a), cleanQuery(req.Title)) {
				titles = append(titles, a)
				break
			}
		}
	}
	add := func(typ, term, label string, p Priority) *job {
		q := arr.Query{IndexerID: ix.ID, Type: typ, Term: term, Categories: cats, Limit: limit(ix)}
		jobs = append(jobs, job{ix: ix, q: q, label: label, prio: p})
		return &jobs[len(jobs)-1]
	}
	tvType := "tvsearch"
	if !ix.SupportsTV() {
		tvType = "search"
	}
	base := byID
	if base == "" {
		base = cleanQuery(req.Title) + " "
	}
	focus := PFocus
	if req.PromoteSeasons {
		focus = PSelection
	}
	for _, ep := range req.Episodes {
		if req.Anime && ep.Absolute > 0 && byID == "" {
			for _, t := range titles {
				add("search", fmt.Sprintf("%s %02d", cleanQuery(t), ep.Absolute), fmt.Sprintf("#%d", ep.Absolute), focus)
			}
			continue
		}
		add(tvType, fmt.Sprintf("%s{Season:%02d}{Episode:%02d}", base, ep.Season, ep.Episode), fmt.Sprintf("S%02dE%02d", ep.Season, ep.Episode), focus)
	}
	seasonJobs := func(seasons []int, p Priority) {
		for _, s := range seasons {
			if req.Anime && byID == "" {
				continue // anime trackers rarely tag seasons; the broad query covers it
			}
			j := add(tvType, fmt.Sprintf("%s{Season:%02d}", base, s), fmt.Sprintf("S%02d", s), p)
			j.promote = req.PromoteSeasons && s > 0
		}
	}
	// A season already queued by prefetch wins a FIFO tie with a new episode.
	if len(req.Episodes) > 0 {
		seasonJobs(req.Seasons, PPack)
	} else {
		seasonJobs(req.Seasons, focus)
	}
	if req.Broad {
		if byID != "" {
			add(tvType, byID, "show", req.BroadPriority)
		}
		if byID == "" || req.Anime {
			for _, t := range titles {
				add("search", cleanQuery(t), "show", req.BroadPriority)
			}
		}
	}
	seasonJobs(req.PrefetchSeasons, PPrefetch)
	return jobs
}

func limit(ix arr.Indexer) int {
	if ix.Capabilities.LimitsMax > 0 && ix.Capabilities.LimitsMax < 100 {
		return ix.Capabilities.LimitsMax
	}
	return 100
}

// cleanQuery strips characters trackers choke on ("Frieren: Beyond" -> "Frieren Beyond").
func cleanQuery(s string) string {
	r := strings.NewReplacer(":", " ", "'", "", "’", "", ",", " ", "!", "", "?", "", "&", "and", "(", " ", ")", " ", ".", " ")
	return strings.Join(strings.Fields(r.Replace(s)), " ")
}

// Run executes the request and calls emit for every batch as soon as it is
// known. Calls to emit are serial and finish before Run returns. Cancellation
// stops waiting for indexers, which can still fill the cache.
func (e *Engine) Run(ctx context.Context, req Request, onPlan func([]IndexerPlan), emit func(Batch)) error {
	indexers, disabled, err := e.Indexers(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(indexers, func(ix arr.Indexer) bool { return ix.Carries(req.Kind.Categories()) }) {
		return fmt.Errorf("no Prowlarr indexer carries %s releases (Newznab categories %v)", req.Kind, req.Kind.Categories())
	}
	jobs := e.plan(req, indexers)
	now := time.Now()
	counts := map[int]int{}
	if err := e.ctx.Err(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}

	// Register the whole plan before a worker can choose its first job.
	type result struct {
		batch   Batch
		promote bool
	}
	results := make(chan result, len(jobs))
	pending := 0
	e.mu.Lock()
	for i := range jobs {
		j := &jobs[i]
		if disabled[j.ix.ID].After(now) {
			continue
		}
		en, cached := e.lookup(j, req.RetryErrors)
		if en == nil {
			continue
		}
		if !j.promote {
			counts[j.ix.ID]++
		}
		pending++
		if cached {
			results <- result{batch: en.batch(j, true)}
			continue
		}
		waiters := &en.waiters[j.prio]
		if j.promote {
			waiters = &en.boosts[j.prio]
		}
		*waiters++
		go func() {
			var b Batch
			select {
			case <-en.done:
				if !j.promote {
					b = en.batch(j, false)
				}
			case <-ctx.Done():
			case <-e.ctx.Done():
			}
			e.mu.Lock()
			*waiters--
			e.mu.Unlock()
			results <- result{batch: b, promote: j.promote}
		}()
	}
	e.mu.Unlock()

	// Once the browser sees the plan it can promote any of its queued seasons.
	var plans []IndexerPlan
	for _, ix := range indexers {
		p := IndexerPlan{ID: ix.ID, Name: ix.Name, Queries: counts[ix.ID]}
		if until := disabled[ix.ID]; until.After(now) {
			p.Disabled = "disabled by Prowlarr until " + until.Local().Format("15:04")
		}
		if p.Queries > 0 || p.Disabled != "" {
			plans = append(plans, p)
		}
	}
	if onPlan != nil {
		onPlan(plans)
	}

	for range pending {
		r := <-results
		if !r.promote && ctx.Err() == nil && e.ctx.Err() == nil {
			emit(r.batch)
		}
	}
	return e.ctx.Err()
}

// The caller holds e.mu. A promotion shares the original stream's delivery,
// unless an episode request needs to refresh an expired season result.
func (e *Engine) lookup(j *job, retryErrors bool) (*entry, bool) {
	key := j.q.Key()
	en := e.cache[key]
	if en != nil {
		if !isClosed(en.done) {
			return en, false
		}
		age := time.Since(en.at)
		if age <= e.TTL && (en.err == nil || !retryErrors && age <= errTTL) {
			if j.promote {
				return nil, false
			}
			return en, true
		}
	}
	if j.promote {
		// RSS invalidation detaches even unsent entries from the cache.
		if q := e.queues[j.ix.ID]; q != nil {
			for _, pending := range q.pending {
				if pending.j.q.Key() == key {
					return pending, false
				}
			}
		}
		if j.prio != PPack {
			return nil, false
		}
		j.promote = false
	}
	en = &entry{j: *j, done: make(chan struct{})}
	e.cache[key] = en
	e.enqueue(en)
	return en, false
}

func (en *entry) batch(j *job, cached bool) Batch {
	b := Batch{IndexerID: j.ix.ID, Indexer: j.ix.Name, Label: j.label, Cached: cached, Results: en.results}
	if !cached {
		b.MS = en.ms
	}
	if en.err != nil {
		b.Error = en.err.Error()
	}
	return b
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// enqueue adds an entry to its indexer's queue; e.mu must be held.
func (e *Engine) enqueue(en *entry) {
	id := en.j.ix.ID
	q, ok := e.queues[id]
	if !ok {
		q = &queue{wake: make(chan struct{}, 1)}
		e.queues[id] = q
		go e.worker(q)
	}
	q.pending = append(q.pending, en)
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// next pops the most urgent entry; e.mu must be held.
func (q *queue) next() *entry {
	best := -1
	var priority Priority
	for i, en := range q.pending {
		if p := en.priority(); best < 0 || p < priority {
			best, priority = i, p
		}
	}
	if best < 0 {
		return nil
	}
	en := q.pending[best]
	q.pending = slices.Delete(q.pending, best, best+1)
	return en
}

// worker runs one indexer's queries one at a time, most urgent first.
func (e *Engine) worker(q *queue) {
	for e.ctx.Err() == nil {
		e.mu.Lock()
		en := q.next()
		if en != nil && en.priority() > PFeed {
			// Forget may have replaced the abandoned entry under the same key.
			if key := en.j.q.Key(); e.cache[key] == en {
				delete(e.cache, key)
			}
			close(en.done) // release any promotion after the last real waiter left
			e.mu.Unlock()
			continue
		}
		e.mu.Unlock()
		if en == nil {
			select {
			case <-q.wake:
				continue
			case <-e.ctx.Done():
				return
			}
		}
		e.run(en)
	}
}

func (e *Engine) run(en *entry) {
	ctx, cancel := context.WithTimeout(e.ctx, e.Timeout)
	defer cancel()
	start := time.Now()
	res, err := e.Prowlarr.Search(ctx, en.j.q)
	e.mu.Lock()
	en.ms = int(time.Since(start).Milliseconds())
	en.results, en.err, en.at = res, err, time.Now()
	e.mu.Unlock()
	if err != nil {
		slog.Debug("indexer query failed", "indexer", en.j.ix.Name, "query", en.j.q.Term, "err", err)
	}
	close(en.done)
}

// Feed fetches every indexer's newest releases of a kind: the query
// without a search term, which Torznab indexers answer
// with their RSS feed. Feed queries wait behind every other query and are
// never cached, since each poll must see what is new.
func (e *Engine) Feed(ctx context.Context, kind media.Kind) ([]Batch, error) {
	indexers, disabled, err := e.Indexers(ctx)
	if err != nil {
		return nil, err
	}
	cats := kind.Categories()
	var ens []*entry
	now := time.Now()
	e.mu.Lock()
	for _, ix := range indexers {
		if disabled[ix.ID].After(now) || !ix.Carries(cats) {
			continue
		}
		en := &entry{j: job{ix: ix, q: arr.Query{IndexerID: ix.ID, Type: "search", Categories: cats, Limit: limit(ix)}, label: "feed"},
			done: make(chan struct{})}
		en.waiters[PFeed]++
		e.enqueue(en)
		ens = append(ens, en)
	}
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		for _, en := range ens {
			en.waiters[PFeed]--
		}
		e.mu.Unlock()
	}()
	// When ctx ends, the feeds that came in are returned with its error: a
	// stuck indexer does not hide the others.
	var out []Batch
	for _, en := range ens {
		if err == nil {
			select {
			case <-en.done:
			case <-ctx.Done():
				err = ctx.Err()
			case <-e.ctx.Done():
				err = e.ctx.Err()
			}
		}
		if !isClosed(en.done) {
			continue
		}
		out = append(out, en.batch(&en.j, false))
	}
	return out, err
}

// Forget drops the cached answers of one indexer, so the next search asks
// it again. RSS sync calls it when the indexer published something new.
// Queries still queued or running are detached too, since they may have
// been sent before the new release was there; their waiters still get
// them.
func (e *Engine) Forget(indexerID int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, en := range e.cache {
		if en.j.ix.ID == indexerID {
			delete(e.cache, k)
		}
	}
}

// Sweep drops expired cache entries. Call periodically.
func (e *Engine) Sweep() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, en := range e.cache {
		if isClosed(en.done) && time.Since(en.at) > e.TTL {
			delete(e.cache, k)
		}
	}
}
