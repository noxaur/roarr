package transcode

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/noxaur/roarr/internal/verify"
)

type sampleRunner struct {
	ExecRunner
	probe func([]string) []byte
}

func (r sampleRunner) Output(_ context.Context, _ string, args ...string) ([]byte, error) {
	return r.probe(args), nil
}

func TestForecastMatchedPackets(t *testing.T) {
	src := mustInfo(t, []byte(`{"streams":[{"index":0,"codec_type":"audio"},
		{"index":1,"codec_type":"video","codec_name":"h264","avg_frame_rate":"1/1"},
		{"index":2,"codec_type":"subtitle"}],"format":{"duration":"960"}}`))
	src.Size = 300_000
	// The audio pre-roll and reordered fifth picture fall outside each window.
	// The sampled picture bytes halve while copied tracks take 40% of the file.
	probes := 0
	grow := false
	r := sampleRunner{probe: func(args []string) []byte {
		probes++
		interval := args[slices.Index(args, "-read_intervals")+1]
		if args[len(args)-1] == "out" {
			if interval != "0%+5" {
				t.Fatalf("unbounded output read: %v", args)
			}
			key := 100
			if grow && probes == 4 {
				key = 350
			}
			return fmt.Appendf(nil, `{"packets":[
				{"stream_index":0,"pts_time":"0","flags":"K_","size":"%d"},
				{"stream_index":0,"pts_time":"3","size":"100"},
				{"stream_index":0,"pts_time":"1","size":"100"},
				{"stream_index":0,"pts_time":"2","size":"100"}]}`, key)
		}
		at := []int{120, 480, 780}[probes-1]
		if interval != fmt.Sprintf("%d%%+5", at) {
			t.Fatalf("unexpected source seek: %v", args)
		}
		start := at - 2
		return fmt.Appendf(nil, `{"packets":[
			{"stream_index":0,"pts_time":"%d","size":"99999"},
			{"stream_index":1,"pts_time":"%d","flags":"K_","size":"%d"},
			{"stream_index":0,"pts_time":"%d","size":"400"},
			{"stream_index":1,"pts_time":"%d","size":"100"},
			{"stream_index":2,"pts_time":"%d","size":"100"},
			{"stream_index":1,"pts_time":"%d","size":"99999"},
			{"stream_index":1,"pts_time":"%d","size":"100"},
			{"stream_index":1,"pts_time":"%d","size":"100"}]}`,
			start-1, start, probes*200+100, start, start+2, start, start+4, start+1, start+3)
	}}
	m := New(r, testTools, t.TempDir())
	full := []string{"-copyts", "-i", "in", "-c:v:0", EncHEVC, "-f", "matroska", "out"}
	original := slices.Clone(full)
	runs := 0
	run := func(ctx context.Context, a []string) error {
		start := []string{"118.000000", "478.000000", "778.000000"}[runs]
		runs++
		if _, ok := ctx.Deadline(); !ok || has(a, "-copyts") || !has(a, "-ss", start) || !has(a, "-t", "4") || !has(a, "-c:v:0", EncHEVC) {
			t.Fatalf("bad sample args or no deadline: %v", a)
		}
		return nil
	}
	saved, err := m.forecast(t.Context(), src, "in", full, 35, run)
	if err != nil || saved != 30 || runs != 3 || probes != 6 || !slices.Equal(full, original) {
		t.Fatalf("saved=%.2f%% err=%v runs=%d probes=%d full=%v", saved, err, runs, probes, full)
	}
	probes, runs = 0, 0
	if _, err := m.forecast(t.Context(), src, "in", full, 61, run); err == nil || !strings.Contains(err.Error(), "60.0%") || runs != 0 {
		t.Fatalf("impossible minimum: err=%v samples encoded=%d", err, runs)
	}
	// A growing window makes the estimate uncertain despite a promising total.
	probes, runs, grow, src.Size = 0, 0, true, 3_000_000
	if _, err := m.forecast(t.Context(), src, "in", full, 35, run); err == nil || !strings.Contains(err.Error(), "grew") {
		t.Fatalf("contradictory samples: %v", err)
	}
}

