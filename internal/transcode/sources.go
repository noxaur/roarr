package transcode

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

const (
	sourceBatch    = 64
	removedMessage = "Source file was removed"
	storageWait    = "Waiting for access to the media folder"
	missingWait    = "Checking whether the source file was removed"
)

// SourcesRemoved records successful native deletions, even when the importer
// also pruned the empty folder. A running worker still owns its output.
func (m *Manager) SourcesRemoved(paths map[string]bool) {
	m.mu.Lock()
	changed := false
	for _, j := range m.jobs {
		if !paths[j.Path] {
			continue
		}
		switch j.State {
		case Queued:
			j.skipRemoved()
			changed = true
		case Running:
			j.removed, j.recheck = true, nil
			if a := m.active[j]; a != nil {
				a.stopping = true
				a.cancel()
			}
		}
	}
	m.mu.Unlock()
	if changed {
		m.save()
	}
}

func (j *Job) skipRemoved() {
	j.reset()
	j.waiting = ""
	j.State, j.FinishedAt, j.Message = Skipped, time.Now(), removedMessage
}

// Run separately from the scheduler. A slow mount must not delay a playback
// or schedule hold, and status requests never have to touch the media disk.
func (m *Manager) watchSources(ctx context.Context) {
	next := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
			next = m.checkSources(ctx, next)
		}
	}
}

// Check again on Resume even if the hold lasted less than one poll.
// Only the worker can clean up its temporary output and requeue the path.
func (m *Manager) checkPaused(j *Job, a *active) {
	file, err := os.Stat(j.Path)
	m.mu.Lock()
	defer m.mu.Unlock()
	a.checking = false
	if m.active[j] != a || a.stopping || !j.Paused {
		return
	}
	if err != nil || !sameFile(file, a.input) {
		a.stopping = true
		a.cancel()
		return
	}
	if !m.heldLocked() {
		if err := a.proc.Resume(); err != nil {
			slog.Warn("transcode: cannot resume ffmpeg", "file", filepath.Base(j.Path), "err", err)
			return
		}
		j.Paused = false
	}
}

type sourceCheck struct {
	job         *Job
	version     int
	knownDir    os.FileInfo
	checkAccess bool
}

func (m *Manager) checkSources(ctx context.Context, next int) int {
	m.mu.Lock()
	roots := m.opts.LibraryRoots
	var checks []sourceCheck
	for j, a := range m.active {
		if j.Paused && !a.stopping && !a.checking {
			a.checking = true
			m.workers.Go(func() { m.checkPaused(j, a) })
		}
	}
	for i, n := 0, 0; i < len(m.jobs) && n < sourceBatch; i++ {
		next %= len(m.jobs)
		j := m.jobs[next]
		next++
		if j.State == Queued {
			checks = append(checks, sourceCheck{job: j, version: j.version, knownDir: j.sourceDir, checkAccess: j.waiting == storageWait})
			n++
		}
	}
	m.mu.Unlock()

	changed := false
	for _, check := range checks {
		if ctx.Err() != nil {
			break
		}
		j := check.job
		file, dir := check.inspect(roots)
		m.mu.Lock()
		if j.State == Queued && j.version == check.version {
			switch {
			case file != nil:
				if j.waiting != "" {
					m.wake()
				}
				j.waiting, j.sourceDir = "", dir
			case dir == nil || j.sourceDir != nil && !os.SameFile(j.sourceDir, dir):
				j.waiting = storageWait
			case j.waiting == missingWait:
				j.skipRemoved()
				changed = true
			default:
				j.waiting, j.sourceDir = missingWait, dir
			}
		}
		m.mu.Unlock()
	}
	if changed {
		m.save()
	}
	return next
}

func readable(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// Only count a missing directory entry. A broken symlink, an inaccessible
// parent or a backup at the swap boundary is not proof of removal.
func (c sourceCheck) inspect(roots []string) (file, dir os.FileInfo) {
	path, knownDir := c.job.Path, c.knownDir
	file, err := os.Stat(path)
	if err == nil {
		if c.checkAccess && file.Mode().IsRegular() && !readable(path) {
			return nil, nil
		}
		if knownDir == nil || c.checkAccess {
			knownDir, _ = os.Stat(filepath.Dir(path))
		}
		return file, knownDir
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if _, err := os.Lstat(backupPath(path)); !errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	parent := filepath.Dir(path)
	dir, err = os.Stat(parent)
	if err != nil || !dir.IsDir() {
		return nil, nil
	}
	// On startup an unmounted share can look like an empty local folder.
	for _, root := range roots {
		if knownDir == nil && root != "" && filepath.Clean(root) == parent {
			d, err := os.Open(parent)
			if err != nil {
				return nil, nil
			}
			names, err := d.Readdirnames(1)
			d.Close()
			if err != nil || len(names) == 0 {
				return nil, nil
			}
			break
		}
	}
	return nil, dir
}
