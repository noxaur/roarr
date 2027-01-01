package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
)

// Watch-first downloads turn a season/series pack into a playlist: files
// download in episode order (a rolling priority window plus sequential piece
// picking), and every episode is imported into Sonarr — and refreshed in
// Jellyfin — the moment its file is complete, while the rest of the pack is
// still downloading.

// WatchJob is one pack being downloaded watch-first.
type WatchJob struct {
	Hash        string      `json:"hash"`
	AlternateID string      `json:"alternateId,omitempty"`
	Title       string      `json:"title"`
	Kind        media.Kind  `json:"kind"`
	SeriesID    int         `json:"seriesId"`
	TvdbID      int         `json:"tvdbId"`
	SeriesTitle string      `json:"seriesTitle"`
	Wanted      []int       `json:"wanted"`
	Covers      []int       `json:"covers"`
	Created     time.Time   `json:"created"`
	Started     bool        `json:"started"`               // priorities applied
	AddedPaused bool        `json:"addedPaused,omitempty"` // roarr added it stopped; resume once planned
	Resumed     bool        `json:"resumed,omitempty"`
	State       string      `json:"state"` // waiting | downloading | done | failed
	Message     string      `json:"message,omitempty"`
	Files       []WatchFile `json:"files"`
	Progress    float64     `json:"progress"`
	Speed       int64       `json:"speed"`
	FirstReady  time.Time   `json:"firstReady,omitempty"` // when episode 1 became watchable
	CompletedAt time.Time   `json:"completedAt,omitempty"`

	PendingCategory *string `json:"pendingCategory,omitempty"`

	PreviousFiles map[int]int `json:"previousFiles,omitempty"` // wanted episode to original Sonarr file ID, zero if missing
	// File index to failure message if Sonarr's episode list cannot confirm
	// the command. An empty message allows retrying a failed submission.
	PendingImports map[int]string `json:"pendingImports,omitempty"`
}

// WatchFile is one episode file inside the pack.
type WatchFile struct {
	Index      int     `json:"index"`
	Name       string  `json:"name"`
	Season     int     `json:"season"`
	Episode    int     `json:"episode"`
	EpisodeIDs []int   `json:"episodeIds"`
	Size       int64   `json:"size"`
	Progress   float64 `json:"progress"`
	Priority   int     `json:"priority"`
	Skipped    bool    `json:"skipped,omitempty"`
	Imported   bool    `json:"imported,omitempty"`
	ImportedAt string  `json:"importedAt,omitempty"`
	Error      string  `json:"error,omitempty"`
}

type WatchFirst struct {
	app  *App
	path string

	saveMu     sync.Mutex // one snapshot+write+rename of watch.json at a time
	mu         sync.Mutex
	saveFailed bool
	jobs       map[string]*WatchJob // by hash, or by title while the hash is unknown
	kick       chan struct{}
	jfAt       map[int]time.Time
	jfPending  map[int]bool
}

// Strategy knobs, chosen by the lab swarm experiment (lab/swarm).
const (
	watchSequential = true // pieces in order inside the focused file
	watchWindow     = 2    // files at elevated priority
)

func newWatchFirst(a *App, dir string) *WatchFirst {
	w := &WatchFirst{app: a, path: filepath.Join(dir, "watch.json"), jobs: map[string]*WatchJob{}, kick: make(chan struct{}, 1), jfAt: map[int]time.Time{}, jfPending: map[int]bool{}}
	jobs, retry := loadJobs[WatchJob](w.path)
	w.saveFailed = retry
	for _, j := range jobs {
		w.jobs[jobKey(j)] = j
	}
	return w
}

func jobKey(j *WatchJob) string {
	if j.Hash != "" {
		return j.Hash
	}
	return "title:" + j.Title
}

// Both backends can be given the same active torrent for more episodes.
func mergeAssignments[T comparable](previous, added []T) []T {
	wanted := slices.Clone(previous)
	for _, ep := range added {
		if !slices.Contains(wanted, ep) {
			wanted = append(wanted, ep)
		}
	}
	return wanted
}

