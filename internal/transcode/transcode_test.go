package transcode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/verify"
)

func probeJSON(codec string, dur float64, audio, subs, chapters int, extraVideo string) []byte {
	var streams []string
	streams = append(streams, fmt.Sprintf(`{"index":0,"codec_type":"video","codec_name":%q,"width":1920,"height":1080,"pix_fmt":"yuv420p","color_range":"tv","color_space":"bt2020nc","color_transfer":"smpte2084","color_primaries":"bt2020","disposition":{"attached_pic":0}%s}`, codec, extraVideo))
	for i := 0; i < audio; i++ {
		streams = append(streams, `{"codec_type":"audio","codec_name":"eac3"}`)
	}
	for i := 0; i < subs; i++ {
		streams = append(streams, `{"codec_type":"subtitle","codec_name":"subrip"}`)
	}
	ch := make([]string, chapters)
	for i := range ch {
		ch[i] = "{}"
	}
	return []byte(fmt.Sprintf(`{"streams":[%s],"chapters":[%s],"format":{"format_name":"matroska","duration":"%.3f"}}`,
		strings.Join(streams, ","), strings.Join(ch, ","), dur))
}

func mustInfo(t *testing.T, b []byte) Info {
	t.Helper()
	p, err := verify.ParseProbe(b)
	if err != nil {
		t.Fatal(err)
	}
	return Info{Probe: p}
}

var testTools = verify.Tools{FFprobe: "ffprobe", FFmpeg: "ffmpeg"}

