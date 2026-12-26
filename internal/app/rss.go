package app

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// rssLoop reads every indexer's feed of new releases every RSSMinutes and
// gets those that a monitored native title misses. A release is noticed
// minutes after an indexer has it, whatever its air date says, and the
// cost is one query per indexer per poll however large the library is.
// The searches by air date (airLoop) and the periodic missing search stay:
// RSS sees only what is new, so they catch what a feed missed while
// roarr was down or what an indexer never puts in its feed.
func (n *Native) rssLoop(ctx context.Context) {
	start := time.Now()
	var last time.Time
	st := &rssState{seen: map[string]time.Time{}, tries: map[string]int{}}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		im := n.app.Settings.Get().Import
		if im.RSSMinutes <= 0 || !im.Native() || time.Since(start) < 2*time.Minute || time.Since(last) < time.Duration(im.RSSMinutes)*time.Minute {
			continue
		}
		last = time.Now()
		n.rssSync(ctx, st)
	}
}

// rssState is what RSS sync remembers between polls: when each feed item
// was first seen, and how often its search ran without getting what it
// wanted.
type rssState struct {
	seen  map[string]time.Time
	tries map[string]int
}

// rssTries is how many polls search again for an item whose search got
// nothing (an indexer was down, a grab failed). A release that the
// preferences reject would otherwise be searched for on every poll.
const rssTries = 3

// rssSeenFor is how long a feed item is remembered. Feeds hold the last
// hundred or so releases, which on a busy indexer is a few hours.
const rssSeenFor = 3 * 24 * time.Hour

// rssSync polls the feeds once and searches for the titles they show new
// releases of. It searches instead of grabbing the feed item, so the pick
// is the same one Get makes: scores, blocklist, packs and every indexer's
// copy of the release. The indexers that published something are asked
// again, not answered from the cache.
func (n *Native) rssSync(ctx context.Context, st *rssState) {
	a := n.app
	eng := a.C().Search
	if eng == nil {
		return
	}
	now := time.Now()
	seen := st.seen
	for k, at := range seen {
		if now.Sub(at) > rssSeenFor {
			delete(seen, k)
			delete(st.tries, k)
		}
	}
	var fresh []arr.SearchResult
	for _, kind := range media.Kinds {
		if !a.nativeLib(kind) {
			continue
		}
		fctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		batches, err := eng.Feed(fctx, kind)
		cancel()
		if err != nil {
			slog.Warn("rss sync: not every feed was read", "kind", kind, "read", len(batches), "err", err)
		}
		for _, b := range batches {
			if b.Error != "" {
				slog.Debug("rss sync: feed failed", "indexer", b.Indexer, "err", b.Error)
			}
			for _, r := range b.Results {
				key := rssKey(r)
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = now
				fresh = append(fresh, r)
			}
		}
	}
	if len(fresh) == 0 {
		return
	}
	found, retry := n.rssMatch(ctx, fresh)
	slog.Info("rss sync", "new", len(fresh), "titles", len(found))
	// An item that could not start its search yet stays new, so the next
	// poll tries it again.
	defer func() {
		for _, r := range retry {
			delete(seen, rssKey(r))
		}
	}()
	for _, f := range found {
		if ctx.Err() != nil {
			return
		}
		for _, id := range f.indexers {
			eng.Forget(id)
		}
		if !n.claimSearch(f.title.Key()) {
			retry = append(retry, f.items...)
			continue
		}
		// Searches take minutes: what the title wants is read again before
		// each one (unmonitored, grabbed, deleted meanwhile), and once more
		// after the last, to retry what is still wanted.
		wants := func(upgrade bool) (AutoRequest, bool) {
			cur, _ := n.rssMatch(ctx, f.items)
			for _, c := range cur {
				for _, r := range c.reqs {
					if c.title.Key() == f.title.Key() && r.Upgrade == upgrade {
						return r, true
					}
				}
			}
			return AutoRequest{}, false
		}
		for _, upgrade := range []bool{false, true} {
			if req, ok := wants(upgrade); ok {
				tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				a.logAuto(tctx, f.title, req)
				cancel()
			}
		}
		_, miss := wants(false)
		_, up := wants(true)
		if miss || up {
			for _, r := range f.items {
				if k := rssKey(r); st.tries[k] < rssTries {
					st.tries[k]++
					retry = append(retry, r)
				}
			}
		}
		n.releaseSearch(f.title.Key())
		select {
		case <-ctx.Done():
			return
		case <-time.After(missingPause):
		}
	}
}

