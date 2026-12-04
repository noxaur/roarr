package app

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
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
