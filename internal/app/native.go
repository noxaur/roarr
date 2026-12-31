package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/noxaur/roarr/internal/extract"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
)

// Native is roarr's own download + import backend (IMPORT_MODE=native).
// A grab goes straight to qBittorrent in roarr's category; this loop maps
// the torrent's files to episodes, skips samples, extras and episodes
// already in the library, downloads packs in episode order when
// watch-first is on, and imports every file into TV_ROOT / MOVIES_ROOT the
// moment it is complete. Jellyfin (and Sonarr/Radarr, when still
// configured) are asked to rescan afterwards.
type Native struct {
	app   *App
	path  string
	store *importer.Store

	mu         sync.Mutex
	jobs       map[string]*NativeJob // by info-hash
	kick       chan struct{}
	saveMu     sync.Mutex // one snapshot+write+rename of native.json at a time
	saveFailed bool       // under mu

	refreshMu      sync.Mutex
	refreshAt      map[string]time.Time
	refreshPending map[string]bool

	// libMu keeps imports and deletes of library files apart.
	libMu sync.Mutex

	searchMu  sync.Mutex
	searching map[string]bool // title keys with a missing search running

	blocklist *Blocklist
	bad       chan *NativeJob // failed jobs for replaceLoop
	takeover  TakeoverState   // under mu

	// started is when this process began. Timeouts count from it at the
	// earliest, so a job does not fail for time roarr was not running.
	started time.Time
}

// NativeJob is one torrent roarr downloads and imports itself.
type NativeJob struct {
	Hash        string     `json:"hash"`
	AlternateID string     `json:"alternateId,omitempty"`
	Cleanup     bool       `json:"cleanup,omitempty"`
	Release     string     `json:"release"`
	Kind        media.Kind `json:"kind"`
	TitleKey    string     `json:"titleKey"`
	TitleName   string     `json:"titleName"`
	Href        string     `json:"href,omitempty"`
	Poster      string     `json:"poster,omitempty"`
	ArrID       int        `json:"arrId,omitempty"`
	Wanted      [][2]int   `json:"wanted,omitempty"`
	Watch       bool       `json:"watch,omitempty"`
	AddedPaused bool       `json:"addedPaused,omitempty"`
	Resumed     bool       `json:"resumed,omitempty"`
	Planned     bool       `json:"planned,omitempty"`
	Seen        bool       `json:"seen,omitempty"` // qBittorrent has listed it
	Created     time.Time  `json:"created"`
	CompletedAt time.Time  `json:"completedAt,omitempty"`
	FirstReady  time.Time  `json:"firstReady,omitempty"`
	State       string     `json:"state"` // waiting | downloading | importing | done | failed | replaced
	Message     string     `json:"message,omitempty"`
	Indexer     string     `json:"indexer,omitempty"`
	// A lost add reply reserves the selection, but monitoring waits
	// until qBittorrent lists the torrent.
	PendingTitle    *importer.Title `json:"pendingTitle,omitempty"`
	PendingCategory *string         `json:"pendingCategory,omitempty"`
	// Bad marks a failure that is the release's fault (dead, fake, nothing
	// usable in it): roarr blocklists it and grabs another. A replaced job
	// has State "replaced" and Replacement says what came instead.
	Bad         bool         `json:"bad,omitempty"`
	Replacement string       `json:"replacement,omitempty"`
	ProgressAt  time.Time    `json:"progressAt,omitempty"` // when data last arrived
	QState      string       `json:"qbitState,omitempty"`
	Progress    float64      `json:"progress"`
	Speed       int64        `json:"speed"`
	Size        int64        `json:"size"`
	Files       []NativeFile `json:"files"`
	Skipped     []string     `json:"skipped,omitempty"` // files left out, with reasons
	// Archives are the archives of a release that holds no video. roarr
	// unpacks them into UnpackDirs when the download is complete, then
	// imports the videos inside.
	Archives   []string `json:"archives,omitempty"`
	Unpacked   bool     `json:"unpacked,omitempty"`
	UnpackDirs []string `json:"unpackDirs,omitempty"`

	SeedCategory string `json:"seedCategory,omitempty"`
	SeedAddedOn  int64  `json:"seedAddedOn,omitempty"` // qBittorrent instance awaiting removal after seeding

	replacing bool // queued for replacement or being replaced (under mu)
}

// NativeFile is one video in a native job and its import state.
type NativeFile struct {
	Placement  importer.Placement `json:"placement"`
	Index      int                `json:"index"`
	SubIndexes []int              `json:"subIndexes,omitempty"`
	Size       int64              `json:"size"`
	Progress   float64            `json:"progress"`
	Priority   int                `json:"priority"`
	Skipped    bool               `json:"skipped,omitempty"` // not downloaded or not imported
	Imported   bool               `json:"imported,omitempty"`
	ImportedAt string             `json:"importedAt,omitempty"`
	Dest       string             `json:"dest,omitempty"`
	Note       string             `json:"note,omitempty"`
	Error      string             `json:"error,omitempty"`
	Attempts   int                `json:"attempts,omitempty"`
	SpaceRetry time.Time          `json:"spaceRetry,omitzero"`
	// SubsPlaced lists the subtitles (by path in the torrent) already next
	// to the imported video. Subtitles that finish after their video, or
	// whose transfer failed, are placed on later passes.
	SubsPlaced  []string `json:"subsPlaced,omitempty"`
	SubAttempts int      `json:"subAttempts,omitempty"`
	SubError    string   `json:"subError,omitempty"`
}

// maxSubAttempts bounds retries of failed subtitle transfers (one per pass).
const maxSubAttempts = 30

// pendingSubs returns the indexes into Placement.Subtitles not placed yet.
func (f NativeFile) pendingSubs() []int {
	done := map[string]bool{}
	for _, r := range f.SubsPlaced {
		done[r] = true
	}
	var out []int
	for k, s := range f.Placement.Subtitles {
		if !done[s.File.Rel] {
			out = append(out, k)
		}
	}
	return out
}

func (f NativeFile) waitingForSubs() bool {
	return f.Imported && f.Dest != "" && f.SubAttempts < maxSubAttempts && len(f.pendingSubs()) > 0
}