func TestForecastSkipsDeclaredCompactVideoBeforeSampling(t *testing.T) {
	for _, stat := range []string{
		`"bit_rate":"3100000"`,
		`"tags":{"BPS-eng":"3100000"}`,
		`"tags":{"NUMBER_OF_BYTES":"372000000"}`,
	} {
		src := mustInfo(t, fmt.Appendf(nil, `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264",
			"width":1920,"height":1080,"avg_frame_rate":"24/1",%s}],"format":{"duration":"960"}}`, stat))
		src.Size = 1_000_000_000
		r := &fakeRunner{}
		m := New(r, testTools, t.TempDir())
		_, err := m.forecast(t.Context(), src, "clip", nil, 35, nil)
		if err == nil || !strings.Contains(err.Error(), "compact") || len(r.names) != 0 {
			t.Fatalf("%s: err=%v commands=%v", stat, err, r.names)
		}
	}
}

func TestUncertainSample(t *testing.T) {
	good := `{"packets":[{"stream_index":0,"pts_time":"120","flags":"K_","size":"100"},
		{"stream_index":0,"pts_time":"121","size":"100"},
		{"stream_index":0,"pts_time":"122","size":"100"},
		{"stream_index":0,"pts_time":"123","size":"100"}]}`
	for reason, data := range map[string]string{
		"no video keyframe": strings.Replace(good, "K_", "__", 1),
		"incomplete":        strings.Replace(good, "123", "124", 1),
		"irregular":         strings.Replace(good, "123", "122", 1),
		"missing":           strings.Replace(good, `"pts_time":"121",`, "", 1),
		"seek":              strings.Replace(good, "120", "0", 1),
	} {
		m := New(&fakeRunner{probes: map[string][]byte{"clip": []byte(data)}}, testTools, t.TempDir())
		if _, err := m.samplePackets(t.Context(), "clip", 120, 0, 1); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s: %v", reason, err)
		}
	}
}

func TestForecastRealFFmpeg(t *testing.T) {
	tools := verify.FindTools()
	if tools.FFmpeg == "" || tools.FFprobe == "" {
		t.Skip("ffmpeg and ffprobe required")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "clip.mkv")
	cmd := exec.CommandContext(t.Context(), tools.FFmpeg, "-v", "error",
		"-f", "lavfi", "-i", "testsrc2=size=192x108:rate=24000/1001:duration=64",
		"-f", "lavfi", "-i", "sine=duration=64", "-map", "1:a", "-map", "0:v",
		"-c:a", "aac", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "8", "-g", "120", "-bf", "3", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cannot generate test clip: %v %s", err, out)
	}
	m := New(ExecRunner{}, tools, dir)
	src, err := Probe(t.Context(), m.run, tools.FFprobe, path)
	if err != nil {
		t.Fatal(err)
	}
	src.Size = size(t, path)
	args := []string{"-v", "error", "-y", "-copyts", "-i", path, "-map", "0", "-c", "copy",
		"-c:v:0", "libx264", "-preset", "ultrafast", "-crf", "32", "-bf", "3", "-f", "matroska", tempPath(path)}
	n := 0
	saved, err := m.forecast(t.Context(), src, path, args, 35, func(ctx context.Context, a []string) error {
		n++
		return m.run.Run(ctx, 10, tools.FFmpeg, a, nil, nil)
	})
	if err != nil || n != 3 || saved < 35 {
		t.Fatalf("saved=%.2f%% err=%v runs=%d", saved, err, n)
	}
}

func TestCompactHDAt30FPS(t *testing.T) {
	src := mustInfo(t, []byte(avcSource))
	src.Size = 50_000_000
	v := &src.Streams[0]
	v.Width, v.Height, v.AvgFrameRate, v.BitRate = 1280, 720, "30/1", "380000"
	r := &fakeRunner{}
	m := New(r, testTools, t.TempDir())
	if _, err := m.forecast(t.Context(), src, "clip", nil, 35, nil); err == nil || !strings.Contains(err.Error(), "compact") || len(r.names) != 0 {
		t.Fatalf("compact video passed: %v %v", err, r.names)
	}
}

func TestUnsampledSubtitles(t *testing.T) {
	src := mustInfo(t, []byte(avcSource))
	src.Size = 120_000
	src.Streams = append(src.Streams, verify.Stream{Index: 1, CodecType: "subtitle"})
	m := New(&hardwareRunner{sampleSize: 60}, testTools, t.TempDir())
	saved, err := m.forecast(t.Context(), src, "clip", []string{"-i", "clip", "out"}, 35, func(context.Context, []string) error { return nil })
	if err != nil || saved != 32 {
		t.Fatalf("saved %.2f%% err %v", saved, err)
	}
}
