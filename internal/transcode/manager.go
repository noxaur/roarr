package transcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/verify"
)

const (
	Queued  = "queued"
	Running = "running"
	Done    = "done"
	Skipped = "skipped"
	Failed  = "failed"
)

const maxFinished = 200

// Item is a file to convert.
type Item struct {
	Path    string // path roarr can read
	Title   string
	Kind    media.Kind
	TitleID int // Sonarr series / Radarr movie id
}

// Job is one file's trip through the queue.
type Job struct {
	ID               string     `json:"id"`
	Path             string     `json:"path"`
	Title            string     `json:"title,omitempty"`
	Kind             media.Kind `json:"kind,omitempty"`
	TitleID          int        `json:"titleId,omitempty"`
	State            string     `json:"state"`
	Percent          float64    `json:"percent"`
	Speed            string     `json:"speed,omitempty"`
	SrcBytes         int64      `json:"srcBytes,omitempty"`
	OutBytes         int64      `json:"outBytes,omitempty"`
	SavedBytes       int64      `json:"savedBytes,omitempty"`
	PredictedSavings float64    `json:"predictedSavings,omitempty"`
	CRF              int        `json:"crf,omitempty"`
	Encoder          string     `json:"encoder,omitempty"`
	Message          string     `json:"message,omitempty"`
	Paused           bool       `json:"paused,omitempty"` // running, but held in place
	QueuedAt         time.Time  `json:"queuedAt"`
	StartedAt        time.Time  `json:"startedAt,omitzero"`
	FinishedAt       time.Time  `json:"finishedAt,omitzero"`
	SourceRemoved    bool       `json:"sourceRemoved,omitempty"`

	recheck   *Item // another import reported while this path was running
	version   int   // invalidate a pending disk check on a new import or attempt
	waiting   string
	sourceDir os.FileInfo
}

// Status is what the API shows.
type Status struct {
	Mode         string `json:"mode"`
	PlaybackHold string `json:"playbackHold,omitempty"`
	Enabled      bool   `json:"enabled"`
	Available    bool   `json:"available"` // encoder found and queue writable
	Encoder      string `json:"encoder,omitempty"`
	Error        string `json:"error,omitempty"`
	Concurrency  int    `json:"concurrency"`
	// Paused is a hold set by hand. Held is true while nothing may run: paused,
	// or outside the schedule. NextChange is when the schedule next opens or
	// closes.
	Paused          bool      `json:"paused"`
	Held            bool      `json:"held"`
	Scheduled       bool      `json:"scheduled"`
	OutsideSchedule bool      `json:"outsideSchedule,omitempty"`
	NextChange      time.Time `json:"nextChange,omitzero"`
	// Zone and ZoneOffset (seconds east of UTC) are the server's time zone,
	// in which the schedule is read.
	Zone             string `json:"zone"`
	ZoneOffset       int    `json:"zoneOffset"`
	NextChangeOffset int    `json:"nextChangeOffset"`
	Counts           struct {
		Queued  int `json:"queued"`
		Running int `json:"running"`
		Done    int `json:"done"`
		Skipped int `json:"skipped"`
		Failed  int `json:"failed"`
	} `json:"counts"`
	BytesSaved int64 `json:"bytesSaved"`
	Jobs       []Job `json:"jobs"`
}

// Manager owns the queue.
type Manager struct {
	run            Runner
	path           string // state file
	loadErr        error  // input could not be read or moved aside
	tools          verify.Tools
	onDone         func(Job, os.FileInfo, os.FileInfo)
	Playback       func(context.Context) (bool, error)
	NativeHardlink func(string) bool

	mu           sync.Mutex
	opts         Options
	enc          string
	encErr       string
	saveErr      error
	jobs         []*Job
	saved        int64
	seq          int
	kick         chan struct{}
	paused       bool
	playbackHold string
	trialCancel  context.CancelFunc
	active       map[*Job]*active
	workers      sync.WaitGroup // running process calls
	stopped      chan struct{}  // closed when Loop returns

	now func() time.Time // test hook

	saveMu                  sync.Mutex              // serializes submissions and saves
	beforeSwap, afterBackup func()                  // test hooks
	linkFn                  func(a, b string) error // test hook (nil = os.Link)
	noReplaceFn             func(a, b string) error // test hook (nil = renameNoReplace)
	removeBackupFn          func(string) error      // test hook (nil = os.Remove)
}

// active is a job whose ffmpeg may be running.
type active struct {
	input    os.FileInfo
	proc     Proc
	cancel   context.CancelFunc
	checking bool // validating the input before resume
	stopping bool // cancelled, awaiting worker cleanup
	bounded  bool // a paused sample would run out of time
}