func newNative(a *App, dir string) *Native {
	n := &Native{app: a, path: filepath.Join(dir, "native.json"), jobs: map[string]*NativeJob{}, kick: make(chan struct{}, 1),
		refreshAt: map[string]time.Time{}, refreshPending: map[string]bool{}, searching: map[string]bool{},
		blocklist: openBlocklist(dir), bad: make(chan *NativeJob, 64), started: time.Now()}
	st, err := importer.OpenStore(filepath.Join(dir, "library.json"))
	if err != nil {
		// Never overwrite a file we could not read: run from memory.
		slog.Error("native import: cannot read library.json; imports are not remembered until it is fixed", "err", err)
		st, _ = importer.OpenStore("")
	}
	n.store = st
	jobs, retry := loadJobs[NativeJob](n.path)
	n.saveFailed = retry
	for _, j := range jobs {
		if j.Kind.Valid() {
			// Older versions saved this stall before trying the import.
			// Only reopen unresolved stalls, never a verification failure.
			if j.unresolvedStall() && (!j.Planned || j.hasPendingImport()) {
				j.State, j.Bad, j.Message = "importing", false, ""
			}
			n.jobs[j.Hash] = j
		}
	}
	return n
}

func (n *Native) Name() string { return "native" }

// Store returns the library store (titles and imported files).
func (n *Native) Store() *importer.Store { return n.store }

// Importer returns an importer for the current settings.
func (n *Native) Importer() *importer.Importer {
	s := n.app.Settings.Get().Import
	return importer.New(importer.Config{TVRoot: s.TVRoot, MovieRoot: s.MovieRoot, Mode: importer.ParseMode(s.Transfer)}, n.store, n.app.Hooks)
}

func (n *Native) keepShowKey(t *importer.Title) {
	if t.Kind != media.TV || t.TvdbID == 0 {
		return
	}
	if t.TmdbID != 0 {
		if _, ok := n.store.Title(t.Key()); ok {
			return
		}
	}
	if old, ok := n.store.Title(importer.Title{Kind: media.TV, TvdbID: t.TvdbID}.Key()); ok {
		t.LinkedTmdbID, t.TmdbID = cmp.Or(t.TmdbID, old.LinkedTmdbID), 0
	}
}

// keepName reuses the name and year a title was first imported under, so
// its library folder stays put when the metadata source changes.
func (n *Native) keepName(t *importer.Title) {
	if old, ok := n.store.Title(t.Key()); ok && old.Title != "" {
		t.Title, t.Year = old.Title, old.Year
	}
}

// markOnDisk flags episodes of a synthetic show detail that roarr
// imported (HasFile) or is downloading (Queued), so "missing" means
// missing in native mode too.
func (n *Native) markOnDisk(d *SeriesDetail) {
	t := importer.Title{Kind: media.TV, TmdbID: d.TmdbID, TvdbID: d.TvdbID}
	n.keepShowKey(&t)
	key := t.Key()
	queued := n.queued(key)
	if _, ok := n.store.Title(key); !ok && len(queued) == 0 {
		return
	}
	for si := range d.Seasons {
		for ei := range d.Seasons[si].Episodes {
			e := &d.Seasons[si].Episodes[ei]
			if !e.HasFile && n.store.HasEpisode(key, e.Season, e.Number) {
				e.HasFile = true
				d.Have++
			}
			if queued[[2]int{e.Season, e.Number}] {
				e.Queued = true
			}
		}
	}
}

func (n *Native) hasMovie(tmdbID int) bool {
	for _, f := range n.store.Files(importer.Title{Kind: media.Movie, TmdbID: tmdbID}.Key()) {
		if _, err := os.Stat(f.Path); err == nil {
			return true
		}
	}
	return false
}

func (n *Native) GrabEpisodes(ctx context.Context, g GrabRequest) (GrabResult, error) {
	if n.app.Settings.Get().Import.TVRoot == "" {
		return GrabResult{}, fmt.Errorf("native import needs a TV library folder: set TV_ROOT")
	}
	return n.grab(ctx, g)
}

func (n *Native) GrabMovie(ctx context.Context, g GrabRequest) (GrabResult, error) {
	if n.app.Settings.Get().Import.MovieRoot == "" {
		return GrabResult{}, fmt.Errorf("native import needs a movie library folder: set MOVIES_ROOT")
	}
	return n.grab(ctx, g)
}

func (n *Native) grab(ctx context.Context, g GrabRequest) (GrabResult, error) {
	a := n.app
	if a.C().QBit == nil {
		return GrabResult{}, fmt.Errorf("qbittorrent %w (native import downloads through qBittorrent: set QBIT_URL / QBIT_PASSWORD)", ErrNotConfigured)
	}
	if g.Release.Protocol == "usenet" {
		return GrabResult{}, errors.New("native import only handles torrents; switch IMPORT_MODE to arr for usenet releases")
	}
	tg, err := a.nativeTarget(ctx, g)
	if err != nil {
		return GrabResult{}, err
	}
	st := a.Settings.Get()
	watch := st.Behaviour.WatchFirst
	if g.WatchFirst != nil {
		watch = *g.WatchFirst
	}
	info := release.Parse(g.Release.Title)
	pack := g.Kind == media.TV && info.IsPack()
	watch = watch && pack
	paused := watch || pack && len(tg.Wanted) > 0
	job := NativeJob{Release: g.Release.Title, Kind: tg.Title.Kind, TitleKey: tg.Title.Key(), TitleName: tg.Title.Title,
		Href: tg.Href, Poster: tg.Title.Poster, ArrID: tg.ArrID, Wanted: tg.Wanted, Watch: watch, AddedPaused: paused, Indexer: g.Release.Indexer}
	hash, err := a.addToQBit(ctx, qbit.Add{Category: st.Import.Category, SavePath: st.Import.SavePath, Paused: paused}, g.Release, &job)
	if hash == "" {
		return GrabResult{}, err
	}
	job.Hash = hash
	job.AlternateID, job.PendingCategory = pendingDetails(err)
	res := GrabResult{OK: true, Via: "roarr", Hash: hash, WatchFirst: watch, Message: "qBittorrent accepted the torrent."}
	if err != nil {
		job.Message = err.Error()
		res.Unconfirmed = true
		res.Message = job.Message + ". roarr is tracking it."
	}
	if errors.Is(err, qbit.ErrAddUnconfirmed) {
		job.PendingTitle = &tg.Title
		res.OK = false
	} else if err := n.monitorGrab(tg.Title, job.Wanted); err != nil || !n.store.Persistent() {
		res.Unconfirmed = true
		res.warn("roarr could not save library.json. Restarting now could lose the title or its monitoring settings.")
	}
	if err := n.Track(job); err != nil {
		res.Unconfirmed = true
		res.warn("roarr could not save native.json and will retry. Restarting now could lose this job.")
	}
	if !res.Unconfirmed {
		if watch {
			res.Message = "Sent to qBittorrent. Episodes are imported one by one, in order, as they finish."
		} else {
			res.Message = "Sent to qBittorrent. roarr will import it when it finishes."
		}
	}
	n.forgetShows()
	libID := tg.ArrID
	if res.OK && a.nativeLib(tg.Title.Kind) {
		libID = NativeID(tg.Title) // the title is in roarr's library now
	}
	if g.Kind == media.Movie {
		res.MovieID = libID
	} else {
		res.SeriesID = libID
	}
	return res, nil
}

