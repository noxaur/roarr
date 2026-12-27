package app

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/media"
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
		if t.State == "error" && t.Progress < 1 {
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
	for h := range tracked {
		if err := c.QBit.Start(ctx, h); err != nil {
			slog.WarnContext(ctx, "could not restart interrupted download", "hash", h, "err", err)
		} else {
			slog.InfoContext(ctx, "asked qBittorrent to retry interrupted download", "hash", h)
		}
	}
}

// A hash can be added again while an older job is still in history.
// Match the original addition and category before removing any data.
func (n *Native) cleanFinished(ctx context.Context) {
	c := n.app.C()
	cfg := n.app.Settings.Get().Import
	if c.QBit == nil || cfg.Mode != "native" || cfg.Category == "" {
		return
	}
	retire := map[string]*NativeJob{}
	var hashes []string
	n.mu.Lock()
	for h, j := range n.jobs {
		if j.State == "done" && j.SeedAddedOn != 0 && !j.replacing {
			retire[h] = j
			hashes = append(hashes, h)
		}
	}
	n.mu.Unlock()
	if len(hashes) == 0 {
		return
	}
	ts, err := c.QBit.Torrents(ctx, hashes...)
	if err != nil {
		slog.WarnContext(ctx, "cannot check finished downloads", "err", err)
		return
	}
	for _, t := range ts {
		h := strings.ToLower(t.Hash)
		j := retire[h]
		n.mu.Lock()
		current := j != nil && !n.retiredLocked(j) && j.State == "done"
		same := current && t.AddedOn == j.SeedAddedOn && t.Category == cfg.Category
		n.mu.Unlock()
		if !same {
			continue
		}
		// Deletion is asynchronous. Keep polling until the torrent is gone.
		delete(retire, h)
		if t.Progress < 1 || (t.State != "stoppedUP" && t.State != "pausedUP") {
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
			j.SeedAddedOn = 0
		}
		n.mu.Unlock()
		n.save()
	}
}