func (w *WatchFirst) addQueued(seriesID int, queued map[int]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, job := range w.jobs {
		if job.SeriesID != seriesID || job.State == "done" || job.State == "failed" {
			continue
		}
		pending := set(job.Wanted)
		for _, f := range job.Files {
			if f.Imported {
				for _, id := range f.EpisodeIDs {
					delete(pending, id)
				}
			}
		}
		maps.Copy(queued, pending)
	}
}

// Track starts watching a pack.
func (w *WatchFirst) Track(j WatchJob) error {
	j.Hash = strings.ToLower(j.Hash)
	j.Created = time.Now()
	if j.Files == nil {
		j.Files = []WatchFile{}
	}
	j.State = "waiting"
	w.mu.Lock()
	key := jobKey(&j)
	if old := w.jobs[key]; old != nil && old.State != "done" && old.State != "failed" && old.SeriesID == j.SeriesID && len(j.Wanted) > 0 {
		wanted := mergeAssignments(old.Wanted, j.Wanted)
		if len(wanted) == len(old.Wanted) {
			w.mu.Unlock()
			return w.save()
		}
		j = *old
		j.Wanted, j.Files = wanted, slices.Clone(old.Files)
		j.Started, j.CompletedAt = false, time.Time{}
	}
	w.jobs[key] = &j
	w.mu.Unlock()
	err := w.saveJobs(true)
	select {
	case w.kick <- struct{}{}:
	default:
	}
	return err
}

// Jobs returns a snapshot of all jobs, newest first.
func (w *WatchFirst) Jobs() []WatchJob {
	return w.jobSnapshot(nil)
}

func (w *WatchFirst) jobSnapshot(include func(*WatchJob) bool) []WatchJob {
	w.mu.Lock()
	var out []WatchJob
	if include == nil {
		out = make([]WatchJob, 0, len(w.jobs))
	}
	for _, j := range w.jobs {
		if include != nil && !include(j) {
			continue
		}
		cp := *j
		cp.Files = append([]WatchFile(nil), j.Files...)
		out = append(out, cp)
	}
	w.mu.Unlock()
	sort.Slice(out, func(i, k int) bool { return out[i].Created.After(out[k].Created) })
	return out
}

// Remove forgets a job by its key (the hash, or "title:..." before the hash
// is known).
func (w *WatchFirst) Remove(key string) {
	w.mu.Lock()
	delete(w.jobs, key)
	delete(w.jobs, strings.ToLower(key))
	w.mu.Unlock()
	w.save()
}

func (w *WatchFirst) save() error {
	return w.saveJobs(false)
}

func (w *WatchFirst) saveJobs(tracking bool) error {
	w.saveMu.Lock()
	defer w.saveMu.Unlock()
	err := writeJobState(w.path, &w.mu, w.jobs, tracking, w.saveFailed)
	w.mu.Lock()
	firstFailure := err != nil && !w.saveFailed
	w.saveFailed = err != nil
	w.mu.Unlock()
	if firstFailure {
		slog.Error("could not save watch state", "err", err)
	}
	return err
}

func (w *WatchFirst) loop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-w.kick:
		}
		w.tick(ctx)
	}
}

func (w *WatchFirst) tick(ctx context.Context) {
	c := w.app.C()
	w.mu.Lock()
	changed := w.saveFailed
	if c.QBit == nil || c.Sonarr == nil {
		w.mu.Unlock()
		if changed {
			w.save()
		}
		return
	}
	var active []*WatchJob
	for _, j := range w.jobs {
		if j.State == "done" || j.State == "failed" {
			if time.Since(j.Created) > 7*24*time.Hour {
				delete(w.jobs, jobKey(j))
				changed = true
			}
			continue
		}
		active = append(active, j)
	}
	w.mu.Unlock()
	var queue watchQueue
	for _, j := range active {
		tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		hash := j.Hash
		if w.step(tctx, c, j, &queue) || j.Hash != hash {
			changed = true
		}
		cancel()
	}
	if changed {
		w.save()
	}
}

// Jobs waiting for a hash share one queue read, even if it fails or is
// empty. The next tick starts fresh.
type watchQueue struct {
	readAt time.Time
	rows   []arr.QueueRecord
	err    error
}