// New builds a manager that runs the given ffmpeg and ffprobe; state is kept
// in dir/transcode.json.
func New(r Runner, tools verify.Tools, dir string) *Manager {
	if r == nil {
		r = ExecRunner{}
	}
	m := &Manager{run: r, opts: Options{Mode: "software"}, path: filepath.Join(dir, "transcode.json"), tools: tools, kick: make(chan struct{}, 1), active: map[*Job]*active{}, stopped: make(chan struct{}), now: time.Now}
	if m.loadErr = m.load(); m.loadErr != nil {
		slog.Error("transcode: cannot load queue", "err", m.loadErr)
	}
	return m
}

// OnDone registers a callback for files that were replaced by a smaller one.
func (m *Manager) OnDone(f func(Job, os.FileInfo, os.FileInfo)) { m.onDone = f }

func (m *Manager) SetOptions(o Options) {
	m.mu.Lock()
	if o.Mode == "" {
		o.Mode = "software"
	}
	if o.Mode != m.opts.Mode || (o.hardware() && o.Enabled != m.opts.Enabled) {
		m.enc, m.encErr, m.playbackHold = "", "", ""
		if m.trialCancel != nil {
			m.trialCancel()
		}
		for _, a := range m.active {
			a.cancel()
		}
	}
	m.opts = o
	m.applyHoldLocked()
	m.mu.Unlock()
	m.wake()
}

// SetPaused holds or releases the queue by hand. Running jobs are suspended
// where they are and carry on when released. The hold survives a restart.
func (m *Manager) SetPaused(p bool) {
	m.mu.Lock()
	m.paused = p
	m.applyHoldLocked()
	m.mu.Unlock()
	m.save()
	m.wake()
}

// heldLocked reports whether jobs must not run now.
func (m *Manager) heldLocked() bool {
	return m.paused || m.playbackHold != "" || !Open(m.opts.Schedule, m.now())
}

// applyHoldLocked suspends or resumes running ffmpeg processes to match the
// hold. Where a process cannot be suspended, it is stopped and its job is
// queued again.
func (m *Manager) applyHoldLocked() {
	held := m.heldLocked()
	if held && m.trialCancel != nil {
		m.trialCancel()
	}
	for j, a := range m.active {
		if a.stopping || j.Paused == held {
			continue
		}
		if held {
			if a.bounded || a.proc.Suspend() != nil {
				a.stopping = true
				a.cancel()
				continue
			}
			j.Paused = true
		} else if !a.checking {
			a.checking = true
			m.workers.Go(func() { m.checkPaused(j, a) })
		}
	}
}

