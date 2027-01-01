package app

import (
	"context"
	"fmt"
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
	st := map[string]*rssState{}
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

type rssState struct {
	seen    time.Time
	tries   int
	covered int
	retry   bool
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
func (n *Native) rssSync(ctx context.Context, st map[string]*rssState) {
	now := time.Now()
	for k, item := range st {
		if now.Sub(item.seen) > rssSeenFor {
			delete(st, k)
		}
	}
	a := n.app
	eng := a.C().Search
	if eng == nil {
		return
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
				item := st[key]
				if item == nil {
					st[key] = &rssState{seen: now}
				} else if !item.retry {
					continue
				} else {
					item.retry = false
				}
				fresh = append(fresh, r)
			}
		}
	}
	if len(fresh) == 0 {
		return
	}
	found := n.rssMatch(ctx, fresh, st)
	slog.Info("rss sync", "new", len(fresh), "titles", len(found))
	for _, f := range found {
		if ctx.Err() != nil {
			return
		}
		for _, id := range f.indexers {
			eng.Forget(id)
		}
		key := f.title.Key()
		if !n.claimSearch(key) {
			for _, h := range f.items {
				st[rssKey(h.r)].retry = true
			}
			continue
		}
		for _, upgrade := range []bool{false, true} {
			for _, req := range n.rssRecheck(ctx, key, f.items) {
				if req.Upgrade != upgrade {
					continue
				}
				tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				a.logAuto(tctx, f.title, req)
				cancel()
			}
		}
		if len(n.rssRecheck(ctx, key, f.items)) > 0 {
			for _, h := range f.items {
				item := st[rssKey(h.r)]
				item.tries++
				if item.tries <= rssTries {
					item.retry = true
				}
			}
		}
		n.releaseSearch(key)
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
		p.imdb = fmt.Sprintf("tt%07d", r.ImdbID)
	}
	return p
}

// rssFind is a title that new feed items are wanted for: the searches to
// run and the indexers whose cached answers are stale.
type rssFind struct {
	title    importer.Title
	reqs     []AutoRequest
	indexers []int
	items    []rssItem // the feed items behind reqs
}

// Searches can take minutes. Recheck the claimed title before each search
// and before retrying, without counting the same poll again.
func (n *Native) rssRecheck(ctx context.Context, key string, items []rssItem) []AutoRequest {
	t, ok := n.store.Title(key)
	if !ok {
		return nil
	}
	found := n.rssMatchTitles(ctx, []importer.Title{t}, items, nil)
	if len(found) == 0 || found[0].title.Key() != key {
		return nil
	}
	return found[0].reqs
}

// rssMatch finds monitored titles that need missing episodes or upgrades.
func (n *Native) rssMatch(ctx context.Context, items []arr.SearchResult, st map[string]*rssState) []rssFind {
	ps := make([]rssItem, 0, len(items))
	for _, r := range items {
		ps = append(ps, parseRSSItem(r))
	}
	return n.rssMatchTitles(ctx, n.store.Titles(), ps, st)
}

func (n *Native) rssMatchTitles(ctx context.Context, titles []importer.Title, ps []rssItem, st map[string]*rssState) (out []rssFind) {
	a := n.app
	prefs := a.Settings.Get().Prefs
	for _, t := range titles {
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
				f.items = append(f.items, h)
			}
		} else {
			missing, upgrade, show, unknown := n.rssWants(t, hits)
			if at, err := time.Parse(time.RFC3339, t.MetaAt); unknown && (err != nil || time.Since(at) > time.Hour) {
				if _, err := a.nativeSeriesDetail(ctx, NativeID(t), seriesRefresh); err == nil {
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
				if st != nil {
					item := st[rssKey(h.r)]
					if rssUnknown(h.i, covers) {
						item.retry = true
					}
					// After the last attempt, new coverage reopens the search.
					if len(covers) > item.covered {
						item.covered, item.tries = len(covers), 0
					}
					if item.tries > rssTries {
						continue
					}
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
				f.items = append(f.items, h)
			}
			req := AutoRequest{Kind: media.TV, SeriesID: NativeID(t), TvdbID: t.TvdbID, TmdbID: t.TMDB(), Monitored: true}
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
	return out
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

// rssWants returns a show's episodes that a release can bring: missing
// (monitored, aired or due within rssEarlyDays, not on disk, not
// downloading) and below the cutoff,
// the show as the coverage logic sees it, and whether a hit names an
// episode the list does not have.
func (n *Native) rssWants(t importer.Title, hits []rssItem) (missing, upgrade map[int]bool, show release.Show, unknown bool) {
	missing, upgrade = map[int]bool{}, map[int]bool{}
	show = release.Show{Titles: append([]string{t.Title}, t.Aliases...), Year: t.Year, Anime: t.Anime, Partial: t.Partial}
	for _, s := range n.showSeasons(t) {
		for _, e := range s.Episodes {
			show.Episodes = append(show.Episodes, release.Episode{ID: e.ID, Season: e.Season, Number: e.Number, Absolute: e.Absolute, HasFile: e.HasFile})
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

// A complete series names no particular season to look up. A season
// pack with no coverage can be the first sign of a new season.
func rssUnknown(i release.Info, covers []int) bool {
	if i.Complete {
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
