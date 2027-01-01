package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// AutoRequest asks roarr to choose and grab releases on its own.
type AutoRequest struct {
	Kind        media.Kind `json:"kind"`
	SeriesID    int        `json:"seriesId"`
	TvdbID      int        `json:"tvdbId"`
	TmdbID      int        `json:"tmdbId"`
	EpisodeIDs  []int      `json:"episodeIds"`            // empty = aired gaps in regular seasons
	Seasons     []int      `json:"seasons"`               // alternative to EpisodeIDs
	MissingOnly bool       `json:"missingOnly,omitempty"` // use the monitored gaps counted on the library shelf
	MovieTmdb   []int      `json:"movies"`                // one or more movies (collections)
	// Upgrade grabs only releases at the quality cutoff (Prefs.AtCutoff):
	// the episodes or movie have a file, and anything less is no upgrade.
	Upgrade bool `json:"upgrade,omitempty"`
	// Monitored marks a search roarr starts on its own (missing, airing,
	// RSS, upgrade) for a native library title. Just before each grab it
	// keeps only what is still monitored: a delete or an unmonitor can land
	// while the search runs.
	Monitored bool `json:"-"`

	maxGrabTime time.Duration // how much search time interactive Get may reserve for grabs
}

// cutoff marks releases below the quality cutoff rejected for an upgrade
// search; other searches take them as they are.
func (a *App) cutoff(r AutoRequest, rels []Release) []Release {
	if !r.Upgrade {
		return rels
	}
	p := a.Settings.Get().Prefs
	for i := range rels {
		if !p.AtCutoff(rels[i].Info) {
			rels[i].Rejected = true
		}
	}
	return rels
}

// AutoResult reports the plan and what was grabbed.
type AutoResult struct {
	unanswered    bool
	IndexerErrors int        `json:"indexerErrors,omitempty"`
	Rejected      int        `json:"rejected,omitempty"`
	Grabs         []AutoGrab `json:"grabs"`
	Missing       []int      `json:"missing,omitempty"`
	Waited        int        `json:"waitedMs"`
	Message       string     `json:"message"`
}

// AutoGrab is one grabbed release.
type AutoGrab struct {
	Release string     `json:"release"`
	Fills   int        `json:"fills"`
	Result  GrabResult `json:"result"`
	Error   string     `json:"error,omitempty"`
}

// errQueueUnknown stops Auto from choosing what is missing while it cannot
// see what is already downloading: it would grab those titles again.
var errQueueUnknown = errors.New("the download queue could not be loaded, so nothing was grabbed")

const autoMinWait = 2500 * time.Millisecond

// Auto handles interactive Get. Background searches call runAuto directly
// so they can spend their full budget waiting for coverage.
func (a *App) Auto(ctx context.Context, r AutoRequest) (AutoResult, error) {
	if deadline, ok := ctx.Deadline(); ok {
		// Even a long list of singles must leave at least half the
		// budget after the initial wait for late coverage and packs.
		r.maxGrabTime = (time.Until(deadline) - autoMinWait) / 2
	}
	return a.runAuto(ctx, r)
}

func (a *App) runAuto(ctx context.Context, r AutoRequest) (AutoResult, error) {
	switch r.Kind {
	case media.Movie:
		movies, err := a.autoMovieTargets(ctx, r)
		if err != nil {
			return AutoResult{}, err
		}
		return a.autoMovies(ctx, r, movies)
	case media.TV:
	default:
		return AutoResult{}, fmt.Errorf("%w %q", ErrUnknownKind, r.Kind)
	}
	var d *SeriesDetail
	var err error
	if r.SeriesID != 0 {
		d, err = a.Series(ctx, r.SeriesID, true)
	} else {
		d, err = a.SeriesByTvdb(ctx, r.TvdbID, r.TmdbID)
	}
	if err != nil {
		return AutoResult{}, err
	}
	if d.queueErr != nil {
		return AutoResult{}, fmt.Errorf("%w: %w", errQueueUnknown, d.queueErr)
	}
	named := make(map[int]bool, len(r.EpisodeIDs))
	for _, id := range r.EpisodeIDs {
		named[id] = true
	}
	var wanted []int
	seasonSet := map[int]bool{}
	for _, s := range r.Seasons {
		seasonSet[s] = true
	}
	explicit := len(named) > 0
	for _, s := range d.Seasons {
		if !explicit && (s.Number == 0 && !r.MissingOnly || len(seasonSet) > 0 && !seasonSet[s.Number]) {
			continue
		}
		for _, e := range s.Episodes {
			if e.Queued || explicit && !named[e.ID] || r.MissingOnly && !e.Monitored {
				continue
			}
			// Explicit picks include upgrades and early RSS releases.
			if explicit && !r.MissingOnly || e.Aired && !e.HasFile {
				wanted = append(wanted, e.ID)
			}
		}
	}
	if len(wanted) == 0 {
		return AutoResult{Message: "Nothing is missing."}, nil
	}
	return a.autoEpisodes(ctx, r, d, wanted)
}

