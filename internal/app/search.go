package app

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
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

	Info    release.Info       `json:"info"`
	Music   *release.Music     `json:"music,omitempty"` // what an audio release holds
	Book    *release.Audiobook `json:"book,omitempty"`
	Kind    string             `json:"kind"`
	Covers  []int              `json:"covers,omitempty"`    // episode IDs (tv), album IDs (music)
	MovieID int                `json:"movieTmdb,omitempty"` // which movie (movie searches)
	Match   bool               `json:"match"`

	Score    float64  `json:"score"`
	Rejected bool     `json:"rejected"`
	Reasons  []string `json:"reasons,omitempty"`
	Notes    []string `json:"notes,omitempty"`

	// Soulseek is the peer's folder a Soulseek release downloads.
	Soulseek *SoulseekSource `json:"soulseek,omitempty"`
}

// Target is what a search is for.
type Target struct {
	Kind   media.Kind
	Series *SeriesDetail
	Movies []*MovieDetail
	Artist *ArtistDetail
}

// Scope narrows a search: which seasons/episodes (TV), albums (music) or
// books (audiobooks) to query explicitly.
type Scope struct {
	RetryErrors bool
	Seasons     []int
	Episodes    []int // episode IDs
	Show        bool
	Albums      []int // album or book IDs
}

// maxAlbumQueries is how many albums or books get a query of their own;
// the artist's or author's query brings the rest.
const maxAlbumQueries = 3

// buildRequest turns a target + scope into the indexer request. The exact
// scope runs first on every indexer; the rest of the show is prefetched
// behind it so switching scope later is instant.
func buildRequest(t Target, sc Scope, movie *MovieDetail) search.Request {
	if t.Kind.ByCreator() {
		d := t.Artist
		req := search.Request{Kind: t.Kind, Title: d.Title, Aliases: d.Aliases, Broad: true}
		if len(sc.Albums) <= maxAlbumQueries {
			for _, al := range d.Albums {
				if slices.Contains(sc.Albums, al.ID) {
					req.Albums = append(req.Albums, al.Title)
				}
			}
		}
		return req
	}
	if t.Kind == media.Movie {
		m := movie
		return search.Request{Kind: media.Movie, Title: m.Title, Aliases: m.Aliases, Year: m.Year, TmdbID: m.TmdbID, ImdbID: m.ImdbID, Broad: true}
	}
	d := t.Series
	req := search.Request{Kind: media.TV, Title: d.Title, Aliases: d.Aliases, Year: d.Year, TvdbID: d.TvdbID, TmdbID: d.TmdbID, ImdbID: d.ImdbID, Anime: d.Anime}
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
	if sc.Show || d.Anime {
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
			if s.Number == 0 || focus[s.Number] || !hasAired(s) {
				continue
			}
			if seasonMissing(s) {
				missingFirst = append(missingFirst, s.Number)
			} else {
				rest = append(rest, s.Number)
			}
		}
		req.PrefetchSeasons = append(missingFirst, rest...)
	}
	sort.Ints(req.Seasons)
	return req
}

func seasonMissing(s SeasonDetail) bool {
	for _, e := range s.Episodes {
		if e.Aired && !e.HasFile {
			return true
		}
	}
	return len(s.Episodes) == 0
}

func hasAired(s SeasonDetail) bool {
	if len(s.Episodes) == 0 {
		return true
	}
	for _, e := range s.Episodes {
		if e.Aired {
			return true
		}
	}
	return false
}

// annotator scores raw results for one target.
type annotator struct {
	t      Target
	show   release.Show
	artist release.Artist
	// torrentsOnly: roarr downloads this title itself, through qBittorrent.
	torrentsOnly bool
	prefs        release.Prefs
	runtime      float64 // minutes per episode
	movies       map[int]*MovieDetail
	movieLangs   map[int]Languages // per movie (TMDB id)
}

