package transcode

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/verify"
)

func frameRate(s string) float64 {
	num, den, _ := strings.Cut(s, "/")
	n, errN := strconv.Atoi(num)
	d, errD := strconv.Atoi(den)
	if errN != nil || errD != nil || n <= 0 || d <= 0 {
		return 0
	}
	return float64(n) / float64(d)
}

func trackBytes(track verify.Stream, duration float64) float64 {
	if n, err := strconv.ParseInt(track.Tag("NUMBER_OF_BYTES"), 10, 64); err == nil && n > 0 {
		return float64(n)
	}
	for _, rate := range []string{track.BitRate, track.Tag("BPS")} {
		if n, err := strconv.ParseInt(rate, 10, 64); err == nil && n > 0 {
			return float64(n) * duration / 8
		}
	}
	return 0
}

type sample struct {
	start  float64
	video  int64
	copied map[int]int64
}

// Measure four seconds starting at the keyframe ffprobe actually reached.
// The relative limit bounds even a seek that lands far too early. A fifth
// second lets reordered pictures arrive before the cutoff.
func (m *Manager) samplePackets(ctx context.Context, path string, seek, video int, fps float64) (sample, error) {
	out, err := m.run.Output(ctx, m.tools.FFprobe, "-v", "error", "-read_intervals", fmt.Sprintf("%d%%+5", seek),
		"-show_entries", "packet=stream_index,pts_time,size,flags", "-of", "json", path)
	if err != nil {
		return sample{}, err
	}
	type packet struct {
		Stream int      `json:"stream_index"`
		PTS    *float64 `json:"pts_time,string"`
		Size   int64    `json:"size,string"`
		Flags  string   `json:"flags"`
	}
	var data struct {
		Packets []packet `json:"packets"`
	}
	if err := json.Unmarshal(out, &data); err != nil {
		return sample{}, fmt.Errorf("cannot read sample packets: %w", err)
	}
	var s sample
	first := slices.IndexFunc(data.Packets, func(p packet) bool { return p.Stream == video })
	if first < 0 || data.Packets[first].PTS == nil || !strings.HasPrefix(data.Packets[first].Flags, "K") {
		return s, fmt.Errorf("no video keyframe near %ds", seek)
	}
	s.start = *data.Packets[first].PTS
	if s.start < 0 || math.Abs(float64(seek)-s.start) > 12 {
		return s, fmt.Errorf("seek to %ds landed at %.3fs", seek, s.start)
	}
	s.copied = make(map[int]int64)
	var times []float64
	for _, p := range data.Packets {
		if p.PTS == nil || p.Size <= 0 {
			return s, fmt.Errorf("missing sample packet time or size")
		}
		if *p.PTS < s.start || *p.PTS >= s.start+4-1e-6 {
			continue
		}
		if p.Stream == video {
			times = append(times, *p.PTS)
			s.video += p.Size
		} else {
			s.copied[p.Stream] += p.Size
		}
	}
	if len(times) != int(math.Round(fps*4)) {
		return s, fmt.Errorf("incomplete video sample at %.3fs (%d frames)", s.start, len(times))
	}
	slices.Sort(times)
	for i, pts := range times {
		if math.Abs(pts-s.start-float64(i)/fps) > .002 {
			return s, fmt.Errorf("irregular sample timing at %.3fs", s.start)
		}
	}
	return s, nil
}

// forecast returns the estimated whole-file percentage saved. Only video
// shrinks. Project copied bytes from the same windows before applying the
// sampled video ratio, so many audio tracks cannot make a file look promising.
func (m *Manager) forecast(ctx context.Context, src Info, path string, args []string, minimum float64, run func(context.Context, []string) error) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	v, _ := src.Video()
	fps, duration := frameRate(v.AvgFrameRate), src.Duration()
	if fps < 1 || fps > 120 || src.Size <= 0 || duration <= 0 || math.IsInf(duration, 0) {
		return 0, fmt.Errorf("unknown video frame rate, file size or duration")
	}
	eligible := func(videoBytes, sampledBytesPerSecond float64) error {
		share := 100 * videoBytes / float64(src.Size)
		if share <= minimum {
			return fmt.Errorf("video accounts for only %.1f%% of the file (need %.0f%% savings)", share, minimum)
		}
		// Limit the early cutoff to the measured 1080p24 reference rate.
		// Higher frame rates and resolutions need not scale linearly.
		pixels := min(float64(v.Width)*float64(v.Height), 1920*1080) * min(fps, 24)
		rate := min(videoBytes/duration, sampledBytesPerSecond) * 8
		if rate <= .07*pixels {
			return fmt.Errorf("already compact AVC (%.2f Mbit/s of video)", rate/1e6)
		}
		return nil
	}
	declared := trackBytes(v, duration)
	if declared > 0 {
		if err := eligible(declared, declared/duration); err != nil {
			return 0, err
		}
	}
	var before, after int64
	var samples []sample
	for _, pos := range []float64{.125, .5, .8125} {
		s, err := m.samplePackets(ctx, path, int(duration*pos), v.Index, fps)
		if err != nil {
			return 0, err
		}
		samples = append(samples, s)
		before += s.video
	}
	seconds := 4 * float64(len(samples))
	videoBytes := float64(src.Size)
	unknown := false
	for _, track := range src.Streams {
		if track.Index == v.Index {
			continue
		}
		var copied int64
		for _, s := range samples {
			if track.CodecType == "audio" && s.copied[track.Index] == 0 {
				return 0, fmt.Errorf("no sampled audio for track %d at %.3fs", track.Index, s.start)
			}
			copied += s.copied[track.Index]
		}
		known := trackBytes(track, duration)
		videoBytes -= max(known, float64(copied)*duration/seconds)
		if copied == 0 && known == 0 && declared == 0 {
			// Sparse subtitles can fall entirely outside the windows.
			// Do not credit all unaccounted bytes to video.
			unknown = true
		}
	}
	if declared > 0 {
		videoBytes = min(videoBytes, declared)
	} else if unknown {
		videoBytes = min(videoBytes, float64(before)*duration/seconds)
	}
	if videoBytes <= 0 {
		return 0, fmt.Errorf("cannot estimate the video share of the file")
	}
	if err := eligible(videoBytes, float64(before)/seconds); err != nil {
		return 0, err
	}
	// FFmpeg must rebase a seek to zero for the four-second output limit.
	short := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "-copyts" })
	for _, s := range samples {
		at := strconv.FormatFloat(s.start, 'f', 6, 64)
		a := slices.Insert(slices.Clone(short), slices.Index(short, "-i"), "-ss", at, "-seek_timestamp", "1")
		a = slices.Insert(a, len(a)-1, "-t", "4", "-an", "-sn")
		if err := run(ctx, a); err != nil {
			return 0, fmt.Errorf("cannot encode sample at %ss: %w", at, err)
		}
		out, err := m.samplePackets(ctx, a[len(a)-1], 0, 0, fps)
		if err != nil {
			return 0, fmt.Errorf("cannot measure encoded sample at %ss: %w", at, err)
		}
		if out.video > s.video {
			return 0, fmt.Errorf("video grew in the sample at %ss", at)
		}
		after += out.video
	}
	return savedPercent(before, after) * videoBytes / float64(src.Size), nil
}
