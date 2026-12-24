package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// AutoRequest asks roarr to choose and grab releases on its own.
type AutoRequest struct {
	Kind       media.Kind `json:"kind"`
	SeriesID   int        `json:"seriesId"`
	TvdbID     int        `json:"tvdbId"`
	TmdbID     int        `json:"tmdbId"`
	EpisodeIDs []int      `json:"episodeIds"`         // empty = every missing aired episode
	Seasons    []int      `json:"seasons"`            // alternative to EpisodeIDs
	MovieTmdb  []int      `json:"movies"`             // one or more movies (collections)
	ArtistID   int        `json:"artistId,omitempty"` // music, audiobooks: library id, or MBID for a creator not in it
	MBID       string     `json:"mbid,omitempty"`
	Albums     []int      `json:"albums,omitempty"` // empty = what is missing, else every studio album or own book
	// Upgrade grabs only releases at the quality cutoff (Prefs.AtCutoff):
	// the episodes or movie have a file, and anything less is no upgrade.
	Upgrade bool `json:"upgrade,omitempty"`
	// Monitored marks a search roarr starts on its own (missing, airing,
	// RSS, upgrade) for a native library title. Just before each grab it
	// keeps only what is still monitored: a delete or an unmonitor can land
	// while the search runs.
	Monitored bool `json:"-"`
}

// cutoff marks releases below the quality cutoff rejected for an upgrade
// search; other searches take them as they are.
func (a *App) cutoff(r AutoRequest, rels []Release) []Release {
	if !r.Upgrade {
		return rels
	}
	p := a.Settings.Get().Prefs
	out := make([]Release, len(rels))
	for i, rel := range rels {
		if !p.AtCutoff(rel.Info) {
			rel.Rejected = true
			rel.Reasons = append(rel.Reasons, "not an upgrade to the quality cutoff")
		}
		out[i] = rel
	}
	return out
}