// rssKey names a feed item per indexer: two indexers can share a GUID (a
// magnet link), and each must have its cached answers dropped.
func rssKey(r arr.SearchResult) string {
	id := r.GUID
	if id == "" {
		id = r.DownloadURL + "|" + r.Title
	}
	return strconv.Itoa(r.IndexerID) + "|" + id
}

// rssItem is a feed item and what its name says.
type rssItem struct {
	r    arr.SearchResult
	i    release.Info
	name string
	imdb string
}

func parseRSSItem(r arr.SearchResult) rssItem {
	i := release.Parse(r.Title)
	p := rssItem{r: r, i: i, name: release.Normalize(i.Title)}
	if r.ImdbID != 0 {
		p.imdb = "tt" + pad7(r.ImdbID)
	}
	return p
}

// rssFind is a title that new feed items are wanted for: the searches to
// run and the indexers whose cached answers are stale.
type rssFind struct {
	title    importer.Title
	reqs     []AutoRequest
	indexers []int
	items    []arr.SearchResult // the feed items behind reqs
}

// rssMatch finds the monitored native titles that feed items bring
// something for: an episode or movie that is missing, or one whose file is
// below the quality cutoff when the item is at it. A show whose episode
// list does not know an episode an item names (a new episode TMDB added
// since the list was loaded) has its list loaded again first; an item that
// still names no known episode is returned in retry, for the next poll.
func (n *Native) rssMatch(ctx context.Context, items []arr.SearchResult) (out []rssFind, retry []arr.SearchResult) {
	a := n.app
	prefs := a.Settings.Get().Prefs
	ps := make([]rssItem, 0, len(items))
	for _, r := range items {
		ps = append(ps, parseRSSItem(r))
	}
	for _, t := range n.store.Titles() {
		if t.Unmonitored || NativeID(t) == 0 || !a.nativeLib(t.Kind) || ctx.Err() != nil {
			continue
		}
		matcher := rssMatcher{title: &t}
		var hits []rssItem
		for j := range ps {
			if matcher.matches(&ps[j]) {
				hits = append(hits, ps[j])
			}
		}
		if len(hits) == 0 {
			continue
		}
		f := rssFind{title: t}
		if t.Kind == media.Movie {
			miss, _, _ := a.missingRequest(ctx, t, false)
			up, _ := a.upgradeRequest(t)
			for _, h := range hits {
				switch {
				case miss.Kind != "":
					f.reqs = []AutoRequest{miss}
				case up.Kind != "" && prefs.AtCutoff(h.i):
					f.reqs = []AutoRequest{up}
				default:
					continue
				}
				f.indexers = addInt(f.indexers, h.r.IndexerID)
				f.items = append(f.items, h.r)
			}
		} else {
			missing, upgrade, show, unknown := n.rssWants(t, hits)
			if at, err := time.Parse(time.RFC3339, t.MetaAt); unknown && (err != nil || time.Since(at) > time.Hour) {
				if _, err := a.nativeSeriesDetail(ctx, NativeID(t), true); err == nil {
					if cur, ok := n.store.Title(t.Key()); ok {
						t = cur
					}
					missing, upgrade, show, _ = n.rssWants(t, hits)
				}
			}
			f.title = t
			var miss, up []int
			for _, h := range hits {
				covers := release.Covers(h.i, show)
				if rssUnknown(h.i, covers) {
					retry = append(retry, h.r)
				}
				m := slices.DeleteFunc(slices.Clone(covers), func(id int) bool { return !missing[id] })
				u := slices.DeleteFunc(slices.Clone(covers), func(id int) bool { return !upgrade[id] || !prefs.AtCutoff(h.i) })
				if len(m)+len(u) == 0 {
					continue
				}
				for _, id := range m {
					miss = addInt(miss, id)
				}
				for _, id := range u {
					up = addInt(up, id)
				}
				f.indexers = addInt(f.indexers, h.r.IndexerID)
				f.items = append(f.items, h.r)
			}
			req := AutoRequest{Kind: media.TV, SeriesID: NativeID(t), TvdbID: t.TvdbID, TmdbID: t.TmdbID, Monitored: true}
			if len(miss) > 0 {
				req.EpisodeIDs = miss
				f.reqs = append(f.reqs, req)
			}
			if len(up) > 0 {
				req.EpisodeIDs, req.Upgrade = up, true
				f.reqs = append(f.reqs, req)
			}
		}
		if len(f.reqs) > 0 {
			out = append(out, f)
		}
	}
	return out, retry
}