// newAnnotator scores with prefs, and with the languages langs returns for
// each title (App.Languages).
func newAnnotator(t Target, prefs release.Prefs, langs func(kind media.Kind, id int) Languages) *annotator {
	a := &annotator{t: t, prefs: prefs, movies: map[int]*MovieDetail{}, movieLangs: map[int]Languages{}}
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
	if t.Artist != nil {
		a.artist = artistForMatching(t.Artist)
	}
	for _, m := range t.Movies {
		a.movies[m.TmdbID] = m
		a.movieLangs[m.TmdbID] = langs(media.Movie, m.TmdbID)
	}
	return a
}

func (an *annotator) annotate(r arr.SearchResult, movie *MovieDetail) Release {
	rel := Release{
		Title: r.Title, Indexer: r.Indexer, IndexerID: r.IndexerID, Indexers: []string{r.Indexer}, Size: r.Size,
		PublishDate: r.PublishDate, Protocol: r.Protocol, GUID: r.GUID, DownloadURL: r.DownloadURL, MagnetURL: r.MagnetURL,
		InfoURL: r.InfoURL, InfoHash: strings.ToLower(r.InfoHash),
	}
	// Prowlarr fills magnetUrl with its own http proxy link for some
	// indexers. Sonarr and Radarr reject a pushed magnetUrl that is not a
	// magnet, so only a real one stays a magnet.
	if !strings.HasPrefix(rel.MagnetURL, "magnet:") {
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
	rel.Key = releaseKey(rel)
	switch an.t.Kind {
	case media.Music:
		return an.annotateMusic(rel)
	case media.Audiobook:
		return an.annotateBook(rel)
	}
	rel.Info = release.Parse(r.Title)
	cand := release.Candidate{Title: r.Title, Size: r.Size, Seeders: rel.Seeders, Protocol: r.Protocol, AgeHours: rel.AgeHours, Info: rel.Info}

	if movie != nil {
		rel.Kind = string(release.KindMovie)
		rel.MovieID = movie.TmdbID
		rel.Match = (r.ImdbID != 0 && "tt"+fmt.Sprintf("%07d", r.ImdbID) == movie.ImdbID) || (r.TmdbID != 0 && r.TmdbID == movie.TmdbID) ||
			release.TitleMatches(rel.Info.Title, append([]string{movie.Title}, movie.Aliases...), movie.Year)
		if rel.Info.Year != 0 && movie.Year != 0 && absInt(rel.Info.Year-movie.Year) > 1 {
			rel.Match = false
		}
		if len(rel.Info.Seasons) > 0 || len(rel.Info.Episodes) > 0 {
			rel.Match = false
		}
		rt := float64(movie.Runtime)
		if rt == 0 {
			rt = 115
		}
		p := an.prefs
		if l, ok := an.movieLangs[movie.TmdbID]; ok {
			p = l.apply(p)
		}
		v := release.Score(cand, p, rt)
		rel.Score, rel.Rejected, rel.Reasons, rel.Notes = v.Score, v.Rejected, v.Reasons, v.Notes
		rejectSubtitles(&rel, p.SubtitleLanguages)
		if !rel.Match {
			rel.Rejected = true
			rel.Reasons = append(rel.Reasons, "different title")
		}
		return rel
	}

	rel.Kind = string(release.Classify(rel.Info))
	rel.Match = (r.TvdbID != 0 && r.TvdbID == an.t.Series.TvdbID) || release.TitleMatches(rel.Info.Title, an.show.Titles, an.show.Year)
	if rel.Match {
		rel.Covers = release.Covers(rel.Info, an.show)
	}
	eps := float64(len(rel.Covers))
	if eps == 0 {
		eps = 1
	}
	v := release.Score(cand, an.prefs, an.runtime*eps)
	rel.Score, rel.Rejected, rel.Reasons, rel.Notes = v.Score, v.Rejected, v.Reasons, v.Notes
	rejectSubtitles(&rel, an.prefs.SubtitleLanguages)
	switch {
	case !rel.Match:
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "different show")
	case len(rel.Covers) == 0 && !an.t.Series.Synthetic:
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "episodes not recognised")
	}
	return rel
}

