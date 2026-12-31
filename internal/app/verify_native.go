package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/verify"
)

// Source stays the original download path even when a recheck reads the
// library copy. It identifies the import and supplies the original claims.
type nativeVerification struct {
	Source    string           `json:"source"`
	Dest      string           `json:"dest,omitempty"`
	TitleKey  string           `json:"titleKey,omitempty"`
	Sidecars  []verify.Sidecar `json:"sidecars,omitempty"`
	Verdict   *verify.Verdict  `json:"verdict"`
	Dismissed bool             `json:"dismissed,omitempty"`
}

func (f nativeVerification) pending() bool {
	return f.Verdict != nil && slices.ContainsFunc(f.Verdict.Checks, func(c verify.Check) bool {
		return c.Name == "streams" && c.Level == verify.Skip
	})
}

func (r *VerifyRecord) pendingProbe() bool {
	return slices.ContainsFunc(r.native, nativeVerification.pending)
}

// A failed release still needs replacement. Otherwise show an outstanding
// probe before warnings, and never let a later pass hide either one.
func (f nativeVerification) priority() int {
	switch {
	case f.Dismissed:
		return -1
	case f.Verdict.Level == verify.Fail:
		return 4
	case f.pending():
		return 3
	case f.Verdict.Level == verify.Warn:
		return 2
	case f.Verdict.Level == verify.Skip:
		return 1
	}
	return 0
}

func (r *VerifyRecord) setNative(f nativeVerification) {
	if f.pending() {
		f.Dismissed = false
	}
	i := slices.IndexFunc(r.native, func(old nativeVerification) bool {
		return old.Source == f.Source || f.Dest != "" && old.Dest == f.Dest
	})
	if i < 0 {
		r.native = append(r.native, f)
	} else {
		r.native[i] = f
	}
	for _, other := range r.native {
		if other.priority() > f.priority() {
			f = other
		}
	}
	r.State, r.Verdict, r.outputPath, r.sidecars, r.Dismissed = "done", f.Verdict, f.Source, f.Sidecars, f.Dismissed
	if f.pending() {
		r.State = "pending"
	}
}

// Only the current candidate can authorize its placement. Native jobs
// already remember which videos finished importing on earlier polls.
func (v *Verification) beforeImport(ctx context.Context, c importer.Candidate) error {
	if c.Hash == "" || v == nil {
		return nil
	}
	hash := strings.ToLower(c.Hash)
	if !v.Enabled() {
		// Auto mode must not forget an outstanding probe after a restart
		// without ffprobe. An explicit off still takes effect immediately.
		r, ok := v.Record(hash)
		if v.app.Settings.Get().Verify.Enabled != nil || !ok || !r.pendingProbe() {
			return nil
		}
	}
	v.mu.Lock()
	r := v.recs[hash]
	if r == nil || r.Source != "roarr" {
		r = &VerifyRecord{Hash: hash, Source: "roarr", Kind: c.Title.Kind, TmdbID: c.Title.TMDB(), TvdbID: c.Title.TvdbID, Title: c.Title.Title, Release: c.Release, Added: time.Now(), State: "pending"}
		v.addLocked(r)
	}
	var previous nativeVerification
	for _, f := range r.native {
		if f.Source == c.Source {
			previous = f
			break
		}
	}
	dismissed := previous.Dismissed || r.Dismissed && c.Source == ""
	v.mu.Unlock()
	if dismissed {
		return nil
	}
	if previous.pending() {
		// A missing executable can stay down for hours. Avoid repeating
		// metadata requests and rewriting verify.json every two seconds.
		if _, err := exec.LookPath(v.Tools().FFprobe); err != nil {
			return probeWait(previous.Verdict.Summary)
		}
	}

	f := nativeVerification{Source: c.Source, Dest: c.Dest, TitleKey: c.Title.Key(), Verdict: previous.Verdict}
	for _, s := range c.Subtitles {
		f.Sidecars = append(f.Sidecars, verify.Sidecar{Name: s.File.Rel, Lang: verify.NormLang(s.Info.Lang), Forced: s.Info.Forced, Size: s.File.Size})
	}
	vctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	if err := v.checkNative(vctx, hash, &f, c.Source); err != nil {
		return fmt.Errorf("verification was interrupted: %v: %w", err, importer.ErrRetryLater)
	}
	switch {
	case f.pending():
		return probeWait(f.Verdict.Summary)
	case f.Verdict.Level == verify.Fail:
		return importer.BadRelease("failed verification: " + f.Verdict.Summary)
	}
	return nil
}

// A missing probe can outlast the grace period for a missing source file.
type probeWait string

func (w probeWait) Error() string {
	return "Waiting for verification. Retrying automatically. " + string(w)
}

func (probeWait) Unwrap() error { return importer.ErrRetryLater }

func (v *Verification) checkNative(ctx context.Context, hash string, f *nativeVerification, path string) error {
	file := verify.File{Name: filepath.Base(f.Source), Path: path}
	if info, err := os.Stat(path); err == nil {
		file.Size = info.Size()
	}
	return v.run(ctx, hash, []verify.File{file}, f, false, true)
}

// Older packs saved only their first verdict. Recover the other imports
// when the library can still tie that source to this title and hash.
func (v *Verification) legacyFiles(r VerifyRecord) []nativeVerification {
	store := v.app.Native.store
	title, ok := store.FindTitle(r.Kind, r.TvdbID, r.TmdbID)
	if !ok {
		return r.native
	}
	first := &r.native[0]
	files := r.native
	for _, file := range store.Files(title.Key()) {
		if file.Source == "" || !strings.EqualFold(file.Hash, r.Hash) {
			continue
		}
		if file.Source == first.Source {
			files[0].Dest, files[0].TitleKey = file.Path, file.TitleKey
			continue
		}
		f := nativeVerification{Source: file.Source, Dest: file.Path, TitleKey: file.TitleKey}
		stem := strings.TrimSuffix(filepath.Base(file.Path), filepath.Ext(file.Path))
		for _, path := range file.Subtitles {
			if info, err := os.Stat(path); err == nil {
				sub := importer.ParseSubtitle(filepath.Base(path), stem)
				f.Sidecars = append(f.Sidecars, verify.Sidecar{Name: filepath.Base(path), Lang: verify.NormLang(sub.Lang), Forced: sub.Forced, Size: info.Size()})
			}
		}
		files = append(files, f)
	}
	if files[0].Dest == "" {
		return r.native
	}
	return files
}

func (v *Verification) recheckNative(ctx context.Context, r VerifyRecord, pendingOnly bool) error {
	n := v.app.Native
	if n != nil && len(r.native) == 1 && r.native[0].Dest == "" {
		r.native = v.legacyFiles(r)
	}
	checked := false
	for _, f := range r.native {
		src := f.Source
		if pendingOnly && f.Verdict != nil && !f.pending() {
			continue
		}
		if pendingOnly || !fileExists(src) {
			// The import loop owns retries before placement. Once placed,
			// a replaced file or a sibling cannot stand in for this source.
			if n == nil || f.Dest == "" {
				continue
			}
			file, ok := n.store.Record(f.Dest)
			if !ok || file.TitleKey != f.TitleKey || !strings.EqualFold(file.Hash, r.Hash) || file.Source != f.Source || !fileExists(file.Path) {
				continue
			}
			src = file.Path
		}
		if err := v.checkNative(ctx, r.Hash, &f, src); err != nil {
			return err
		}
		checked = true
	}
	if !checked {
		return errors.New("the download's files are gone")
	}
	return nil
}
