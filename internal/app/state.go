package app

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"
)

// loadState reads a JSON state file into v and reports whether it did. A
// file that does not decode is renamed aside, so the next save cannot
// overwrite what a person may still recover from it.
func loadState(path string, v any) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Error("cannot read state file; starting empty", "file", path, "err", err)
		}
		return false
	}
	if err := json.Unmarshal(b, v); err != nil {
		aside := path + ".corrupt-" + time.Now().Format("20060102-150405")
		if rerr := os.Rename(path, aside); rerr != nil {
			slog.Error("state file is not valid JSON and cannot be moved aside", "file", path, "err", err, "renameErr", rerr)
		} else {
			slog.Error("state file is not valid JSON; moved aside, starting empty", "file", path, "movedTo", aside, "err", err)
		}
		return false
	}
	return true
}

// A failed handoff to the main file can leave a complete, newer snapshot.
// Never load a .tmp file, which could be a partial write.
func loadJobs[T any](path string) (jobs []*T, retry bool) {
	if loadState(path+".pending", &jobs) {
		return jobs, true
	}
	jobs = nil
	if !loadState(path, &jobs) {
		return nil, false
	}
	return jobs, false
}

// The caller holds saveMu through the rename so an older snapshot cannot
// overtake a newer one. Allow job updates during disk I/O.
func writeJobState[T any](path string, mu *sync.Mutex, jobs map[string]*T, tracking, retry bool) error {
	mu.Lock()
	records := make([]*T, 0, len(jobs))
	for _, j := range jobs {
		records = append(records, j)
	}
	b, err := json.MarshalIndent(records, "", " ")
	mu.Unlock()
	if err != nil {
		return err
	}
	// The client may already be downloading a new job. If its first
	// save fails, keep a recovery snapshot where possible. Promote it
	// atomically on retry so a stale copy cannot revive a removed job.
	pending := path + ".pending"
	if retry {
		if err := writeState(pending, b); err != nil {
			return err
		}
		return os.Rename(pending, path)
	}
	err = writeState(path, b)
	if err != nil && tracking {
		if backupErr := writeState(pending, b); backupErr != nil {
			return errors.Join(err, backupErr)
		}
	}
	return err
}

// writeState replaces a state file atomically: a crash mid-write leaves the
// old file, never half of the new one.
func writeState(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := writeJobs(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// writeJobs is os.WriteFile; tests slow it down to widen race windows.
var writeJobs = os.WriteFile
