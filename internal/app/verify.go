package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/httpx"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/verify"
)

// Media verification: every download the *arrs queue is followed until its
// files are on disk, then checked with ffprobe/ffmpeg (internal/verify). A
// pack is judged by its first episode as soon as that file is complete, so a
// fake is caught long before the whole pack has downloaded. A release that
// fails is thrown away, blocklisted and re-grabbed at once. A native
// download is checked one video at a time before placement, and the native
// backend replaces a failed release.

// VerifyRecord is one download followed by the verifier.
type VerifyRecord struct {
	Hash       string          `json:"hash"`   // download id, lowercase
	Source     string          `json:"source"` // sonarr | radarr | roarr (native import)
	Kind       media.Kind      `json:"kind"`
	SeriesID   int             `json:"seriesId,omitempty"`
	MovieID    int             `json:"movieId,omitempty"`
	TvdbID     int             `json:"tvdbId,omitempty"`
	TmdbID     int             `json:"tmdbId,omitempty"` // movies, and native imports, which have no *arr id
	EpisodeIDs []int           `json:"episodeIds,omitempty"`
	Title      string          `json:"title"`
	Release    string          `json:"release"`
	Added      time.Time       `json:"added"`
	State      string          `json:"state"` // pending | checking | done
	Verdict    *verify.Verdict `json:"verdict,omitempty"`
	Dismissed  bool            `json:"dismissed,omitempty"` // a person accepted it despite the verdict
	Rejected   bool            `json:"rejected,omitempty"`  // thrown away and re-grabbed, whatever the verdict
	Regrab     *VerifyRegrab   `json:"regrab,omitempty"`

	FileVerdicts map[string]*verify.Verdict `json:"fileVerdicts,omitempty"` // native TV problems by library filename

	native     []nativeVerification
	outputPath string
	sidecars   []verify.Sidecar
	planned    []int // qBittorrent file indices selected by watch-first
	runtimeMin int   // all videos in a native pack use the same expected episode length
	seen       time.Time
	triedEarly bool // checked once before the torrent finished
}

// Keep the original download location and subtitle selection in verify.json
// without adding the client's paths to API responses.
type savedVerification struct {
	*VerifyRecord
	OutputPath string               `json:"outputPath,omitempty"`
	Sidecars   []verify.Sidecar     `json:"sidecars,omitempty"`
	Planned    []int                `json:"planned,omitempty"`
	Native     []nativeVerification `json:"native,omitempty"`
}

// Failed reports a failing verdict nobody has dismissed.
func (r VerifyRecord) Failed() bool {
	return r.Verdict != nil && r.Verdict.Level == verify.Fail && !r.Dismissed
}

// Blocked reports a release roarr must not pick again.
func (r VerifyRecord) Blocked() bool { return r.Rejected || r.Failed() }

// VerifyRegrab records a replacement grab.
type VerifyRegrab struct {
	At      time.Time   `json:"at"`
	Auto    bool        `json:"auto"` // started by a failing verdict, not a person
	Message string      `json:"message"`
	Note    string      `json:"note,omitempty"` // which library files were deleted or kept
	Error   string      `json:"error,omitempty"`
	Result  *AutoResult `json:"result,omitempty"`
}

type Verification struct {
	app    *App
	path   string
	tools  verify.Tools
	runner verify.Runner
	sem    chan struct{} // one verification at a time: ffmpeg is heavy

	mu    sync.Mutex
	recs  map[string]*VerifyRecord
	rev   uint64 // advance under mu when Records can change
	dirty bool   // includes private fields the live feed never sees

	blockedRev       uint64
	blockedByHash    map[string]*VerifyRecord
	blockedByRelease map[string]*VerifyRecord

	// saveMu makes snapshot, write and rename one step, so an older
	// snapshot never replaces a newer file.
	saveMu sync.Mutex
}

func newVerification(a *App, dir string) *Verification {
	v := &Verification{app: a, path: filepath.Join(dir, "verify.json"), tools: verify.FindTools(), runner: verify.ExecRunner{}, sem: make(chan struct{}, 1), recs: map[string]*VerifyRecord{}}
	var recs []savedVerification
	if loadState(v.path, &recs) {
		for _, entry := range recs {
			r := entry.VerifyRecord
			if r == nil {
				continue
			}
			r.outputPath, r.sidecars, r.planned = entry.OutputPath, entry.Sidecars, entry.Planned
			if r.Source == "roarr" {
				r.native = entry.Native
				if len(r.native) == 0 && r.Verdict != nil {
					// Before per-file checks, only the first import was recorded.
					r.setNative(nativeVerification{Source: cmp.Or(r.outputPath, r.Verdict.File), Sidecars: r.sidecars, Verdict: r.Verdict, Dismissed: r.Dismissed})
				}
			}
			if r.State == "checking" {
				r.State = "pending"
			}
			r.triedEarly = r.State == "pending" && r.Verdict != nil && r.Verdict.Level == verify.Skip
			v.recs[r.Hash] = r
		}
	}
	if v.tools.FFprobe == "" {
		slog.Info("media verification: ffprobe not found")
	}
	return v
}

// Tools reports the ffprobe/ffmpeg binaries in use.
func (v *Verification) Tools() verify.Tools {
	if v.tools.FFprobe == "" {
		return verify.FindTools()
	}
	return v.tools
}