// annotateMusic scores an audio release: which of the artist's albums it
// holds, and how good it is.
func (an *annotator) annotateMusic(rel Release) Release {
	m := release.ParseMusic(rel.Title)
	rel.Music, rel.Kind = &m, "album"
	if m.Discography {
		rel.Kind = "discography"
	}
	rel.Match = an.artist.ArtistMatches(m)
	if rel.Match {
		rel.Covers = an.artist.AlbumsOf(m)
	}
	cand := release.Candidate{Title: rel.Title, Size: rel.Size, Seeders: rel.Seeders, Protocol: rel.Protocol, AgeHours: rel.AgeHours}
	v := release.ScoreMusic(cand, m, an.prefs, len(rel.Covers))
	rel.Score, rel.Rejected, rel.Reasons, rel.Notes = v.Score, v.Rejected, v.Reasons, v.Notes
	switch {
	case !rel.Match:
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "different artist")
	case len(rel.Covers) == 0:
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "album not recognised")
	}
	an.rejectUsenet(&rel)
	return rel
}

// annotateBook scores an audiobook release: which of the author's books it
// holds, and how good it is.
func (an *annotator) annotateBook(rel Release) Release {
	b := release.ParseAudiobook(rel.Title)
	rel.Book, rel.Kind = &b, "book"
	rel.Match = an.artist.AuthorIn(rel.Title)
	if rel.Match {
		rel.Covers = an.artist.BooksIn(rel.Title)
	}
	if len(rel.Covers) > 1 {
		rel.Kind = "series"
	}
	cand := release.Candidate{Title: rel.Title, Size: rel.Size, Seeders: rel.Seeders, Protocol: rel.Protocol, AgeHours: rel.AgeHours}
	var minutes []int
	for _, al := range an.t.Artist.Albums {
		if slices.Contains(rel.Covers, al.ID) {
			minutes = append(minutes, al.Minutes)
		}
	}
	v := release.ScoreAudiobook(cand, b, an.prefs, minutes)
	rel.Score, rel.Rejected, rel.Reasons, rel.Notes = v.Score, v.Rejected, v.Reasons, v.Notes
	switch {
	case !rel.Match:
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "different author")
	case len(rel.Covers) == 0:
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "book not recognised")
	}
	an.rejectUsenet(&rel)
	return rel
}

// rejectUsenet rejects a usenet release when roarr downloads it: roarr's
// own libraries go through qBittorrent.
func (an *annotator) rejectUsenet(rel *Release) {
	if an.torrentsOnly && rel.Protocol == "usenet" {
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, "usenet: roarr downloads its own library through qBittorrent")
	}
}

