package app

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/verify"
)

// Release is a search result annotated with everything the UI and the
// planner need: what it is, which episodes it fills, and how good it is.
type Release struct {
	Key         string    `json:"key"`
	Title       string    `json:"title"`
	Indexer     string    `json:"indexer"`
	IndexerID   int       `json:"indexerId"`
	Indexers    []string  `json:"indexers"`
	Size        int64     `json:"size"`
	Seeders     int       `json:"seeders"`
	Leechers    int       `json:"leechers"`
	AgeHours    float64   `json:"ageHours"`
	PublishDate time.Time `json:"publishDate"`
	Protocol    string    `json:"protocol"`
	GUID        string    `json:"guid"`
	DownloadURL string    `json:"downloadUrl,omitempty"`
	MagnetURL   string    `json:"magnetUrl,omitempty"`
	InfoURL     string    `json:"infoUrl,omitempty"`
	InfoHash    string    `json:"infoHash,omitempty"`

	Info    release.Info `json:"info"`
	Kind    string       `json:"kind"`
	Covers  []int        `json:"covers,omitempty"`    // episode IDs (tv)
	MovieID int          `json:"movieTmdb,omitempty"` // which movie (movie searches)
	Match   bool         `json:"match"`

	Score          float64  `json:"score"`
	Rejected       bool     `json:"rejected"`
	Reasons        []string `json:"reasons,omitempty"`
	Notes          []string `json:"notes,omitempty"`
	MergeRank      int      `json:"mergeRank"`
	AlternateLinks []string `json:"alternateLinks,omitempty"`
	audioRejected  bool
}

func (r Release) downloadLink() string {
	if r.DownloadURL != "" {
		return r.DownloadURL
	}
	return r.MagnetURL
}

// Check the link the backend will actually use, including both IDs of a
// hybrid magnet. A hash alone isn't a download link.
func (a *App) checkDownload(rel Release) Release {
	link := rel.downloadLink()
	var ids []string
	if scheme, _, _ := strings.Cut(rel.DownloadURL, ":"); strings.EqualFold(scheme, "magnet") {
		if rel.Protocol != "usenet" {
			ids = magnetIDs(rel.DownloadURL)
		}
		if len(ids) > 0 {
			rel.MagnetURL = rel.DownloadURL
		}
		rel.DownloadURL = ""
	} else if rel.DownloadURL != "" {
		u, err := url.Parse(rel.DownloadURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			rel.DownloadURL = ""
		}
	}
	if len(ids) == 0 && rel.MagnetURL != "" && rel.Protocol != "usenet" {
		ids = magnetIDs(rel.MagnetURL)
	}
	if len(ids) == 0 {
		rel.MagnetURL = ""
	} else if rel.InfoHash == "" || slices.Contains(ids, rel.InfoHash) {
		// Use the same key whichever ID an indexer reports for a hybrid.
		if rel.InfoHash != ids[0] {
			rel.InfoHash = ids[0]
			rel.Key = releaseKey(rel)
		}
		ids = ids[1:]
	} else if len(rel.InfoHash) == 40 {
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "magnet and indexer hashes disagree")
	}
	if rel.downloadLink() == "" {
		reason := "invalid download link"
		if link == "" {
			reason = "no download link"
		}
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, reason)
	}
	rel = a.Verify.annotate(rel, ids...)
	return a.Blocklist().annotate(rel, ids...)
}

// Target is what a search is for.
type Target struct {
	Kind   media.Kind
	Series *SeriesDetail
	Movies []*MovieDetail
}

// Scope narrows a TV search: which seasons/episodes to query explicitly.
type Scope struct {
	RetryErrors bool
	Seasons     []int
	Episodes    []int // episode IDs
	Show        bool
	FollowShow  bool // the open show stream already delivers season and broad results
}