// step advances one job; it returns true when persisted state changed.
func (w *WatchFirst) step(ctx context.Context, c *Clients, j *WatchJob, queue *watchQueue) bool {
	const startTimeout = 10 * time.Minute
	w.mu.Lock()
	hash := j.Hash
	w.mu.Unlock()

	if hash == "" {
		// Sonarr grabbed it from a .torrent link: learn the hash from its queue.
		if queue.readAt.IsZero() {
			// A miss can only time out a job if the read began after its deadline.
			queue.readAt = time.Now()
			queue.rows, queue.err = c.Sonarr.Queue(ctx, "")
		}
		if queue.err != nil || ctx.Err() != nil {
			return false
		}
		for _, r := range queue.rows {
			if r.SeriesID == j.SeriesID && strings.EqualFold(r.Title, j.Title) && r.DownloadID != "" {
				hash = strings.ToLower(r.DownloadID)
				break
			}
		}
		if hash == "" {
			return w.timeout(j, queue.readAt, startTimeout, "Sonarr never sent the release to qBittorrent")
		}
		w.mu.Lock()
		if w.jobs[jobKey(j)] != j { // removed while Sonarr answered
			w.mu.Unlock()
			return false
		}
		delete(w.jobs, jobKey(j))
		j.Hash = hash
		w.jobs[hash] = j
		w.mu.Unlock()
	}

	ids := []string{hash}
	if j.AlternateID != "" {
		ids = append(ids, j.AlternateID)
	}
	ts, err := c.QBit.Torrents(ctx, ids...)
	if err != nil {
		return w.pollError(j, err)
	}
	if len(ts) == 0 {
		return w.timeout(j, time.Now(), startTimeout, "torrent never appeared in qBittorrent")
	}
	t := ts[0]
	if j.PendingCategory != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		if t.Category != *j.PendingCategory {
			j.State, j.Message = "failed", "Cannot confirm this add. The torrent belongs to another qBittorrent category."
		}
		j.PendingCategory = nil
		return true
	}
	if j.AlternateID != "" {
		w.mu.Lock()
		if w.jobs[hash] != j {
			w.mu.Unlock()
			return false
		}
		delete(w.jobs, hash)
		hash = strings.ToLower(t.Hash)
		j.Hash, j.AlternateID = hash, ""
		w.jobs[hash] = j
		w.mu.Unlock()
		return true
	}
	if err := t.StorageError(); err != nil {
		return w.pollError(j, err)
	}
	files, err := c.QBit.Files(ctx, hash)
	if err != nil {
		return w.pollError(j, err)
	}
	if len(files) == 0 {
		// A magnet has no file list until peers send the metadata, and a
		// stopped torrent never asks for it: start it now, prioritise later.
		if j.AddedPaused && !j.Resumed && t.Stopped() {
			if err := c.QBit.Start(ctx, hash); err != nil {
				return w.pollError(j, err)
			}
			return w.setMsg(j, "starting torrent to fetch metadata")
		}
		changed := w.setMsg(j, "waiting for torrent metadata from peers")
		return w.timeout(j, time.Now(), 30*time.Minute, "no peer ever sent the torrent's metadata") || changed
	}

	// Even at the same torrent progress, individual files, imports and
	// messages can change. Compare only this job, and only when necessary.
	w.mu.Lock()
	changed := j.Progress != t.Progress || j.Speed != t.DLSpeed
	var before []byte
	if !changed {
		before, err = json.Marshal(j)
	}
	j.Progress, j.Speed = t.Progress, t.DLSpeed
	w.mu.Unlock()

	w.advance(ctx, c, j, t, files)
	if changed || err != nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	after, err := json.Marshal(j)
	return err != nil || !bytes.Equal(before, after)
}

