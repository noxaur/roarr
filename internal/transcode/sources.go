package transcode

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/noxaur/roarr/internal/verify"
)

const (
	sourceBatch    = 64
	removedMessage = "Source file was removed"
	seedWait       = "Waiting for the download hardlink to be removed"
	storageWait    = "Waiting for access to the media folder"
	missingWait    = "Checking whether the source file was removed"
)

// SourcesRemoved records successful native deletions, even when the importer
// also pruned the empty folder. A running worker still owns its output.
func (m *Manager) SourcesRemoved(paths map[string]bool) {
	m.mu.Lock()
	var checks []sourceCheck
	for _, j := range m.jobs {
		if paths[j.Path] && (j.State == Queued || j.State == Running) {
			checks = append(checks, sourceCheck{job: j, version: j.version})
		}
	}
	m.mu.Unlock()

	// An Arr import can reuse the name while a native batch is deleting
	// other files. A newer submission also invalidates this last check.
	changed := false
	for _, check := range checks {
		j := check.job
		if _, err := os.Lstat(j.Path); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		m.mu.Lock()
		if j.version != check.version {
			m.mu.Unlock()
			continue
		}
		switch j.State {
		case Queued:
			j.skipRemoved()
			changed = true
		case Running:
			j.SourceRemoved, j.recheck = true, nil
			changed = true
			if a := m.active[j]; a != nil {
				a.stopping = true
				a.cancel()
			}
		}
		m.mu.Unlock()
	}
	if changed {
		m.save()
	}
}

func (j *Job) skipRemoved() {
	j.reset()
	j.SourceRemoved = true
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
	job      *Job
	version  int
	knownDir os.FileInfo
	waiting  string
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
			checks = append(checks, sourceCheck{
				job: j, version: j.version, knownDir: j.sourceDir,
				waiting: j.waiting,
			})
			n++
		}
	}
	m.mu.Unlock()

	changed := false
	mounted := make(map[string]bool)
	for _, check := range checks {
		if ctx.Err() != nil {
			break
		}
		j := check.job
		file, dir := check.inspect(roots, mounted)
		shared := check.waiting == seedWait && file != nil && file.Mode().IsRegular() && !singleLink(j.Path, file)
		m.mu.Lock()
		if j.State == Queued && j.version == check.version {
			switch {
			case shared && m.opts.hardware():
				j.sourceDir = dir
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
func (c sourceCheck) inspect(roots []string, mounted map[string]bool) (file, dir os.FileInfo) {
	path, knownDir := c.job.Path, c.knownDir
	file, err := os.Stat(path)
	if err == nil {
		if c.waiting == storageWait && file.Mode().IsRegular() && !readable(path) {
			return nil, nil
		}
		if knownDir == nil || c.waiting == storageWait {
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
	// An unmounted share can still have a local directory and marker
	// files. Require actual media when the mount itself is the parent.
	for _, root := range roots {
		if knownDir != nil || root == "" || filepath.Clean(root) != parent {
			continue
		}
		if _, seen := mounted[parent]; !seen {
			mounted[parent] = hasMedia(parent)
		}
		if !mounted[parent] {
			return nil, nil
		}
		break
	}
	// A failed cancellation cleanup must not strand partial output. The
	// first observation holds this path out of the scheduler until now.
	if c.waiting == missingWait && os.SameFile(knownDir, dir) {
		if err := discardTemp(path, tempPath(path)); err != nil {
			return nil, nil
		}
	}
	return nil, dir
}

func hasMedia(dir string) bool {
	d, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer d.Close()
	entries, err := d.ReadDir(sourceBatch)
	return err == nil && slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		return e.Type().IsRegular() && verify.IsVideo(e.Name())
	})
}