// rejectSubtitles rejects a release whose name tags subtitles, none of them
// in a needed language. It reads the name with the verifier's parser, so a
// release is never skipped for subtitles the verifier would accept.
func rejectSubtitles(rel *Release, need []string) {
	if len(need) == 0 {
		return
	}
	cl := verify.ParseClaims(rel.Title)
	if len(cl.Subs) == 0 || cl.MultiSubs {
		return
	}
	for _, l := range need {
		if containsStr(cl.Subs, verify.NormLang(l)) {
			return
		}
	}
	names := make([]string, len(cl.Subs))
	for i, l := range cl.Subs {
		names[i] = verify.LangName(l)
	}
	rel.Rejected = true
	rel.Reasons = append(rel.Reasons, strings.Join(names, "/")+" subtitles")
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// releaseKey identifies the same release across indexers.
// Title plus size (to the MB) is used rather than the info-hash: private
// trackers re-hash the same files, and the user cares about the content.
func releaseKey(r Release) string {
	return fmt.Sprintf("%s:%d", release.Normalize(r.Title), r.Size/(1<<20))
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
}

func newSession() *Session { return &Session{seen: map[string]*Release{}} }

// merge folds a release into the session. It returns the release to send
// (new, or the updated existing one) and whether anything changed.
func (s *Session) merge(r Release) (Release, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.seen[r.Key]
	if !ok {
		cp := r
		s.seen[r.Key] = &cp
		return cp, true
	}
	changed := false
	if !containsStr(cur.Indexers, r.Indexer) {
		cur.Indexers = append(cur.Indexers, r.Indexer)
		changed = true
	}
	if cur.Rejected && !r.Rejected || cur.Rejected == r.Rejected && r.Seeders > cur.Seeders {
		// Grab from whichever indexer reports the healthiest swarm, and
		// never a blocklisted copy when another one is fine.
		keep := cur.Indexers
		*cur = r
		cur.Indexers = keep
		changed = true
	}
	return *cur, changed
}

// All returns every release seen so far.
func (s *Session) All() []Release {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Release, 0, len(s.seen))
	for _, r := range s.seen {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rejected != out[j].Rejected {
			return !out[i].Rejected
		}
		return out[i].Score > out[j].Score
	})
	return out
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Search streams annotated results for a target. emit is never called
// concurrently.
func (a *App) Search(ctx context.Context, t Target, sc Scope, emit func(SearchEvent)) (*Session, error) {
	c := a.C()
	if c.Search == nil {
		return nil, fmt.Errorf("prowlarr %w", ErrNotConfigured)
	}
	an := newAnnotator(t, a.Settings.Get().Prefs, a.Languages)
	an.torrentsOnly = t.Kind.ByCreator() && a.Backend(t.Kind) == Backend(a.Native)
	sess := newSession()
	start := time.Now()
	var emitMu sync.Mutex
	send := func(ev SearchEvent) {
		emitMu.Lock()
		defer emitMu.Unlock()
		emit(ev)
	}

	annotate := func(r arr.SearchResult, movie *MovieDetail) (Release, bool) {
		return sess.merge(a.Blocklist().annotate(a.Verify.annotate(an.annotate(r, movie))))
	}
	run := func(req search.Request, movie *MovieDetail, plan func([]search.IndexerPlan)) error {
		req.RetryErrors = sc.RetryErrors
		return c.Search.Run(ctx, req, plan, func(b search.Batch) {
			out := make([]Release, 0, len(b.Results))
			for _, r := range b.Results {
				if rel, changed := annotate(r, movie); changed {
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
		if firstErr != nil && len(sess.All()) == 0 {
			return sess, firstErr
		}
	} else {
		req := buildRequest(t, sc, nil)
		var slsk sync.WaitGroup
		if qs := a.soulseekQueries(t, req, an.torrentsOnly); len(qs) > 0 {
			send(SearchEvent{Type: "plan", Indexers: []search.IndexerPlan{{ID: soulseekIndexer, Name: "Soulseek", Queries: len(qs)}}})
			slsk.Add(1)
			go func() {
				defer slsk.Done()
				ttl := time.Duration(a.Settings.Get().Behaviour.CacheMinutes) * time.Minute
				a.searchSoulseek(ctx, c.Slskd, qs, t.Artist.Title, ttl, func(r arr.SearchResult, src *SoulseekSource) (Release, bool) {
					rel := a.Verify.annotate(an.annotate(r, nil))
					rel.Soulseek = src
					return sess.merge(a.Blocklist().annotate(rel))
				}, send)
			}()
		}
		err := run(req, nil, func(ps []search.IndexerPlan) {
			send(SearchEvent{Type: "plan", Indexers: ps})
		})
		slsk.Wait()
		if err != nil && len(sess.All()) == 0 {
			return sess, err
		}
	}
	send(SearchEvent{Type: "done", MS: int(time.Since(start).Milliseconds()), Total: len(sess.All())})
	return sess, nil
}