func (m *Manager) wake() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Detect probes once per policy. A settings change invalidates an in-flight
// result, so an earlier software choice can never start a hardware job.
func (m *Manager) Detect(ctx context.Context) {
	m.mu.Lock()
	opts := m.opts
	if opts.hardware() {
		if !opts.Enabled || m.paused || !Open(opts.Schedule, m.now()) {
			m.mu.Unlock()
			return
		}
		m.checkPlaybackLocked(ctx)
		if m.heldLocked() || m.opts.Mode != opts.Mode || !m.opts.Enabled {
			m.mu.Unlock()
			return
		}
		// The scheduler waits for detection, so enforce the closing
		// minute even if it arrives while a driver is opening.
		now := m.now()
		if end := NextChange(m.opts.Schedule, now); !end.IsZero() {
			ctx, m.trialCancel = context.WithTimeout(ctx, end.Sub(now))
		} else {
			ctx, m.trialCancel = context.WithCancel(ctx)
		}
		defer m.trialCancel()
	}
	m.mu.Unlock()
	var enc string
	var err error
	if opts.hardware() {
		enc, err = m.detectHardware(ctx, opts)
	} else {
		enc, err = detectEncoder(ctx, m.run, m.tools)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if opts.hardware() {
		m.trialCancel = nil
		if ctx.Err() != nil || m.heldLocked() {
			return
		}
	}
	if opts.Mode != m.opts.Mode || opts.Enabled != m.opts.Enabled {
		return
	}
	m.enc, m.encErr = enc, ""
	if err != nil {
		m.encErr = err.Error()
		slog.Warn("transcode: conversion unavailable", "err", err)
	} else {
		slog.Info("transcode: encoder found", "encoder", enc)
	}
}

func detectEncoder(ctx context.Context, r Runner, t verify.Tools) (string, error) {
	if t.FFmpeg == "" || t.FFprobe == "" {
		return "", errors.New("ffmpeg or ffprobe not found (looked at FFMPEG_PATH / FFPROBE_PATH, then $PATH)")
	}
	out, err := r.Output(ctx, t.FFmpeg, "-hide_banner", "-encoders")
	if err != nil {
		return "", fmt.Errorf("ffmpeg not found: %w", err)
	}
	if _, err := r.Output(ctx, t.FFprobe, "-version"); err != nil {
		return "", fmt.Errorf("ffprobe not found: %w", err)
	}
	return pickEncoder(string(out))
}

func pickEncoder(encoders string) (string, error) {
	has := func(name string) bool {
		for _, l := range strings.Split(encoders, "\n") {
			f := strings.Fields(l)
			if len(f) >= 2 && f[1] == name {
				return true
			}
		}
		return false
	}
	switch {
	case has(EncSVT):
		return EncSVT, nil
	case has(EncAOM):
		return EncAOM, nil
	}
	return "", errors.New("this ffmpeg has no AV1 encoder (libsvtav1 or libaom-av1)")
}

// Submit queues a file. It reports whether a new entry was saved. A failed
// write leaves the job in memory for the scheduler to retry.
func (m *Manager) Submit(it Item) bool {
	added, _ := m.submit([]Item{it}, false)
	return added
}

// SubmitHistory saves one source's imports in order before its cursor advances.
// Disabled conversion and paths already in the queue consume their events too.
func (m *Manager) SubmitHistory(items []Item) error {
	_, err := m.submit(items, true)
	return err
}

func (m *Manager) submit(items []Item, history bool) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	if !m.opts.Enabled {
		m.mu.Unlock()
		return false, nil
	}
	if m.loadErr != nil {
		m.mu.Unlock()
		return false, m.loadErr
	}
	updated := false
	wanted := make(map[string]*Item, len(items))
	for i := range items {
		wanted[items[i].Path] = &items[i]
	}
	for _, j := range m.jobs {
		if it := wanted[j.Path]; it != nil && (j.State == Queued || j.State == Running) {
			next := *it
			if next.Title == "" && next.Kind == j.Kind && next.TitleID == j.TitleID {
				next.Title = j.Title
			}
			if next.Title == "" {
				next.Title = filepath.Base(next.Path)
			}
			j.version++
			if j.State == Running {
				j.recheck = &next
			} else {
				j.sourceDir = nil
				if j.waiting != "" {
					j.waiting = storageWait
				}
				if j.Title != next.Title || j.Kind != next.Kind || j.TitleID != next.TitleID {
					j.Title, j.Kind, j.TitleID = next.Title, next.Kind, next.TitleID
					updated = true
				}
			}
			delete(wanted, j.Path)
		}
	}
	pending := make([]*Job, 0, len(wanted))
	for _, it := range items {
		if wanted[it.Path] == nil {
			continue
		}
		delete(wanted, it.Path)
		if it.Title == "" {
			it.Title = filepath.Base(it.Path)
		}
		m.seq++
		now := time.Now()
		pending = append(pending, &Job{
			ID: strconv.FormatInt(now.UnixNano(), 36) + "-" + strconv.Itoa(m.seq), Path: it.Path, Title: it.Title,
			Kind: it.Kind, TitleID: it.TitleID, State: Queued, QueuedAt: now,
		})
	}
	retry := m.saveErr != nil
	m.mu.Unlock()
	if len(pending) == 0 {
		if updated || history && retry {
			return false, m.persist(nil)
		}
		return false, nil
	}
	// Workers must not start a batch that history will retry. Native imports
	// have no history to replay, so keep them in memory even if saving fails.
	err := m.persist(pending)
	if err != nil && history {
		return false, err
	}
	m.mu.Lock()
	m.jobs = append(m.jobs, pending...)
	m.mu.Unlock()
	m.wake()
	return err == nil, err
}

// Status returns a snapshot: running jobs, then queued, then finished
// (newest first).
func (m *Manager) Status() Status {
	return m.status("", nil, false)
}

// StatusFor returns pending conversions for the requested IDs. Native imports use ID zero.
// Counts and savings still describe the whole queue.
func (m *Manager) StatusFor(kind media.Kind, titleIDs ...int) Status {
	return m.status(kind, titleIDs, false)
}

// Summary keeps all counts but only the first 20 pending jobs.
func (m *Manager) Summary() Status {
	return m.status("", nil, true)
}

func (m *Manager) status(kind media.Kind, titleIDs []int, summary bool) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Mode: m.opts.Mode, PlaybackHold: m.playbackHold, Enabled: m.opts.Enabled, Available: m.enc != "", Encoder: m.enc, Error: m.encErr, Concurrency: m.opts.concurrency(), BytesSaved: m.saved}
	if m.loadErr != nil {
		st.Available, st.Error = false, m.loadErr.Error()
	} else if m.saveErr != nil {
		st.Available, st.Error = false, "Cannot save transcode queue, retrying: "+m.saveErr.Error()
	}
	st.Paused, st.Held, st.Scheduled = m.paused, m.heldLocked(), len(m.opts.Schedule) > 0
	now := m.now()
	st.OutsideSchedule = !Open(m.opts.Schedule, now)
	st.NextChange = NextChange(m.opts.Schedule, now)
	st.Zone, st.ZoneOffset = now.Zone()
	_, st.NextChangeOffset = st.NextChange.Zone()
	rank := func(s string) int {
		switch {
		case s == Running:
			return 0
		case s == Queued:
			return 1
		}
		return 2
	}
	var jobs []*Job
	if kind == "" {
		jobs = make([]*Job, 0, len(m.jobs))
	}
	for _, j := range m.jobs {
		switch j.State {
		case Queued:
			st.Counts.Queued++
		case Running:
			st.Counts.Running++
		case Done:
			st.Counts.Done++
		case Skipped:
			st.Counts.Skipped++
		case Failed:
			st.Counts.Failed++
		}
		pending := j.State == Queued || j.State == Running
		if !pending && (summary || kind != "") {
			continue
		}
		if kind == "" || j.Kind == kind && slices.Contains(titleIDs, j.TitleID) {
			jobs = append(jobs, j)
		}
	}
	slices.SortStableFunc(jobs, func(a, b *Job) int {
		if d := rank(a.State) - rank(b.State); d != 0 {
			return d
		}
		if a.State == Queued {
			return a.QueuedAt.Compare(b.QueuedAt)
		}
		return b.FinishedAt.Compare(a.FinishedAt)
	})
	if summary {
		jobs = jobs[:min(len(jobs), 20)]
	}
	st.Jobs = make([]Job, len(jobs))
	for i, j := range jobs {
		st.Jobs[i] = *j
		if j.waiting != "" {
			st.Jobs[i].Message = j.waiting
		}
	}
	return st
}