func (a *App) autoEpisodes(ctx context.Context, r AutoRequest, d *SeriesDetail, wanted []int) (AutoResult, error) {
	sc := scopeFor(d, wanted)
	// Preserve explicit selections already in the native queue. The
	// importer skips those files when assigning the remaining episodes.
	selected := wanted
	if len(r.EpisodeIDs) > 0 && !r.MissingOnly && a.Backend().Name() == "native" {
		selected = r.EpisodeIDs
	}
	allowed := release.WithinSelection(selected)
	if r.Monitored && a.Backend().Name() == "native" {
		// Background native jobs assign only the monitored files from a pack.
		allowed = showForMatching(d).SeasonSelection(wanted)
	}
	var opts []release.Option
	sess, waited, err := a.searchUntilStable(ctx, Target{Kind: media.TV, Series: d}, sc, r.maxGrabTime, func(s *Session) (any, int) {
		opts = a.episodeOptions(s, r.Upgrade, opts)
		for j := range opts {
			if !allowed(opts[j].Covers) {
				opts[j].Rejected = true
			}
		}
		plan := release.PlanEpisodes(wanted, opts)
		// A healthier copy can reorder picks without changing their fills.
		// Only compare in key order. grabPlan replans in rank order.
		slices.SortFunc(plan.Picks, func(a, b release.Pick) int { return strings.Compare(a.Key, b.Key) })
		return plan, len(plan.Picks)
	})
	if err != nil {
		return AutoResult{}, err
	}
	var queued []int
	for _, season := range d.Seasons {
		for _, e := range season.Episodes {
			if e.Queued {
				queued = append(queued, e.ID)
			}
		}
	}
	rels := a.cutoff(r, sess.All())
	for j := range rels {
		if !allowed(rels[j].Covers) {
			rels[j].Rejected = true
		}
	}
	return sess.grabPlan(ctx, r.Kind, wanted, rels, waited, func(rel Release, ids []int) (GrabResult, error) {
		if r.Monitored {
			ids = a.Native.stillMonitored(media.TV, d.ID, ids)
			if len(ids) == 0 {
				return GrabResult{}, errUnmonitored
			}
		}
		g := GrabRequest{Kind: media.TV, SeriesID: d.ID, TvdbID: d.TvdbID, TmdbID: d.TmdbID, EpisodeIDs: ids, Release: rel}
		if d.Synthetic {
			g.SeriesID = 0
		}
		gr, err := a.Grab(ctx, g)
		if gr.SeriesID != 0 && d.Synthetic {
			if nd, err := a.Series(ctx, gr.SeriesID, true); err == nil {
				d = nd
			}
		}
		return gr, err
	}, queued...), nil
}

// A library movie needs two parallel Radarr requests. Count both against
// the selection's limit and stop the other as soon as either fails.
type movieBatch struct {
	slots  chan struct{}
	cancel context.CancelCauseFunc
}

