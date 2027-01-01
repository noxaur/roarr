package transcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/verify"
)

const avcSource = `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","profile":"High","pix_fmt":"yuv420p","width":8,"height":8,"field_order":"progressive","avg_frame_rate":"1/1","start_time":"0.000000"}],"format":{"format_name":"matroska","duration":"960"}}`

func TestHardwareProfileArgs(t *testing.T) {
	for _, tt := range []struct {
		enc, device, options string
	}{
		{EncNVENC, "cuda", "-highbitdepth 1 -preset p5 -tune hq -rc vbr -b:v 0 -cq 33 -g 240 -bf 3"},
		{EncHEVC, "vaapi", "-rc_mode CQP -global_quality 23 -g 240 -bf 3 -compression_level 7"},
		{EncAVC, "vaapi", "-rc_mode CQP -global_quality 24 -g 240 -bf 3 -low_power 1"},
	} {
		args := BuildArgs(Options{Preset: 8, CRF: 30, FilmGrain: 7}, tt.enc, mustInfo(t, []byte(avcSource)), "in.mkv", "out.tmp")
		if !has(args, "-hwaccel", tt.device) || !has(args, "-hwaccel_output_format", tt.device, "-i", "in.mkv") ||
			!has(args, "-copyts") || !has(args, "-enc_time_base:v", "demux") || !has(args, "-fps_mode:v", "passthrough") || !has(args, "-map", "0", "-c", "copy") ||
			!has(args, strings.Fields("-c:v:0 "+tt.enc+" "+tt.options)...) || has(args, "-crf:v:0") {
			t.Errorf("unexpected recipe %v", args)
		}
	}
}

type trialRunner struct {
	success   bool
	onAttempt func(context.Context)
	attempts  []string
	decoded   []string
	enc       string
}

func (r *trialRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	if filepath.Base(args[len(args)-1]) == "input.mkv" {
		return []byte(avcSource), nil
	}
	return []byte(strings.Replace(avcSource, "h264", r.enc, 1)), nil
}

func (r *trialRunner) Run(ctx context.Context, nice int, name string, args []string, line func(string), started func(Proc)) error {
	if has(args, "-c:v", "libx264") {
		return nil
	}
	if has(args, "-abort_on", "empty_output") {
		r.decoded = append(r.decoded, r.enc)
		if r.success {
			return nil
		}
		return errors.New("bad decode")
	}
	r.enc = args[slices.Index(args, "-c:v:0")+1]
	r.attempts = append(r.attempts, r.enc)
	if r.onAttempt != nil {
		r.onAttempt(ctx)
	}
	switch r.enc {
	case EncNVENC:
		return errors.New("no GPU")
	case EncHEVC:
		r.enc = "hevc" // trial returns the wrong profile
	case EncAVC:
		r.enc = "h264"
	}
	return nil
}

func TestHardwareRequiresRealDecodeAndNeverFallsBackToCPU(t *testing.T) {
	for mode, encs := range map[string][]string{"auto": {EncNVENC, EncHEVC, EncAVC}, "hevc": {EncHEVC, EncAVC}, "h264": {EncAVC}, "typo": nil} {
		r := &trialRunner{}
		m := New(r, testTools, t.TempDir())
		m.enc = EncSVT
		m.SetOptions(Options{Enabled: true, Mode: mode, Concurrency: 5})
		if m.Status().Available {
			t.Fatal("stale encoder after mode change")
		}
		m.Detect(t.Context())
		st := m.Status()
		if st.Available || st.Encoder != "" || st.Error == "" || st.Concurrency != 1 || !slices.Equal(r.attempts, encs) ||
			(mode != "typo" && !slices.Equal(r.decoded, []string{"h264"})) {
			t.Errorf("%s: status %+v, trial %+v", mode, st, r)
		}
	}
}