// Loop repairs what a crash left behind, then starts queued jobs while there
// is capacity. It returns once ctx has ended and every running job has
// stopped. A job that is already swapping its file in finishes that first.
func (m *Manager) Loop(ctx context.Context) {
	defer close(m.stopped)
	m.recoverSwaps()
	m.workers.Go(func() { m.watchSources(ctx) })
	t := time.NewTicker(15 * time.Second) // the schedule is followed to the minute
	defer t.Stop()
	for {
		m.mu.Lock()
		detect := m.enc == "" && m.encErr == ""
		m.mu.Unlock()
		if detect {
			m.Detect(ctx)
		}
		m.startReady(ctx)
		select {
		case <-ctx.Done():
			m.workers.Wait()
			return
		case <-m.kick:
		case <-t.C:
		}
	}
}

// Wait blocks until Loop has returned.
func (m *Manager) Wait() { <-m.stopped }

func (m *Manager) startReady(ctx context.Context) {
	checked := false
	for {
		m.mu.Lock()
		// An import can arrive while the hardware trial is running.
		if !checked && m.opts.hardware() && m.opts.Enabled && m.enc != "" && slices.ContainsFunc(m.jobs, func(j *Job) bool {
			return j.State == Queued && j.waiting == "" || j.State == Running
		}) {
			m.checkPlaybackLocked(ctx)
			checked = true
		}
		m.applyHoldLocked()
		if m.saveErr != nil {
			m.mu.Unlock()
			if m.save() != nil {
				return
			}
			continue
		}
		if ctx.Err() != nil || !m.opts.Enabled || m.enc == "" || m.heldLocked() {
			m.mu.Unlock()
			return
		}
		running := 0
		var next *Job
		for _, j := range m.jobs {
			switch {
			case j.State == Running:
				running++
			case j.State == Queued && next == nil && j.waiting == "":
				next = j
			}
		}
		if next == nil || running >= m.opts.concurrency() {
			m.mu.Unlock()
			return
		}
		next.version++
		next.SourceRemoved = false
		next.State, next.StartedAt, next.Percent, next.Message = Running, time.Now(), 0, ""
		next.Encoder, next.CRF, next.PredictedSavings, next.OutBytes = m.enc, 0, 0, 0
		opts, enc := m.opts, m.enc
		m.mu.Unlock()
		m.workers.Go(func() {
			m.process(ctx, next, opts, enc)
			m.save()
			m.wake()
		})
	}
}

// update changes a job under the lock.
func (m *Manager) update(j *Job, f func(*Job)) {
	m.mu.Lock()
	f(j)
	m.mu.Unlock()
}

func (m *Manager) finish(j *Job, state, msg string) {
	m.update(j, func(j *Job) {
		j.State, j.Message, j.FinishedAt = state, msg, time.Now()
		if state == Done {
			j.Percent = 100
		}
	})
}

func (j *Job) reset() {
	j.State, j.Percent, j.Speed, j.Paused = Queued, 0, "", false
	j.SourceRemoved = false
	j.StartedAt, j.FinishedAt, j.Message, j.Encoder = time.Time{}, time.Time{}, "", ""
	j.SrcBytes, j.OutBytes, j.SavedBytes, j.CRF, j.PredictedSavings = 0, 0, 0, 0, 0
}