// buildRequest turns a target + scope into the indexer request. The exact
// scope runs first on every indexer; the rest of the show is prefetched
// behind it so switching scope later is instant.
func buildRequest(t Target, sc Scope, movie *MovieDetail) search.Request {
	if t.Kind == media.Movie {
		m := movie
		return search.Request{Kind: media.Movie, Title: m.Title, Year: m.Year, TmdbID: m.TmdbID, ImdbID: m.ImdbID}
	}
	d := t.Series
	req := search.Request{Kind: media.TV, Title: d.Title, Aliases: d.Aliases, TvdbID: d.TvdbID, ImdbID: d.ImdbID, Anime: d.Anime}
	focus := map[int]bool{}
	for _, s := range sc.Seasons {
		if !focus[s] {
			focus[s] = true
			req.Seasons = append(req.Seasons, s)
		}
	}
	if len(sc.Episodes) > 0 {
		want := map[int]bool{}
		for _, id := range sc.Episodes {
			want[id] = true
		}
		var eps []search.EpQuery
		for _, s := range d.Seasons {
			for _, e := range s.Episodes {
				if !want[e.ID] {
					continue
				}
				eps = append(eps, search.EpQuery{Season: e.Season, Episode: e.Number, Absolute: e.Absolute})
				// Packs containing the episode come from its season query.
				if e.Season > 0 && !focus[e.Season] {
					focus[e.Season] = true
					req.Seasons = append(req.Seasons, e.Season)
				}
			}
		}
		// Per-episode queries only pay off for a handful of episodes; for
		// more, the season queries already return them.
		if len(eps) <= 3 {
			req.Episodes = eps
		}
	}
	req.PromoteSeasons = sc.FollowShow
	if sc.Show || (d.Anime && !sc.FollowShow) {
		req.Broad = true
		req.BroadPriority = search.PShow
		if len(focus) == 0 && len(req.Episodes) == 0 {
			req.BroadPriority = search.PFocus
		}
	}
	if sc.Show {
		// Seasons with missing episodes first: they are the likeliest next click.
		var missingFirst, rest []int
		for _, s := range d.Seasons {
			if s.Number == 0 || focus[s.Number] {
				continue
			}
			aired, missing := false, len(s.Episodes) == 0
			for _, e := range s.Episodes {
				if e.Aired {
					aired = true
					if !e.HasFile {
						missing = true
						break
					}
				}
			}
			if missing {
				missingFirst = append(missingFirst, s.Number)
			} else if aired {
				rest = append(rest, s.Number)
			}
		}
		req.PrefetchSeasons = append(missingFirst, rest...)
	}
	sort.Ints(req.Seasons)
	return req
}

// Only the exact title goes into Parse. Even case can change language and
// service tags. Keep a FIFO so hits never need the write lock.
type titleCache struct {
	mu      sync.RWMutex
	byTitle map[string]*cachedTitle
	order   []string
	next    int
}

type cachedTitle struct {
	info     release.Info
	subsOnce sync.Once
	subs     []string
}

const maxParsedTitles = 4096

func (c *titleCache) parse(title string) release.Info {
	info, _ := c.lookup(title)
	return info
}

func (c *titleCache) lookup(title string) (release.Info, *cachedTitle) {
	if c == nil || len(title) > 512 {
		return release.Parse(title), nil
	}
	c.mu.RLock()
	entry := c.byTitle[title]
	c.mu.RUnlock()
	if entry == nil {
		// Never hold the lock while parsing. Separate searches can
		// occasionally parse the same new title in parallel.
		info := release.Parse(title)
		// A short title can expand to thousands of episode numbers.
		if info.NumberCount() > 128 {
			return info, nil
		}
		entry = c.add(title, info)
	}

	// Each result owns its slices, including the first one to use a title.
	info := entry.info
	info.Seasons = slices.Clone(info.Seasons)
	info.Episodes = slices.Clone(info.Episodes)
	info.Absolute = slices.Clone(info.Absolute)
	info.Languages = slices.Clone(info.Languages)
	info.Subtitles = slices.Clone(info.Subtitles)
	return info, entry
}

func (c *titleCache) add(title string, info release.Info) *cachedTitle {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.byTitle[title]; entry != nil {
		return entry
	}
	if c.byTitle == nil {
		c.byTitle = make(map[string]*cachedTitle)
	}
	if len(c.order) < maxParsedTitles {
		c.order = append(c.order, title)
	} else {
		delete(c.byTitle, c.order[c.next])
		c.order[c.next] = title
		c.next = (c.next + 1) % maxParsedTitles
	}
	entry := &cachedTitle{info: info}
	c.byTitle[title] = entry
	return entry
}

// annotator scores raw results for one target.
type annotator struct {
	parsed     *titleCache
	t          Target
	show       release.Show
	prefs      release.Prefs
	runtime    float64           // minutes per episode
	movieLangs map[int]Languages // per movie (TMDB id)
}

// newAnnotator scores with prefs, and with the languages langs returns for
// each title (App.Languages).
func newAnnotator(t Target, prefs release.Prefs, langs func(kind media.Kind, id int) Languages) *annotator {
	a := &annotator{t: t, prefs: prefs, movieLangs: map[int]Languages{}}
	if t.Series != nil {
		a.prefs = langs(media.TV, t.Series.TvdbID).apply(a.prefs)
		a.show = showForMatching(t.Series)
		a.runtime = float64(t.Series.Runtime)
		if a.runtime == 0 {
			a.runtime = 45
			if t.Series.Anime {
				a.runtime = 24
			}
		}
	}
	for _, m := range t.Movies {
		a.movieLangs[m.TmdbID] = langs(media.Movie, m.TmdbID)
	}
	return a
}