func (n *Native) monitorGrab(title importer.Title, wanted [][2]int) error {
	ids := make([]int, 0, len(wanted))
	for _, w := range wanted {
		ids = append(ids, importer.EpisodeID(w[0], w[1]))
	}
	return n.store.PutGrabbedTitle(title, func(t *importer.Title) {
		monitorEpisodes(t, ids, true)
	})
}

// Track starts following a torrent.
func (n *Native) Track(j NativeJob) error {
	j.Hash = strings.ToLower(j.Hash)
	j.Created, j.State = time.Now(), "waiting"
	if j.Files == nil {
		j.Files = []NativeFile{}
	}
	n.mu.Lock()
	// qBittorrent can return an active pack for a second assignment.
	// Keep its imports and re-enable any newly requested files on the next poll.
	old := n.jobs[j.Hash]
	if old == nil && len(j.Wanted) > 0 {
		// A pending hybrid may be listed under its alternate ID by the
		// time the next add resolves. Keep a single job before rekeying.
		if j.AlternateID != "" {
			old = n.jobs[j.AlternateID]
		}
		if old == nil {
			for _, active := range n.jobs {
				if active.AlternateID == j.Hash {
					old = active
					break
				}
			}
		}
	}
	if old != nil && !old.final() && !old.replacing && old.TitleKey == j.TitleKey && len(j.Wanted) > 0 {
		wanted := mergeAssignments(old.Wanted, j.Wanted)
		if len(wanted) == len(old.Wanted) {
			n.mu.Unlock()
			return n.save()
		}
		added := set(j.Wanted)
		j = *old
		j.Wanted, j.Files = wanted, slices.Clone(old.Files)
		j.CompletedAt = time.Time{}
		for i := range j.Files {
			f := &j.Files[i]
			if f.Skipped && assigned(f.Placement, added) {
				f.Skipped, f.Note = false, ""
			}
		}
		if len(j.Archives) == 0 {
			j.Planned = false
		}
	}
	n.jobs[j.Hash] = &j
	n.mu.Unlock()
	err := n.saveJobs(true)
	select {
	case n.kick <- struct{}{}:
	default:
	}
	return err
}

// Jobs returns a snapshot of all jobs, newest first.
func (n *Native) Jobs() []NativeJob {
	return n.jobSnapshot(false)
}

func (n *Native) jobSnapshot(activityOnly bool) []NativeJob {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []NativeJob
	if !activityOnly {
		out = make([]NativeJob, 0, len(n.jobs))
	}
	for _, j := range n.jobs {
		if activityOnly && (j.State == "done" || j.State == "replaced") {
			continue
		}
		cp := *j
		cp.Files = append([]NativeFile(nil), j.Files...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Created.After(out[k].Created) })
	return out
}

type NativeJobSummary struct {
	Hash      string  `json:"hash"`
	Release   string  `json:"release"`
	TitleName string  `json:"titleName"`
	State     string  `json:"state"`
	Message   string  `json:"message,omitempty"`
	Progress  float64 `json:"progress"`
}

// RecentJobs keeps just the newest jobs for Admin without copying their files.
func (n *Native) RecentJobs() []NativeJobSummary {
	n.mu.Lock()
	defer n.mu.Unlock()
	const limit = 12
	recent := make([]*NativeJob, 0, limit+1)
	for _, j := range n.jobs {
		i := sort.Search(len(recent), func(i int) bool { return recent[i].Created.Before(j.Created) })
		if i < limit {
			recent = slices.Insert(recent, i, j)
			recent = recent[:min(len(recent), limit)]
		}
	}
	out := make([]NativeJobSummary, len(recent))
	for i, j := range recent {
		out[i] = NativeJobSummary{Hash: j.Hash, Release: j.Release, TitleName: j.TitleName,
			State: j.State, Message: j.Message, Progress: j.Progress}
	}
	return out
}

// Remove forgets a job.
func (n *Native) Remove(hash string) {
	hash = strings.ToLower(hash)
	n.mu.Lock()
	j := n.jobs[hash]
	if j == nil {
		n.mu.Unlock()
		return
	}
	dirs := j.UnpackDirs
	j.UnpackDirs = nil
	delete(n.jobs, hash)
	n.mu.Unlock()
	if j.Kind == media.TV {
		n.forgetShows()
	}
	n.save()
	removeUnpacked(dirs)
}

func (n *Native) save() error {
	return n.saveJobs(false)
}

func (n *Native) saveJobs(tracking bool) error {
	n.saveMu.Lock()
	defer n.saveMu.Unlock()
	err := writeJobState(n.path, &n.mu, n.jobs, tracking, n.saveFailed)
	n.mu.Lock()
	firstFailure := err != nil && !n.saveFailed
	n.saveFailed = err != nil
	n.mu.Unlock()
	if firstFailure {
		slog.Error("could not save native downloads", "err", err)
	}
	return err
}

func (n *Native) loop(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-n.kick:
		}
		n.tick(ctx)
	}
}

func (n *Native) tick(ctx context.Context) {
	c := n.app.C()
	n.mu.Lock()
	changed := n.saveFailed // retry even if the next poll changes nothing
	if c.QBit == nil {
		n.mu.Unlock()
		if changed {
			n.save()
		}
		return
	}
	var active []*NativeJob
	var scratch []string
	for _, j := range n.jobs {
		if j.final() {
			// A finished job, also a failed or replaced one, needs its
			// unpacked files no more: the library holds its own copies.
			if len(j.UnpackDirs) > 0 {
				scratch, j.UnpackDirs, changed = append(scratch, j.UnpackDirs...), nil, true
			}
			// A pack can already be a week old when it first needs a retry.
			unresolved := j.Cleanup || j.Bad && j.Replacement == "" ||
				j.State == "failed" && len(j.Wanted) > 0 || j.State == "done" && j.SeedAddedOn != 0
			if time.Since(j.Created) > 7*24*time.Hour && !unresolved {
				delete(n.jobs, j.Hash)
				changed = true
			}
			continue
		}
		active = append(active, j)
	}
	n.mu.Unlock()
	if len(scratch) > 0 {
		go removeUnpacked(scratch)
	}
	for _, j := range active {
		if n.step(ctx, c, j) {
			changed = true
		}
	}
	// Every failed release not replaced yet is offered again, also one
	// that failed before a restart or whose replacement waited for a search.
	n.mu.Lock()
	for _, j := range n.jobs {
		if j.State == "failed" && j.Bad && j.Replacement == "" && !j.replacing {
			select {
			case n.bad <- j:
				j.replacing = true
			default: // the queue is full: the next tick offers it again
			}
		}
	}
	n.mu.Unlock()
	if changed {
		n.save()
	}
}