// process converts one file. The original stays untouched until the very
// last step, the swap of the verified result. Until then a cancelled ctx
// (shutdown) puts the job back in the queue; the swap itself is not
// interrupted.
func (m *Manager) process(ctx context.Context, j *Job, opts Options, enc string) {
	var retry bool
	path := j.Path
	st, err := os.Stat(path)
	expected := st
	defer func() {
		m.mu.Lock()
		it := j.recheck
		j.recheck = nil
		if retry || j.SourceRemoved && j.State != Done {
			switch {
			case it != nil:
				j.reset()
				j.Title, j.Kind, j.TitleID = it.Title, it.Kind, it.TitleID
				j.waiting, j.sourceDir = "", nil
			case j.SourceRemoved && (j.waiting == "" || j.waiting == seedWait):
				j.skipRemoved()
			default:
				j.reset()
			}
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		if it != nil {
			if current, err := os.Stat(path); err == nil && (expected == nil || !sameFile(expected, current)) {
				m.Submit(*it)
			}
		}
	}()
	if err != nil {
		m.update(j, func(j *Job) { j.waiting = storageWait })
		retry = true
		return
	}
	if opts.hardware() {
		file, err := os.Lstat(path)
		if err != nil {
			m.update(j, func(j *Job) { j.waiting = storageWait })
			retry = true
			return
		}
		if !file.Mode().IsRegular() || !singleLink(path, file) {
			if file.Mode().IsRegular() && j.TitleID == 0 && m.NativeHardlink != nil && m.NativeHardlink(path) {
				m.update(j, func(j *Job) { j.waiting = seedWait })
				retry = true
				return
			}
			m.finish(j, Skipped, "hardware conversion needs an unshared regular file (check hardlinks and active seeds)")
			return
		}
	}
	src, err := Probe(ctx, m.run, m.tools.FFprobe, path)
	if ctx.Err() != nil {
		retry = true
		return
	}
	if err != nil {
		// Stat can succeed even when the worker cannot open the video.
		if st.Mode().IsRegular() && !readable(path) {
			m.update(j, func(j *Job) { j.waiting = storageWait })
			retry = true
			return
		}
		m.finish(j, Failed, err.Error())
		return
	}
	src.Size = st.Size()
	reason := Skip(src, path)
	if reason == "" && opts.hardware() {
		reason = skipHardware(src, path)
	}
	if reason != "" {
		m.update(j, func(j *Job) { j.SrcBytes = src.Size })
		m.finish(j, Skipped, reason)
		return
	}
	tmp := tempPath(path)
	if err := discardTemp(path, tmp); err != nil {
		m.finish(j, Failed, err.Error())
		return
	}
	installed := false
	defer func() {
		if !installed {
			if err := discardTemp(path, tmp); err != nil && retry {
				m.update(j, func(j *Job) { j.waiting = storageWait })
			}
		}
	}()
	picture, _ := src.Video()
	m.update(j, func(j *Job) {
		j.SrcBytes, j.Encoder = src.Size, enc
		if !opts.hardware() {
			j.CRF = opts.crf(picture.Width, picture.Height)
		}
	})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	run := func(c context.Context, args []string, line func(string), bounded bool) error {
		err := m.run.Run(c, opts.Nice, m.tools.FFmpeg, args, line, func(p Proc) {
			m.mu.Lock()
			m.active[j] = &active{input: st, proc: p, cancel: cancel, bounded: bounded}
			if j.SourceRemoved || m.opts.Mode != opts.Mode || (opts.hardware() && !m.opts.Enabled) {
				cancel()
			}
			m.applyHoldLocked()
			m.mu.Unlock()
		})
		m.mu.Lock()
		delete(m.active, j)
		j.Paused = false
		m.mu.Unlock()
		return err
	}

	args := BuildArgs(opts, enc, src, path, tmp)
	dur := src.Duration()
	var copied *packetDigest
	if opts.hardware() {
		need := max(35, opts.MinSavings)
		forecast, err := m.forecast(ctx, src, path, args, float64(need), func(c context.Context, a []string) error {
			return run(c, a, nil, true)
		})
		if ctx.Err() != nil {
			retry = true
			return
		}
		if err != nil {
			m.finish(j, Skipped, "original kept: "+err.Error())
			return
		}
		m.update(j, func(j *Job) { j.PredictedSavings = forecast })
		if forecast < float64(need) {
			m.finish(j, Skipped, fmt.Sprintf("predicted %.1f%% savings (need %d%%), original kept", forecast, need))
			return
		}
		opts.MinSavings = max(25, opts.MinSavings)
		copied = newPacketDigest()
		args = append(args, packetArgs...)
	}
	err = run(ctx, args, func(line string) {
		if copied != nil && copied.add(line) {
			return
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return
		}
		// With -copyts and sparse subtitles, FFmpeg can report zero
		// out_time throughout. Count encoded pictures on hardware.
		if opts.hardware() {
			if k != "frame" && k != "fps" {
				return
			}
			rate := frameRate(picture.AvgFrameRate)
			n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err == nil && n > 0 {
				switch k {
				case "frame":
					m.update(j, func(j *Job) { j.Percent = min(n/rate/dur*100, 99.9) })
				case "fps":
					m.update(j, func(j *Job) { j.Speed = fmt.Sprintf("%.1fx", n/rate) })
				}
			}
			return
		}
		switch k {
		case "out_time_us":
			if us, err := strconv.ParseInt(v, 10, 64); err == nil && dur > 0 {
				p := min(float64(us)/1e6/dur*100, 99.9)
				m.update(j, func(j *Job) { j.Percent = p })
			}
		case "speed":
			m.update(j, func(j *Job) { j.Speed = strings.TrimSpace(v) })
		}
	}, false)
	if err != nil {
		if ctx.Err() != nil {
			// Shutting down, or held where ffmpeg cannot be suspended.
			retry = true
			return
		}
		m.finish(j, Failed, "ffmpeg failed: "+err.Error())
		return
	}

	ost, err := os.Stat(tmp)
	if err != nil {
		m.finish(j, Failed, "ffmpeg produced no output")
		return
	}
	out, err := Probe(ctx, m.run, m.tools.FFprobe, tmp)
	if ctx.Err() != nil {
		retry = true
		return
	}
	if err != nil {
		m.finish(j, Failed, "cannot read the result: "+err.Error())
		return
	}
	out.Size = ost.Size()
	if err := Verify(src, out, enc); err != nil {
		m.finish(j, Failed, "result rejected, original kept: "+err.Error())
		return
	}
	m.update(j, func(j *Job) { j.OutBytes = out.Size })
	if !WorthKeeping(src.Size, out.Size, opts.MinSavings) {
		change := fmt.Sprintf("%.0f%% smaller", savedPercent(src.Size, out.Size))
		if out.Size > src.Size {
			change = fmt.Sprintf("%.0f%% larger", -savedPercent(src.Size, out.Size))
		}
		m.finish(j, Skipped, fmt.Sprintf("result is %s (need %d%% savings), original kept", change, opts.MinSavings))
		return
	}
	if opts.hardware() {
		result := newPacketDigest()
		check := append([]string{"-nostdin", "-v", "error", "-xerror", "-copyts", "-i", tmp}, packetArgs...)
		err = run(ctx, check, func(line string) { result.add(line) }, false)
		if err == nil && (!copied.matches(result) || len(src.Streams) > 1 && copied.packets == 0) {
			err = errors.New("video timing or copied audio or subtitle packets changed")
		}
		for _, at := range []float64{0, dur / 2, dur - 1} {
			if err != nil {
				break
			}
			err = run(ctx, decodeArgs(tmp, at), nil, false)
		}
		if ctx.Err() != nil {
			retry = true
			return
		}
		if err != nil {
			m.finish(j, Failed, "result rejected, original kept: "+err.Error())
			return
		}
	}
	_ = os.Chmod(tmp, st.Mode().Perm())
	if err := m.swap(path, tmp, st, opts.hardware()); err != nil {
		m.finish(j, Failed, err.Error())
		return
	}
	installed = true
	expected = ost // a repeated event must not requeue our own output
	warning := m.cleanupSwap(path)
	m.converted(j, st, ost, warning)
	slog.Info("transcode: converted", "file", filepath.Base(path), "saved", src.Size-out.Size, "encoder", enc)
}

func (m *Manager) converted(j *Job, input, result os.FileInfo, warning string) {
	before, after := input.Size(), result.Size()
	saved := before - after
	m.mu.Lock()
	m.saved += saved
	j.SrcBytes, j.OutBytes, j.SavedBytes = before, after, saved
	m.mu.Unlock()
	m.finish(j, Done, warning)
	if m.onDone != nil {
		m.onDone(*j, input, result)
	}
}

func sameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// swap puts the verified file tmp in place of path. Sonarr/Radarr may
// replace path at any time, so the original is first moved aside and checked
// to be the very file that was encoded (same inode, size and mtime as orig).
// A newer file is put back untouched. The new file is linked in without
// overwriting (moved in with an atomic no-replace rename when the filesystem
// has no hard links), so a file that appears in the gap is never clobbered.
// Where no atomic no-replace move exists the job fails and the backup is
// kept. The caller cleans up only after the new file is in place.
// An existing backup from an earlier job is never deleted or overwritten.
func (m *Manager) swap(path, tmp string, orig os.FileInfo, requireSingleLink bool) error {
	if now, err := os.Stat(path); err != nil || !sameFile(orig, now) {
		return errors.New("the original changed during conversion, result discarded")
	}
	bak := backupPath(path)
	if m.beforeSwap != nil {
		m.beforeSwap()
	}
	link, noReplace := orDefault(m.linkFn, os.Link), orDefault(m.noReplaceFn, renameNoReplace)
	if err := moveOriginal(noReplace, path, bak); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("an earlier backup is kept at %s; remove it to allow this file to be converted", bak)
	} else if err != nil {
		return fmt.Errorf("cannot replace the original: %w", err)
	}
	if m.afterBackup != nil {
		m.afterBackup()
	}
	moved, err := os.Stat(bak)
	if err != nil || !sameFile(orig, moved) {
		return restore(noReplace, link, bak, path, "the original changed during conversion, result discarded")
	}
	if requireSingleLink && !singleLink(bak, moved) {
		return restore(noReplace, link, bak, path, "the original gained a hardlink, result discarded")
	}
	err = link(tmp, path)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrExist):
		return restore(noReplace, link, bak, path, "a new file appeared during conversion, result discarded")
	default:
		// No hard links here (SMB, exFAT, some FUSE): move the result in
		// atomically, and only if nothing is at path.
		switch rerr := noReplace(tmp, path); {
		case rerr == nil:
		case errors.Is(rerr, fs.ErrExist):
			return restore(noReplace, link, bak, path, "a new file appeared during conversion, result discarded")
		case errors.Is(rerr, errNoReplaceUnsupported):
			return restore(noReplace, link, bak, path, "cannot put the result in place without risking a newer file: "+rerr.Error())
		default:
			return restore(noReplace, link, bak, path, "cannot replace the original: "+rerr.Error())
		}
	}
	return nil
}