func (an *annotator) matchesTitle(r *arr.SearchResult, info *release.Info, movie *MovieDetail) bool {
	var target *LibraryItem
	if movie != nil {
		if !info.SingleMovie() {
			return false
		}
		target = &movie.LibraryItem
	} else {
		target = &an.t.Series.LibraryItem
	}

	// A shared ID can establish an unfamiliar alias but cannot erase
	// another shared ID's disagreement. Ignore IDs missing on either side.
	shared := false
	agrees := func(a, b int) bool {
		if a <= 0 || b <= 0 {
			return true
		}
		shared = true
		return a == b
	}
	if movie == nil && !agrees(r.TvdbID, target.TvdbID) || !agrees(r.TmdbID, target.TmdbID) {
		return false
	}
	if r.ImdbID > 0 && target.ImdbID != "" {
		if id, err := strconv.Atoi(strings.TrimPrefix(target.ImdbID, "tt")); err == nil && !agrees(r.ImdbID, id) {
			return false
		}
	}
	titles := an.show.Titles
	if movie != nil {
		titles = append([]string{target.Title}, target.Aliases...)
	}
	if info.Year > 0 && info.Year != target.Year {
		// A last word like the 1999 in "Space: 1999" belongs to the name.
		if release.TitleMatches(info.Title+" "+strconv.Itoa(info.Year), titles, 0) {
			return true
		}
		if target.Year > 0 {
			// Movie premieres and local release dates can straddle New Year.
			return movie != nil && shared && math.Abs(float64(info.Year-target.Year)) == 1
		}
	}
	return shared || release.TitleMatches(info.Title, titles, target.Year)
}

func (an *annotator) annotate(r arr.SearchResult, movie *MovieDetail) Release {
	rel := Release{
		Title: r.Title, Indexer: r.Indexer, IndexerID: r.IndexerID, Indexers: []string{r.Indexer}, Size: r.Size,
		PublishDate: r.PublishDate, Protocol: r.Protocol, GUID: r.GUID, DownloadURL: strings.TrimSpace(r.DownloadURL), MagnetURL: strings.TrimSpace(r.MagnetURL),
		InfoURL: r.InfoURL, InfoHash: strings.ToLower(strings.TrimSpace(r.InfoHash)),
	}
	// Prowlarr fills magnetUrl with its own http proxy link for some
	// indexers. Sonarr and Radarr reject a pushed magnetUrl that is not a
	// magnet, so only a real one stays a magnet.
	if scheme, _, _ := strings.Cut(rel.MagnetURL, ":"); !strings.EqualFold(scheme, "magnet") {
		if rel.DownloadURL == "" {
			rel.DownloadURL = rel.MagnetURL
		}
		rel.MagnetURL = ""
	}
	if r.Seeders != nil {
		rel.Seeders = *r.Seeders
	}
	if r.Leechers != nil {
		rel.Leechers = *r.Leechers
	}
	if !r.PublishDate.IsZero() {
		rel.AgeHours = math.Round(time.Since(r.PublishDate).Hours()*10) / 10
	}
	var entry *cachedTitle
	rel.Info, entry = an.parsed.lookup(r.Title)
	rel.Match = an.matchesTitle(&r, &rel.Info, movie)
	prefs, runtime := an.prefs, an.runtime
	if movie != nil {
		rel.Kind = string(release.KindMovie)
		rel.MovieID = movie.TmdbID
		prefs = an.movieLangs[movie.TmdbID].apply(prefs)
		runtime = float64(movie.Runtime)
		if runtime == 0 {
			runtime = 115
		}
	} else {
		rel.Kind = string(release.Classify(rel.Info))
		if rel.Match {
			rel.Covers = release.Selectable(rel.Info, an.show)
			if an.show.Partial && rel.Info.UsesAbsolute() {
				rel.Covers = release.Covers(rel.Info, an.show)
			}
		}
		runtime *= float64(max(1, len(rel.Covers)))
	}
	rel.Key = releaseKey(rel)
	cand := release.Candidate{Title: r.Title, Size: r.Size, Seeders: rel.Seeders, Protocol: r.Protocol, Info: rel.Info}
	v := release.Score(cand, prefs, runtime)
	rel.audioRejected = v.AudioRejected
	rel.Score, rel.Rejected, rel.Reasons, rel.Notes = v.Score, v.Rejected, v.Reasons, v.Notes
	entry.rejectSubtitles(&rel, prefs.SubtitleLanguages)
	switch {
	case !rel.Match:
		reason := "different show"
		if movie != nil {
			reason = "different title"
		}
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, reason)
	case movie == nil && an.show.Partial && rel.Info.UsesAbsolute():
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "incomplete absolute numbering")
	case movie == nil && len(rel.Covers) == 0 && (!an.t.Series.Synthetic || rel.Info.ScopeIssue != "" || rel.Info.Sample):
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "episodes not recognised")
	}
	return rel
}

