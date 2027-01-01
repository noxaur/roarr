package app

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
)

// Recovery runs even with no open browser and verification turned off.
// A start can succeed while the next write still fails, so only retry on
// the next minute's poll, never on every watch-first or native tick.
func (a *App) recoveryLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pass, cancel := context.WithTimeout(ctx, 45*time.Second)
			a.recoverDownloads(pass)
			a.Native.cleanFinished(pass)
			cancel()
		}
	}
}

func (a *App) recoverDownloads(ctx context.Context) {
	c := a.C()
	if c.QBit == nil {
		return
	}
	ts, err := c.QBit.Errored(ctx)
	if err != nil {
		slog.WarnContext(ctx, "cannot check qBittorrent for interrupted downloads", "err", err)
		return
	}
	pending := map[string]bool{}
	for _, t := range ts {
		// The filter also includes missingFiles. Starting those can
		// redownload files someone intentionally moved or deleted.
		if t.State == "error" && t.Progress < 1 && qbit.IsSingleHash(t.Hash) {
			pending[strings.ToLower(t.Hash)] = true
		}
	}
	if len(pending) == 0 {
		return
	}

	tracked := map[string]bool{}
	a.Native.mu.Lock()
	for h := range pending {
		if j := a.Native.jobs[h]; j != nil && !j.final() && !a.Native.retiredLocked(j) {
			tracked[h] = true
		}
	}
	a.Native.mu.Unlock()
	a.Watch.mu.Lock()
	for h := range pending {
		if j := a.Watch.jobs[h]; j != nil && j.State != "done" && j.State != "failed" {
			tracked[h] = true
		}
	}
	a.Watch.mu.Unlock()
	for _, kind := range media.Kinds {
		cl := c.Arr(kind)
		if cl == nil || len(tracked) == len(pending) {
			continue
		}
		queue, err := cl.Queue(ctx, "")
		if err != nil {
			slog.WarnContext(ctx, "cannot check download queue for recovery", "service", cl.Service, "err", err)
			continue
		}
		for _, row := range queue {
			if h := strings.ToLower(row.DownloadID); pending[h] {
				tracked[h] = true
			}
		}
	}
	// Bound each form to about 43 KiB even after a large storage outage.
	for batch := range slices.Chunk(slices.Collect(maps.Keys(tracked)), 1000) {
		if err := c.QBit.Start(ctx, batch...); err != nil {
			slog.WarnContext(ctx, "could not restart interrupted downloads", "count", len(batch), "err", err)
		} else {
			slog.InfoContext(ctx, "asked qBittorrent to retry interrupted downloads", "count", len(batch))
		}
	}
}

// A hash can be added again while an older job is still in history.
// Match the original addition and category before removing any data.
func (n *Native) cleanFinished(ctx context.Context) {
	c := n.app.C()
	cfg := n.app.Settings.Get().Import
	if c.QBit == nil || cfg.Mode != "native" {
		return
	}
	retire := map[string]*NativeJob{}
	var hashes []string
	n.mu.Lock()
	for h, j := range n.jobs {
		if j.State == "done" && !j.replacing && (j.SeedAddedOn != 0 || j.Seen && j.Progress < 1) {
			retire[h] = j
			hashes = append(hashes, h)
		}
	}
	n.mu.Unlock()
	if len(hashes) == 0 {
		return
	}
	// Keep the hashes query below common proxy request-line limits.
	var ts []qbit.Torrent
	for batch := range slices.Chunk(hashes, 100) {
		rows, err := c.QBit.Torrents(ctx, batch...)
		if err != nil {
			slog.WarnContext(ctx, "cannot check finished downloads", "err", err)
			return
		}
		ts = append(ts, rows...)
	}
	pm := pathMap("QBIT_PATH_MAP", cfg.PathMap)
	changed := false
	for _, t := range ts {
		h := strings.ToLower(t.Hash)
		j := retire[h]
		n.mu.Lock()
		if j == nil || n.retiredLocked(j) || j.State != "done" {
			n.mu.Unlock()
			delete(retire, h)
			continue
		}
		owned := j.SeedAddedOn != 0
		if owned && (t.AddedOn != j.SeedAddedOn || t.Category == "" || t.Category != j.SeedCategory) {
			n.mu.Unlock()
			continue
		}
		// A selective import can finish before the client reports 100%.
		if j.Seen && j.Progress < 1 && t.Progress >= 1 {
			j.QState, j.Progress, j.Speed, j.Size = t.State, t.Progress, t.DLSpeed, t.Size
			j.CompletedAt = time.Now()
			changed = true
		}
		n.mu.Unlock()
		// Deletion is asynchronous. Keep polling until the torrent is gone.
		delete(retire, h)
		if !owned || t.Progress < 1 || (t.State != "stoppedUP" && t.State != "pausedUP") {
			continue
		}
		if !separateDownloads(pm.Map(t.SavePath), cfg.MovieRoot, cfg.TVRoot) {
			continue
		}
		if err := c.QBit.Delete(ctx, h, true); err != nil {
			slog.WarnContext(ctx, "cannot remove finished download", "hash", h, "err", err)
			continue
		}
		slog.InfoContext(ctx, "requested cleanup of finished download", "hash", h)
	}
	// Missing torrents and ones now owned by someone else also retire.
	if len(retire) > 0 {
		n.mu.Lock()
		for _, j := range retire {
			if j.SeedAddedOn != 0 {
				j.SeedAddedOn = 0
				changed = true
			}
		}
		n.mu.Unlock()
	}
	if changed {
		n.save()
	}
}

// qBittorrent deletes the whole payload, including skipped episodes.
// Never let a library path double as the download directory.
func separateDownloads(save string, roots ...string) bool {
	if !filepath.IsAbs(save) {
		return false
	}
	dir, err := filepath.EvalSymlinks(save)
	if err != nil {
		return false
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		library, err := filepath.EvalSymlinks(root)
		if os.IsNotExist(err) {
			library = filepath.Clean(root)
		} else if err != nil {
			return false
		}
		rel, err := filepath.Rel(library, dir)
		if err != nil || filepath.IsLocal(rel) {
			return false
		}
		rel, err = filepath.Rel(dir, library)
		if err != nil || filepath.IsLocal(rel) {
			return false
		}
	}
	return true
}