func TestHardwareExclusions(t *testing.T) {
	for what, edit := range map[string]func(*verify.Stream){
		"interlaced": func(v *verify.Stream) { v.FieldOrder = "tt" },
		"unknown":    func(v *verify.Stream) { v.Profile = "" },
		"10-bit":     func(v *verify.Stream) { v.PixFmt = "yuv420p10le" },
		"4:4:4":      func(v *verify.Stream) { v.PixFmt = "yuv444p" },
		"HDR":        func(v *verify.Stream) { v.ColorTransfer = "smpte2084" },
		"HLG":        func(v *verify.Stream) { v.ColorTransfer = "arib-std-b67" },
		"wide":       func(v *verify.Stream) { v.ColorPrimaries = "bt2020" },
		"matrix":     func(v *verify.Stream) { v.SideData = []map[string]any{{"side_data_type": "Display Matrix"}} },
		"HEVC":       func(v *verify.Stream) { v.CodecName = "hevc" },
	} {
		src := mustInfo(t, []byte(avcSource))
		edit(&src.Streams[0])
		if skipHardware(src, "a.mkv") == "" {
			t.Errorf("accepted %s", what)
		}
	}
	for _, kind := range []string{"data", "attachment", "video"} {
		src := mustInfo(t, []byte(avcSource))
		src.Streams = append(src.Streams, verify.Stream{CodecType: kind})
		if skipHardware(src, "a.mkv") == "" {
			t.Errorf("accepted extra %s", kind)
		}
	}
	src := mustInfo(t, []byte(avcSource))
	if skipHardware(src, "a.mp4") == "" {
		t.Fatal("unexpected container")
	}
	src.Format.Duration = "899"
	if skipHardware(src, "a.mkv") == "" {
		t.Fatal("short video")
	}
}

func TestVerifyHardware(t *testing.T) {
	makeInfo := func() Info {
		info := mustInfo(t, []byte(avcSource))
		info.Streams[0].Tags = map[string]string{"DURATION": "00:15:59.999000000"}
		info.Streams = append(info.Streams, verify.Stream{CodecType: "audio", CodecName: "aac", Channels: 2, Tags: map[string]string{"language": "eng"}, Disposition: map[string]int{"default": 1}})
		info.Chapters = []json.RawMessage{json.RawMessage(`{"start_time":"0","end_time":"7","tags":{"title":"intro"}}`)}
		info.Format.Tags = map[string]string{"title": "original"}
		info.Size = 1000
		return info
	}
	src := makeInfo()
	for what, edit := range map[string]func(*Info){
		"duration": func(i *Info) { i.Streams[0].Tags["DURATION"] = "00:15:59.958000000" },
		"codec":    func(i *Info) { i.Streams[0].CodecName = "h264" },
		"colour":   func(i *Info) { i.Streams[0].ColorTransfer = "bt709" },
		"aspect":   func(i *Info) { i.Streams[0].SAR = "2:1" },
		"sync":     func(i *Info) { i.Streams[0].StartTime = "0.021000" },
		"flags":    func(i *Info) { i.Streams[1].Disposition["default"] = 0 },
		"audio":    func(i *Info) { i.Streams[1].Channels = 1 },
		"language": func(i *Info) { i.Streams[1].Tags["language"] = "spa" },
		"title":    func(i *Info) { delete(i.Format.Tags, "title") },
		"chapter": func(i *Info) {
			i.Chapters[0] = json.RawMessage(`{"start_time":"0","end_time":"8","tags":{"title":"intro"}}`)
		},
	} {
		out := makeInfo()
		out.Streams[0].CodecName, out.Streams[0].Profile = "hevc", "Main"
		out.Streams[0].Tags["DURATION"] = "00:16:00.000000000"
		if err := Verify(src, out, EncHEVC); err != nil {
			t.Fatal(err)
		}
		edit(&out)
		if err := Verify(src, out, EncHEVC); err == nil {
			t.Errorf("missed changed %s", what)
		}
	}
}