// While the backup exists, tmp must keep naming the linked-in result.
// That is how recovery can prove which file was installed.
func (m *Manager) cleanupSwap(path string) string {
	bak := backupPath(path)
	remove := m.removeBackupFn
	if remove == nil {
		remove = os.Remove
	}
	if err := remove(bak); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("transcode: cannot remove original after conversion", "backup", bak, "err", err)
		return fmt.Sprintf("converted, but could not remove backup %s: %v", bak, err)
	}
	_ = os.Remove(tempPath(path))
	return ""
}

func orDefault(f, def func(a, b string) error) func(a, b string) error {
	if f != nil {
		return f
	}
	return def
}

// Both swap names start with a dot, regardless of how the filesystem
// folds case. Only skip regular files we actually saw: a missing library
// path may need restoring even if the listing didn't show its backup.
func skipCleanFiles(prefix string, jobs int, skip map[string]bool) {
	d, err := os.Open(prefix)
	if err != nil {
		return
	}
	defer d.Close()
	// Leave room for sidecars without walking a whole library for a few jobs.
	entries, err := d.ReadDir(min(4*jobs, 256))
	if err != nil {
		return
	}
	if more, err := d.ReadDir(1); len(more) != 0 || err != io.EOF {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			return
		}
	}
	for _, e := range entries {
		if e.Type().IsRegular() {
			skip[prefix+e.Name()] = true
		}
	}
}

