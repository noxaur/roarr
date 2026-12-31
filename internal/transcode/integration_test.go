package transcode

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noxaur/roarr/internal/verify"
)

// TestRealFFmpeg converts a generated clip with the real ffmpeg. It is
// skipped where ffmpeg has no AV1 encoder.
func TestRealFFmpeg(t *testing.T) {
	ctx := context.Background()
	tools := verify.FindTools()
	enc, err := detectEncoder(ctx, ExecRunner{}, tools)
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	srt := filepath.Join(dir, "s.srt")
	meta := filepath.Join(dir, "m.txt")
	_ = os.WriteFile(srt, []byte("1\n00:00:00,000 --> 00:00:01,000\nhi\n"), 0o644)
	_ = os.WriteFile(meta, []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1000\ntitle=a\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=1000\nEND=3000\ntitle=b\n"), 0o644)
	src := filepath.Join(dir, "clip.mkv")
	gen := exec.Command(tools.FFmpeg, "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=192x108:rate=4:duration=3",
		"-f", "lavfi", "-i", "sine=duration=3", "-f", "lavfi", "-i", "sine=frequency=880:duration=3",
		"-i", srt, "-i", meta, "-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:s", "-map_chapters", "4",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "12", "-c:a", "aac", "-c:s", "srt", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("cannot generate a clip: %v %s", err, out)
	}
	m := New(ExecRunner{}, tools, t.TempDir())
	m.SetOptions(Options{Enabled: true, Concurrency: 1, Preset: 10, MinSavings: 5, Nice: 5})
	before := size(t, src)
	m.Submit(Item{Path: src})
	j := m.jobs[0]
	m.process(ctx, j, m.opts, enc)
	if j.State != Done {
		t.Fatalf("state %s: %s", j.State, j.Message)
	}
	info, err := Probe(ctx, ExecRunner{}, tools.FFprobe, src)
	if err != nil {
		t.Fatal(err)
	}
	if v := info.MainVideo(); len(v) != 1 || v[0].CodecName != "av1" || v[0].PixFmt != "yuv420p10le" {
		t.Errorf("video = %+v", v)
	}
	if len(info.Kind("audio")) != 2 || len(info.Kind("subtitle")) != 1 || len(info.Chapters) != 2 {
		t.Errorf("streams lost: audio %d subs %d chapters %d", len(info.Kind("audio")), len(info.Kind("subtitle")), len(info.Chapters))
	}
	t.Logf("%s: %d -> %d bytes", enc, before, size(t, src))
}

func TestRealFFmpegMP4(t *testing.T) {
	tools := verify.FindTools()
	enc, err := detectEncoder(t.Context(), ExecRunner{}, tools)
	if err != nil {
		t.Skip(err)
	}
	for _, format := range []string{"iTunes", "mdta"} {
		t.Run(format, func(t *testing.T) {
			ctx := t.Context()
			src := filepath.Join(t.TempDir(), "clip.mp4")
			args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=192x108:rate=4:duration=2",
				"-f", "lavfi", "-i", "sine=duration=2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "12", "-c:a", "aac", "-metadata", "title=Clip"}
			if format == "mdta" {
				args = append(args, "-movflags", "use_metadata_tags", "-metadata", "originaltitle=Original")
			}
			if out, err := exec.CommandContext(ctx, tools.FFmpeg, append(args, src)...).CombinedOutput(); err != nil {
				t.Skipf("cannot generate a clip: %v %s", err, out)
			}
			m := New(ExecRunner{}, tools, t.TempDir())
			m.SetOptions(Options{Enabled: true, Concurrency: 1, Preset: 10, MinSavings: 5})
			m.Submit(Item{Path: src})
			j := m.jobs[0]
			m.process(ctx, j, m.opts, enc)
			if j.State != Done {
				t.Fatalf("state %s: %s", j.State, j.Message)
			}
			info, err := Probe(ctx, m.run, tools.FFprobe, src)
			if err != nil {
				t.Fatal(err)
			}
			if info.mdta != (format == "mdta") || info.Format.Tags["title"] != "Clip" || info.mdta && info.Format.Tags["originaltitle"] != "Original" {
				t.Errorf("metadata after conversion: mdta=%t, tags=%v", info.mdta, info.Format.Tags)
			}
		})
	}
}

// Set ROARR_TEST_HARDWARE to a hardware mode to exercise the real queue.
// Sparse high-rate scenes make all three samples unrepresentative in the
// last case. The much smaller remainder must defeat the final size gate.
func TestHardwareFFmpeg(t *testing.T) {
	mode := os.Getenv("ROARR_TEST_HARDWARE")
	if mode == "" {
		t.Skip("set ROARR_TEST_HARDWARE on an idle device")
	}
	dir := t.TempDir()
	m := New(nil, verify.FindTools(), dir)
	m.SetOptions(Options{Enabled: true, Mode: mode, Nice: 15})
	if !m.opts.hardware() {
		t.Fatal("expected a hardware mode")
	}
	m.Detect(t.Context())
	if !m.Status().Available {
		t.Fatal(m.Status().Error)
	}
	generate := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), m.tools.FFmpeg, append([]string{"-v", "error", "-nostdin"}, args...)...)
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
	}
	for _, q := range []string{"8", "38"} {
		generate("-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24:duration=4",
			"-c:v", "libx264", "-preset", "veryfast", "-threads", "2", "-bf", "0", "-g", "96", "-crf", q, q+".mkv")
	}
	for _, name := range []string{"high", "compact", "uneven"} {
		var playlist strings.Builder
		for i := range 226 {
			q := "38"
			// A 903.999 s duration puts the midpoint seek one GOP earlier than 904 s.
			if name == "high" || name == "uneven" && (i == 28 || i == 112 || i == 113 || i == 183) {
				q = "8"
			}
			fmt.Fprintf(&playlist, "file %s.mkv\nduration 4.000\n", q)
		}
		if err := os.WriteFile(filepath.Join(dir, "list"), []byte(playlist.String()), 0600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name+".mkv")
		if name == "high" {
			if err := os.WriteFile(filepath.Join(dir, "one.srt"), []byte("1\n00:00:01,000 --> 00:00:03,000\nhello\n"), 0600); err != nil {
				t.Fatal(err)
			}
			generate("-f", "concat", "-i", "list", "-f", "lavfi", "-i", "anullsrc=d=904:r=48000", "-i", "one.srt",
				"-map", "0:v", "-map", "1:a", "-map", "2:s", "-c", "copy", "-c:a", "flac", "-metadata:s:a", "language=eng",
				"-bsf:v", `setts=pts=PTS+10*eq(N\,60)`, "-metadata:s:v", "BPS=1200000", "-metadata:s:v", "title=Picture", path)
		} else {
			generate("-f", "concat", "-i", "list", "-c", "copy", path)
		}
		checkJitter := func() {
			t.Helper()
			b, err := m.run.Output(t.Context(), m.tools.FFprobe, "-v", "error", "-read_intervals", "0%+3", "-select_streams", "v:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0", path)
			if err != nil || !strings.Contains(string(b), "2.510000") {
				t.Fatalf("missing off-cadence picture at 2.510s: %v %s", err, b)
			}
		}
		if name == "high" {
			checkJitter()
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.SubmitHistory([]Item{{Path: path}}); err != nil {
			t.Fatal(err)
		}
		m.startReady(t.Context())
		m.workers.Wait()
		j := m.Status().Jobs[0]
		t.Logf("%s: %+v", name, j)
		cur, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case "high":
			checkJitter()
			if j.State != Done || j.PredictedSavings < 35 || j.SavedBytes <= 0 || os.SameFile(st, cur) {
				t.Fatal("high-rate input was not converted")
			}
		default:
			if j.State != Skipped || !sameFile(st, cur) || (name == "compact") != (j.OutBytes == 0) {
				t.Fatal("wrong gate or changed original")
			}
		}
		assertAbsent(t, tempPath(path), backupPath(path))
	}
}