// rejectSubtitles rejects a release whose name tags subtitles, none of them
// in a needed language. It reads the name with the verifier's parser, so a
// release is never skipped for subtitles the verifier would accept.
func (entry *cachedTitle) rejectSubtitles(rel *Release, need []string) {
	if len(need) == 0 {
		return
	}
	if entry == nil {
		entry = &cachedTitle{}
	}
	entry.subsOnce.Do(func() {
		cl := verify.ParseClaimsWithInfo(rel.Title, &rel.Info)
		if !cl.MultiSubs {
			entry.subs = cl.Subs
		}
	})
	if len(entry.subs) == 0 {
		return
	}
	for _, l := range need {
		if slices.Contains(entry.subs, verify.NormLang(l)) {
			return
		}
	}
	names := make([]string, len(entry.subs))
	for i, l := range entry.subs {
		names[i] = verify.LangName(l)
	}
	rel.Rejected = true
	rel.Reasons = append(rel.Reasons, strings.Join(names, "/")+" subtitles")
}

// Covers is sorted. Punctuation alone can change a list into a range, and
// distinct swarms must remain available as separate retry candidates.
func releaseKey(r Release) string {
	var key strings.Builder
	if r.InfoHash != "" {
		key.Grow(5 + len(r.InfoHash) + 8*len(r.Covers))
		key.WriteString("hash:")
		key.WriteString(r.InfoHash)
	} else {
		key.WriteString(release.Normalize(r.Title))
		key.WriteByte(':')
		key.WriteString(strconv.FormatInt(r.Size>>20, 10))
	}
	if r.MovieID != 0 {
		key.WriteString(":movie:")
		key.WriteString(strconv.Itoa(r.MovieID))
	}
	for _, id := range r.Covers {
		key.WriteByte(':')
		key.WriteString(strconv.Itoa(id))
	}
	return key.String()
}

// SearchEvent is streamed to the browser.
type SearchEvent struct {
	Type     string               `json:"type"` // plan | batch | done | error
	Indexers []search.IndexerPlan `json:"indexers,omitempty"`
	Batch    *search.Batch        `json:"batch,omitempty"`
	Releases []Release            `json:"releases,omitempty"`
	Error    string               `json:"error,omitempty"`
	MS       int                  `json:"ms,omitempty"`
	Total    int                  `json:"total,omitempty"`
}

// Session collects and de-duplicates releases for one search.
type Session struct {
	mu            sync.Mutex
	seen          map[string]*Release
	indexerErrors map[int]bool
	answered      bool
}

func newSession() *Session { return &Session{seen: map[string]*Release{}} }

// Send this ordering with the result so independent browser streams
// agree with the session. On the very same torrent an explicit audio
// claim beats silence. A broken source cannot veto a working one.
func (r *Release) mergeRank() int {
	switch {
	case r.Rejected:
		if r.InfoHash != "" && r.audioRejected && len(r.Reasons) == 1 {
			return 3
		}
		return 0
	case r.Score <= 0:
		return 1
	case r.InfoHash != "" && (len(r.Info.Languages) > 0 || r.Info.Multi || r.Info.DualAudio):
		return 4
	default:
		return 2
	}
}

func (r *Release) betterSource(cur *Release) bool {
	if r.MergeRank != cur.MergeRank {
		return r.MergeRank > cur.MergeRank
	}
	if r.Seeders != cur.Seeders {
		return r.Seeders > cur.Seeders
	}
	if r.Score != cur.Score {
		return r.Score > cur.Score
	}
	if r.IndexerID != cur.IndexerID {
		return r.IndexerID < cur.IndexerID
	}
	if r.GUID != cur.GUID {
		return r.GUID < cur.GUID
	}
	// A later observation of the same post can refresh an expired URL.
	return r.DownloadURL != cur.DownloadURL || r.MagnetURL != cur.MagnetURL
}