func (j *NativeJob) final() bool {
	return j.State == "done" || j.State == "failed" || j.State == "replaced"
}

// step advances one job; it returns true when persisted state changed.
func (n *Native) step(ctx context.Context, c *Clients, j *NativeJob) bool {
	n.mu.Lock()
	if n.retiredLocked(j) {
		n.mu.Unlock()
		return false
	}
	// Snapshot just this job in its persisted form. A struct copy would
	// share nested slices with the live job and miss in-place edits.
	before, beforeErr := json.Marshal(j)
	n.mu.Unlock()

	n.advance(ctx, c, j)

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.retiredLocked(j) {
		return false
	}
	after, afterErr := json.Marshal(j)
	return beforeErr != nil || afterErr != nil || !bytes.Equal(before, after)
}

func (n *Native) advance(ctx context.Context, c *Clients, j *NativeJob) {
	qctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ids := []string{j.Hash}
	if j.AlternateID != "" {
		ids = append(ids, j.AlternateID)
	}
	ts, err := c.QBit.Torrents(qctx, ids...)
	if err != nil {
		n.clientError(j, err)
		return
	}
	if len(ts) == 0 {
		if j.Seen {
			n.fail(j, "the torrent was removed from qBittorrent before everything was imported")
		} else if n.since(j.Created) >= 10*time.Minute {
			if j.PendingTitle != nil {
				n.fail(j, "qBittorrent never confirmed the add. You can try again.")
				n.forgetShows()
			} else {
				n.failRelease(j, "the torrent never appeared in qBittorrent")
			}
		}
		return
	}
	if j.PendingTitle != nil {
		if j.PendingCategory != nil && ts[0].Category != *j.PendingCategory {
			n.fail(j, "Cannot confirm this add. The torrent belongs to another qBittorrent category.")
			n.forgetShows()
			return
		}
		n.mu.Lock()
		retired := n.retiredLocked(j)
		n.mu.Unlock()
		if retired {
			return
		}
		if err := n.monitorGrab(*j.PendingTitle, j.Wanted); err != nil {
			n.clientError(j, fmt.Errorf("could not save library.json: %w", err))
			return
		}
		n.set(j, func() { j.PendingTitle, j.PendingCategory = nil, nil })
		n.forgetShows()
		n.app.Library.Refresh(ctx)
	}
	t := ts[0]
	n.set(j, func() {
		if j.AlternateID != "" {
			delete(n.jobs, j.Hash)
			j.Hash, j.AlternateID = strings.ToLower(t.Hash), ""
			n.jobs[j.Hash] = j
		}
		if t.Progress > j.Progress || j.ProgressAt.IsZero() || (j.QState == "error" && t.State != "error") {
			j.ProgressAt = time.Now()
		}
		j.Seen, j.QState, j.Progress, j.Speed, j.Size = true, t.State, t.Progress, t.DLSpeed, t.Size
	})
	if err := t.StorageError(); err != nil {
		n.clientError(j, err)
		return
	}
	files, err := c.QBit.Files(qctx, j.Hash)
	if err != nil {
		// qBittorrent did not answer: say so and ask again next tick. Only
		// an answer with no files means the metadata is missing.
		n.clientError(j, err)
		return
	}
	if len(files) == 0 {
		// A magnet has no file list until peers send the metadata, and a
		// stopped torrent never asks for it.
		if j.AddedPaused && !j.Resumed && t.Stopped() {
			if err := c.QBit.Start(qctx, j.Hash); err != nil {
				n.clientError(j, err)
				return
			}
			n.set(j, func() { j.Message = "starting torrent to fetch metadata" })
			return
		}
		n.set(j, func() { j.Message = "waiting for torrent metadata from peers" })
		if n.since(j.Created) >= 30*time.Minute && !j.hasPendingImport() {
			n.failRelease(j, "no peer ever sent the torrent's metadata")
		}
		return
	}
	if !j.Planned {
		n.plan(qctx, c, j, files)
		if j.Planned && j.Kind == media.TV {
			n.forgetShows()
		}
		if !j.Planned || j.final() {
			return
		}
	}
	byIdx := n.syncProgress(j, files)
	if j.Watch {
		if err := n.prioritise(qctx, c, j); err != nil {
			n.clientError(j, err)
			return
		}
	}
	if j.AddedPaused && !j.Resumed {
		if t.Stopped() {
			if err := c.QBit.Start(qctx, j.Hash); err != nil {
				n.clientError(j, err)
				return
			}
		} else if !strings.HasPrefix(t.State, "checking") {
			n.set(j, func() { j.Resumed = true })
		}
	}
	if len(j.Archives) > 0 && !j.Unpacked && t.Progress >= 1 && j.State != "failed" {
		if n.unpack(ctx, j, t) && j.Kind == media.TV {
			n.forgetShows()
		}
	}
	waiting := n.importReady(ctx, j, t, byIdx)

	n.mu.Lock()
	if n.retiredLocked(j) {
		n.mu.Unlock()
		return
	}
	if t.Progress >= 1 && j.CompletedAt.IsZero() {
		j.CompletedAt = time.Now()
	}
	if !j.Planned || j.final() {
		n.mu.Unlock()
		return
	}
	// Replacement deletes the whole torrent. Give finished videos their
	// import pass first, and keep their sources across local retries.
	stalled := t.Progress < 1 && strings.HasPrefix(t.State, "stalledDL") && n.since(j.ProgressAt) > stallAfter
	j.Message = "" // a successful poll clears any previous client error
	pending, failed, imported, subsWaiting := 0, 0, 0, 0
	var lastErr, spaceErr string
	for _, f := range j.Files {
		if !f.SpaceRetry.IsZero() {
			spaceErr = f.Note
		}
		if f.waitingForSubs() {
			subsWaiting++
		}
		switch {
		case f.Error != "":
			failed++
			lastErr = f.Error
		case f.Imported:
			imported++
		case !f.Skipped:
			pending++
		}
	}
	packed := len(j.Archives) > 0 && !j.Unpacked
	switch {
	case stalled && (packed || pending > 0 || subsWaiting > 0) && !j.hasPendingImport():
		j.State, j.Message, j.Bad = "failed", stallReason(), true
	case packed:
		j.State = "downloading"
		j.Message = "the release is packed in archives; roarr unpacks them when the download is complete"
	case pending == 0 && failed > 0:
		j.State, j.Message = "failed", fmt.Sprintf("%d of %d file(s) could not be imported: %s", failed, failed+imported, lastErr)
	case pending == 0 && subsWaiting > 0 && (j.CompletedAt.IsZero() || n.since(j.CompletedAt) < 10*time.Minute):
		// Videos are in; subtitles are still downloading or being retried.
		j.State = "importing"
	case pending == 0 && t.Progress < 1 && !slices.ContainsFunc(files, func(f qbit.File) bool {
		return f.Priority == qbit.PrioSkip && f.Progress < 1
	}):
		// Torrent info was read before the file list. Let it catch up
		// without waiting on files left unfinished by selective downloads.
		j.State = "downloading"
	case pending == 0:
		n.mu.Unlock()
		n.finish(j, t, imported)
		return
	case spaceErr != "":
		j.State, j.Message = "importing", "Waiting for library space. Retrying every minute. "+spaceErr
		j.CompletedAt = time.Time{}
	case waiting != "":
		j.State, j.Message = "importing", waiting
		j.CompletedAt = time.Time{}
	case !j.CompletedAt.IsZero() && n.since(j.CompletedAt) > 30*time.Minute:
		j.State, j.Message = "failed", fmt.Sprintf("%d file(s) were never imported", pending)
	case t.Progress >= 1:
		j.State = "importing"
	default:
		j.State = "downloading"
	}
	n.mu.Unlock()
}