// Enabled reports whether downloads are verified: the setting, or when it
// is unset, whether ffprobe is installed.
func (v *Verification) Enabled() bool {
	if v == nil {
		return false
	}
	s := v.app.Settings.Get()
	if s.Verify.Enabled != nil && !*s.Verify.Enabled {
		return false
	}
	if !s.Import.Native() {
		return v.tools.FFprobe != ""
	}
	// A configured native probe may be absent while its mount is down.
	return s.Verify.Enabled != nil || strings.TrimSpace(os.Getenv("FFPROBE_PATH")) != "" || v.Tools().FFprobe != ""
}

func (v *Verification) revision() uint64 {
	if v == nil {
		return 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.rev
}

// Records lists records, newest first. seriesID/movieID filter when non-zero.
func (v *Verification) Records(seriesID, movieID int) []VerifyRecord {
	if v == nil {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]VerifyRecord, 0, len(v.recs))
	for _, r := range v.recs {
		if seriesID != 0 && r.SeriesID != seriesID || movieID != 0 && r.MovieID != movieID {
			continue
		}
		out = append(out, copyRecord(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].newerThan(&out[j]) })
	return out
}

func (r *VerifyRecord) newerThan(other *VerifyRecord) bool {
	if n := r.Added.Compare(other.Added); n != 0 {
		return n > 0
	}
	return r.Hash < other.Hash
}