type hardwareRunner struct {
	fakeRunner
	sampleSize    int
	full, decodes int
	shifted       bool
}

func (r *hardwareRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	if i := slices.Index(args, "-read_intervals"); i >= 0 {
		var start int
		fmt.Sscanf(args[i+1], "%d", &start)
		n := 100
		if start == 0 {
			n = r.sampleSize
		}
		var packets []string
		for frame := range 4 {
			packets = append(packets, fmt.Sprintf(`{"stream_index":0,"pts_time":"%d","flags":"K_","size":"%d"}`, start+frame, n))
		}
		return []byte(`{"packets":[` + strings.Join(packets, ",") + `]}`), nil
	}
	return r.fakeRunner.Output(ctx, name, args...)
}

func (r *hardwareRunner) Run(ctx context.Context, nice int, name string, args []string, line func(string), started func(Proc)) error {
	if has(args, "-f", "null") {
		r.decodes++
		return nil
	}
	if !has(args, "-t", "4") {
		line("#tb 0: 1/1000")
		if !has(args, "-c:v:0") {
			if r.shifted {
				line("0, 0, 10, 41, 100, 0x12345678")
			} else {
				line("0, 0, 0, 41, 100, 0x12345678")
			}
			return nil
		}
		line("0, 0, 0, 41, 100, 0x12345678")
		args = args[:len(args)-len(packetArgs)]
		r.full++
	}
	if line == nil {
		line = func(string) {}
	}
	return r.fakeRunner.Run(ctx, nice, name, args, line, started)
}

func TestHardwareGatesAndOriginal(t *testing.T) {
	for _, tt := range []struct {
		name             string
		sample, out, min int
		state            string
		full, decode     int
	}{
		{"success", 65, 750, 15, Done, 1, 3},
		{"compact", 66, 400, 15, Skipped, 0, 0},
		{"optimistic", 40, 751, 15, Skipped, 1, 0},
		{"strong forecast", 60, 400, 45, Skipped, 0, 0},
		{"strong minimum", 40, 551, 45, Skipped, 1, 0},
		{"linked", 40, 400, 15, Skipped, 0, 0},
		{"linked during encode", 40, 400, 15, Failed, 1, 3},
		{"pause sample", 40, 400, 15, Queued, 0, 0},
		{"sample failure", 40, 400, 15, Skipped, 0, 0},
		{"timestamp shift", 40, 400, 15, Failed, 1, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := &hardwareRunner{sampleSize: tt.sample}
			r.proc = &fakeProc{}
			r.outSize = tt.out
			r.outProbe = []byte(strings.NewReplacer("h264", "hevc", "High", "Main").Replace(avcSource))
			m, j, path := setup(t, &r.fakeRunner, 1000, []byte(avcSource))
			m.run = r
			m.SetOptions(Options{Enabled: true, Mode: "hevc", MinSavings: tt.min})
			seed := func() {
				if err := os.Link(path, path+".seed"); err != nil {
					t.Skip(err)
				}
			}
			switch tt.name {
			case "linked":
				seed()
			case "linked during encode":
				m.beforeSwap = seed
			case "pause sample":
				r.onRun = func() { m.SetPaused(true) }
			case "timestamp shift":
				r.shifted = true
			case "sample failure":
				r.runErr = errors.New("device gone")
			}
			m.process(t.Context(), j, m.opts, EncHEVC)
			if j.State != tt.state || r.full != tt.full || r.decodes != tt.decode || j.CRF != 0 {
				t.Fatalf("job %+v full=%d decodes=%d", j, r.full, r.decodes)
			}
			if j.State != Done && size(t, path) != 1000 {
				t.Fatal("original changed")
			}
			if tt.name == "linked" && len(r.names) != 0 {
				t.Fatal("probed a seed")
			}
			assertAbsent(t, tempPath(path), backupPath(path))
		})
	}
}