// A file can be skipped to preserve an overlapping video that covers
// only some of its episodes. Check the library outside the job lock.
func (n *Native) finish(j *NativeJob, t qbit.Torrent, imported int) {
	if j.Kind == media.TV && len(j.Wanted) > 0 {
		title, ok := n.store.Title(j.TitleKey)
		if !ok {
			n.fail(j, "roarr lost the metadata for this title (library.json)")
			return
		}
		if missing := n.missingEpisodes(title, j.Wanted); len(missing) > 0 {
			n.fail(j, "This download did not supply "+episodeList(missing)+".")
			n.forgetShows()
			return
		}
	}
	n.set(j, func() {
		j.State, j.Message = "done", ""
		if imported > 0 && t.AddedOn > 0 && t.Category != "" && t.Category == j.SeedCategory {
			j.SeedAddedOn = t.AddedOn
		}
	})
}

func (n *Native) missingEpisodes(title importer.Title, wanted [][2]int) [][2]int {
	episodes := map[int][]int{}
	for _, w := range wanted {
		episodes[w[0]] = append(episodes[w[0]], w[1])
	}
	have := n.Importer().ExistingEpisodes(title, episodes)
	var missing [][2]int
	for _, w := range wanted {
		// Another download may still skip an overlapping file. Only
		// retry selection can count a queued episode as covered.
		if !have[w] {
			missing = append(missing, w)
		}
	}
	return missing
}

func episodeList(eps [][2]int) string {
	labels := make([]string, len(eps))
	for i, e := range eps {
		labels[i] = fmt.Sprintf("S%02dE%02d", e[0], e[1])
	}
	return strings.Join(labels, ", ")
}

func (j *NativeJob) hasPendingImport() bool {
	for _, f := range j.Files {
		if !f.Imported && !f.Skipped && (f.Progress >= 1 || !f.SpaceRetry.IsZero()) {
			return true
		}
	}
	return false
}

func (n *Native) clientError(j *NativeJob, err error) {
	msg := err.Error()
	changed := false
	n.set(j, func() { changed = j.Message != msg; j.Message = msg })
	if changed && !errors.Is(err, context.Canceled) {
		slog.Warn("native: qBittorrent poll failed", "hash", j.Hash, "err", err)
	}
}

// set changes a job the loop is stepping. It does nothing once the job is
// retired, so a step that was running when the job was replaced or removed
// cannot write over it.
func (n *Native) set(j *NativeJob, fn func()) {
	n.mu.Lock()
	if !n.retiredLocked(j) {
		fn()
	}
	n.mu.Unlock()
}

// retiredLocked reports whether the loop must leave j alone: Replace has
// claimed it or replaced it, or it is no longer the tracked job. Call with
// mu held.
func (n *Native) retiredLocked(j *NativeJob) bool {
	return j.State == "replaced" || j.replacing || n.jobs[j.Hash] != j
}

func (n *Native) fail(j *NativeJob, msg string) bool {
	n.set(j, func() { j.State, j.Message = "failed", msg })
	return true
}

// failRelease fails a job because of the release itself; tick then
// blocklists it and grabs another (replace).
func (n *Native) failRelease(j *NativeJob, msg string) bool {
	n.set(j, func() { j.State, j.Message, j.Bad = "failed", msg, true })
	return true
}

// since is the time since t, but at most the time this process has run.
func (n *Native) since(t time.Time) time.Duration {
	if t.Before(n.started) {
		t = n.started
	}
	return time.Since(t)
}

// stallAfter is how long a started torrent may receive nothing before
// roarr gives up on the release.
var stallAfter = time.Hour

func stallReason() string {
	return fmt.Sprintf("no data arrived for %s: nobody seeds this release", stallAfter)
}

func (j *NativeJob) unresolvedStall() bool {
	return j.State == "failed" && j.Bad && j.Replacement == "" && j.Message == stallReason()
}