// recoverSwaps repairs what a crash inside swap left next to the files of
// known jobs. It runs before any encoder starts.
// An original is put back when nothing is in its place. Its backup is
// deleted only when the file in place is provably the result; otherwise
// both are kept and the waiting job fails.
func (m *Manager) recoverSwaps() {
	m.mu.Lock()
	jobs := append([]*Job(nil), m.jobs...)
	m.mu.Unlock()
	noReplace, link := orDefault(m.noReplaceFn, renameNoReplace), orDefault(m.linkFn, os.Link)
	counts := map[string]int{}
	for _, j := range jobs {
		dir, _ := filepath.Split(j.Path)
		counts[dir]++
	}
	seen := make(map[string]bool, len(jobs))
	clean := map[string]bool{}
	changed := false
	for i := len(jobs) - 1; i >= 0; i-- { // newest first: a path's waiting job is its last
		j := jobs[i]
		path := j.Path
		dir, _ := filepath.Split(path)
		if n := counts[dir]; n >= 8 && path == filepath.Clean(path) {
			skipCleanFiles(dir, n, clean)
			delete(counts, dir)
		}
		if seen[path] || clean[path] {
			continue
		}
		seen[path] = true
		m.mu.Lock()
		waiting, removed := j.State == Queued, j.SourceRemoved
		m.mu.Unlock()
		bak, tmp := backupPath(path), tempPath(path)
		if old, err := os.Lstat(bak); err == nil {
			// Recovery can change the library and invoke import callbacks.
			clear(clean)
			msg := ""
			cur, err := os.Lstat(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				// Died between moving the original aside and putting the result in.
				if err := moveNoReplace(noReplace, link, bak, path); err != nil {
					msg = fmt.Sprintf("the original is kept as %s and could not be put back: %v", bak, err)
				} else {
					slog.Info("transcode: restored the original after an interrupted swap", "file", filepath.Base(path))
				}
			case err != nil:
				msg = fmt.Sprintf("an earlier backup is kept at %s and the file in place cannot be read: %v", bak, err)
			case cur.Mode().IsRegular() && os.SameFile(old, cur):
				// Died while the original was linked back: the backup is a second name for it.
				_ = os.Remove(bak)
			default:
				res, err := os.Lstat(tmp)
				if err != nil || !cur.Mode().IsRegular() || !os.SameFile(res, cur) {
					msg = fmt.Sprintf("an earlier backup is kept at %s and roarr cannot tell whether the file in place replaces it; compare the two and remove the backup to allow this file to be converted", bak)
					break
				}
				// Died after the result was linked in: finish the swap.
				warning := m.cleanupSwap(path)
				if waiting {
					m.converted(j, old, cur, warning)
					waiting, changed = false, true
					slog.Info("transcode: finished an interrupted swap", "file", filepath.Base(path), "saved", old.Size()-cur.Size())
				} else if j.State == Done && j.Message != warning {
					m.update(j, func(j *Job) { j.Message = warning })
					changed = true
				}
			}
			if msg != "" {
				slog.Warn("transcode: interrupted swap left for you to resolve", "file", filepath.Base(path), "detail", msg)
				if waiting {
					m.finish(j, Failed, msg)
					waiting, changed = false, true
				}
			}
		}
		if waiting {
			if err := discardTemp(path, tmp); err != nil {
				slog.Warn("transcode: will retry temporary file cleanup when the job starts", "err", err)
			} else if removed {
				// Native deletion can prune the parent before a suspended
				// worker has finished shutting down and saved its result.
				if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
					m.update(j, (*Job).skipRemoved)
					changed = true
				}
			}
		}
	}
	if changed {
		m.save()
	}
}