func TestPlaybackHold(t *testing.T) {
	m, j, _, _ := setupConversion(t)
	m.SetOptions(Options{Enabled: true, Mode: "auto"})
	proc := &fakeProc{}
	input, err := os.Stat(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	m.active[j] = &active{proc: proc, input: input}
	for _, tt := range []struct {
		playing bool
		err     error
		held    bool
	}{{true, nil, true}, {false, errors.New("offline"), true}, {false, nil, false}} {
		m.Playback = func(context.Context) (bool, error) { return tt.playing, tt.err }
		m.mu.Lock()
		m.checkPlaybackLocked(t.Context())
		m.applyHoldLocked()
		m.mu.Unlock()
		m.workers.Wait()
		if st := m.Status(); st.Held != tt.held || (st.PlaybackHold != "") != tt.held || j.Paused != tt.held {
			t.Errorf("unexpected hold %+v", st)
		}
	}
	if proc.suspends != 1 || proc.resumes != 1 {
		t.Fatalf("process %+v", proc)
	}
}

func TestCopiedPacketTiming(t *testing.T) {
	digest := func(video, sub string) *packetDigest {
		d := newPacketDigest()
		d.add("frame=103")
		d.add("#tb 0: 1/1000")
		d.add("#tb 1: 1/1000")
		d.add(video)
		d.add(sub)
		return d
	}
	video := "0, 2458, 2510, 41, 100, 0x00000011"
	sub := "1, 500, 500, 3000, 9, 0x1a780396"
	src := digest(video, sub)
	if !src.matches(digest("0, 2510, 2510, 41, 20, 0x00000022", sub)) {
		t.Fatal("rejected re-encoded picture")
	}
	for _, row := range []string{"1, 521, 521, 3000, 9, 0x1a780396", "1, 500, 500, 3000, 9, 0x00000000", ""} {
		if src.matches(digest(video, row)) {
			t.Fatalf("accepted changed or missing subtitle: %q", row)
		}
	}
	if src.matches(digest("0, 2458, 2500, 41, 100, 0x00000011", sub)) {
		t.Fatal("accepted rounded picture timestamp")
	}
}

func TestMatroskaStatistics(t *testing.T) {
	src := mustInfo(t, []byte(avcSource))
	src.Streams[0].Tags = map[string]string{"BPS": "12345", "NUMBER_OF_BYTES-eng": "1481400", "DURATION-eng": "00:16:00.000000000", "_STATISTICS_TAGS": "BPS", "title": "keep"}
	args := BuildArgs(Options{}, EncAVC, src, "video.mkv", "out")
	for key := range src.Streams[0].Tags {
		if has(args, "-metadata:s:v:0", key+"=") != (key != "title") {
			t.Errorf("wrong handling for %s", key)
		}
	}
	out := mustInfo(t, []byte(avcSource))
	out.Size = 100
	out.Streams[0].Tags = map[string]string{"DURATION": "00:16:00.000000000", "title": "keep"}
	if err := Verify(src, out, EncAVC); err != nil {
		t.Fatal(err)
	}
	out.Streams[0].Tags["BPS"] = "12345"
	if err := Verify(src, out, EncAVC); err == nil {
		t.Fatal("accepted stale bitrate")
	}
	delete(out.Streams[0].Tags, "BPS")
	delete(out.Streams[0].Tags, "title")
	if err := Verify(src, out, EncAVC); err == nil {
		t.Fatal("lost track title")
	}
}

func TestPlaybackDuringDetection(t *testing.T) {
	r := &trialRunner{success: true}
	m := New(r, testTools, t.TempDir())
	m.SetOptions(Options{Enabled: true, Mode: "h264"})
	r.onAttempt = func(context.Context) { m.Submit(Item{Path: "arrived.mkv"}) }
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	m.Playback = func(context.Context) (bool, error) {
		st := m.Status()
		if st.Available {
			cancel()
			if st.Counts.Queued != 1 {
				t.Errorf("import started before checking playback: %+v", st)
			}
			return true, nil
		}
		return false, nil
	}
	m.Loop(ctx)
	if st := m.Status(); !st.Held || st.Counts.Queued != 1 {
		t.Fatalf("expected playback hold: %+v", st)
	}
}

func TestHoldDuringDetection(t *testing.T) {
	for _, hold := range []string{"pause", "schedule", "disable"} {
		t.Run(hold, func(t *testing.T) {
			r := &trialRunner{success: true}
			m := New(r, testTools, t.TempDir())
			opts := Options{Enabled: true, Mode: "auto"}
			m.SetOptions(opts)
			r.onAttempt = func(ctx context.Context) {
				switch hold {
				case "pause":
					m.SetPaused(true)
				case "schedule":
					n := m.now()
					minute := n.Hour()*60 + n.Minute()
					closed := opts
					closed.Schedule = []Window{{From: (minute + 2) % 1440, To: (minute + 3) % 1440}}
					m.SetOptions(closed)
				case "disable":
					m.SetOptions(Options{Mode: "auto"})
				}
				if ctx.Err() == nil {
					t.Error("trial still running")
				}
			}
			m.Detect(t.Context())
			if st := m.Status(); st.Available || st.Error != "" || len(r.attempts) != 1 {
				t.Fatalf("unexpected detection %+v attempts %v", st, r.attempts)
			}
			r.onAttempt = nil
			m.SetPaused(false)
			m.SetOptions(opts)
			m.Detect(t.Context())
			if !m.Status().Available {
				t.Fatal("trial did not retry")
			}
		})
	}
}

func TestHardwareWaitsForNativeSeed(t *testing.T) {
	r := &hardwareRunner{sampleSize: 40}
	r.proc = &fakeProc{}
	r.outSize = 400
	r.outProbe = []byte(strings.NewReplacer("h264", "hevc", "High", "Main").Replace(avcSource))
	m, j, path := setup(t, &r.fakeRunner, 1000, []byte(avcSource))
	if err := os.Link(path, path+".seed"); err != nil {
		t.Skip(err)
	}
	j.TitleID = 0
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	checks := 0
	run := func() {
		m.run = r
		m.NativeHardlink = func(p string) bool { checks++; return p == path }
		m.SetOptions(Options{Enabled: true, Mode: "hevc"})
		m.enc = EncHEVC
		m.startReady(t.Context())
		m.workers.Wait()
	}
	run()
	m.checkSources(t.Context(), 0)
	run()
	if checks != 1 || j.State != Queued || m.Status().Jobs[0].Message != seedWait || r.full != 0 {
		t.Fatalf("seed was not deferred: checks=%d job=%+v", checks, j)
	}
	m = New(r, testTools, filepath.Dir(m.path))
	other := filepath.Join(filepath.Dir(path), "other.mkv")
	if err := os.WriteFile(other, make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	r.probes[other] = []byte(avcSource)
	m.SetOptions(Options{Enabled: true, Mode: "hevc"})
	m.Submit(Item{Path: other})
	run()
	run()
	if st := m.Status(); st.Counts.Queued != 1 || st.Counts.Done != 1 || checks != 2 {
		t.Fatalf("waiting seed blocked another job after restart: %+v", st)
	}
	m.SetPaused(true)
	if err := os.Remove(path + ".seed"); err != nil {
		t.Fatal(err)
	}
	m.checkSources(t.Context(), 0)
	run()
	if st := m.Summary(); !st.Paused || st.Counts.Queued != 1 || st.Jobs[0].Message != "" || r.full != 1 {
		t.Fatalf("seed cleanup did not respect pause: %+v", st)
	}
	m.SetPaused(false)
	run()
	if st := m.Status(); st.Counts.Done != 2 || st.Counts.Queued != 0 || r.full != 2 || size(t, path) != 400 {
		t.Fatalf("released seed did not convert once: %+v", st)
	}
}
