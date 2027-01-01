package app

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

// RequestItem is a Seerr request enriched with title metadata and library
// links so the inbox can go straight to "fetch".
type RequestItem struct {
	ID          int        `json:"id"`
	Status      string     `json:"status"` // pending | approved | declined | failed | completed
	Kind        media.Kind `json:"kind"`
	Title       string     `json:"title"`
	Year        int        `json:"year,omitempty"`
	Poster      string     `json:"poster,omitempty"`
	TmdbID      int        `json:"tmdbId"`
	TvdbID      int        `json:"tvdbId,omitempty"`
	Seasons     []int      `json:"seasons,omitempty"`
	RequestedBy string     `json:"requestedBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	Is4K        bool       `json:"is4k,omitempty"`
	Available   string     `json:"available"` // unknown | pending | processing | partial | available
	InLibrary   bool       `json:"inLibrary"`
	LibraryID   int        `json:"libraryId,omitempty"`
}

var requestStatus = map[int]string{1: "pending", 2: "approved", 3: "declined", 4: "failed", 5: "completed"}
var mediaStatus = map[int]string{1: "unknown", 2: "pending", 3: "processing", 4: "partial", 5: "available"}

type titleKey struct {
	kind   media.Kind
	tmdbID int
}

type titleMeta struct {
	title  string
	year   int
	poster string
	at     time.Time
}

var (
	metaMu    sync.Mutex
	metaCache = map[titleKey]titleMeta{}
)

// Requests lists Seerr requests (newest first).
func (a *App) Requests(ctx context.Context, filter string) ([]RequestItem, error) {
	c := a.C()
	if c.Seerr == nil {
		return nil, fmt.Errorf("seerr %w", ErrNotConfigured)
	}
	if filter == "" {
		filter = "all"
	}
	reqs, _, err := c.Seerr.Requests(ctx, filter, "added", 60, 0)
	if err != nil {
		return nil, err
	}
	out := make([]RequestItem, len(reqs))
	for i, r := range reqs {
		kind, _ := media.Parse(r.Type)
		status := r.Media.Status
		if r.Is4K {
			status = r.Media.Status4K
		}
		it := RequestItem{ID: r.ID, Status: requestStatus[r.Status], Kind: kind, TmdbID: r.Media.TmdbID,
			RequestedBy: r.RequestedBy.DisplayName, CreatedAt: r.CreatedAt, Is4K: r.Is4K, Available: mediaStatus[status]}
		for _, s := range r.Seasons {
			it.Seasons = append(it.Seasons, s.SeasonNumber)
		}
		out[i] = it
	}

	// Recheck links after slow detail calls in case the library changed.
	// Each Seerr title is fetched at most once, including failed lookups.
	details := make(map[titleKey]*titleMeta)
	for {
		var pending []titleKey
		for i := range out {
			it := &out[i]
			d := DiscoverItem{Kind: it.Kind, TmdbID: it.TmdbID, TvdbID: reqs[i].Media.TvdbID}
			li := a.markLibrary(&d)
			it.InLibrary, it.LibraryID, it.TvdbID = d.InLibrary, d.LibraryID, d.TvdbID
			// A TVDB link alone doesn't establish which TMDB title Seerr requested.
			sameTitle := it.TmdbID > 0 && it.TmdbID == li.TmdbID && (it.Kind != media.TV || li.TvdbID == 0 || it.TvdbID == li.TvdbID && it.TvdbID > 0)
			// Relative MediaCover paths only work on the upstream server.
			remotePoster := strings.HasPrefix(li.Poster, "https://") || strings.HasPrefix(li.Poster, "http://")
			if sameTitle && li.ID > 0 && li.Year > 0 && strings.TrimSpace(li.Title) != "" && remotePoster {
				it.Title, it.Year, it.Poster = li.Title, li.Year, li.Poster
				continue
			}
			key := titleKey{it.Kind, it.TmdbID}
			if m := details[key]; m != nil {
				it.Title, it.Year, it.Poster = m.title, m.year, m.poster
			} else {
				details[key] = new(titleMeta)
				pending = append(pending, key)
			}
		}
		if len(pending) == 0 {
			return out, nil
		}
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8)
		for _, key := range pending {
			sem <- struct{}{}
			wg.Go(func() {
				defer func() { <-sem }()
				*details[key] = a.meta(ctx, c.Seerr, key)
			})
		}
		wg.Wait()
	}
}

func (a *App) meta(ctx context.Context, s *seerr.Client, key titleKey) titleMeta {
	metaMu.Lock()
	m, ok := metaCache[key]
	metaMu.Unlock()
	if ok && time.Since(m.at) < 24*time.Hour {
		return m
	}
	var res seerr.Summary
	path := fmt.Sprintf("/api/v1/%s/%d", key.kind, key.tmdbID)
	if err := s.Get(ctx, path, nil, &res); err != nil {
		slog.Debug("seerr meta failed", "path", path, "err", err)
		return titleMeta{title: fmt.Sprintf("TMDB %d", key.tmdbID)}
	}
	m = titleMeta{title: res.DisplayTitle(), year: res.Year(), poster: seerr.Poster(res.PosterPath, "w342"), at: time.Now()}
	metaMu.Lock()
	metaCache[key] = m
	metaMu.Unlock()
	return m
}

// RequestAction approves or declines a Seerr request.
func (a *App) RequestAction(ctx context.Context, id int, action string) error {
	c := a.C()
	if c.Seerr == nil {
		return fmt.Errorf("seerr %w", ErrNotConfigured)
	}
	switch action {
	case "approve":
		return c.Seerr.Approve(ctx, id)
	case "decline":
		return c.Seerr.Decline(ctx, id)
	}
	return fmt.Errorf("unknown action %q", action)
}

// SeerrAutoFetch reports whether roarr grabs approved Seerr requests: when
// SEERR_AUTO_FETCH is on, and always after a standalone takeover, because
// Seerr then has no Sonarr or Radarr to send them to.
func (a *App) SeerrAutoFetch() bool {
	s := a.Settings.Get()
	return s.Behaviour.SeerrAutoFetch || s.Import.OwnsLibrary()
}

// seerrLoop grabs newly approved Seerr requests with roarr's fast search
// (see SeerrAutoFetch).
func (a *App) seerrLoop(ctx context.Context) {
	path := filepath.Join(a.DataDir, "seerr-handled.json")
	handled := map[int]time.Time{}
	if !loadState(path, &handled) || handled == nil {
		handled = map[int]time.Time{}
	}
	t := time.NewTicker(90 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !a.SeerrAutoFetch() {
			continue
		}
		c := a.C()
		if c.Seerr == nil {
			continue
		}
		if a.seerrPass(ctx, c.Seerr, handled) {
			if b, err := json.Marshal(handled); err == nil {
				_ = writeState(path, b)
			}
		}
	}
}

// An approval updates a request even if it spent weeks in the inbox.
// Seerr exposes the modification time, but no separate approval time.
func recentApprovals(ctx context.Context, s *seerr.Client) ([]seerr.Request, error) {
	const size = 30
	since := time.Now().Add(-7 * 24 * time.Hour)
	var requests []seerr.Request
	for skip := 0; ; skip += size {
		page, total, err := s.Requests(ctx, "approved", "modified", size, skip)
		if err != nil {
			return requests, err
		}
		for _, r := range page {
			at := cmp.Or(r.UpdatedAt, r.CreatedAt)
			if at.IsZero() {
				continue
			}
			if at.Before(since) {
				return requests, nil
			}
			requests = append(requests, r)
		}
		if len(page) < size || total > 0 && skip+len(page) >= total {
			return requests, nil
		}
	}
}

func (a *App) seerrPass(ctx context.Context, s *seerr.Client, handled map[int]time.Time) bool {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	reqs, err := recentApprovals(rctx, s)
	cancel()
	if err != nil {
		slog.Warn("seerr auto-fetch: listing requests failed", "err", err)
	}
	changed := false
	for id, at := range handled {
		if time.Since(at) > 30*24*time.Hour { // far older than any request a pass looks at
			delete(handled, id)
			changed = true
		}
	}
	for _, r := range reqs {
		// The planner cannot select a separate 4K library or quality profile.
		if _, done := handled[r.ID]; done || r.Status != 2 || r.Is4K || r.Media.Status >= 5 {
			continue
		}
		kind, ok := media.Parse(r.Type)
		if !ok {
			continue
		}
		ar := AutoRequest{Kind: kind, TvdbID: r.Media.TvdbID, TmdbID: r.Media.TmdbID}
		if kind == media.Movie {
			if r.Media.Status == 4 || ar.TmdbID == 0 {
				continue
			}
			ar.MovieTmdb = []int{r.Media.TmdbID}
		} else {
			// Auto treats an empty list as a request for the entire show.
			if len(r.Seasons) == 0 {
				continue
			}
			for _, s := range r.Seasons {
				ar.Seasons = append(ar.Seasons, s.SeasonNumber)
			}
		}
		actx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		res, err := a.runAuto(actx, ar)
		cancel()
		if err != nil {
			slog.Warn("seerr auto-fetch failed, will retry", "request", r.ID, "err", err)
			continue
		}
		if res.unanswered {
			slog.Warn("seerr auto-fetch: no indexer answered, will retry", "request", r.ID)
			continue
		}
		handled[r.ID] = time.Now()
		changed = true
		slog.Info("seerr auto-fetch", "request", r.ID, "result", res.Message)
	}
	return changed
}