func movieRequest[T any](ctx context.Context, batch *movieBatch, get func() (T, error)) (T, error) {
	if batch == nil {
		return get()
	}
	select {
	case batch.slots <- struct{}{}:
		defer func() { <-batch.slots }()
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
	result, err := get()
	if err != nil {
		batch.cancel(err)
	}
	return result, err
}

func (a *App) autoMovieTargets(ctx context.Context, r AutoRequest) ([]*MovieDetail, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	batch := &movieBatch{slots: make(chan struct{}, 4), cancel: cancel}
	ids := make([]int, 0, len(r.MovieTmdb))
	seen := make(map[int]bool, len(r.MovieTmdb))
	for _, id := range r.MovieTmdb {
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	movies := make([]*MovieDetail, len(ids))
	var next atomic.Int64
	lookup := func() {
		for ctx.Err() == nil {
			i := int(next.Add(1)) - 1
			if i >= len(movies) {
				return
			}
			m, err := a.movieByTmdb(ctx, ids[i], false, batch)
			if err != nil {
				cancel(err)
				return
			}
			movies[i] = m
		}
	}
	var wg sync.WaitGroup
	for i := 1; i < min(cap(batch.slots), len(movies)); i++ {
		wg.Go(lookup)
	}
	lookup()
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(movies, func(m *MovieDetail) bool {
		return m.Queued || m.HasFile && !r.Upgrade
	}), nil
}

func (a *App) autoMovies(ctx context.Context, r AutoRequest, movies []*MovieDetail) (AutoResult, error) {
	if len(movies) == 0 {
		return AutoResult{Message: "Nothing is missing."}, nil
	}
	sess, waited, err := a.searchUntilStable(ctx, Target{Kind: media.Movie, Movies: movies}, Scope{}, r.maxGrabTime, func(s *Session) (any, int) {
		picks := a.liveMoviePicks(s, len(movies), r.Upgrade)
		return picks, len(picks.best)
	})
	if err != nil {
		return AutoResult{}, err
	}
	ids := make([]int, 0, len(movies))
	byID := make(map[int]*MovieDetail)
	for _, m := range movies {
		ids = append(ids, m.TmdbID)
		byID[m.TmdbID] = m
	}
	rels := a.cutoff(r, sess.All())
	return sess.grabPlan(ctx, r.Kind, ids, rels, waited, func(rel Release, _ []int) (GrabResult, error) {
		m := byID[rel.MovieID]
		if r.Monitored && len(a.Native.stillMonitored(media.Movie, m.ID, []int{m.ID})) == 0 {
			return GrabResult{}, errUnmonitored
		}
		return a.Grab(ctx, GrabRequest{Kind: media.Movie, MovieID: m.ID, TmdbID: m.TmdbID, Release: rel})
	}), nil
}

var errUnmonitored = errors.New("selection is no longer monitored")

// Replan only failed items. A pack may split into singles or vice versa.
func (s *Session) grabPlan(ctx context.Context, kind media.Kind, wanted []int, rels []Release, waited int, grab func(Release, []int) (GrabResult, error), queued ...int) AutoResult {
	res := AutoResult{Waited: waited}
	byKey := make(map[string]int, len(rels))
	for i, rel := range rels {
		byKey[rel.Key] = i
	}
	requested := set(wanted)
	blocked := set(queued)
	// A skipped overlap costs no attempt. Count actual submissions per
	// target so a split can still use its last safe alternative.
	attempts := make(map[int]int)
	for round := 0; len(wanted) > 0; round++ {
		var plan release.Plan
		if kind == media.Movie {
			best := pickMovies(len(wanted), rels).best
			for _, id := range wanted {
				if key, ok := best[id]; ok {
					plan.Picks = append(plan.Picks, release.Pick{Key: key, Fills: []int{id}})
				} else {
					plan.Missing = append(plan.Missing, id)
				}
			}
		} else {
			opts := options(rels)
			if round > 0 {
				for i, opt := range opts {
					if slices.ContainsFunc(opt.Covers, func(id int) bool { return blocked[id] }) {
						opts[i].Rejected = true
					}
				}
			}
			plan = release.PlanEpisodes(wanted, opts)
		}
		res.Missing = append(res.Missing, plan.Missing...)
		wanted = nil
		uncertain := map[int]bool{}
		for _, p := range plan.Picks {
			i := byKey[p.Key]
			if ctx.Err() != nil {
				res.Missing = append(res.Missing, p.Fills...)
				continue
			}
			// Keep the initial assignments, but recheck alternatives as
			// each submission settles, including within a split retry.
			if slices.ContainsFunc(rels[i].Covers, func(id int) bool { return uncertain[id] || round > 0 && blocked[id] }) {
				wanted = append(wanted, p.Fills...)
				continue
			}
			gr, err := grab(rels[i], p.Fills)
			rels[i].Rejected = true
			if errors.Is(err, errUnmonitored) {
				continue
			}
			ag := AutoGrab{Release: rels[i].Title, Fills: len(p.Fills), Result: gr}
			if err != nil {
				ag.Error = err.Error()
			}
			res.Grabs = append(res.Grabs, ag)
			if gr.Retryable {
				for _, id := range p.Fills {
					attempts[id]++
					if attempts[id] < 4 {
						wanted = append(wanted, id)
					} else {
						res.Missing = append(res.Missing, id)
					}
				}
			} else {
				for _, id := range p.Fills {
					blocked[id] = true
				}
				for _, id := range rels[i].Covers {
					if err != nil || gr.Unconfirmed {
						uncertain[id], blocked[id] = true, true
					} else if gr.OK && !requested[id] {
						// Avoid sharing extras between packs. A requested
						// episode only counts if it was actually assigned.
						blocked[id] = true
					}
				}
				if !gr.OK && !gr.Unconfirmed {
					res.Missing = append(res.Missing, p.Fills...)
				}
			}
		}
	}
	if len(res.Missing) > 0 {
		s.mu.Lock()
		res.IndexerErrors = len(s.indexerErrors)
		res.unanswered = !s.answered && len(res.Grabs) == 0
		s.mu.Unlock()
		if len(res.Grabs) == 0 {
			missing := make(map[int]bool, len(res.Missing))
			for _, id := range res.Missing {
				missing[id] = true
			}
			for _, r := range rels {
				if r.Rejected && r.Match && (missing[r.MovieID] || slices.ContainsFunc(r.Covers, func(id int) bool { return missing[id] })) {
					res.Rejected++
				}
			}
		}
	}
	res.Message = summarize(res)
	return res
}

// moviePicks is the movie decision: the best release for each movie that has
// one, and how many movies were asked for.
type moviePicks struct {
	wanted int
	best   map[int]string
}

// While waiting, only the winning keys matter. A merge can replace a
// release in place, so reconsider the current rows on every batch.
func (a *App) liveMoviePicks(s *Session, wanted int, upgrade bool) moviePicks {
	var prefs release.Prefs
	if upgrade {
		prefs = a.Settings.Get().Prefs
	}
	best := make(map[int]string, wanted)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.seen {
		if r.Rejected || r.MovieID == 0 || r.Score <= 0 || upgrade && !prefs.AtCutoff(r.Info) {
			continue
		}
		if key, ok := best[r.MovieID]; !ok || r.ranksBefore(s.seen[key]) {
			best[r.MovieID] = r.Key
		}
	}
	return moviePicks{wanted: wanted, best: best}
}

func pickMovies(wanted int, rels []Release) moviePicks {
	p := moviePicks{wanted: wanted, best: map[int]string{}}
	score := map[int]float64{}
	for _, rel := range rels {
		if rel.Rejected || rel.MovieID == 0 {
			continue
		}
		if rel.Score > score[rel.MovieID] {
			p.best[rel.MovieID], score[rel.MovieID] = rel.Key, rel.Score
		}
	}
	return p
}

// episodeLevel reports whether *arr rejections are about the episodes rather
// than the release, so trying another release would be declined as well.
func episodeLevel(rej []string) bool {
	for _, r := range rej {
		l := strings.ToLower(r)
		for _, k := range []string{"cutoff", "not an upgrade", "already in queue", "already imported", "not monitored", "episode is not wanted", "movie is not wanted"} {
			if strings.Contains(l, k) {
				return true
			}
		}
	}
	return false
}

func summarize(r AutoResult) string {
	if len(r.Grabs) == 0 && len(r.Missing) > 0 {
		switch {
		case r.Rejected == 1:
			return "1 matching release was rejected."
		case r.Rejected > 1:
			return fmt.Sprintf("%d matching releases were rejected.", r.Rejected)
		case r.IndexerErrors == 1:
			return "No automatic pick. 1 indexer reported an error."
		case r.IndexerErrors > 1:
			return fmt.Sprintf("No automatic pick. %d indexers reported errors.", r.IndexerErrors)
		default:
			return "No suitable release found for this selection."
		}
	}
	ok, pending := 0, 0
	reason := ""
	var warnings []string
	for _, g := range r.Grabs {
		w := g.Result.Warning
		switch {
		case g.Result.Unconfirmed:
			pending++
			w = g.Result.Message
		case g.Result.OK:
			ok++
		case reason == "":
			reason = g.Error
			if len(g.Result.Rejections) > 0 {
				reason = g.Result.Rejections[0]
			} else if reason == "" {
				reason = g.Result.Message
			}
		}
		if w != "" && !slices.Contains(warnings, w) {
			warnings = append(warnings, w)
		}
	}
	var msg string
	if ok == 0 && pending == 0 && reason != "" {
		msg = "Nothing grabbed: " + reason
	} else {
		if ok > 0 || pending == 0 {
			msg = fmt.Sprintf("Grabbed %d release(s) in %d attempt(s). ", ok, len(r.Grabs))
		}
		if pending > 0 {
			msg += fmt.Sprintf("%d unconfirmed. ", pending)
		}
		if len(r.Missing) > 0 {
			msg += fmt.Sprintf("Nothing suitable for %d item(s).", len(r.Missing))
		}
		msg = strings.TrimSpace(msg)
	}
	for _, w := range warnings {
		if !strings.Contains(msg, w) {
			msg += " " + w
		}
	}
	return msg
}

func (r *Release) option() release.Option {
	return release.Option{Key: r.Key, Score: r.Score, Rejected: r.Rejected, Covers: r.Covers}
}

func options(rels []Release) []release.Option {
	out := make([]release.Option, len(rels))
	for i := range rels {
		out[i] = rels[i].option()
	}
	return out
}

// While Auto waits, copy only what the planner reads, in the same order
// as the final grab.
func (a *App) episodeOptions(s *Session, upgrade bool, dst []release.Option) []release.Option {
	var prefs release.Prefs
	if upgrade {
		prefs = a.Settings.Get().Prefs
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ranked := make([]*Release, 0, len(s.seen))
	for _, r := range s.seen {
		ranked = append(ranked, r)
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].ranksBefore(ranked[j]) })

	dst = slices.Grow(dst[:0], len(ranked))
	for _, r := range ranked {
		opt := r.option()
		if upgrade && !prefs.AtCutoff(r.Info) {
			opt.Rejected = true
		}
		dst = append(dst, opt)
	}
	return dst
}

// scopeFor queries seasons for wanted episodes (and episodes when few).
func scopeFor(d *SeriesDetail, wanted []int) Scope {
	want := map[int]bool{}
	for _, id := range wanted {
		want[id] = true
	}
	sc := Scope{}
	seasons := map[int]bool{}
	total := 0
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			if s.Number > 0 {
				total++
			}
			if want[e.ID] {
				seasons[s.Number] = true
			}
		}
	}
	for s := range seasons {
		sc.Seasons = append(sc.Seasons, s)
	}
	if len(wanted) <= 3 {
		sc.Episodes = wanted
	}
	if len(seasons) > 1 || len(wanted) > total/2 {
		sc.Show = true
	}
	return sc
}