func (w *WatchFirst) advance(ctx context.Context, c *Clients, j *WatchJob, t qbit.Torrent, files []qbit.File) {
	first := !j.Started
	if first || len(j.Wanted) > 0 && j.PreviousFiles == nil {
		if err := w.plan(ctx, c, j, files); err != nil {
			// Without the episode list nothing maps to an episode, and an
			// empty plan would read as "done": plan again next tick.
			w.pollError(j, err)
			return
		}
	}
	if len(j.Files) == 0 {
		w.mu.Lock()
		j.State, j.Message = "failed", "No files matched an episode of this series in Sonarr."
		w.mu.Unlock()
		return
	}
	w.syncProgress(j, files)
	if err := w.prioritise(ctx, c, j); err != nil {
		w.pollError(j, err)
		return
	}
	if first {
		if err := c.QBit.SetSequential(ctx, j.Hash, watchSequential); err != nil {
			w.pollError(j, err)
			return
		}
		w.mu.Lock()
		j.Started, j.State, j.Message = true, "downloading", ""
		w.mu.Unlock()
	}
	// roarr added the torrent stopped so priorities apply before the first
	// byte. Keep resuming until qBittorrent reports it running (it may still
	// be checking files on the first attempt).
	if j.AddedPaused && !j.Resumed {
		if t.Stopped() {
			if err := c.QBit.Start(ctx, j.Hash); err != nil {
				w.pollError(j, err)
				return
			}
		} else if !strings.HasPrefix(t.State, "checking") {
			w.mu.Lock()
			j.Resumed = true
			w.mu.Unlock()
		}
	}
	// Track and Remove can save while Sonarr answers. Publish only the
	// final result, since an unchanged retry won't save again.
	submitted, message := w.importReady(ctx, c, j, t)
	if err := w.markImportedBySonarr(ctx, c.Sonarr, j, submitted); err != nil {
		w.mu.Lock()
		j.PendingImports = submitted
		w.mu.Unlock()
		w.pollError(j, fmt.Errorf("cannot confirm imports in Sonarr: %w", err))
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	j.PendingImports = nil
	if t.Progress >= 1 && j.CompletedAt.IsZero() {
		j.CompletedAt = time.Now()
	}
	pending, failed := 0, 0
	for _, f := range j.Files {
		if f.Skipped || f.Imported {
			continue
		}
		if f.Error != "" {
			failed++
		} else {
			pending++
		}
	}
	switch {
	case pending+failed == 0:
		j.State, j.Message = "done", ""
	case pending == 0 || !j.CompletedAt.IsZero() && time.Since(j.CompletedAt) > 10*time.Minute:
		j.State, j.Message = "failed", "Sonarr could not import "+plural(pending+failed, "episode file")+"."
	case failed > 0:
		j.Message = "Sonarr could not import " + plural(failed, "episode file") + "."
	default:
		j.Message = message
	}
}

// A command can skip individual files or fail after importing them.
// At torrent completion Sonarr can also import files on its own.
func (w *WatchFirst) markImportedBySonarr(ctx context.Context, sonarr *arr.Sonarr, j *WatchJob, pending map[int]string) error {
	eligible := func(f WatchFile) bool {
		_, submitted := pending[f.Index]
		return (submitted || j.Progress >= 1) && !f.Imported && !f.Skipped && len(f.EpisodeIDs) > 0
	}
	w.mu.Lock()
	needed := slices.ContainsFunc(j.Files, eligible)
	w.mu.Unlock()
	if !needed {
		return nil
	}

	episodes, err := sonarr.Episodes(ctx, j.SeriesID)
	if err != nil {
		return err
	}
	current := make(map[int]int, len(episodes))
	for _, e := range episodes {
		if e.HasFile {
			current[e.ID] = e.EpisodeFileID
		}
	}
	imported := 0
	at := time.Now()
	w.mu.Lock()
	for i := range j.Files {
		f := &j.Files[i]
		if !eligible(*f) {
			continue
		}
		all := true
		for _, id := range f.EpisodeIDs {
			now, present := current[id]
			before, known := j.PreviousFiles[id]
			unknown := !known && slices.Contains(j.Wanted, id)
			unchanged := before != 0 && (now == 0 || before == now)
			if !present || unknown || unchanged {
				all = false
				break
			}
		}
		if all {
			f.Imported, f.Error = true, ""
			f.ImportedAt = at.Format(time.RFC3339)
			if j.FirstReady.IsZero() {
				j.FirstReady = at
			}
			imported++
		} else if msg, submitted := pending[f.Index]; submitted {
			f.Error = msg
		}
	}
	w.mu.Unlock()
	if imported > 0 {
		slog.Info("watch-first: imported episodes", "title", j.SeriesTitle, "files", imported)
		w.refreshJellyfin(j)
		w.app.forget(GrabRequest{SeriesID: j.SeriesID})
	}
	return nil
}

func (w *WatchFirst) timeout(j *WatchJob, checkedAt time.Time, d time.Duration, msg string) bool {
	if checkedAt.Sub(j.Created) < d {
		return false
	}
	w.mu.Lock()
	j.State, j.Message = "failed", msg
	w.mu.Unlock()
	return true
}

func (w *WatchFirst) pollError(j *WatchJob, err error) bool {
	changed := w.setMsg(j, err.Error())
	if changed && !errors.Is(err, context.Canceled) {
		slog.Warn("watch-first: poll failed", "hash", j.Hash, "err", err)
	}
	return changed
}

func (w *WatchFirst) setMsg(j *WatchJob, msg string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	changed := j.Message != msg
	j.Message = msg
	return changed
}

// plan maps torrent files to episodes and decides which to skip.
func (w *WatchFirst) plan(ctx context.Context, c *Clients, j *WatchJob, files []qbit.File) error {
	d, err := w.app.sonarrSeries(ctx, j.SeriesID, seriesGrab)
	if err != nil {
		return fmt.Errorf("cannot read the series from Sonarr yet: %w", err)
	}
	wanted := set(j.Wanted)
	if len(wanted) > 0 {
		previous := make(map[int]int, len(wanted))
		for _, sn := range d.Seasons {
			for _, e := range sn.Episodes {
				if wanted[e.ID] && (!e.HasFile || e.fileID != 0) {
					previous[e.ID] = e.fileID
				}
			}
		}
		w.mu.Lock()
		maps.Copy(previous, j.PreviousFiles)
		j.PreviousFiles = previous
		w.mu.Unlock()
	}
	if j.Started {
		return nil // Resumed an older plan without its original file IDs.
	}
	if len(j.Files) > 0 {
		// The active pack already has a file map. Preserve import progress
		// while putting newly assigned files into the priority window.
		w.mu.Lock()
		for i := range j.Files {
			f := &j.Files[i]
			if f.Skipped && slices.ContainsFunc(f.EpisodeIDs, func(id int) bool { return wanted[id] }) {
				f.Skipped = false
			}
		}
		w.mu.Unlock()
		return nil
	}
	show := showForMatching(d)
	packInfo := release.Parse(j.Title)
	var wf []WatchFile
	var skip []int
	for _, f := range files {
		switch importer.Classify(f.Name) {
		case importer.ClassSample, importer.ClassExtra:
			// Never imported, so never needed: safe to leave out for good.
			skip = append(skip, f.Index)
			continue
		case importer.ClassVideo:
		default:
			continue
		}
		season, eps, _ := importer.EpisodesOf(f.Name, packInfo, show, show.Anime)
		// qBittorrent marks unfinished files "name.mkv.!qB" until each completes.
		file := WatchFile{Index: f.Index, Name: strings.TrimSuffix(f.Name, ".!qB"), Size: f.Size, Season: season}
		need := false
		for _, e := range show.Episodes {
			if e.Season == season && slices.Contains(eps, e.Number) {
				if len(file.EpisodeIDs) == 0 {
					file.Episode = e.Number
				}
				file.EpisodeIDs = append(file.EpisodeIDs, e.ID)
				need = need || wanted[e.ID] || len(wanted) == 0 && !e.HasFile
			}
		}
		if len(file.EpisodeIDs) == 0 {
			if len(wanted) > 0 {
				skip = append(skip, f.Index)
			}
			continue // names no episode Sonarr lists
		}
		if !need {
			file.Skipped = true
			skip = append(skip, f.Index)
		}
		wf = append(wf, file)
	}
	sort.Slice(wf, func(a, b int) bool {
		if wf[a].Season != wf[b].Season {
			return wf[a].Season < wf[b].Season
		}
		return wf[a].Episode < wf[b].Episode
	})
	if err := c.QBit.SetFilePriority(ctx, j.Hash, skip, qbit.PrioSkip); err != nil {
		return err
	}
	if wf == nil {
		wf = []WatchFile{}
	}
	w.mu.Lock()
	j.Files = wf
	w.mu.Unlock()
	return nil
}

func (w *WatchFirst) syncProgress(j *WatchJob, files []qbit.File) {
	byIdx := map[int]qbit.File{}
	for _, f := range files {
		byIdx[f.Index] = f
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range j.Files {
		if f, ok := byIdx[j.Files[i].Index]; ok {
			j.Files[i].Progress = f.Progress
			j.Files[i].Priority = f.Priority
		}
	}
}

func (w *WatchFirst) prioritise(ctx context.Context, c *Clients, j *WatchJob) error {
	w.mu.Lock()
	var window priorityWindow
	for _, f := range j.Files {
		if !f.Skipped && f.Progress < 1 {
			window.add(f.Index, f.Priority)
		}
	}
	w.mu.Unlock()
	return window.apply(ctx, c.QBit, j.Hash)
}

// Both import modes prioritise unfinished episodes in playback order.
type priorityWindow struct {
	slot    int
	changes [qbit.PrioMax + 1][]int
}

func (w *priorityWindow) add(index, current int) {
	p := qbit.PrioNormal
	switch {
	case w.slot == 0:
		p = qbit.PrioMax
	case w.slot < watchWindow:
		p = qbit.PrioHigh
	}
	w.slot++
	if current != p {
		w.changes[p] = append(w.changes[p], index)
	}
}

func (w *priorityWindow) apply(ctx context.Context, c *qbit.Client, hash string) error {
	for _, p := range []int{qbit.PrioMax, qbit.PrioHigh, qbit.PrioNormal} {
		if err := c.SetFilePriority(ctx, hash, w.changes[p], p); err != nil {
			return err
		}
	}
	return nil
}

// importReady imports every completed, not yet imported episode file.
func (w *WatchFirst) importReady(ctx context.Context, c *Clients, j *WatchJob, t qbit.Torrent) (map[int]string, string) {
	w.mu.Lock()
	if pending := j.PendingImports; len(pending) > 0 {
		w.mu.Unlock()
		return pending, ""
	}
	var ready []WatchFile
	for _, f := range j.Files {
		if !f.Skipped && !f.Imported && f.Error == "" && f.Progress >= 1 && len(f.EpisodeIDs) > 0 {
			ready = append(ready, f)
		}
	}
	hash, seriesID := j.Hash, j.SeriesID
	w.mu.Unlock()
	if len(ready) == 0 {
		return nil, ""
	}
	// Sonarr knows downloads it grabbed (or has seen in its category) by
	// id; for anything else scan the torrent's folder directly. That works
	// when Sonarr and qBittorrent see the same paths (the usual /data layout)
	// or Sonarr has a remote path mapping for qBittorrent's.
	items, err := c.Sonarr.ManualImportCandidates(ctx, strings.ToUpper(hash), "")
	tracked := err == nil && len(items) > 0
	if !tracked && t.ContentPath != "" {
		folder := t.ContentPath
		if len(j.Files) > 0 && !strings.Contains(j.Files[0].Name, "/") {
			folder = t.SavePath // single-folder-less torrent
		}
		if ms, mErr := c.Sonarr.RemotePathMappings(ctx); mErr == nil && len(ms) > 0 {
			host := ""
			if u, pErr := url.Parse(c.QBit.Base); pErr == nil {
				host = u.Hostname()
			}
			folder = arr.MapRemotePath(ms, host, folder)
		}
		items, err = c.Sonarr.ManualImportCandidates(ctx, "", folder)
	}
	if err != nil {
		return nil, "Sonarr cannot see the download yet: " + err.Error()
	}
	var batch []arr.ManualImportItem
	pending := map[int]string{}
	rejected := map[int]string{}
	for _, f := range ready {
		it, ok := matchImportItem(items, f, j.Files)
		if !ok {
			continue // Sonarr has not seen the finished file yet
		}
		if it.Series != nil && it.Series.ID != 0 && it.Series.ID != seriesID {
			continue
		}
		if len(it.Episodes) == 0 {
			for _, id := range f.EpisodeIDs {
				it.Episodes = append(it.Episodes, arr.Episode{ID: id})
			}
		} else {
			missing := set(f.EpisodeIDs)
			for _, e := range it.Episodes {
				if e.SeriesID == 0 || e.SeriesID == seriesID {
					delete(missing, e.ID)
				}
			}
			if len(missing) != 0 || len(it.Episodes) != len(f.EpisodeIDs) {
				continue
			}
		}
		if reason := permanentRejection(it); reason != "" {
			rejected[f.Index] = reason
			continue
		}
		// Sonarr imports the file but then fails the command with a null
		// reference when the download id names a download it does not track.
		if tracked {
			it.DownloadID = strings.ToUpper(hash)
		}
		batch = append(batch, it)
		pending[f.Index] = ""
	}
	var message string
	if len(batch) > 0 {
		cmd, err := c.Sonarr.ImportFiles(ctx, batch, seriesID)
		if err != nil {
			message = "Sonarr could not start the import: " + err.Error()
			slog.Warn("watch-first: import failed", "err", err)
		} else {
			wctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			done, err := c.Sonarr.WaitCommand(wctx, cmd.ID)
			cancel()
			msg := "Sonarr did not import this file."
			if err != nil {
				msg = err.Error()
			} else if done.Status != "completed" && done.Message != "" {
				msg = done.Message
			}
			for idx := range pending {
				pending[idx] = msg
			}
		}
	}
	w.mu.Lock()
	for i := range j.Files {
		if reason := rejected[j.Files[i].Index]; reason != "" {
			j.Files[i].Error = reason
		}
	}
	w.mu.Unlock()
	return pending, message
}

func matchImportItem(items []arr.ManualImportItem, file WatchFile, planned []WatchFile) (arr.ManualImportItem, bool) {
	name := normClientPath(file.Name)
	base := path.Base(name)
	var match arr.ManualImportItem
	best, count := 0, 0
	for _, it := range items {
		p, rel := normClientPath(it.Path), normClientPath(it.RelativePath)
		if path.Base(p) != base {
			continue
		}
		score := 1
		switch {
		case name != base && (p == name || strings.HasSuffix(p, "/"+name) || rel == name):
			score = 3
		case strings.Contains(rel, "/") && strings.HasSuffix(name, "/"+rel):
			score = 2
		}
		if score > best {
			match, best, count = it, score, 1
		} else if score == best {
			count++
		}
	}
	if count != 1 || match.SeasonNumber != nil && *match.SeasonNumber != file.Season {
		return arr.ManualImportItem{}, false
	}
	// Sonarr may only see one of two identically named episodes so far.
	if best < 3 {
		p := normClientPath(match.Path)
		if season := importer.FolderSeason(p); season >= 0 && season != file.Season {
			return arr.ManualImportItem{}, false
		}
		suffix := base
		if best == 2 {
			suffix = normClientPath(match.RelativePath)
		} else if strings.Contains(normClientPath(match.RelativePath), "/") || importer.Classify(p) != importer.ClassVideo {
			return arr.ManualImportItem{}, false
		}
		for _, f := range planned {
			other := normClientPath(f.Name)
			if other != name && (other == suffix || strings.HasSuffix(other, "/"+suffix)) {
				return arr.ManualImportItem{}, false
			}
		}
	}
	return match, true
}

func permanentRejection(it arr.ManualImportItem) string {
	for _, r := range it.Rejections {
		if strings.EqualFold(r.Type, "permanent") {
			if r.Reason == "" {
				return "Sonarr rejected this file."
			}
			return r.Reason
		}
	}
	return ""
}

// refreshJellyfin nudges Jellyfin to pick up new episodes. Refreshes are
// coalesced per show (at most one every 15s), but a refresh is always
// scheduled after the latest import so the last episode is never missed.
func (w *WatchFirst) refreshJellyfin(j *WatchJob) {
	c := w.app.C()
	if c.Jellyfin == nil || w.app.Settings.Get().Jellyfin.APIKey == "" {
		return
	}
	id, title, tvdb := j.SeriesID, j.SeriesTitle, j.TvdbID
	w.mu.Lock()
	if w.jfPending[id] {
		w.mu.Unlock()
		return // a refresh is already scheduled and will see this file
	}
	// Give Sonarr a moment to finish moving the file into place.
	wait := 2 * time.Second
	if since := time.Since(w.jfAt[id]); since < 15*time.Second {
		wait += 15*time.Second - since
	}
	w.jfPending[id] = true
	w.mu.Unlock()
	go func() {
		time.Sleep(wait)
		w.mu.Lock()
		w.jfPending[id] = false
		w.jfAt[id] = time.Now()
		w.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		how, err := c.Jellyfin.Refresh(ctx, "Series", title, "Tvdb", strconv.Itoa(tvdb))
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("jellyfin refresh failed", "err", err)
			return
		}
		slog.Info("jellyfin refreshed", "title", title, "how", how)
	}()
}