type rssMatcher struct {
	title *importer.Title
	names []string
}

// matches trusts a shared indexer ID before falling back to a name.
func (m *rssMatcher) matches(p *rssItem) bool {
	t, r, i := m.title, &p.r, &p.i
	if t.Kind == media.TV {
		if len(i.Seasons) == 0 && len(i.Absolute) == 0 && !i.Complete {
			return false // a movie or something unnumbered
		}
		if r.TvdbID != 0 && t.TvdbID != 0 {
			return r.TvdbID == t.TvdbID
		}
		return m.matchesName(p.name)
	}
	if len(i.Seasons) > 0 || len(i.Absolute) > 0 {
		return false
	}
	if r.TmdbID != 0 && t.TmdbID != 0 {
		return r.TmdbID == t.TmdbID
	}
	if p.imdb != "" && t.ImdbID != "" {
		return p.imdb == t.ImdbID
	}
	if i.Year != 0 && t.Year != 0 && i.Year != t.Year {
		return false
	}
	return m.matchesName(p.name)
}

func (m *rssMatcher) matchesName(parsed string) bool {
	if m.names == nil {
		m.names = make([]string, 1+len(m.title.Aliases))
		m.names[0] = release.Normalize(m.title.Title)
		for j, alias := range m.title.Aliases {
			m.names[j+1] = release.Normalize(alias)
		}
	}
	for _, name := range m.names {
		if release.SameNormalizedTitle(parsed, name, m.title.Year) {
			return true
		}
	}
	return false
}

func pad7(n int) string {
	s := strconv.Itoa(n)
	for len(s) < 7 {
		s = "0" + s
	}
	return s
}

// rssWants returns a show's episodes that a release can bring: missing
// (monitored, aired or due within rssEarlyDays, not on disk, not
// downloading) and below the cutoff,
// the show as the coverage logic sees it, and whether a hit names an
// episode the list does not have.
func (n *Native) rssWants(t importer.Title, hits []rssItem) (missing, upgrade map[int]bool, show release.Show, unknown bool) {
	missing, upgrade = map[int]bool{}, map[int]bool{}
	show = release.Show{Titles: append([]string{t.Title}, t.Aliases...), Year: t.Year, Anime: t.Anime}
	for _, s := range n.showState(t).seasons {
		for _, e := range s.Episodes {
			show.Episodes = append(show.Episodes, release.Episode{ID: e.ID, Season: e.Season, Number: e.Number, Absolute: e.Absolute, HasFile: e.HasFile, Aired: e.Aired})
			if e.Monitored && !e.HasFile && !e.Queued && (e.Aired || rssEarly(e.AirDate)) {
				missing[e.ID] = true
			}
		}
	}
	if up, _ := n.app.upgradeRequest(t); up.Kind != "" {
		for _, id := range up.EpisodeIDs {
			upgrade[id] = true
		}
	}
	for _, h := range hits {
		unknown = unknown || rssUnknown(h.i, release.Covers(h.i, show))
	}
	return missing, upgrade, show, unknown
}

// rssUnknown reports whether a release names an episode that the show's
// list does not have (covers is what it covers of the list).
func rssUnknown(i release.Info, covers []int) bool {
	if i.Complete || i.FullSeason {
		return false
	}
	return len(covers) == 0 || len(covers) < max(len(i.Episodes), len(i.Absolute))
}

// rssEarlyDays is how far ahead of its listed air date an episode is
// wanted when a feed shows a release of it. TMDB dates are the original
// broadcast in one country; simulcasts, streaming drops and regional
// schedules put episodes out days earlier. A release in a feed is the
// proof that it is out, which an air date can only guess.
const rssEarlyDays = 7

func rssEarly(airDate string) bool {
	d, err := time.ParseInLocation(time.DateOnly, airDate, time.Local)
	return err == nil && time.Until(d) <= rssEarlyDays*24*time.Hour
}
