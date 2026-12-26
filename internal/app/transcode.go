package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/transcode"
)

// Finished downloads are converted to AV1 in the background. Sonarr and
// Radarr record every import in their history, whoever did it (their own
// download handling or watch-first), so one poller of that history feeds the
// transcode queue. Native imports are not in that history; the after-import
// hook (importHooks) queues them.

func transcodeOptions(s config.Settings) transcode.Options {
	t := s.Transcode
	o := transcode.Options{Enabled: t.Enabled, Concurrency: t.Concurrency, Nice: t.Nice, CRF: t.CRF, Preset: t.Preset, FilmGrain: t.FilmGrain, MinSavings: t.MinSavings}
	for _, w := range t.Schedule {
		from, _ := config.ParseClock(w.From)
		to, _ := config.ParseClock(w.To)
		tw := transcode.Window{From: from, To: to}
		for _, d := range w.Days {
			tw.Days = append(tw.Days, time.Weekday(d))
		}
		o.Schedule = append(o.Schedule, tw)
	}
	return o
}

func (a *App) startTranscode(ctx context.Context) {
	a.Transcode = transcode.New(nil, a.Verify.Tools(), a.DataDir)
	a.Transcode.SetOptions(transcodeOptions(a.Settings.Get()))
	a.Settings.Subscribe(func(s config.Settings) { a.Transcode.SetOptions(transcodeOptions(s)) })
	a.Transcode.OnDone(a.afterTranscode)
	go a.Transcode.Loop(ctx)
	go a.transcodeImports(ctx)
}

// afterTranscode lets Sonarr/Radarr and Jellyfin see the new file.
func (a *App) afterTranscode(j transcode.Job) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := a.C()
	if j.TitleID > 0 {
		_ = c.rescan(ctx, j.Kind, j.TitleID)
	}
	if c.Jellyfin != nil {
		_ = c.Jellyfin.RefreshLibrary(ctx)
	}
	a.Library.Refresh(ctx)
}

// transcodeImports polls both *arr histories for new imports.
func (a *App) transcodeImports(ctx context.Context) {
	cursorPath := filepath.Join(a.DataDir, "transcode-cursor.json")
	cursor := map[string]int{}
	if !loadState(cursorPath, &cursor) {
		cursor = map[string]int{}
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	retryCursor := false
	for {
		c := a.C()
		for _, src := range []struct {
			name string
			cl   *arr.Client
		}{{"sonarr", sonarrClient(c)}, {"radarr", radarrClient(c)}} {
			if src.cl == nil {
				continue
			}
			last, seen := cursor[src.name]
			cl := src.cl
			fresh, next, err := newImports(func(page int) ([]arr.Import, error) {
				return cl.RecentImports(ctx, page, importPageSize)
			}, last, seen)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Debug("transcode: history", "service", src.name, "err", err)
				continue // cursor stays; the next poll retries everything
			}
			pm := pathMap("TRANSCODE_PATH_MAP", a.Settings.Get().Transcode.PathMap)
			items := make([]transcode.Item, 0, len(fresh))
			for _, im := range fresh {
				it := transcode.Item{Path: pm.Map(im.Path), Kind: media.TV, TitleID: im.SeriesID}
				if src.name == "radarr" {
					it.Kind, it.TitleID = media.Movie, im.MovieID
				}
				if l, ok := a.Library.Find(string(it.Kind) + ":" + strconv.Itoa(it.TitleID)); ok {
					it.Title = l.Title
				}
				items = append(items, it)
			}
			if err := a.Transcode.SubmitHistory(items); err != nil {
				slog.Warn("transcode: cannot save imports", "service", src.name, "err", err)
				continue
			}
			if next != last || !seen || retryCursor {
				cursor[src.name] = next
				b, _ := json.Marshal(cursor)
				err := writeState(cursorPath, b)
				retryCursor = err != nil
				if err != nil {
					slog.Warn("transcode: cannot save cursor", "err", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

const (
	importPageSize = 200
	importMaxPages = 50 // 10 000 imports between two polls is the most we follow
)

// newImports returns the imports newer than the cursor, oldest first, and
// the cursor to store. Without a cursor (first run) nothing is returned: the
// newest id, or 0 for an empty history, becomes the cursor so only later
// imports are converted. With one, history is read page by page until it
// reaches records at or below the cursor, so a backlog is never skipped. An
// error anywhere returns no imports and leaves the cursor alone.
func newImports(fetch func(page int) ([]arr.Import, error), last int, seen bool) ([]arr.Import, int, error) {
	next := last
	var fresh []arr.Import
	got := map[int]bool{}
	for page := 1; page <= importMaxPages; page++ {
		recs, err := fetch(page)
		if err != nil {
			return nil, last, err
		}
		reached := false
		for _, im := range recs {
			next = max(next, im.ID)
			if im.ID <= last {
				reached = true
			} else if seen && im.Path != "" && !got[im.ID] {
				got[im.ID] = true
				fresh = append(fresh, im)
			}
		}
		if !seen || reached || len(recs) < importPageSize {
			break
		}
	}
	// Oldest first, so episodes convert in the order they arrived.
	sort.Slice(fresh, func(i, k int) bool { return fresh[i].ID < fresh[k].ID })
	return fresh, next, nil
}

func sonarrClient(c *Clients) *arr.Client {
	if c.Sonarr == nil {
		return nil
	}
	return c.Sonarr.Client
}

func radarrClient(c *Clients) *arr.Client {
	if c.Radarr == nil {
		return nil
	}
	return c.Radarr.Client
}