// searchUntilStable waits for a complete, quiet plan or search exhaustion.
// Near the caller's deadline, take a partial plan too. decide returns
// the plan and the number of releases it would submit.
func (a *App) searchUntilStable(ctx context.Context, t Target, sc Scope, maxGrabTime time.Duration, decide func(*Session) (any, int)) (*Session, int, error) {
	const quiet = 2 * time.Second
	start := time.Now()
	deadline, _ := ctx.Deadline()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu        sync.Mutex
		last      any
		reserve   time.Duration
		changedAt = time.Now()
		live      = newSession()
	)
	done := make(chan error, 1)
	go func() {
		_, err := a.search(sctx, t, sc, live, func(ev SearchEvent) {
			if ev.Batch == nil {
				return
			}
			live.mu.Lock()
			if ev.Batch.Error == "" {
				live.answered = true
			} else {
				if live.indexerErrors == nil {
					live.indexerErrors = map[int]bool{}
				}
				live.indexerErrors[ev.Batch.IndexerID] = true
			}
			live.mu.Unlock()
			d, picks := decide(live)
			mu.Lock()
			if !reflect.DeepEqual(d, last) {
				last, changedAt = d, time.Now()
				// Pushes and their history checks run one at a time.
				reserve = min(maxGrabTime, time.Duration(picks)*(2*time.Second+grabConfirmWait))
			}
			mu.Unlock()
		})
		done <- err
	}()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				return nil, 0, err
			}
			return live, int(time.Since(start).Milliseconds()), nil
		case <-tick.C:
			mu.Lock()
			stable := last != nil && time.Since(start) > autoMinWait && time.Since(changedAt) > quiet && complete(last)
			due := reserve > 0 && time.Until(deadline) <= reserve
			mu.Unlock()
			if stable || due {
				tick.Stop()
				cancel()
				slog.Info("auto: stopped waiting for slow indexers", "stable", stable, "waited", time.Since(start).Round(time.Millisecond))
			}
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
}

// complete reports whether a decision covers everything it was asked for.
func complete(d any) bool {
	switch v := d.(type) {
	case release.Plan:
		return len(v.Picks) > 0 && len(v.Missing) == 0
	case moviePicks:
		return len(v.best) == v.wanted
	}
	return false
}