// plan maps the torrent's files to placements, decides what to skip and
// sets file priorities accordingly. A release that holds no video but
// archives is unpacked when it is complete (see unpack).
func (n *Native) plan(ctx context.Context, c *Clients, j *NativeJob, files []qbit.File) {
	title, ok := n.store.Title(j.TitleKey)
	if !ok {
		n.set(j, func() {
			j.Planned, j.State, j.Message = true, "failed", "roarr lost the metadata for this title (library.json)"
		})
		return
	}
	src := make([]importer.SourceFile, 0, len(files))
	index := map[string]int{}
	for _, f := range files {
		rel := strings.TrimSuffix(f.Name, ".!qB")
		src = append(src, importer.SourceFile{Rel: rel, Size: f.Size})
		index[rel] = f.Index
	}
	nf, skips := j.Files, j.Skipped
	if len(nf) == 0 {
		nf, skips = n.placements(j, title, src, index)
	}
	keep := map[int]bool{}
	var subs []int
	for _, f := range nf {
		if !f.Skipped {
			keep[f.Index] = true
			for _, s := range f.SubIndexes {
				keep[s] = true
				subs = append(subs, s)
			}
		}
	}
	var archives []string
	if len(nf) == 0 {
		for _, f := range src {
			if !extract.IsArchive(f.Rel) {
				continue
			}
			archives = append(archives, f.Rel)
			extract.WalkVolumes(f.Rel, func(part string) bool {
				i, ok := index[part]
				if ok {
					keep[i] = true
				}
				return ok
			})
		}
	}
	var skipIdx, enable []int
	for _, f := range files {
		if !keep[f.Index] {
			skipIdx = append(skipIdx, f.Index)
		} else if !j.Watch && len(j.Wanted) > 0 && f.Priority == qbit.PrioSkip && f.Progress < 1 && importer.Classify(f.Name) == importer.ClassVideo {
			enable = append(enable, f.Index)
		}
	}
	if err := c.QBit.SetFilePriority(ctx, j.Hash, skipIdx, qbit.PrioSkip); err != nil {
		n.clientError(j, err)
		return
	}
	if err := c.QBit.SetFilePriority(ctx, j.Hash, enable, qbit.PrioNormal); err != nil {
		n.clientError(j, err)
		return
	}
	if err := c.QBit.SetFilePriority(ctx, j.Hash, subs, qbit.PrioMax); err != nil {
		n.clientError(j, err)
		return
	}
	if j.Watch && len(archives) == 0 {
		if err := c.QBit.SetSequential(ctx, j.Hash, watchSequential); err != nil {
			n.clientError(j, err)
			return
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.retiredLocked(j) {
		return
	}
	j.Files, j.Skipped, j.Planned, j.Message = nf, skips, true, ""
	switch {
	case len(archives) > 0:
		j.Archives, j.Watch = archives, false
	case len(nf) == 0:
		j.State, j.Message, j.Bad = "failed", "nothing in this download matches "+title.Title, true
	}
}

func assigned(p importer.Placement, wanted map[[2]int]bool) bool {
	for _, e := range p.Episodes {
		if wanted[[2]int{p.Season, e}] {
			return true
		}
	}
	return false
}

// placements plans source files against a title. index gives the
// torrent file index of a path; files missing from it (unpacked from an
// archive) get index -1.
func (n *Native) placements(j *NativeJob, title importer.Title, src []importer.SourceFile, index map[string]int) ([]NativeFile, []string) {
	idx := func(rel string) int {
		if i, ok := index[rel]; ok {
			return i
		}
		return -1
	}
	var ps []importer.Placement
	var skips []importer.Skip
	var protected map[[2]int]bool
	wanted := set(j.Wanted)
	im := n.Importer()
	if j.Kind == media.Movie {
		ps, skips = importer.PlanMovie(src, j.Release, title)
	} else {
		ps, skips, protected = importer.PlanTVSelection(src, j.Release, title, im, wanted)
	}
	nf := make([]NativeFile, 0, len(ps))
	for _, p := range ps {
		f := NativeFile{Placement: p, Index: idx(p.Video.Rel), Size: p.Video.Size}
		for _, s := range p.Subtitles {
			f.SubIndexes = append(f.SubIndexes, idx(s.File.Rel))
		}
		needed := j.Kind == media.Movie || assigned(p, wanted)
		if !needed && len(wanted) == 0 {
			needed = slices.ContainsFunc(p.Episodes, func(e int) bool { return !protected[[2]int{p.Season, e}] })
		}
		if !needed && j.Created.Before(n.started) {
			needed = im.Replaying(importer.Request{Title: title, Placement: p, Hash: j.Hash, Release: j.Release})
		}
		if !needed {
			f.Skipped, f.Note = true, "outside the selection"
			if len(wanted) == 0 {
				f.Note = "already in the library"
			}
		}
		nf = append(nf, f)
	}
	var skipped []string
	for _, s := range skips {
		skipped = append(skipped, s.File.Rel+": "+s.Reason)
	}
	return nf, skipped
}

// unpack unpacks the archives of a complete download next to them
// (extract.UnpackDir) and plans the videos inside. The unpacked files have
// no torrent index (-1) and count as complete.
func (n *Native) unpack(ctx context.Context, j *NativeJob, t qbit.Torrent) bool {
	title, ok := n.store.Title(j.TitleKey)
	if !ok {
		return false
	}
	n.mu.Lock()
	archives := append([]string(nil), j.Archives...)
	n.mu.Unlock()
	var src []importer.SourceFile
	var dirs []string
	defer func() { removeUnpacked(dirs) }() // until the job takes ownership
	for _, rel := range archives {
		p := n.resolve(t, rel, 0)
		size, err := extract.SetSize(p)
		if err != nil {
			return n.fail(j, "the archive is not readable from roarr (check QBIT_PATH_MAP): "+err.Error())
		}
		dir := filepath.Join(filepath.Dir(p), extract.UnpackDir(j.Hash))
		dirs = append(dirs, dir)
		names, err := extract.Unpack(ctx, p, dir, extract.UnpackLimit(size))
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			msg := "could not unpack " + path.Base(rel) + ": " + err.Error()
			var pathErr *os.PathError
			var linkErr *os.LinkError
			if errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.Is(err, importer.ErrOutsideLibrary) {
				return n.fail(j, msg)
			}
			return n.failRelease(j, msg)
		}
		base := path.Join(path.Dir(rel), extract.UnpackDir(j.Hash))
		for _, name := range names {
			fp := filepath.Join(dir, filepath.FromSlash(name))
			fi, err := os.Stat(fp)
			if err != nil {
				return n.fail(j, "could not read unpacked file: "+err.Error())
			}
			src = append(src, importer.SourceFile{Rel: path.Join(base, name), Path: fp, Size: fi.Size()})
		}
	}
	nf, skips := n.placements(j, title, src, nil)
	for i := range nf {
		nf[i].Progress = 1
	}
	slog.Info("native: unpacked", "release", j.Release, "archives", len(archives), "videos", len(nf))
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.retiredLocked(j) {
		return false
	}
	j.Unpacked, j.UnpackDirs, j.Files, j.Skipped, j.Message = true, dirs, nf, append(j.Skipped, skips...), ""
	dirs = nil
	if len(nf) == 0 {
		j.State, j.Message, j.Bad = "failed", "nothing in the archives matches "+title.Title, true
	}
	return true
}

// removeUnpacked removes the folders a job unpacked archives into. The
// library keeps its own links or copies of the files.
func removeUnpacked(dirs []string) {
	for _, d := range dirs {
		if !strings.HasPrefix(filepath.Base(d), ".roarr-unpacked-") {
			continue
		}
		st, err := os.Lstat(d)
		if err == nil && st.IsDir() {
			err = os.RemoveAll(d)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("native: could not remove unpacked files", "dir", d, "err", err)
		}
	}
}

func (n *Native) syncProgress(j *NativeJob, files []qbit.File) map[int]qbit.File {
	byIdx := make(map[int]qbit.File, len(files))
	for _, f := range files {
		byIdx[f.Index] = f
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range j.Files {
		if f, ok := byIdx[j.Files[i].Index]; ok {
			j.Files[i].Progress, j.Files[i].Priority = f.Progress, f.Priority
		}
	}
	return byIdx
}

// prioritise applies the watch-first rolling window (see watch.go).
func (n *Native) prioritise(ctx context.Context, c *Clients, j *NativeJob) error {
	n.mu.Lock()
	var window priorityWindow
	for _, f := range j.Files {
		if !f.Skipped && f.Progress < 1 {
			window.add(f.Index, f.Priority)
		}
	}
	n.mu.Unlock()
	return window.apply(ctx, c.QBit, j.Hash)
}

// resolve finds a torrent file on roarr's side: qBittorrent's save path
// (or its incomplete-files folder while the torrent is unfinished) joined
// with the file's path in the torrent, then rewritten by QBIT_PATH_MAP.
func (n *Native) resolve(t qbit.Torrent, rel string, size int64) string {
	pm := pathMap("QBIT_PATH_MAP", n.app.Settings.Get().Import.PathMap)
	join := func(base string) string {
		return pm.Map(strings.TrimRight(base, `/\`) + "/" + rel)
	}
	first, second := t.SavePath, t.DownloadPath
	if first == "" || second != "" && t.Progress < 1 {
		first, second = second, first
	}
	p := join(first)
	if second == "" {
		return p
	}
	// During a pack the save folder can still hold another release.
	// An incomplete name in the active folder means the rename is due.
	matches := func(path string) bool {
		st, err := os.Stat(path)
		return err == nil && st.Mode().IsRegular() && (size == 0 || st.Size() == size)
	}
	if !matches(p) && !fileExists(p+".!qB") {
		if alt := join(second); matches(alt) {
			return alt
		}
	}
	return p
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// importReady imports every finished, not yet imported file, and places
// subtitles that finished after their video.
func (n *Native) importReady(ctx context.Context, j *NativeJob, t qbit.Torrent, byIdx map[int]qbit.File) (waiting string) {
	title, ok := n.store.Title(j.TitleKey)
	if !ok {
		return
	}
	n.mu.Lock()
	var ready, subsDue []int
	for i, f := range j.Files {
		switch {
		case !f.Skipped && !f.Imported && f.Error == "" && f.Progress >= 1 && !time.Now().Before(f.SpaceRetry):
			ready = append(ready, i)
		case f.waitingForSubs():
			subsDue = append(subsDue, i)
		}
	}
	n.mu.Unlock()
	if len(ready) == 0 && len(subsDue) == 0 {
		return
	}
	// finishedSubs are the pending subtitles of f whose download is complete.
	finishedSubs := func(f NativeFile) []importer.SubtitleRef {
		var out []importer.SubtitleRef
		for _, k := range f.pendingSubs() {
			if k < len(f.SubIndexes) && f.SubIndexes[k] != -1 && byIdx[f.SubIndexes[k]].Progress < 1 {
				continue
			}
			s := f.Placement.Subtitles[k]
			s.File.Path = n.resolve(t, s.File.Rel, s.File.Size)
			if fileExists(s.File.Path + ".!qB") {
				continue
			}
			out = append(out, s)
		}
		return out
	}
	// placedSubs records which of subs made it, and counts a failed pass.
	placedSubs := func(ff *NativeFile, subs []importer.SubtitleRef, errs map[string]string) {
		for _, s := range subs {
			if _, failed := errs[s.File.Rel]; !failed {
				ff.SubsPlaced = append(ff.SubsPlaced, s.File.Rel)
			}
		}
		for rel, e := range errs {
			ff.SubAttempts++
			ff.SubError = rel + ": " + e
			break
		}
	}
	n.libMu.Lock()
	defer n.libMu.Unlock()
	im := n.Importer()
	wanted := set(j.Wanted)
	changed := 0
	for _, i := range ready {
		n.mu.Lock()
		f, stop := j.Files[i], j.State == "failed" || n.retiredLocked(j)
		n.mu.Unlock()
		if stop {
			break
		}
		p := f.Placement
		p.Video.Path = n.resolve(t, p.Video.Rel, p.Video.Size)
		p.Subtitles = finishedSubs(f)
		// Verification judges subtitles by name and size, so ones still
		// downloading count.
		res, err := im.Import(ctx, importer.Request{
			Title: title, Placement: p, Release: j.Release, Hash: j.Hash,
			Replace: j.Kind == media.Movie, ReplaceEpisodes: wanted, Subtitles: f.Placement.Subtitles,
		})
		n.mu.Lock()
		ff := &j.Files[i]
		ff.SpaceRetry = time.Time{}
		switch {
		case n.retiredLocked(j):
		case errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT):
			ff.SpaceRetry = time.Now().Add(time.Minute)
			ff.Note = err.Error()
		case errors.Is(err, importer.ErrRetryLater):
			ff.Note = err.Error()
			var wait probeWait
			if errors.As(err, &wait) {
				waiting = p.Video.Rel + ": " + ff.Note
			}
		case errors.Is(err, importer.ErrBadRelease):
			// The whole download is no good: stop it now rather than
			// download the rest of a fake pack.
			ff.Error = err.Error()
			j.State, j.Message, j.Bad = "failed", err.Error(), true
		case err != nil:
			ff.Attempts++
			ff.Note = err.Error()
			if ff.Attempts >= 30 {
				ff.Error = err.Error()
			}
		case res.Skipped:
			ff.Skipped, ff.Note, ff.Dest = true, res.Reason, res.Path
		default:
			ff.Imported, ff.Dest, ff.Note = true, res.Path, ""
			ff.ImportedAt = res.ImportedAt.Format(time.RFC3339)
			placedSubs(ff, p.Subtitles, res.SubtitleErrors)
			if j.FirstReady.IsZero() {
				j.FirstReady = res.ImportedAt
			}
			changed++
		}
		n.mu.Unlock()
		if err == nil && !res.Skipped {
			slog.Info("native: imported", "title", title.Title, "file", p.Video.Rel, "to", res.Path, "method", res.Method, "replaced", len(res.Replaced))
		} else if err != nil && !errors.Is(err, importer.ErrRetryLater) {
			slog.Warn("native: import failed", "title", title.Title, "file", p.Video.Rel, "err", err)
		}
	}
	for _, i := range subsDue {
		n.mu.Lock()
		f, stop := j.Files[i], n.retiredLocked(j)
		n.mu.Unlock()
		if stop {
			break
		}
		subs := finishedSubs(f)
		if len(subs) == 0 {
			continue
		}
		placed, errs, err := im.AddSubtitles(f.Dest, j.Hash, j.Release, subs)
		n.mu.Lock()
		ff := &j.Files[i]
		switch {
		case errors.Is(err, importer.ErrVideoReplaced):
			ff.SubAttempts, ff.SubError = maxSubAttempts, err.Error() // give up: not ours any more
		case err != nil:
			ff.SubAttempts++
			ff.SubError = err.Error()
		default:
			placedSubs(ff, subs, errs)
		}
		n.mu.Unlock()
		if len(placed) > 0 {
			changed++
			slog.Info("native: placed late subtitles", "title", title.Title, "video", f.Dest, "subtitles", len(placed))
		}
	}
	if changed > 0 {
		n.refreshTitle(title, j.ArrID, false)
		n.forgetShows()
	}
	return waiting
}

// forgetShows drops cached show pages: their on-disk and queued state
// changed.
func (n *Native) forgetShows() {
	n.app.detailMu.Lock()
	defer n.app.detailMu.Unlock()
	for k := range n.app.details {
		if strings.HasPrefix(k, "tv") {
			delete(n.app.details, k)
		}
	}
}

// refreshTitle asks Jellyfin (and Sonarr/Radarr, for an arrID) to rescan a
// title. full asks for a scan of the whole library: the title's folder is
// gone, so Jellyfin cannot refresh the item. Refreshes are coalesced per
// title, at most one every 15 s, and one always runs after the latest
// change.
func (n *Native) refreshTitle(t importer.Title, arrID int, full bool) {
	key, kind := t.Key(), t.Kind
	n.refreshMu.Lock()
	if n.refreshPending[key] && !full {
		n.refreshMu.Unlock()
		return
	}
	wait := time.Second
	if since := time.Since(n.refreshAt[key]); since < 15*time.Second {
		wait += 15*time.Second - since
	}
	n.refreshPending[key] = true
	n.refreshMu.Unlock()
	go func() {
		time.Sleep(wait)
		n.refreshMu.Lock()
		n.refreshPending[key] = false
		n.refreshAt[key] = time.Now()
		n.refreshMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c := n.app.C()
		if arrID > 0 {
			if err := c.rescan(ctx, kind, arrID); err != nil {
				slog.Warn("native: *arr rescan failed", "title", t.Title, "err", err)
			}
		}
		if c.Jellyfin == nil || n.app.Settings.Get().Jellyfin.APIKey == "" {
			return
		}
		if full {
			if err := c.Jellyfin.RefreshLibrary(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("jellyfin refresh failed", "err", err)
			}
			return
		}
		jkind, provider, id := "Series", "Tmdb", strconv.Itoa(t.TmdbID)
		if kind == media.Movie {
			jkind = "Movie"
		}
		if t.TmdbID == 0 && t.TvdbID != 0 {
			provider, id = "Tvdb", strconv.Itoa(t.TvdbID)
		}
		how, err := c.Jellyfin.Refresh(ctx, jkind, t.Title, provider, id)
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("jellyfin refresh failed", "err", err)
			return
		}
		slog.Info("jellyfin refreshed", "title", t.Title, "how", how)
	}()
}

func (n *Native) activity() []ActivityItem {
	var out []ActivityItem
	for _, j := range n.jobSnapshot(true) {
		it := ActivityItem{ID: "roarr:" + j.Hash, Source: "roarr", Kind: j.Kind, Title: j.TitleName, Release: j.Release, Poster: j.Poster, Href: j.Href,
			Status: nativeStatus(j), Progress: j.Progress, Speed: j.Speed, Size: j.Size, DownloadID: j.Hash, Client: "qBittorrent"}
		it.SizeLeft = int64(float64(j.Size) * (1 - j.Progress))
		if j.Message != "" {
			it.Messages = append(it.Messages, j.Message)
		} else if it.Status == "failed" {
			if err := (qbit.Torrent{State: j.QState}).StorageError(); err != nil {
				it.Messages = append(it.Messages, err.Error())
			}
		}
		switch {
		case j.Replacement != "":
			it.Messages = append(it.Messages, j.Replacement)
		case j.Bad:
			it.Status = "replacing"
		}
		for _, f := range j.Files {
			if f.Error != "" {
				it.Messages = append(it.Messages, f.Placement.Video.Rel+": "+f.Error)
			}
		}
		if j.Kind == media.TV {
			it.Subtitle = describeRelease(j.Release)
			w := j.watchView()
			if it.Subtitle == "" {
				var episodes [][2]int
				for _, f := range w.Files {
					if !f.Skipped && f.Episode > 0 {
						episodes = append(episodes, [2]int{f.Season, f.Episode})
					}
				}
				if len(episodes) > 0 {
					it.Subtitle = describeEpisodes(episodes)
				}
			}
			it.Watch = &w
		}
		out = append(out, it)
	}
	return out
}

func nativeStatus(j NativeJob) string {
	if j.State == "failed" {
		return "failed"
	}
	if j.State == "importing" {
		return "importing"
	}
	st := strings.ToLower(j.QState)
	switch {
	case st == "error" || st == "missingfiles":
		return "failed"
	case strings.HasPrefix(st, "stalled") && j.Progress < 1:
		return "stalled"
	case strings.HasPrefix(st, "paused") || strings.HasPrefix(st, "stopped"):
		return "paused"
	case strings.HasPrefix(st, "queued"):
		return "queued"
	case j.State == "waiting":
		return "queued"
	}
	return "downloading"
}

// watchView shows a native TV job in the watch-first shape the activity
// UI already renders (per-episode progress and import trail).
func (j NativeJob) watchView() WatchJob {
	state := j.State
	if state == "importing" {
		state = "downloading"
	}
	w := WatchJob{Hash: j.Hash, Title: j.Release, Kind: j.Kind, SeriesID: j.ArrID, SeriesTitle: j.TitleName, Created: j.Created, Started: j.Planned,
		State: state, Message: j.Message, Progress: j.Progress, Speed: j.Speed, FirstReady: j.FirstReady, CompletedAt: j.CompletedAt, Files: []WatchFile{}}
	for _, f := range j.Files {
		wf := WatchFile{Index: f.Index, Name: f.Placement.Video.Rel, Season: f.Placement.Season, Size: f.Size, Progress: f.Progress, Priority: f.Priority,
			Skipped: f.Skipped, Imported: f.Imported, ImportedAt: f.ImportedAt, Error: f.Error}
		if len(f.Placement.Episodes) > 0 {
			wf.Episode = f.Placement.Episodes[0]
		}
		w.Files = append(w.Files, wf)
	}
	return w
}