// AutoResult reports the plan and what was grabbed.
type AutoResult struct {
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

// Auto searches, waits until the best plan is stable, and grabs it.
//
// It does not wait for the slowest indexer when it does not have to: once
// every wanted episode is covered and the plan has not changed for a short
// quiet period, the plan is taken. Slow indexers keep filling the cache.
func (a *App) Auto(ctx context.Context, r AutoRequest) (AutoResult, error) {
	switch r.Kind {
	case media.Movie:
		return a.autoMovies(ctx, r)
	case media.Music, media.Audiobook:
		return a.autoWorks(ctx, r)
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
	wanted := r.EpisodeIDs
	seasonSet := map[int]bool{}
	for _, s := range r.Seasons {
		seasonSet[s] = true
	}
	if len(wanted) == 0 {
		for _, s := range d.Seasons {
			if s.Number == 0 || (len(seasonSet) > 0 && !seasonSet[s.Number]) {
				continue
			}
			for _, e := range s.Episodes {
				if e.Aired && !e.HasFile && !e.Queued {
					wanted = append(wanted, e.ID)
				}
			}
		}
	}
	if len(wanted) == 0 {
		return AutoResult{Message: "Nothing is missing."}, nil
	}
	sc := scopeFor(d, wanted)
	sess, waited, err := a.searchUntilStable(ctx, Target{Kind: media.TV, Series: d}, sc, func(rels []Release) any {
		return release.PlanEpisodes(wanted, options(a.cutoff(r, rels)))
	})
	if err != nil {
		return AutoResult{}, err
	}
	return sess.grabPlan(ctx, r.Kind, wanted, a.cutoff(r, sess.All()), waited, func(rel Release, ids []int) (GrabResult, error) {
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
	}), nil
}

func (a *App) autoMovies(ctx context.Context, r AutoRequest) (AutoResult, error) {
	var movies []*MovieDetail
	for _, id := range r.MovieTmdb {
		m, err := a.MovieByTmdb(ctx, id)
		if err != nil {
			return AutoResult{}, err
		}
		if m.queueErr != nil {
			return AutoResult{}, fmt.Errorf("%w: %w", errQueueUnknown, m.queueErr)
		}
		if (!m.HasFile || r.Upgrade) && !m.Queued {
			movies = append(movies, m)
		}
	}
	if len(movies) == 0 {
		return AutoResult{Message: "Nothing is missing."}, nil
	}
	sess, waited, err := a.searchUntilStable(ctx, Target{Kind: media.Movie, Movies: movies}, Scope{}, func(rels []Release) any {
		return pickMovies(len(movies), a.cutoff(r, rels))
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

func (a *App) autoWorks(ctx context.Context, r AutoRequest) (AutoResult, error) {
	var d *ArtistDetail
	var err error
	if r.ArtistID > 0 {
		d, err = a.Artist(ctx, r.Kind, r.ArtistID)
	} else {
		d, err = a.ArtistByMBID(ctx, r.Kind, r.MBID)
	}
	if err != nil {
		return AutoResult{}, err
	}
	wanted := missingAlbums(d)
	if len(r.Albums) > 0 {
		wanted = nil
		for _, al := range d.Albums {
			// An album named on disk is one to get again: the page offers it
			// only when ticked.
			if slices.Contains(r.Albums, al.ID) && !al.Queued {
				wanted = append(wanted, al.ID)
			}
		}
	}
	if len(wanted) == 0 {
		return AutoResult{Message: "Nothing is missing."}, nil
	}
	sess, waited, err := a.searchUntilStable(ctx, Target{Kind: r.Kind, Artist: d}, Scope{Albums: wanted}, func(rels []Release) any {
		return release.PlanEpisodes(wanted, options(rels))
	})
	if err != nil {
		return AutoResult{}, err
	}
	return sess.grabPlan(ctx, r.Kind, wanted, sess.All(), waited, func(rel Release, ids []int) (GrabResult, error) {
		g := GrabRequest{Kind: r.Kind, MBID: d.MBID, AlbumIDs: ids, Release: rel}
		if d.InLibrary {
			g.ArtistID = d.ID
		}
		return a.Grab(ctx, g)
	}), nil
}

var errUnmonitored = errors.New("selection is no longer monitored")

// Replan only failed items. A pack may split into singles or vice versa.
func (s *Session) grabPlan(ctx context.Context, kind media.Kind, wanted []int, rels []Release, waited int, grab func(Release, []int) (GrabResult, error)) AutoResult {
	res := AutoResult{Waited: waited}
	byKey := make(map[string]int, len(rels))
	for i, rel := range rels {
		byKey[rel.Key] = i
	}
	settled := make(map[int]bool)
	for round := 0; round < 4 && len(wanted) > 0; round++ {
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
			for i, opt := range opts {
				if slices.ContainsFunc(opt.Covers, func(id int) bool { return settled[id] }) {
					opts[i].Rejected = true
				}
			}
			plan = release.PlanEpisodes(wanted, opts)
		}
		res.Missing = append(res.Missing, plan.Missing...)
		wanted = nil
		for _, p := range plan.Picks {
			i := byKey[p.Key]
			if ctx.Err() != nil {
				res.Missing = append(res.Missing, p.Fills...)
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
				wanted = append(wanted, p.Fills...)
			} else {
				// A replacement pack also downloads its extras. Keep it
				// away from successful and uncertain submissions.
				for _, id := range p.Fills {
					settled[id] = true
				}
				if !gr.OK {
					res.Missing = append(res.Missing, p.Fills...)
				}
			}
		}
	}
	res.Missing = append(res.Missing, wanted...)
	if len(res.Missing) > 0 {
		s.mu.Lock()
		res.IndexerErrors = len(s.indexerErrors)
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
	ok := 0
	reason := ""
	for _, g := range r.Grabs {
		if g.Result.OK {
			ok++
		} else if reason == "" {
			reason = g.Error
			if len(g.Result.Rejections) > 0 {
				reason = g.Result.Rejections[0]
			} else if reason == "" {
				reason = g.Result.Message
			}
		}
	}
	if ok == 0 && reason != "" {
		return "Nothing grabbed: " + reason
	}
	msg := fmt.Sprintf("Grabbed %d release(s) in %d attempt(s)", ok, len(r.Grabs))
	if len(r.Missing) > 0 {
		msg += fmt.Sprintf("; nothing suitable for %d item(s)", len(r.Missing))
	}
	return msg + "."
}

func options(rels []Release) []release.Option {
	out := make([]release.Option, 0, len(rels))
	for _, r := range rels {
		out = append(out, release.Option{Key: r.Key, Score: r.Score, Rejected: r.Rejected, Covers: r.Covers})
	}
	return out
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

// searchUntilStable runs a search and returns early once decide() has
// returned the same answer for a quiet period after every fast indexer
// answered. decide must return a comparable summary of the decision.
func (a *App) searchUntilStable(ctx context.Context, t Target, sc Scope, decide func([]Release) any) (*Session, int, error) {
	const (
		minWait = 2500 * time.Millisecond
		quiet   = 2 * time.Second
	)
	start := time.Now()
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu        sync.Mutex
		last      any
		changedAt = time.Now()
		live      = newSession()
	)
	done := make(chan error, 1)
	go func() {
		_, err := a.Search(sctx, t, sc, func(ev SearchEvent) {
			if ev.Type != "batch" {
				return
			}
			if ev.Batch != nil && ev.Batch.Error != "" {
				live.mu.Lock()
				if live.indexerErrors == nil {
					live.indexerErrors = map[int]bool{}
				}
				live.indexerErrors[ev.Batch.IndexerID] = true
				live.mu.Unlock()
			}
			for _, r := range ev.Releases {
				live.merge(r)
			}
			d := decide(live.All())
			mu.Lock()
			if !reflect.DeepEqual(d, last) {
				last, changedAt = d, time.Now()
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
			if err != nil && !errors.Is(err, context.Canceled) {
				return nil, 0, err
			}
			return live, int(time.Since(start).Milliseconds()), nil
		case <-tick.C:
			mu.Lock()
			stable := last != nil && time.Since(start) > minWait && time.Since(changedAt) > quiet && complete(last)
			mu.Unlock()
			if stable {
				cancel()
				<-done
				slog.Info("auto: plan stable, not waiting for slow indexers", "waited", time.Since(start).Round(time.Millisecond))
				return live, int(time.Since(start).Milliseconds()), nil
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