// merge folds a release into the session. It returns the release to send
// (new, or the updated existing one) and whether anything changed.
func (s *Session) merge(r Release) (Release, bool) {
	r.MergeRank = r.mergeRank()
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.seen[r.Key]
	if !ok {
		cp := r
		s.seen[r.Key] = &cp
		return cp, true
	}
	changed := false
	if !slices.Contains(cur.Indexers, r.Indexer) {
		cur.Indexers = append(cur.Indexers, r.Indexer)
		changed = true
	}
	if r.betterSource(cur) {
		keep := cur.Indexers
		*cur, r = r, *cur
		cur.Indexers = keep
		changed = true
	}
	if cur.InfoHash != "" && !cur.Rejected && !r.Rejected && cur.Score > 0 && r.Score > 0 {
		keepLink := func(link string) {
			if link != "" && link != cur.DownloadURL && link != cur.MagnetURL && !slices.Contains(cur.AlternateLinks, link) {
				cur.AlternateLinks = append(cur.AlternateLinks, link)
				changed = true
			}
		}
		keepLink(r.DownloadURL)
		keepLink(r.MagnetURL)
		for _, link := range r.AlternateLinks {
			keepLink(link)
		}
	}
	return *cur, changed
}

func (r *Release) ranksBefore(other *Release) bool {
	if r.Rejected != other.Rejected {
		return !r.Rejected
	}
	if r.Score == other.Score {
		return r.Key < other.Key
	}
	return r.Score > other.Score
}

// All returns every release seen so far.
func (s *Session) All() []Release {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Release, 0, len(s.seen))
	for _, r := range s.seen {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ranksBefore(&out[j]) })
	return out
}

func (s *Session) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

// Search streams annotated results for a target. emit is never called
// concurrently.
func (a *App) Search(ctx context.Context, t Target, sc Scope, emit func(SearchEvent)) (*Session, error) {
	return a.search(ctx, t, sc, newSession(), emit)
}

func (a *App) search(ctx context.Context, t Target, sc Scope, sess *Session, emit func(SearchEvent)) (*Session, error) {
	c := a.C()
	if c.Search == nil {
		return nil, fmt.Errorf("prowlarr %w", ErrNotConfigured)
	}
	settings := a.Settings.Get()
	an := newAnnotator(t, settings.Prefs, a.Languages)
	native := settings.Import.Native()
	an.parsed = &a.parsed
	start := time.Now()
	var emitMu sync.Mutex
	send := func(ev SearchEvent) {
		emitMu.Lock()
		defer emitMu.Unlock()
		emit(ev)
	}

	run := func(req search.Request, movie *MovieDetail, plan func([]search.IndexerPlan)) error {
		req.RetryErrors = sc.RetryErrors
		return c.Search.Run(ctx, req, plan, func(b search.Batch) {
			out := make([]Release, 0, len(b.Results))
			for _, r := range b.Results {
				rel := an.annotate(r, movie)
				if native && rel.Protocol == "usenet" {
					rel.Rejected = true
					rel.Reasons = append(rel.Reasons, "native import only handles torrents")
				}
				rel, changed := sess.merge(a.checkDownload(rel))
				if changed {
					out = append(out, rel)
				}
			}
			bb := b
			bb.Results = nil
			send(SearchEvent{Type: "batch", Batch: &bb, Releases: out})
		})
	}

	if t.Kind == media.Movie {
		// A collection searches each movie at once; merge indexer plans.
		var wg sync.WaitGroup
		var pmu sync.Mutex
		plans := map[int]*search.IndexerPlan{}
		pending := len(t.Movies)
		var firstErr error
		for _, m := range t.Movies {
			wg.Add(1)
			go func(m *MovieDetail) {
				defer wg.Done()
				err := run(buildRequest(t, sc, m), m, func(ps []search.IndexerPlan) {
					pmu.Lock()
					defer pmu.Unlock()
					for _, p := range ps {
						if cur, ok := plans[p.ID]; ok {
							cur.Queries += p.Queries
						} else {
							cp := p
							plans[p.ID] = &cp
						}
					}
					pending--
					if pending == 0 {
						list := make([]search.IndexerPlan, 0, len(plans))
						for _, p := range plans {
							list = append(list, *p)
						}
						sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
						send(SearchEvent{Type: "plan", Indexers: list})
					}
				})
				if err != nil {
					pmu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					pmu.Unlock()
				}
			}(m)
		}
		wg.Wait()
		if firstErr != nil && sess.count() == 0 {
			return sess, firstErr
		}
	} else {
		err := run(buildRequest(t, sc, nil), nil, func(ps []search.IndexerPlan) {
			send(SearchEvent{Type: "plan", Indexers: ps})
		})
		if err != nil {
			return sess, err
		}
	}
	send(SearchEvent{Type: "done", MS: int(time.Since(start).Milliseconds()), Total: sess.count()})
	return sess, nil
}