// Record returns one record by download id.
func (v *Verification) Record(hash string) (VerifyRecord, bool) {
	if v == nil {
		return VerifyRecord{}, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	r, ok := v.recs[strings.ToLower(hash)]
	if !ok {
		return VerifyRecord{}, false
	}
	return copyRecord(r), true
}

func copyRecord(r *VerifyRecord) VerifyRecord {
	cp := *r
	cp.EpisodeIDs = append([]int(nil), r.EpisodeIDs...)
	cp.native = slices.Clone(r.native)
	if r.Kind == media.TV {
		for _, f := range r.native {
			if f.Dest != "" && f.Verdict != nil && f.priority() >= 2 {
				if cp.FileVerdicts == nil {
					cp.FileVerdicts = map[string]*verify.Verdict{}
				}
				cp.FileVerdicts[filepath.Base(f.Dest)] = f.Verdict
			}
		}
	}
	return cp
}

// verificationKey preserves strings.EqualFold, including fold sets like
// S/s/ſ. Use lowercase for ASCII so magnet IDs are already keys.
func verificationKey(s string) string {
	return strings.Map(func(r rune) rune {
		for r > unicode.MaxASCII {
			next := unicode.SimpleFold(r)
			if next <= r && next > unicode.MaxASCII {
				return next
			}
			r = next
		}
		return unicode.ToLower(r)
	}, s)
}

func (v *Verification) indexBlockedLocked() {
	v.blockedByHash = make(map[string]*VerifyRecord)
	v.blockedByRelease = make(map[string]*VerifyRecord)
	// When several downloads match, show the first one in verification history.
	index := func(byKey map[string]*VerifyRecord, key string, r *VerifyRecord) {
		key = verificationKey(key)
		if prev := byKey[key]; prev == nil || r.newerThan(prev) {
			byKey[key] = r
		}
	}
	for _, r := range v.recs {
		if !r.Blocked() {
			continue
		}
		index(v.blockedByHash, r.Hash, r)
		index(v.blockedByRelease, r.Release, r)
	}
	v.blockedRev = v.rev
}

// annotate marks a search result whose release failed verification, so the
// planner skips it and the release list shows why.
func (v *Verification) annotate(rel Release, otherHashes ...string) Release {
	if v == nil {
		return rel
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.blockedByHash == nil || v.blockedRev != v.rev {
		v.indexBlockedLocked()
	}
	if len(v.blockedByHash) == 0 {
		return rel
	}
	var r *VerifyRecord
	if rel.InfoHash != "" {
		r = v.blockedByHash[verificationKey(rel.InfoHash)]
	}
	for _, hash := range otherHashes {
		if r != nil {
			break
		}
		r = v.blockedByHash[hash]
	}
	if r == nil {
		r = v.blockedByRelease[verificationKey(rel.Title)]
	}
	if r != nil {
		reason := "thrown away after download"
		if r.Failed() {
			reason = "failed verification: " + r.Verdict.Summary
		}
		rel.Rejected = true
		rel.Reasons = append(rel.Reasons, reason)
	}
	return rel
}

// Dismiss accepts the download's current verdict.
func (v *Verification) Dismiss(hash string) (VerifyRecord, error) {
	return v.DismissFile(hash, "")
}

// DismissFile accepts a single native episode file when its badge shows
// a different verdict from the one on the download.
func (v *Verification) DismissFile(hash, filename string) (VerifyRecord, error) {
	v.saveMu.Lock()
	defer v.saveMu.Unlock()
	v.mu.Lock()
	r := v.recs[strings.ToLower(hash)]
	if r == nil {
		v.mu.Unlock()
		return VerifyRecord{}, fmt.Errorf("download %s not verified", hash)
	}
	// Searches must still see the rejection while the write is in flight.
	dismissed := *r
	apply := func(rec *VerifyRecord) { rec.Dismissed, rec.Rejected = true, false }
	if len(r.native) > 0 {
		i := slices.IndexFunc(r.native, func(f nativeVerification) bool {
			if filename != "" {
				return filepath.Base(f.Dest) == filename
			}
			return f.Source == r.outputPath
		})
		if i < 0 || r.native[i].pending() {
			v.mu.Unlock()
			return VerifyRecord{}, ErrVerifyNotReady
		}
		dismissed.native = slices.Clone(r.native)
		f := r.native[i]
		f.Dismissed = true
		apply = func(rec *VerifyRecord) {
			if rec.native[i].Verdict == f.Verdict {
				if filename == "" {
					rec.Rejected = false
				}
				rec.setNative(f)
			}
		}
	}
	apply(&dismissed)
	b, err := v.marshalLocked(&dismissed)
	v.mu.Unlock()
	if err == nil {
		err = writeState(v.path, b)
	}
	if err != nil {
		return VerifyRecord{}, fmt.Errorf("could not save dismissal: %w", err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	apply(r)
	v.rev++
	return copyRecord(r), nil
}

func (v *Verification) mustRecord(hash string) VerifyRecord {
	r, _ := v.Record(hash)
	return r
}

func (v *Verification) marshalLocked(dismissed *VerifyRecord) ([]byte, error) {
	recs := make([]savedVerification, 0, len(v.recs))
	for _, r := range v.recs {
		if dismissed != nil && r.Hash == dismissed.Hash {
			r = dismissed
		}
		recs = append(recs, savedVerification{VerifyRecord: r, OutputPath: r.outputPath, Sidecars: r.sidecars, Planned: r.planned, Native: r.native})
	}
	return json.MarshalIndent(recs, "", " ")
}

func (v *Verification) save() error {
	v.saveMu.Lock()
	defer v.saveMu.Unlock()
	v.mu.Lock()
	v.dirty = false
	b, err := v.marshalLocked(nil)
	v.mu.Unlock()
	if err == nil {
		err = writeState(v.path, b)
	}
	if err != nil {
		slog.Error("could not save verify state", "err", err)
		v.mu.Lock()
		v.dirty = true
		v.mu.Unlock()
		return fmt.Errorf("could not save verification state: %w", err)
	}
	return nil
}

func (v *Verification) loop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !v.Enabled() {
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
		v.tick(tctx)
		cancel()
	}
}

// tick learns new downloads from the queues and verifies the ready ones.
func (v *Verification) tick(ctx context.Context) {
	c := v.app.C()
	qctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	if c.Sonarr != nil {
		q, err := c.Sonarr.Queue(qctx, "includeSeries")
		if c.QBit != nil && v.app.Watch != nil {
			direct := v.followDirect()
			q = slices.DeleteFunc(q, func(it arr.QueueRecord) bool { return direct[strings.ToLower(it.DownloadID)] })
		}
		if err == nil {
			v.learn("sonarr", q)
		}
	}
	if c.Radarr != nil {
		if q, err := c.Radarr.Queue(qctx, "includeMovie"); err == nil {
			v.learn("radarr", q)
		}
	}
	cancel()
	v.prune()

	v.mu.Lock()
	dirty := v.dirty
	var pending []VerifyRecord
	for _, r := range v.recs {
		if r.State == "pending" || r.State == "done" && r.pendingProbe() {
			pending = append(pending, copyRecord(r))
		}
	}
	v.mu.Unlock()
	if dirty {
		v.save()
	}
	if len(pending) == 0 {
		return
	}
	torrents := map[string]qbit.Torrent{}
	listFailed := false
	if c.QBit != nil {
		var hashes []string
		for _, r := range pending {
			if r.Source != "roarr" && len(r.Hash) == 40 {
				hashes = append(hashes, r.Hash)
			}
		}
		if len(hashes) > 0 {
			tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			ts, err := c.QBit.Torrents(tctx, hashes...)
			cancel()
			if err != nil {
				listFailed = true
				slog.WarnContext(ctx, "verify: cannot list torrents", "err", err)
			} else {
				for _, t := range ts {
					torrents[strings.ToLower(t.Hash)] = t
				}
			}
		}
	}
	pm := pathMap("VERIFY_PATH_MAP", v.app.Settings.Get().Verify.PathMap)
	for _, r := range pending {
		if ctx.Err() != nil {
			return
		}
		if r.Source == "roarr" {
			v.recheckNative(ctx, r, true)
			continue
		}
		if listFailed && len(r.Hash) == 40 {
			continue
		}
		var files []verify.File
		ready, final := false, true
		if t, ok := torrents[r.Hash]; ok {
			final = t.Progress >= 1
			if final || !r.triedEarly {
				var err error
				files, ready, err = torrentFiles(ctx, c, t, r, pm)
				if err != nil {
					slog.WarnContext(ctx, "verify: cannot read torrent files", "hash", r.Hash, "err", err)
					continue
				}
			}
			if added := time.Unix(t.AddedOn, 0); t.AddedOn > 0 && r.Added != added {
				v.update(r.Hash, func(rec *VerifyRecord) { rec.Added = added })
			}
		} else if len(r.planned) == 0 && r.outputPath != "" {
			files = walkFiles(pm.Map(r.outputPath))
			ready = len(files) > 0
		}
		if !ready {
			continue
		}
		v.run(ctx, r.Hash, files, nil, true, final)
	}
}

// Direct packs can finish before Sonarr ever sees them. If a queue row
// does arrive, the watch plan still decides which episodes to verify.
func (v *Verification) followDirect() map[string]bool {
	direct := map[string]bool{}
	for _, job := range v.app.Watch.Jobs() {
		if !job.AddedPaused || job.Hash == "" {
			continue
		}
		direct[job.Hash] = true
		if job.AlternateID != "" {
			direct[job.AlternateID] = true
			continue
		}
		if !job.Started {
			continue
		}
		ids := map[int]bool{}
		var planned []int
		for _, f := range job.Files {
			if f.Skipped || len(f.EpisodeIDs) == 0 {
				continue
			}
			planned = append(planned, f.Index)
			for _, id := range f.EpisodeIDs {
				ids[id] = true
			}
		}
		if len(ids) > 0 {
			v.follow(VerifyRecord{
				Hash: job.Hash, Source: "sonarr", Kind: media.TV, SeriesID: job.SeriesID, TvdbID: job.TvdbID,
				Title: job.SeriesTitle, Release: job.Title, EpisodeIDs: slices.Sorted(maps.Keys(ids)), Added: job.Created, planned: planned,
			})
		}
	}
	return direct
}

// learn adds new downloads from an *arr queue.
func (v *Verification) learn(source string, q []arr.QueueRecord) {
	now := time.Now()
	for _, it := range q {
		if it.DownloadID == "" {
			continue
		}
		r := VerifyRecord{Hash: strings.ToLower(it.DownloadID), Source: source, Release: it.Title, Added: now}
		if source == "sonarr" {
			r.Kind, r.SeriesID = media.TV, it.SeriesID
			if it.Series != nil {
				r.SeriesID = cmp.Or(r.SeriesID, it.Series.ID)
				r.Title, r.TvdbID = it.Series.Title, it.Series.TvdbID
			}
			ep := it.EpisodeID
			if ep == 0 && it.Episode != nil {
				ep = it.Episode.ID
			}
			if ep != 0 {
				r.EpisodeIDs = []int{ep}
			}
		} else {
			r.Kind, r.MovieID = media.Movie, it.MovieID
			if it.Movie != nil {
				r.MovieID = cmp.Or(r.MovieID, it.Movie.ID)
				r.Title, r.TmdbID = it.Movie.Title, it.Movie.TmdbID
			}
		}
		if strings.EqualFold(it.Status, "completed") {
			r.outputPath = it.OutputPath
		}
		v.follow(r)
	}
}

func (v *Verification) follow(in VerifyRecord) {
	v.mu.Lock()
	defer v.mu.Unlock()
	r := v.recs[in.Hash]
	if r == nil {
		in.State, in.seen = "pending", time.Now()
		v.addLocked(&in)
		return
	}
	if in.Source != r.Source ||
		r.SeriesID != 0 && in.SeriesID != 0 && r.SeriesID != in.SeriesID ||
		r.MovieID != 0 && in.MovieID != 0 && r.MovieID != in.MovieID ||
		r.TvdbID != 0 && in.TvdbID != 0 && r.TvdbID != in.TvdbID ||
		r.TmdbID != 0 && in.TmdbID != 0 && r.TmdbID != in.TmdbID {
		return
	}
	r.seen = time.Now()

	// The first queue row can arrive before the download is identified.
	prev := *r
	r.outputPath = cmp.Or(in.outputPath, r.outputPath)
	r.Release = cmp.Or(r.Release, in.Release)
	r.SeriesID, r.MovieID = cmp.Or(r.SeriesID, in.SeriesID), cmp.Or(r.MovieID, in.MovieID)
	r.TvdbID, r.TmdbID = cmp.Or(r.TvdbID, in.TvdbID), cmp.Or(r.TmdbID, in.TmdbID)
	r.Title = cmp.Or(r.Title, in.Title)
	// A queue row can include episodes watch-first left in the library.
	if len(in.planned) > 0 {
		r.planned, r.EpisodeIDs = in.planned, in.EpisodeIDs
	} else if len(r.planned) == 0 {
		for _, id := range in.EpisodeIDs {
			if !slices.Contains(r.EpisodeIDs, id) {
				r.EpisodeIDs = append(r.EpisodeIDs, id)
			}
		}
	}
	if prev.Release != r.Release || prev.Title != r.Title ||
		prev.SeriesID != r.SeriesID || prev.MovieID != r.MovieID || prev.TvdbID != r.TvdbID || prev.TmdbID != r.TmdbID ||
		!slices.Equal(prev.EpisodeIDs, r.EpisodeIDs) {
		v.rev++
		v.dirty = true
	} else if prev.outputPath != r.outputPath || !slices.Equal(prev.planned, r.planned) {
		v.dirty = true
	}
}

// prune forgets verdicts after 30 days and downloads that never finished.
func (v *Verification) prune() {
	v.mu.Lock()
	for k, r := range v.recs {
		old := r.State == "done" && time.Since(r.Added) > 30*24*time.Hour ||
			r.State == "pending" && time.Since(r.Added) > 7*24*time.Hour && time.Since(r.seen) > time.Hour
		// A completed native download awaiting ffprobe can outlive both
		// the queue and the seed. Its library copy can still be checked.
		if old && !r.pendingProbe() {
			delete(v.recs, k)
			v.rev++
			v.dirty = true
		}
	}
	v.mu.Unlock()
}

func (v *Verification) addLocked(r *VerifyRecord) {
	v.recs[r.Hash] = r
	v.rev++
	v.dirty = true
}

func (v *Verification) update(hash string, fn func(*VerifyRecord)) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	r, ok := v.recs[hash]
	if ok {
		fn(r)
		v.rev++
		v.dirty = true
	}
	return ok
}

// torrentFiles lists a torrent's files as roarr sees them, and whether the
// download is ready to judge: finished, or its first episode is, or its file
// list alone already shows junk.
func torrentFiles(ctx context.Context, c *Clients, t qbit.Torrent, r VerifyRecord, pm importer.PathMap) ([]verify.File, bool, error) {
	if err := t.StorageError(); err != nil {
		return nil, false, err
	}
	fctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	qf, err := c.QBit.Files(fctx, t.Hash)
	cancel()
	if err != nil || len(qf) == 0 {
		return nil, false, err
	}
	files := make([]verify.File, 0, len(qf))
	finished := map[string]bool{}
	planned := set(r.planned)
	matched := len(planned) == 0
	for _, f := range qf {
		name := strings.TrimSuffix(filepath.ToSlash(f.Name), ".!qB")
		if verify.IsVideo(name) {
			if f.Priority == qbit.PrioSkip || len(planned) > 0 && !planned[f.Index] {
				continue
			}
			matched = true
			finished[name] = f.Progress >= 1
		}
		files = append(files, verify.File{Name: name, Size: f.Size, Path: pm.Map(joinClientPath(t.SavePath, name))})
	}
	// A missing selection says nothing about the media. Executables still
	// count even if they were deselected.
	if !matched && !slices.ContainsFunc(files, func(f verify.File) bool { return verify.IsExecutable(f.Name) }) {
		return nil, false, nil
	}
	if t.Progress >= 1 {
		return files, true, nil
	}
	payload, videos := verify.CheckPayload(files)
	if payload.Level == verify.Fail {
		return files, true, nil
	}
	if !slices.ContainsFunc(videos, func(f verify.File) bool { return finished[f.Name] }) {
		return files, false, nil
	}
	primary, _ := verify.PickPrimary(videos, r.Kind)
	return files, finished[primary.Name], nil
}

// run verifies one download and acts on the verdict.
func (v *Verification) run(ctx context.Context, hash string, files []verify.File, native *nativeVerification, auto, final bool) error {
	select {
	case v.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-v.sem }()

	r, ok := v.Record(hash)
	if !ok {
		return ErrNotFound
	}
	v.update(hash, func(rec *VerifyRecord) { rec.State = "checking" })
	var sidecars []verify.Sidecar
	if native != nil {
		sidecars = native.Sidecars
	}
	vf := &verify.Verifier{Tools: v.Tools(), Run: v.runner}
	langs := v.languages(ctx, r)
	minutes := r.runtimeMin
	if minutes == 0 {
		minutes = v.runtime(ctx, r)
	}
	vd := vf.Verify(ctx, verify.Target{Release: r.Release, Kind: r.Kind, RuntimeMin: minutes, Languages: langs.AudioLanguages, Subtitles: langs.SubtitleLanguages, Sidecars: sidecars, Files: files})
	err := ctx.Err()
	if err == nil && native != nil && native.Verdict != nil && native.Verdict.Level == verify.Fail && vd.Level == verify.Skip {
		// A tool outage during recheck cannot clear a known failure.
		err = errors.New(vd.Summary)
	}
	if err != nil {
		v.update(hash, func(rec *VerifyRecord) { rec.State = r.State })
		return err
	}
	saved := v.update(hash, func(rec *VerifyRecord) {
		if native != nil {
			rec.runtimeMin = minutes
			native.Verdict = &vd
			rec.setNative(*native)
			return
		}
		rec.State, rec.Verdict = "done", &vd
		rec.triedEarly = r.State == "pending" && !final && vd.Level == verify.Skip
		if rec.triedEarly {
			rec.State = "pending"
		}
	})
	if !saved {
		return ErrNotFound
	}
	saveErr := v.save()
	attrs := []any{"title", r.Title, "release", r.Release, "level", vd.Level, "summary", vd.Summary, "took", time.Duration(vd.TookMS) * time.Millisecond}
	switch vd.Level {
	case verify.Fail:
		slog.Warn("media verification failed", attrs...)
	case verify.Warn:
		slog.Info("media verification warning", attrs...)
	case verify.Skip:
		slog.Info("media verification incomplete", attrs...)
	default:
		slog.Info("media verified", attrs...)
	}
	if auto && vd.Level == verify.Fail {
		go func() {
			gctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if _, err := v.Regrab(gctx, hash, true); err != nil {
				slog.Warn("media verification: re-grab failed", "release", r.Release, "err", err)
			}
		}()
	}
	return saveErr
}

// languages are the languages the download must have. A record saved
// before the ids were kept asks the *arr for its id.
func (v *Verification) languages(ctx context.Context, r VerifyRecord) Languages {
	c := v.app.C()
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch {
	case r.Kind == media.TV && r.TvdbID == 0 && r.SeriesID != 0 && c.Sonarr != nil:
		if s, err := c.Sonarr.Series(rctx, r.SeriesID); err == nil {
			r.TvdbID = s.TvdbID
		}
	case r.Kind == media.Movie && r.TmdbID == 0 && r.MovieID != 0 && c.Radarr != nil:
		if m, err := c.Radarr.Movie(rctx, r.MovieID); err == nil {
			r.TmdbID = m.TmdbID
		}
	}
	if r.Kind == media.TV {
		return v.app.Languages(media.TV, r.TvdbID)
	}
	return v.app.Languages(media.Movie, r.TmdbID)
}

// runtime is the expected minutes per episode or for the movie.
func (v *Verification) runtime(ctx context.Context, r VerifyRecord) int {
	c := v.app.C()
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch {
	case r.Kind == media.TV && r.SeriesID != 0 && c.Sonarr != nil:
		if s, err := c.Sonarr.Series(rctx, r.SeriesID); err == nil {
			return s.Runtime
		}
	case r.Kind == media.Movie && r.MovieID != 0 && c.Radarr != nil:
		if m, err := c.Radarr.Movie(rctx, r.MovieID); err == nil {
			return m.Runtime
		}
	case r.Kind == media.Movie && r.TmdbID != 0 && c.Seerr != nil:
		if m, err := c.Seerr.Movie(rctx, r.TmdbID); err == nil {
			return m.Runtime
		}
	case r.Kind == media.TV && r.TmdbID != 0 && c.Seerr != nil:
		if s, err := c.Seerr.TV(rctx, r.TmdbID); err == nil && len(s.EpisodeRunTime) > 0 {
			return s.EpisodeRunTime[0]
		}
	}
	return 0
}

var ErrVerifyNotReady = errors.New("the download is not ready to verify")

// Recheck verifies a download again now.
func (v *Verification) Recheck(ctx context.Context, hash string) (VerifyRecord, error) {
	hash = strings.ToLower(hash)
	r, ok := v.Record(hash)
	if !ok {
		return VerifyRecord{}, fmt.Errorf("download %s not verified", hash)
	}
	if v.Tools().FFprobe == "" {
		return VerifyRecord{}, fmt.Errorf("ffprobe %w", ErrNotConfigured)
	}
	if r.Source == "roarr" {
		err := v.recheckNative(ctx, r, false)
		return v.mustRecord(hash), err
	}
	c := v.app.C()
	pm := pathMap("VERIFY_PATH_MAP", v.app.Settings.Get().Verify.PathMap)
	var files []verify.File
	final := true
	if c.QBit != nil && len(hash) == 40 {
		ts, err := c.QBit.Torrents(ctx, hash)
		if err != nil {
			return VerifyRecord{}, err
		}
		if len(ts) > 0 {
			var ready bool
			files, ready, err = torrentFiles(ctx, c, ts[0], r, pm)
			if err != nil {
				return VerifyRecord{}, err
			}
			if !ready {
				return r, ErrVerifyNotReady
			}
			final = ts[0].Progress >= 1
		}
	}
	if files == nil && len(r.planned) == 0 && r.outputPath != "" {
		files = walkFiles(pm.Map(r.outputPath))
	}
	if files == nil {
		return VerifyRecord{}, errors.New("the download's files are gone")
	}
	err := v.run(ctx, hash, files, nil, false, final)
	return v.mustRecord(hash), err
}

// Regrab throws a download away and grabs the next best release. In order,
// and stopping at the first failure: the download is removed from the *arr
// queue with blocklisting and from qBittorrent (both confirmed), library
// files the *arr's history shows it imported are deleted, and roarr's
// planner picks again. The failed release stays hidden from roarr's picks.
func (v *Verification) Regrab(ctx context.Context, hash string, auto bool) (VerifyRecord, error) {
	hash = strings.ToLower(hash)
	r, ok := v.Record(hash)
	if !ok {
		return VerifyRecord{}, fmt.Errorf("download %s not verified", hash)
	}
	c := v.app.C()
	// Hide the release from roarr's picks even if it only warned: a person
	// asked for something else.
	v.update(hash, func(rec *VerifyRecord) { rec.Rejected, rec.Dismissed, rec.Regrab = true, false, nil })
	if r.Source == "roarr" {
		res, err := v.app.Native.Replace(ctx, hash, "thrown away after verification", true)
		return v.finishRegrab(hash, auto, "", &res, err)
	}
	if err := v.removeDownload(ctx, c, r); err != nil {
		return v.finishRegrab(hash, auto, "", nil, err)
	}
	deleted, kept, err := v.deleteImported(ctx, c, r)
	if err != nil {
		err = fmt.Errorf("the download is removed, but its imported files could not be checked or deleted: %w", err)
		return v.finishRegrab(hash, auto, "", nil, err)
	}
	note := ""
	if deleted > 0 {
		note = fmt.Sprintf("Deleted %d imported file(s). ", deleted)
	}
	if kept > 0 {
		note += fmt.Sprintf("Kept %d library file(s): no import history links them to this download. ", kept)
	}
	note = strings.TrimSpace(note)
	finish := func(res *AutoResult, err error) (VerifyRecord, error) {
		return v.finishRegrab(hash, auto, note, res, err)
	}
	var req AutoRequest
	switch r.Kind {
	case media.TV:
		if r.SeriesID == 0 || len(r.EpisodeIDs) == 0 {
			return finish(nil, errors.New("Sonarr did not say which episodes this download was for"))
		}
		req = AutoRequest{Kind: media.TV, SeriesID: r.SeriesID, EpisodeIDs: r.EpisodeIDs}
	case media.Movie:
		if c.Radarr == nil {
			return finish(nil, fmt.Errorf("radarr %w", ErrNotConfigured))
		}
		m, err := c.Radarr.Movie(ctx, r.MovieID)
		if err != nil {
			return finish(nil, err)
		}
		req = AutoRequest{Kind: media.Movie, MovieTmdb: []int{m.TmdbID}}
	}
	if req.Kind == media.TV {
		// Episodes the library had before this download keep their files;
		// only what is missing now is grabbed again.
		if d, err := v.app.Series(ctx, r.SeriesID, true); err == nil {
			has := d.episodesOnDisk()
			var missing []int
			for _, id := range r.EpisodeIDs {
				if !has[id] {
					missing = append(missing, id)
				}
			}
			if len(missing) == 0 {
				return finish(&AutoResult{Message: "Nothing is missing."}, nil)
			}
			req.EpisodeIDs = missing
		}
	}
	res, err := v.app.runAuto(ctx, req)
	return finish(&res, err)
}

func (v *Verification) finishRegrab(hash string, auto bool, note string, res *AutoResult, err error) (VerifyRecord, error) {
	g := &VerifyRegrab{At: time.Now(), Auto: auto, Note: note, Result: res}
	if res != nil {
		g.Message = res.Message
	}
	if err != nil {
		g.Error = err.Error()
	}
	v.update(hash, func(rec *VerifyRecord) { rec.Regrab = g })
	if saveErr := v.save(); saveErr != nil {
		if err == nil {
			return v.mustRecord(hash), fmt.Errorf("the re-grab completed but its result was not saved: %w", saveErr)
		}
		err = errors.Join(err, saveErr)
	}
	rec := v.mustRecord(hash)
	if g.Error == "" {
		slog.Info("media verification: re-grabbed", "release", rec.Release, "auto", auto, "message", g.Message, "note", note)
	}
	return rec, err
}

// removalChecks are the waits before each look that confirms a removal;
// the *arr and qBittorrent delete asynchronously.
var removalChecks = []time.Duration{0, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

// removeDownload takes the download out of the *arr queue (blocklisting it)
// and out of qBittorrent, and confirms both. Nothing in the library may be
// touched before it returns nil.
func (v *Verification) removeDownload(ctx context.Context, c *Clients, r VerifyRecord) error {
	cl := c.App(r.Source)
	if cl == nil {
		return fmt.Errorf("%s %w", r.Source, ErrNotConfigured)
	}
	app := cl.Service
	inQueue := func() ([]int, error) {
		q, err := cl.Queue(ctx, "")
		if err != nil {
			return nil, fmt.Errorf("could not read the %s queue, so nothing was removed or deleted; retry when %s answers: %w", app, app, err)
		}
		var ids []int
		for _, it := range q {
			if strings.EqualFold(it.DownloadID, r.Hash) {
				ids = append(ids, it.ID)
			}
		}
		return ids, nil
	}
	ids, err := inQueue()
	if err != nil {
		return err
	}
	for i, id := range ids {
		// The first removal deletes the download and blocklists it.
		err := cl.RemoveQueue(ctx, id, i == 0, i == 0)
		var he *httpx.Error
		if err != nil && !(errors.As(err, &he) && he.Status == http.StatusNotFound) {
			return fmt.Errorf("%s would not remove the download from its queue, so no library files were deleted; remove it in %s and retry: %w", app, app, err)
		}
	}
	if len(ids) > 0 {
		if err := confirmGone(ctx, func() (bool, error) { ids, err := inQueue(); return len(ids) > 0, err }); err != nil {
			return fmt.Errorf("the download is still in the %s queue, so no library files were deleted; remove it in %s and retry: %w", app, app, err)
		}
	}
	if c.QBit != nil && len(r.Hash) == 40 {
		if err := c.QBit.Delete(ctx, r.Hash, true); err != nil {
			return fmt.Errorf("qBittorrent would not delete the torrent, so no library files were deleted; delete it in qBittorrent and retry: %w", err)
		}
		err := confirmGone(ctx, func() (bool, error) {
			ts, err := c.QBit.Torrents(ctx, r.Hash)
			if err != nil {
				return false, fmt.Errorf("could not ask qBittorrent: %w", err)
			}
			return len(ts) > 0, nil
		})
		if err != nil {
			return fmt.Errorf("the torrent is still in qBittorrent, so no library files were deleted; delete it there and retry: %w", err)
		}
	}
	v.app.Watch.Remove(r.Hash)
	return nil
}

// confirmGone polls present until it reports false.
func confirmGone(ctx context.Context, present func() (bool, error)) error {
	var last error
	for _, wait := range removalChecks {
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		still, err := present()
		if err == nil && !still {
			return nil
		}
		last = err
	}
	if last != nil {
		return last
	}
	return errors.New("still present after removal")
}

// deleteImported deletes library files that this download put there.
// Evidence is the *arr's import history: a file is deleted only when the
// latest import for its episode or movie came from this download id and
// the file is still the one that import placed. Anything else stays, and is
// counted in kept.
func (v *Verification) deleteImported(ctx context.Context, c *Clients, r VerifyRecord) (deleted, kept int, err error) {
	switch r.Kind {
	case media.TV:
		if c.Sonarr == nil || r.SeriesID == 0 {
			return 0, 0, nil
		}
		eps, err := c.Sonarr.Episodes(ctx, r.SeriesID)
		if err != nil {
			return 0, 0, err
		}
		fileOf := map[int]int{}
		for _, e := range eps {
			if e.EpisodeFileID != 0 && slices.Contains(r.EpisodeIDs, e.ID) {
				fileOf[e.ID] = e.EpisodeFileID
			}
		}
		if len(fileOf) == 0 {
			return 0, 0, nil
		}
		files, err := c.Sonarr.EpisodeFiles(ctx, r.SeriesID)
		if err != nil {
			return 0, 0, err
		}
		pathOf := map[int]string{}
		for _, f := range files {
			pathOf[f.ID] = f.Path
		}
		hist, err := c.Sonarr.SeriesHistory(ctx, r.SeriesID)
		if err != nil {
			return 0, 0, err
		}
		byEpisode := map[int][]arr.HistoryRecord{}
		for _, h := range hist {
			byEpisode[h.EpisodeID] = append(byEpisode[h.EpisodeID], h)
		}
		// One file can cover several episodes. Count it once even when
		// only one episode has the matching import event.
		remove := map[int]bool{}
		for epID, fileID := range fileOf {
			if remove[fileID] {
				continue
			}
			p, id, ok := importedBy(byEpisode[epID], r.Hash)
			remove[fileID] = ok && id == fileID && normClientPath(p) == normClientPath(pathOf[fileID])
		}
		var ids []int
		for id, yes := range remove {
			if yes {
				ids = append(ids, id)
			} else {
				kept++
			}
		}
		sort.Ints(ids)
		if err := c.Sonarr.DeleteEpisodeFiles(ctx, ids); err != nil {
			return 0, kept, err
		}
		v.app.forget(GrabRequest{SeriesID: r.SeriesID})
		return len(ids), kept, nil
	case media.Movie:
		if c.Radarr == nil || r.MovieID == 0 {
			return 0, 0, nil
		}
		m, err := c.Radarr.Movie(ctx, r.MovieID)
		if err != nil {
			return 0, 0, err
		}
		if m.MovieFile == nil || m.MovieFile.ID == 0 {
			return 0, 0, nil
		}
		hist, err := c.Radarr.MovieHistory(ctx, r.MovieID)
		if err != nil {
			return 0, 0, err
		}
		if p, id, ok := importedBy(hist, r.Hash); !ok || id != m.MovieFile.ID || normClientPath(p) != normClientPath(m.MovieFile.Path) {
			return 0, 1, nil
		}
		if err := c.Radarr.DeleteMovieFile(ctx, m.MovieFile.ID); err != nil {
			return 0, 0, err
		}
		return 1, 0, nil
	}
	return 0, 0, nil
}

// importedBy returns the path and file id of the file the latest import put
// in place, when that import came from downloadID. hist must be one
// episode's or movie's history. A file replaced at the same path without a
// new import keeps the old event as the latest, so callers must compare the
// file id as well as the path.
func importedBy(hist []arr.HistoryRecord, downloadID string) (string, int, bool) {
	var latest *arr.HistoryRecord
	for i := range hist {
		h := &hist[i]
		switch h.EventType {
		case "downloadFolderImported", "seriesFolderImported", "movieFolderImported":
			if latest == nil || h.Date.After(latest.Date) {
				latest = h
			}
		}
	}
	if latest == nil || latest.EventType != "downloadFolderImported" || !strings.EqualFold(latest.DownloadID, downloadID) {
		return "", 0, false
	}
	p := latest.Field("importedPath")
	id, err := strconv.Atoi(latest.Field("fileId"))
	if p == "" || err != nil || id <= 0 {
		return "", 0, false
	}
	return p, id, true
}

// pathMap reads a path-map setting. A rule it cannot read is logged under
// the setting's name and left out.
func pathMap(setting, spec string) importer.PathMap {
	pm, err := importer.ParsePathMap(spec)
	if err != nil {
		slog.Warn(setting+" is invalid", "err", err)
	}
	return pm
}

func normClientPath(p string) string {
	return importer.TrimTrailingSeparators(strings.ReplaceAll(p, `\`, "/"))
}

func joinClientPath(dir, name string) string {
	return path.Join(normClientPath(dir), name)
}

// walkFiles lists a download folder (or a single file) on disk.
func walkFiles(root string) []verify.File {
	st, err := os.Stat(root)
	if err != nil {
		return nil
	}
	if !st.IsDir() {
		return []verify.File{{Name: filepath.Base(root), Path: root, Size: st.Size()}}
	}
	var out []verify.File
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || len(out) >= 5000 {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, verify.File{Name: filepath.ToSlash(rel), Path: p, Size: info.Size()})
		return nil
	})
	return out
}