func has(args []string, seq ...string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		if slices.Equal(args[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

func TestAutoCRF(t *testing.T) {
	for _, c := range []struct{ w, h, want int }{
		{720, 480, 26}, {1280, 720, 28}, {1920, 1080, 30}, {1920, 800, 30}, {2560, 1440, 32}, {3840, 2160, 34}, {0, 0, 30},
	} {
		if got := AutoCRF(c.w, c.h); got != c.want {
			t.Errorf("AutoCRF(%d,%d) = %d, want %d", c.w, c.h, got, c.want)
		}
	}
}

func TestBuildArgsMKV(t *testing.T) {
	info := mustInfo(t, probeJSON("hevc", 100, 2, 3, 4, ""))
	a := BuildArgs(Options{Preset: 6}, EncSVT, info, "/m/a.mkv", "/m/.a.tmp")
	for _, seq := range [][]string{
		{"-i", "/m/a.mkv"}, {"-map", "0"}, {"-c", "copy"}, {"-map_chapters", "0"}, {"-map_metadata", "0"},
		{"-c:v:0", "libsvtav1"}, {"-crf:v:0", "30"}, {"-preset:v:0", "6"}, {"-pix_fmt:v:0", "yuv420p10le"},
		{"-svtav1-params:v:0", "tune=0:enable-qm=1"},
		{"-color_primaries:v:0", "bt2020"}, {"-color_trc:v:0", "smpte2084"}, {"-colorspace:v:0", "bt2020nc"},
		{"-f", "matroska", "/m/.a.tmp"},
	} {
		if !has(a, seq...) {
			t.Errorf("args lack %v:\n%v", seq, a)
		}
	}
	if has(a, "-c:s", "mov_text") {
		t.Error("mkv must copy subtitles")
	}
}

func TestBuildArgsOptions(t *testing.T) {
	info := mustInfo(t, probeJSON("h264", 100, 1, 0, 0, ""))
	a := BuildArgs(Options{CRF: 24, Preset: 8, FilmGrain: 10}, EncSVT, info, "/m/a.mkv", "/m/t")
	if !has(a, "-crf:v:0", "24") || !has(a, "-preset:v:0", "8") || !has(a, "-svtav1-params:v:0", "tune=0:enable-qm=1:film-grain=10:film-grain-denoise=0") {
		t.Errorf("options not applied: %v", a)
	}
	a = BuildArgs(Options{Preset: 6}, EncAOM, info, "/m/a.mkv", "/m/t")
	if !has(a, "-c:v:0", "libaom-av1") || !has(a, "-b:v:0", "0") || !has(a, "-cpu-used:v:0", "4") {
		t.Errorf("libaom args wrong: %v", a)
	}
}

func TestBuildArgsMP4AndCoverArt(t *testing.T) {
	b := `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1280,"height":720,"disposition":{"attached_pic":0}},
	 {"index":1,"codec_type":"video","codec_name":"mjpeg","width":300,"height":300,"disposition":{"attached_pic":1}},
	 {"index":2,"codec_type":"video","codec_name":"png","width":600,"height":900},
	 {"index":3,"codec_type":"audio","codec_name":"aac"}],"format":{"duration":"10"}}`
	info := mustInfo(t, []byte(b))
	info.mdta = true
	a := BuildArgs(Options{Preset: 6}, EncSVT, info, "/m/a.mp4", "/m/t")
	if !has(a, "-movflags", "+faststart") || !has(a, "-c:s", "mov_text") || !has(a, "-f", "mp4", "/m/t") || !has(a, "-crf:v:0", "28") {
		t.Errorf("mp4 args wrong: %v", a)
	}
	if has(a, "-c:v:1", "libsvtav1") || has(a, "-c:v:2", "libsvtav1") {
		t.Errorf("cover art must not be re-encoded: %v", a)
	}
}

func TestPickEncoder(t *testing.T) {
	both := " V....D libaom-av1           libaom AV1\n V..... libsvtav1            SVT-AV1\n"
	if e, err := pickEncoder(both); err != nil || e != EncSVT {
		t.Errorf("want svt, got %q %v", e, err)
	}
	if e, _ := pickEncoder(" V....D libaom-av1  libaom AV1\n"); e != EncAOM {
		t.Errorf("want libaom fallback, got %q", e)
	}
	if _, err := pickEncoder(" V..... libx264  x\n"); err == nil {
		t.Error("want error without AV1 encoder")
	}
}

func TestSkip(t *testing.T) {
	dv := `,"side_data_list":[{"side_data_type":"DOVI configuration record"}]`
	for _, c := range []struct {
		name, path string
		info       Info
		want       string
	}{
		{"h264", "a.mkv", mustInfo(t, probeJSON("h264", 60, 1, 0, 0, "")), ""},
		{"av1", "a.mkv", mustInfo(t, probeJSON("av1", 60, 1, 0, 0, "")), "already AV1"},
		{"dolby vision", "a.mkv", mustInfo(t, probeJSON("hevc", 60, 1, 0, 0, dv)), "Dolby Vision"},
		{"avi", "a.avi", mustInfo(t, probeJSON("h264", 60, 1, 0, 0, "")), "container not supported"},
		{"audio only", "a.mkv", mustInfo(t, []byte(`{"streams":[{"codec_type":"audio","codec_name":"flac"}],"format":{"duration":"5"}}`)), "no video"},
		{"stream duration", "a.mkv", mustInfo(t, []byte(`{"streams":[{"codec_type":"video","codec_name":"h264","tags":{"DURATION":"00:01:40.500000000"}}]}`)), ""},
		{"no duration", "a.mkv", mustInfo(t, probeJSON("h264", 0, 1, 0, 0, "")), "unknown duration"},
	} {
		got := Skip(c.info, c.path)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: Skip = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWorthKeeping(t *testing.T) {
	for _, c := range []struct {
		src, out int64
		want     bool
	}{{1000, 850, true}, {1000, 851, false}, {1000, 400, true}, {1000, 1000, false}, {1000, 0, false}, {0, 10, false}} {
		if got := WorthKeeping(c.src, c.out, 15); got != c.want {
			t.Errorf("WorthKeeping(%d,%d) = %v", c.src, c.out, got)
		}
	}
	if !WorthKeeping(1_000_000_000, 200_000_000, 80) || WorthKeeping(1_000_000_000, 200_000_001, 80) {
		t.Error("the 80% savings threshold must include equality")
	}
	if !WorthKeeping(9_000_000_000_000_000_004, 1_800_000_000_000_000_000, 80) || WorthKeeping(9_000_000_000_000_000_004, 1_800_000_000_000_000_001, 80) {
		t.Error("lost precision at a fractional byte threshold")
	}
}

func TestVerify(t *testing.T) {
	src := mustInfo(t, probeJSON("hevc", 100, 2, 3, 4, ""))
	good := mustInfo(t, probeJSON("av1", 100.6, 2, 3, 4, ""))
	good.Size = 10
	if err := Verify(src, good, EncSVT); err != nil {
		t.Errorf("good output rejected: %v", err)
	}
	for name, c := range map[string]struct {
		info Info
		want string
	}{
		"short":    {mustInfo(t, probeJSON("av1", 98.5, 2, 3, 4, "")), "duration"},
		"audio":    {mustInfo(t, probeJSON("av1", 100, 1, 3, 4, "")), "audio stream count"},
		"subs":     {mustInfo(t, probeJSON("av1", 100, 2, 0, 4, "")), "subtitle stream count"},
		"chapters": {mustInfo(t, probeJSON("av1", 100, 2, 3, 0, "")), "chapter"},
		"codec":    {mustInfo(t, probeJSON("hevc", 100, 2, 3, 4, "")), "not AV1"},
	} {
		c.info.Size = 10
		if err := Verify(src, c.info, EncSVT); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want error containing %q", name, err, c.want)
		}
	}
	empty := mustInfo(t, probeJSON("av1", 100, 2, 3, 4, ""))
	if err := Verify(src, empty, EncSVT); err == nil {
		t.Error("empty output accepted")
	}
}

func TestVerifyMP4Metadata(t *testing.T) {
	src := mustInfo(t, probeJSON("h264", 100, 1, 0, 0, ""))
	out := mustInfo(t, probeJSON("av1", 100, 1, 0, 0, ""))
	out.Size = 10
	out.Format.FormatName = "mov,mp4,m4a,3gp,3g2,mj2"
	src.Format.FormatName = out.Format.FormatName
	src.Format.Tags = map[string]string{"originaltitle": "original", "encoder": "old", "compatible_brands": "avc1"}
	out.Format.Tags = map[string]string{"encoder": "new", "compatible_brands": "av01"}
	if err := Verify(src, out, EncSVT); err == nil || !strings.Contains(err.Error(), "originaltitle") {
		t.Fatalf("missing tag accepted: %v", err)
	}
	out.Format.Tags["originaltitle"] = "different"
	if err := Verify(src, out, EncSVT); err == nil {
		t.Fatal("changed originaltitle accepted")
	}
	out.Format.Tags["originaltitle"] = "original"
	if err := Verify(src, out, EncSVT); err != nil {
		t.Fatal(err)
	}
}

// fakeRunner stands in for ffmpeg and ffprobe.
type fakeRunner struct {
	probes   map[string][]byte // path -> ffprobe json
	outSize  int               // bytes ffmpeg "writes"
	outProbe []byte            // ffprobe json of the written file
	runErr   error
	onRun    func()       // runs while ffmpeg "encodes"
	onProbe  func(string) // runs before a file is probed
	proc     *fakeProc
	ran      [][]string
	names    []string // programs run
}

// fakeProc records suspend and resume calls.
type fakeProc struct {
	err               error
	suspends, resumes int
}

func (p *fakeProc) Suspend() error {
	p.suspends++
	return p.err
}

func (p *fakeProc) Resume() error {
	p.resumes++
	return nil
}

func (f *fakeRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.names = append(f.names, name)
	if strings.HasSuffix(name, "ffprobe") && len(args) > 1 {
		p := args[len(args)-1]
		if f.onProbe != nil {
			f.onProbe(p)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if b, ok := f.probes[p]; ok {
			return b, nil
		}
		if strings.HasSuffix(p, ".roarr-av1.tmp") {
			return f.outProbe, nil
		}
		return nil, fmt.Errorf("no such file")
	}
	return []byte(" V..... libsvtav1            SVT-AV1\n"), nil
}

func (f *fakeRunner) Run(ctx context.Context, _ int, name string, args []string, line func(string), started func(Proc)) error {
	f.names = append(f.names, name)
	f.ran = append(f.ran, args)
	if f.proc != nil && started != nil {
		started(f.proc)
	}
	if f.onRun != nil {
		f.onRun()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	line("out_time_us=50000000")
	line("speed=2.5x")
	if f.runErr != nil {
		return f.runErr
	}
	return os.WriteFile(args[len(args)-1], make([]byte, f.outSize), 0o644)
}

func setup(t *testing.T, f *fakeRunner, srcBytes int, srcProbe []byte) (*Manager, *Job, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "Show S01E01.mkv")
	if err := os.WriteFile(path, make([]byte, srcBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	f.probes = map[string][]byte{path: srcProbe}
	m := New(f, testTools, t.TempDir())
	m.SetOptions(Options{Enabled: true, Concurrency: 1, Preset: 6, MinSavings: 15})
	if !m.Submit(Item{Path: path, Title: "Show", Kind: media.TV, TitleID: 1}) {
		t.Fatal("submit refused")
	}
	return m, m.jobs[0], path
}

func setupConversion(t *testing.T) (*Manager, *Job, string, *fakeRunner) {
	t.Helper()
	f := &fakeRunner{outSize: 300, outProbe: probeJSON("av1", 100, 2, 3, 4, "")}
	m, j, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
	return m, j, path, f
}

func assertAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("expected %s to be absent, got %v", path, err)
		}
	}
}

func size(t *testing.T, p string) int64 {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Size()
}

func TestProcessReplacesOriginal(t *testing.T) {
	f := &fakeRunner{outSize: 400, outProbe: probeJSON("av1", 100, 2, 3, 4, "")}
	m, j, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
	var done Job
	m.OnDone(func(j Job, _, _ os.FileInfo) { done = j })
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Done || size(t, path) != 400 || j.SavedBytes != 600 || m.saved != 600 {
		t.Fatalf("state %s (%s), size %d, saved %d", j.State, j.Message, size(t, path), j.SavedBytes)
	}
	if done.ID != j.ID {
		t.Error("OnDone not called")
	}
	if j.Speed != "2.5x" {
		t.Errorf("speed = %q", j.Speed)
	}
	assertAbsent(t, tempPath(path), backupPath(path))
	if st := m.Status(); st.Counts.Done != 1 || st.BytesSaved != 600 {
		t.Errorf("status = %+v", st)
	}
}

func TestProcessKeepsOriginalWhenNotSmaller(t *testing.T) {
	f := &fakeRunner{outSize: 900, outProbe: probeJSON("av1", 100, 2, 3, 4, "")}
	m, j, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Skipped || size(t, path) != 1000 || !strings.Contains(j.Message, "10% smaller") {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
	assertAbsent(t, tempPath(path))
}

func TestProcessKeepsOriginalWhenVerifyFails(t *testing.T) {
	f := &fakeRunner{outSize: 300, outProbe: probeJSON("av1", 90, 2, 3, 4, "")}
	m, j, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 1000 || !strings.Contains(j.Message, "duration") {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
}

func TestProcessFfmpegErrorKeepsOriginal(t *testing.T) {
	f := &fakeRunner{runErr: fmt.Errorf("exit status 1: boom")}
	m, j, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 1000 || !strings.Contains(j.Message, "boom") {
		t.Fatalf("state %s (%s)", j.State, j.Message)
	}
}

func TestProcessSkipsAV1WithoutEncoding(t *testing.T) {
	f := &fakeRunner{}
	m, j, _ := setup(t, f, 1000, probeJSON("av1", 100, 2, 3, 4, ""))
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Skipped || len(f.ran) != 0 {
		t.Fatalf("state %s (%s), ffmpeg runs %d", j.State, j.Message, len(f.ran))
	}
}

func TestProcessDiscardsResultWhenSourceChanged(t *testing.T) {
	m, j, path, f := setupConversion(t)
	f.onRun = func() { _ = os.WriteFile(path, make([]byte, 1234), 0o644) } // the *arr swapped the file
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 1234 {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
}

func TestStatusForTitle(t *testing.T) {
	m := New(nil, testTools, t.TempDir())
	m.SetOptions(Options{Enabled: true})
	m.paused, m.saved = true, 1234
	for i := range maxFinished {
		m.jobs = append(m.jobs, &Job{Kind: media.TV, TitleID: 7, State: []string{Done, Skipped, Failed}[i%3]})
	}
	running := &Job{Kind: media.TV, TitleID: 7, Path: "S01E01.mkv", State: Running, Percent: 42, Paused: true}
	first := &Job{Kind: media.TV, TitleID: 7, Path: "S01E02.mkv", State: Queued, QueuedAt: time.Unix(1, 0)}
	second := &Job{Kind: media.TV, TitleID: 7, Path: "S01E03.mkv", State: Queued, QueuedAt: time.Unix(2, 0)}
	m.jobs = append(m.jobs, second, &Job{Kind: media.TV, TitleID: 8, State: Running}, first, running)

	st := m.StatusFor(media.TV, 7)
	if !slices.Equal(st.Jobs, []Job{*running, *first, *second}) {
		t.Fatalf("pending episodes: %+v", st.Jobs)
	}
	full := m.Status()
	if len(full.Jobs) != maxFinished+4 || st.Counts != full.Counts || st.BytesSaved != m.saved || !st.Held || !st.Paused {
		t.Errorf("full jobs: %d, counts: %+v, title status: %+v", len(full.Jobs), full.Counts, st)
	}
}

func TestSubmitDedupesAndRespectsToggle(t *testing.T) {
	m := New(&fakeRunner{}, testTools, t.TempDir())
	if m.Submit(Item{Path: "/a.mkv"}) {
		t.Error("submit must be refused while disabled")
	}
	m.SetOptions(Options{Enabled: true, Concurrency: 1})
	if !m.Submit(Item{Path: "/a.mkv"}) || m.Submit(Item{Path: "/a.mkv"}) {
		t.Error("duplicate path must be queued once")
	}
}

func TestSubmitHistorySkipsOnlyActivePaths(t *testing.T) {
	m := New(&fakeRunner{}, testTools, t.TempDir())
	items := []Item{{Path: "/running"}, {Path: "/queued"}, {Path: "/done"}, {Path: "/new"}}
	if err := m.SubmitHistory(items); err != nil || len(m.jobs) != 0 {
		t.Fatalf("disabled: %v, jobs %v", err, m.jobs)
	}
	m.SetOptions(Options{Enabled: true})
	for _, it := range items[:3] {
		m.Submit(it)
	}
	m.jobs[0].State = Running
	m.finish(m.jobs[2], Done, "")
	m.kick = make(chan struct{}, len(items)) // count wakeups without coalescing
	if err := m.SubmitHistory(items); err != nil {
		t.Fatal(err)
	}
	if len(m.jobs) != 5 || m.jobs[3].Path != "/done" || m.jobs[4].Path != "/new" {
		t.Fatalf("jobs: %+v", m.Status().Jobs)
	}
	if err := m.SubmitHistory(items); err != nil || m.Submit(items[3]) {
		t.Fatal("replaying history or submitting a duplicate native job must be a no-op")
	}
	if len(m.kick) != 1 {
		t.Errorf("worker woken %d times, want once", len(m.kick))
	}
}

func TestQueueRunsWithConcurrencyLimitAndPersists(t *testing.T) {
	dir := t.TempDir()
	f := &fakeRunner{outSize: 100, outProbe: probeJSON("av1", 100, 1, 0, 0, ""), probes: map[string][]byte{}}
	m := New(f, testTools, dir)
	m.SetOptions(Options{Enabled: true, Concurrency: 1, Preset: 6, MinSavings: 15})
	m.enc = EncSVT
	for _, n := range []string{"a", "b"} {
		p := filepath.Join(t.TempDir(), n+".mkv")
		_ = os.WriteFile(p, make([]byte, 1000), 0o644)
		f.probes[p] = probeJSON("hevc", 100, 1, 0, 0, "")
		m.Submit(Item{Path: p, Title: n})
	}
	release := make(chan struct{})
	f.onRun = func() { <-release }
	m.startReady(t.Context())
	st := m.Status()
	close(release)
	m.workers.Wait()
	if st.Counts.Running != 1 || st.Counts.Queued != 1 {
		t.Fatalf("expected one active worker and one waiting job: %+v", st.Counts)
	}
	m.startReady(t.Context())
	m.workers.Wait()
	if st := m.Status(); st.Counts.Done != 2 || st.BytesSaved != 1800 {
		t.Fatalf("status %+v", st)
	}
	again := New(f, testTools, dir)
	if st := again.Status(); st.Counts.Done != 2 || st.BytesSaved != 1800 {
		t.Errorf("state not restored: %+v", st)
	}
}

// replaceFile swaps in a different file at path (new inode), like a *arr
// importing an upgrade.
func replaceFile(t *testing.T, path string, content int) {
	t.Helper()
	nf := path + ".new"
	if err := os.WriteFile(nf, make([]byte, content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(nf, path); err != nil {
		t.Fatal(err)
	}
}

func TestSwapKeepsNewerFileReplacedBeforeBackup(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	// Same size and mtime, different inode: only an identity check sees it.
	m.beforeSwap = func() {
		st, _ := os.Stat(path)
		replaceFile(t, path, 1000)
		_ = os.Chtimes(path, st.ModTime(), st.ModTime())
	}
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 1000 {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
	assertAbsent(t, tempPath(path), backupPath(path))
}

func TestSwapDoesNotClobberFileAppearingInGap(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	m.afterBackup = func() { _ = os.WriteFile(path, make([]byte, 777), 0o644) } // *arr imports into the gap
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 777 {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
	if size(t, backupPath(path)) != 1000 {
		t.Error("previous file not kept as backup")
	}
}

func TestConcurrentSavesStayValid(t *testing.T) {
	dir := t.TempDir()
	m := New(&fakeRunner{}, testTools, dir)
	m.SetOptions(Options{Enabled: true, Concurrency: 1})
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m.Submit(Item{Path: fmt.Sprintf("/a/%d.mkv", i)})
		}(i)
	}
	wg.Wait()
	if st := New(&fakeRunner{}, testTools, dir).Status(); st.Counts.Queued != 40 {
		t.Errorf("reloaded %d queued jobs, want 40", st.Counts.Queued)
	}
}

func TestSwapWithoutHardLinksRenamesIn(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	m.linkFn = func(a, b string) error { return &os.LinkError{Op: "link", Old: a, New: b, Err: syscall.ENOTSUP} }
	m.noReplaceFn = lstatRename
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Done || size(t, path) != 300 {
		t.Fatalf("state %s (%s)", j.State, j.Message)
	}
	assertAbsent(t, tempPath(path), backupPath(path))
}

func TestSwapFailureWithoutHardLinksRestoresOriginal(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	m.linkFn = func(a, b string) error { return syscall.ENOTSUP }
	m.noReplaceFn = func(a, b string) error { // moving the result in fails; everything else works
		if a == tempPath(path) {
			return errors.New("disk error")
		}
		return lstatRename(a, b)
	}
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 1000 {
		t.Fatalf("state %s (%s)", j.State, j.Message)
	}
	assertAbsent(t, backupPath(path))
}

// lstatRename stands in for renameNoReplace on any platform: it is not
// atomic, but tests that use it do not race.
func lstatRename(a, b string) error {
	if _, err := os.Lstat(b); err == nil {
		return &os.LinkError{Op: "rename", Old: a, New: b, Err: syscall.EEXIST}
	}
	return os.Rename(a, b)
}

func noHardLinkOnResult(path string) func(a, b string) error {
	return func(a, b string) error {
		if a == tempPath(path) {
			return &os.LinkError{Op: "link", Old: a, New: b, Err: syscall.ENOTSUP}
		}
		return os.Link(a, b)
	}
}

func TestSwapWithoutHardLinksKeepsFileAppearingAtInstall(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	m.linkFn = noHardLinkOnResult(path)
	m.noReplaceFn = func(a, b string) error { // *arr imports after the check, before the move
		if a == tempPath(path) {
			_ = os.WriteFile(b, make([]byte, 777), 0o644)
		}
		return lstatRename(a, b)
	}
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 777 {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
	if size(t, backupPath(path)) != 1000 {
		t.Error("previous file not kept as backup")
	}
}

func TestSwapWithoutNoReplaceRenameRestoresViaLink(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	m.linkFn = noHardLinkOnResult(path)
	m.noReplaceFn = func(a, b string) error { return errNoReplaceUnsupported }
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || size(t, path) != 1000 {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
	assertAbsent(t, backupPath(path))
}

func TestSwapWithoutAnyNoReplaceMoveKeepsBackup(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	m.linkFn = func(a, b string) error { return syscall.ENOTSUP }
	m.noReplaceFn = func(a, b string) error { return errNoReplaceUnsupported }
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || !strings.Contains(j.Message, backupPath(path)) {
		t.Fatalf("state %s (%s)", j.State, j.Message)
	}
	if size(t, backupPath(path)) != 1000 {
		t.Error("original not kept as backup")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Error("path was refilled without a safe move")
	}
}

func TestSwapRefusesWhenBackupExists(t *testing.T) {
	m, j, path, _ := setupConversion(t)
	if err := os.WriteFile(backupPath(path), make([]byte, 555), 0o644); err != nil {
		t.Fatal(err)
	}
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Failed || !strings.Contains(j.Message, backupPath(path)) {
		t.Fatalf("state %s (%s)", j.State, j.Message)
	}
	if size(t, backupPath(path)) != 555 || size(t, path) != 1000 {
		t.Error("backup or original touched")
	}
}

// stopInSwap runs the job until it calls stop, which arm puts somewhere
// inside the swap, and holds it there: the disk then looks as it would had
// roarr died at that point.
func stopInSwap(t *testing.T, m *Manager, j *Job, arm func(stop func())) {
	t.Helper()
	reached, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	arm(func() { close(reached); <-release })
	go func() {
		defer close(done)
		m.process(context.Background(), j, m.opts, EncSVT)
	}()
	<-reached
	t.Cleanup(func() { close(release); <-done })
}

// restart loads the state m saved into a new manager and runs its startup.
func restart(m *Manager, f *fakeRunner) *Manager {
	again := New(f, testTools, filepath.Dir(m.path))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	again.Loop(ctx)
	return again
}

func TestRecoveryRestoresOriginalAfterCrashInSwap(t *testing.T) {
	m, j, path, f := setupConversion(t)
	stopInSwap(t, m, j, func(stop func()) { m.afterBackup = stop })
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("the original should be moved aside at this point")
	}
	again := restart(m, f)
	if size(t, path) != 1000 {
		t.Fatalf("original not restored, size %d", size(t, path))
	}
	assertAbsent(t, tempPath(path), backupPath(path))
	if s := again.jobs[0].State; s != Queued {
		t.Errorf("state %s (%s), want queued", s, again.jobs[0].Message)
	}
}

func TestRecoveryDropsBackupBehindFinishedEncode(t *testing.T) {
	m, j, path, f := setupConversion(t)
	stopInSwap(t, m, j, func(stop func()) {
		m.linkFn = func(a, b string) error {
			err := os.Link(a, b)
			if a == tempPath(path) {
				stop()
			}
			return err
		}
	})
	if size(t, backupPath(path)) != 1000 || size(t, path) != 300 {
		t.Fatal("the result should be linked in with the backup still there")
	}
	again := restart(m, f)
	if size(t, path) != 300 {
		t.Fatalf("result not kept, size %d", size(t, path))
	}
	assertAbsent(t, tempPath(path), backupPath(path))
	if aj := again.jobs[0]; aj.State != Done || aj.SavedBytes != 700 || again.Status().BytesSaved != 700 {
		t.Errorf("state %s (%s), saved %d", aj.State, aj.Message, aj.SavedBytes)
	}
}

func TestRecoveryKeepsBackupBesideUnknownFile(t *testing.T) {
	f := &fakeRunner{}
	m, j, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
	if err := os.WriteFile(backupPath(path), make([]byte, 555), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Loop(ctx)
	if size(t, backupPath(path)) != 555 || size(t, path) != 1000 {
		t.Error("backup or file in place touched")
	}
	if j.State != Failed || !strings.Contains(j.Message, backupPath(path)) {
		t.Errorf("state %s (%s)", j.State, j.Message)
	}
}

func TestCancelDuringResultProbeRequeues(t *testing.T) {
	m, j, path, f := setupConversion(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onProbe = func(p string) {
		if p == tempPath(path) {
			cancel() // shutdown while the result is checked
		}
	}
	m.enc = EncSVT
	m.startReady(ctx)
	m.workers.Wait()
	if ctx.Err() != context.Canceled {
		t.Fatal("the worker never reached the result probe")
	}
	if j.State != Queued || size(t, path) != 1000 {
		t.Fatalf("state %s (%s), size %d", j.State, j.Message, size(t, path))
	}
	assertAbsent(t, tempPath(path))
}

func TestLoopWaitsForSwap(t *testing.T) {
	m, _, path, _ := setupConversion(t)
	inSwap, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.beforeSwap = func() { close(inSwap); <-release }
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		m.Loop(ctx)
		close(returned)
	}()
	<-inSwap
	cancel()
	select {
	case <-returned:
		close(release)
		t.Fatal("Loop returned while a worker was swapping")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-returned
	if st := m.Status(); st.Counts.Done != 1 || size(t, path) != 300 {
		t.Fatalf("the swap did not finish: %+v, size %d", st.Counts, size(t, path))
	}
}

func TestManagerUsesConfiguredTools(t *testing.T) {
	bin := t.TempDir()
	ffmpeg, ffprobe := filepath.Join(bin, "my-ffmpeg"), filepath.Join(bin, "my-ffprobe")
	for _, p := range []string{ffmpeg, ffprobe} {
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FFMPEG_PATH", ffmpeg)
	t.Setenv("FFPROBE_PATH", ffprobe)
	path := filepath.Join(t.TempDir(), "a.mkv")
	if err := os.WriteFile(path, make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{outSize: 300, outProbe: probeJSON("av1", 100, 2, 3, 4, ""), probes: map[string][]byte{path: probeJSON("hevc", 100, 2, 3, 4, "")}}
	m := New(f, verify.FindTools(), t.TempDir()) // as internal/app builds it
	m.SetOptions(Options{Enabled: true, Concurrency: 1, Preset: 6, MinSavings: 15})
	m.Submit(Item{Path: path})
	j := m.jobs[0]
	m.Detect(context.Background())
	m.process(context.Background(), j, m.opts, EncSVT)
	if j.State != Done {
		t.Fatalf("state %s (%s)", j.State, j.Message)
	}
	for _, name := range f.names {
		if name != ffmpeg && name != ffprobe {
			t.Errorf("ran %q, want only the configured tools", name)
		}
	}
	if !slices.Contains(f.names, ffmpeg) || !slices.Contains(f.names, ffprobe) {
		t.Errorf("ran %v", f.names)
	}
}

func TestRecoveryPreservesMediaSymlinks(t *testing.T) {
	for name, target := range map[string]func(string) string{"backup": backupPath, "result": tempPath} {
		t.Run(name, func(t *testing.T) {
			f := &fakeRunner{}
			m, _, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
			if err := os.Rename(path, backupPath(path)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(tempPath(path), make([]byte, 300), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(target(path)), path); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			again := restart(m, f)
			if j := again.jobs[0]; j.State != Failed || !strings.Contains(j.Message, backupPath(path)) {
				t.Errorf("state %s (%s), want an ambiguous swap", j.State, j.Message)
			}
			if size(t, path) != size(t, target(path)) || size(t, backupPath(path)) != 1000 || size(t, tempPath(path)) != 300 {
				t.Error("recovery changed the original or the result")
			}
		})
	}
}

func TestRecoveryFinishesHardLinkRestore(t *testing.T) {
	f := &fakeRunner{}
	m, _, path := setup(t, f, 1000, probeJSON("hevc", 100, 2, 3, 4, ""))
	if err := os.Link(path, backupPath(path)); err != nil {
		t.Fatal(err)
	}
	again := restart(m, f)
	if size(t, path) != 1000 || again.jobs[0].State != Queued {
		t.Fatalf("restored job = %+v", again.jobs[0])
	}
	assertAbsent(t, backupPath(path))
}

func TestSwapRefusesBackupCreatedJustBeforeMove(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("fallback=%t", fallback), func(t *testing.T) {
			m, j, path, _ := setupConversion(t)
			if fallback {
				m.noReplaceFn = func(a, b string) error { return errNoReplaceUnsupported }
			}
			m.beforeSwap = func() {
				if err := os.WriteFile(backupPath(path), make([]byte, 888), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			m.process(context.Background(), j, m.opts, EncSVT)
			if j.State != Failed || !strings.Contains(j.Message, backupPath(path)) {
				t.Errorf("state %s (%s)", j.State, j.Message)
			}
			if size(t, path) != 1000 || size(t, backupPath(path)) != 888 {
				t.Error("backup or original touched")
			}
		})
	}
}

func TestBackupCleanupFailurePreservesProofAndRescans(t *testing.T) {
	m, j, path, f := setupConversion(t)
	bak, tmp := backupPath(path), tempPath(path)
	var rescans int
	m.OnDone(func(Job, os.FileInfo, os.FileInfo) { rescans++ })
	m.removeBackupFn = func(string) error { return os.ErrPermission }
	m.enc = EncSVT
	m.startReady(context.Background())
	m.workers.Wait()
	if j.State != Done || !strings.Contains(j.Message, bak) || rescans != 1 || m.Status().BytesSaved != 700 {
		t.Fatalf("job %+v, rescans %d", j, rescans)
	}
	again := New(f, testTools, filepath.Dir(m.path))
	again.OnDone(func(Job, os.FileInfo, os.FileInfo) { rescans++ })
	again.removeBackupFn = m.removeBackupFn
	again.recoverSwaps()
	result, err := os.Lstat(tmp)
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(current, result) || size(t, bak) != 1000 {
		t.Fatalf("missing proof or original: %v", err)
	}
	again.removeBackupFn = nil
	again.recoverSwaps()
	if st := again.Status(); st.BytesSaved != 700 || st.Jobs[0].Message != "" || rescans != 1 || size(t, path) != 300 {
		t.Errorf("after cleanup %+v, rescans %d", st, rescans)
	}
	assertAbsent(t, tmp, bak)
}

func TestSubmissionDuringEncodeRechecksOnlyChangedFile(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		t.Run(fmt.Sprintf("upgrade=%t", upgrade), func(t *testing.T) {
			m, _, path, f := setupConversion(t)
			m.enc = EncSVT
			entered, release := make(chan struct{}), make(chan struct{})
			f.onRun = func() { close(entered); <-release }
			m.startReady(t.Context())
			<-entered
			func() {
				defer close(release)
				if upgrade {
					replaceFile(t, path, 1200)
				}
				it := Item{Path: path, Title: "New import", TitleID: 42}
				if err := m.SubmitHistory([]Item{it, it}); err != nil {
					t.Fatal(err)
				}
				if st := m.Status(); st.Counts.Running != 1 || st.Counts.Queued != 0 {
					t.Errorf("parallel jobs for the same path: %+v", st)
				}
			}()
			m.workers.Wait()
			again := New(f, testTools, filepath.Dir(m.path))
			st := again.Status()
			if !upgrade {
				if st.Counts.Done != 1 || len(st.Jobs) != 1 {
					t.Fatalf("the conversion was mistaken for an upgrade: %+v", st)
				}
				return
			}
			if st.Counts.Queued != 1 || st.Jobs[0].TitleID != 42 || size(t, path) != 1200 {
				t.Fatalf("upgrade lost: %+v", st)
			}
			f.onRun = nil
			again.enc = EncSVT
			again.SetOptions(m.opts)
			again.startReady(t.Context())
			again.workers.Wait()
			if st := again.Status(); st.Counts.Done != 1 || st.BytesSaved != 900 || size(t, path) != 300 {
				t.Fatalf("upgrade not converted: %+v", st)
			}
		})
	}
}

func TestLiveOutputLinkWithoutBackup(t *testing.T) {
	m, _, path, f := setupConversion(t)
	tmp := tempPath(path)
	if err := os.Rename(path, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(tmp), path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	again := restart(m, f)
	if size(t, path) != 1000 || again.jobs[0].State != Queued {
		t.Fatal("restart lost the target or the waiting job")
	}
	again.SetOptions(m.opts)
	again.startReady(t.Context())
	again.workers.Wait()
	if j := again.jobs[0]; j.State != Failed || !strings.Contains(j.Message, tmp) || len(f.ran) != 0 {
		t.Errorf("expected a warning before encoding, got %+v", j)
	}
	if size(t, path) != 1000 || size(t, tmp) != 1000 {
		t.Error("the library link lost its only target")
	}
}

func TestConvertedNativeVideoAcceptsLateTrack(t *testing.T) {
	m, j, src, f := setupConversion(t)
	dir := t.TempDir()
	st, err := importer.OpenStore(filepath.Join(dir, "library.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := importer.Config{MovieRoot: dir}
	im := importer.New(cfg, st, nil)
	req := importer.Request{Title: importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 1}, Hash: "hash", Release: "Film", Placement: importer.Placement{Video: importer.SourceFile{Rel: "Film.mkv", Path: src}}}
	res, err := im.Import(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	j.Path = res.Path
	f.probes[j.Path] = f.probes[src]
	m.OnDone(func(job Job, input, output os.FileInfo) {
		if err := st.Converted(job.Path, input, output); err != nil {
			t.Fatal(err)
		}
	})
	m.process(t.Context(), j, m.opts, EncSVT)
	if j.State != Done {
		t.Fatalf("conversion: %+v", j)
	}
	st, err = importer.OpenStore(filepath.Join(dir, "library.json"))
	if err != nil {
		t.Fatal(err)
	}
	im = importer.New(cfg, st, nil)
	sub := importer.SubtitleRef{File: importer.SourceFile{Rel: "Film.srt", Path: src + ".srt"}}
	if err := os.WriteFile(sub.File.Path, []byte("sub"), 0600); err != nil {
		t.Fatal(err)
	}
	placed, _, err := im.AddSubtitles(j.Path, req.Hash, req.Release, []importer.SubtitleRef{sub})
	if err != nil || len(placed) != 1 {
		t.Fatalf("late track: %v, %v", placed, err)
	}
}