// restore moves the backup back to path without overwriting. If another
// writer has put a file there, or no safe no-replace move exists, the backup
// is kept and named in the error.
func restore(noReplace, link func(a, b string) error, bak, path, reason string) error {
	err := moveNoReplace(noReplace, link, bak, path)
	switch {
	case err == nil:
		return errors.New(reason)
	case errors.Is(err, fs.ErrExist):
		return fmt.Errorf("%s; a newer file is in place, the previous one is kept as %s", reason, bak)
	}
	return fmt.Errorf("%s; restoring failed (%v), the original is kept as %s", reason, err, bak)
}

// A library symlink can depend on the temporary name even when there
// is no backup. A second hard link remains readable after removal.
func discardTemp(path, tmp string) error {
	file, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if file != nil && file.Mode()&os.ModeSymlink != 0 {
		target, err := os.Stat(path)
		if err != nil {
			return err
		}
		result, err := os.Stat(tmp)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if result != nil && os.SameFile(target, result) {
			return fmt.Errorf("keeping %s because the library link %s points to it", tmp, path)
		}
	}
	if err := os.Remove(tmp); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func backupPath(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".roarr-orig.bak")
}

func tempPath(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".roarr-av1.tmp")
}

type state struct {
	Jobs       []*Job `json:"jobs"`
	BytesSaved int64  `json:"bytesSaved"`
	Paused     bool   `json:"paused,omitempty"`
}

func (m *Manager) load() error {
	b, err := os.ReadFile(m.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read transcode queue: %w", err)
	}
	var s *state
	if err = json.Unmarshal(b, &s); err == nil && (s == nil || slices.Contains(s.Jobs, nil)) {
		err = errors.New("null queue or job")
	}
	if err != nil {
		aside := m.path + ".corrupt-" + time.Now().Format("20060102-150405.000000000")
		if rerr := moveNoReplace(renameNoReplace, os.Link, m.path, aside); rerr != nil {
			return fmt.Errorf("cannot move invalid transcode queue (%v) aside: %w", err, rerr)
		}
		slog.Error("transcode: invalid queue moved aside, starting empty", "movedTo", aside, "err", err)
		return nil
	}
	m.saved, m.paused = s.BytesSaved, s.Paused
	for _, j := range s.Jobs {
		j.Paused = false
		if j.State == Running {
			removed := j.SourceRemoved
			j.reset()
			j.SourceRemoved = removed
		}
		m.jobs = append(m.jobs, j)
	}
	return nil
}

func (m *Manager) save() error {
	if m.loadErr != nil {
		return m.loadErr
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	return m.persist(nil)
}

// persist writes a snapshot while saveMu keeps other submissions and saves out.
func (m *Manager) persist(pending []*Job) error {
	m.mu.Lock()
	// Retiring a backlog of missing sources must not evict past errors,
	// savings or the records needed to recover a swap.
	finished, removed := 0, 0
	for _, j := range m.jobs {
		if j.State != Queued && j.State != Running {
			finished++
			if j.State == Skipped && j.SourceRemoved {
				removed++
			}
		}
	}
	if extra := finished - maxFinished; extra > 0 {
		dropRemoved := min(extra, removed)
		dropOther := extra - dropRemoved
		m.jobs = slices.DeleteFunc(m.jobs, func(j *Job) bool {
			if j.State == Queued || j.State == Running {
				return false
			}
			if j.State == Skipped && j.SourceRemoved {
				dropRemoved--
				return dropRemoved >= 0
			}
			dropOther--
			return dropOther >= 0
		})
	}
	b, err := json.Marshal(state{Jobs: append(m.jobs, pending...), BytesSaved: m.saved, Paused: m.paused})
	m.mu.Unlock()
	if err == nil {
		tmp := m.path + ".tmp"
		if err = os.WriteFile(tmp, b, 0o600); err == nil {
			err = os.Rename(tmp, m.path)
		}
	}
	m.mu.Lock()
	firstFailure := err != nil && m.saveErr == nil
	m.saveErr = err
	m.mu.Unlock()
	if firstFailure {
		slog.Error("transcode: cannot save queue, retrying", "err", err)
	}
	return err
}
