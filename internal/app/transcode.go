package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/transcode"
)

// Finished downloads are converted in the background. Sonarr and
// Radarr record every import in their history, whoever did it (their own
// download handling or watch-first), so one poller of that history feeds the
// transcode queue. Native imports are not in that history; the after-import
// hook (importHooks) queues them.

func transcodeOptions(s config.Settings) transcode.Options {
	t := s.Transcode
	o := transcode.Options{Enabled: t.Enabled, Mode: t.Mode, Concurrency: t.Concurrency, Nice: t.Nice, CRF: t.CRF, Preset: t.Preset, FilmGrain: t.FilmGrain, MinSavings: t.MinSavings}
	o.LibraryRoots = []string{s.Import.TVRoot, s.Import.MovieRoot}
	for _, rule := range pathMap("TRANSCODE_PATH_MAP", t.PathMap) {
		o.LibraryRoots = append(o.LibraryRoots, rule.Local)
	}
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
	a.Transcode.NativeHardlink = func(path string) bool {
		if !a.Settings.Get().Import.Native() {
			return false
		}
		f, ok := a.Native.store.Record(path)
		return ok && f.Method == "hardlink" && f.Hash != ""
	}
	a.Transcode.Playback = func(ctx context.Context) (bool, error) {
		c := a.C().Jellyfin
		if c == nil || a.Settings.Get().Jellyfin.APIKey == "" {
			return false, nil
		}
		return c.Playing(ctx)
	}
	go a.Transcode.Loop(ctx)
	go a.transcodeImports(ctx)
}

// TitleTranscodes reports native jobs against the current file owner.
// Only the response gets a title ID. A stored ID would trigger an Arr rescan.
func (a *App) TitleTranscodes(kind media.Kind, id int) transcode.Status {
	if a.Native == nil || !a.Settings.Get().Import.Native() {
		return a.Transcode.StatusFor(kind, id)
	}
	var item LibraryItem
	if a.C().Arr(kind) != nil {
		// Sonarr or Radarr keeps the library, but roarr also imports files.
		var ok bool
		item, ok = a.Library.Find(string(kind) + ":" + strconv.Itoa(id))
		if !ok {
			return a.Transcode.StatusFor(kind, id)
		}
	}
	owns := func(path string) bool {
		file, ok := a.Native.store.Record(path)
		if !ok {
			return false
		}
		owner, ok := a.Native.store.Title(file.TitleKey)
		if !ok || owner.Kind != kind {
			return false
		}
		if item.ID == 0 {
			return NativeID(owner) == id
		}
		return item.matchesNative(owner)
	}
	st := a.Transcode.StatusFor(kind, item.ID, 0)
	pending := st.Jobs[:0]
	for _, j := range st.Jobs {
		if j.TitleID != 0 || owns(j.Path) {
			j.TitleID = id
			pending = append(pending, j)
		}
	}
	st.Jobs = pending
	return st
}

// afterTranscode lets Sonarr/Radarr and Jellyfin see the new file.
func (a *App) afterTranscode(j transcode.Job, input, result os.FileInfo) {
	if j.TitleID == 0 && a.Native != nil {
		a.Native.libMu.Lock()
		err := a.Native.store.Converted(j.Path, input, result)
		a.Native.libMu.Unlock()
		if err != nil {
			slog.Warn("native: could not record converted video", "path", j.Path, "err", err)
		}
	}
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

func (a *App) transcodeImports(ctx context.Context) {
	cursorPath := filepath.Join(a.DataDir, "transcode-cursor.json")
	var cursor map[string]int
	if !loadState(cursorPath, &cursor) || cursor == nil {
		cursor = map[string]int{}
	}
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	retryCursor := false
	for {
		c := a.C()
		for _, kind := range media.Kinds {
			cl := c.Arr(kind)
			if cl == nil {
				continue
			}
			name := cl.Service
			key := fmt.Sprintf("%s@%x", name, sha256.Sum256([]byte(cl.Base)))
			last, bound := cursor[key]
			seen := bound
			if !bound {
				// Older state only recorded the service name.
				last, seen = cursor[name]
			}
			fresh, next, err := newImports(func(page int) ([]arr.Import, error) {
				return cl.RecentImports(ctx, page, importPageSize)
			}, last, seen)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Debug("transcode: history", "service", name, "err", err)
				continue // cursor stays; the next poll retries everything
			}
			pm := pathMap("TRANSCODE_PATH_MAP", a.Settings.Get().Transcode.PathMap)
			items := make([]transcode.Item, 0, len(fresh))
			for _, im := range fresh {
				it := transcode.Item{Path: pm.Map(im.Path), Kind: kind, TitleID: im.SeriesID}
				if kind == media.Movie {
					it.TitleID = im.MovieID
				}
				if l, ok := a.Library.Find(string(it.Kind) + ":" + strconv.Itoa(it.TitleID)); ok {
					it.Title = l.Title
				}
				items = append(items, it)
			}
			if err := a.Transcode.SubmitHistory(items); err != nil {
				slog.Warn("transcode: cannot save imports", "service", name, "err", err)
				continue
			}
			if bound && next == last && !retryCursor {
				continue
			}
			if !bound {
				for k := range cursor {
					if k == name || strings.HasPrefix(k, name+"@") {
						delete(cursor, k)
					}
				}
			}
			cursor[key] = next
			b, _ := json.Marshal(cursor)
			err = writeState(cursorPath, b)
			retryCursor = err != nil
			if err != nil {
				slog.Warn("transcode: cannot save cursor", "err", err)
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
