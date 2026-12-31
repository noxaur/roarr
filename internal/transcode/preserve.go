package transcode

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

func skipHardware(src Info, path string) string {
	if containerFor(path) != "matroska" || !strings.Contains(src.Format.FormatName, "matroska") {
		return "hardware conversion supports Matroska (.mkv) only"
	}
	if len(src.Kind("video")) != 1 {
		return "hardware conversion requires one picture and no cover art"
	}
	v, ok := src.Video()
	if !ok || v.CodecName != "h264" || !slices.Contains([]string{"Baseline", "Constrained Baseline", "Main", "High"}, v.Profile) {
		return "only standard AVC (H.264) profiles qualify for hardware conversion"
	}
	if v.Width <= 0 || v.Height <= 0 || v.FieldOrder != "progressive" || v.PixFmt != "yuv420p" ||
		(v.BitsPerRawSample != "" && v.BitsPerRawSample != "8") {
		return "hardware conversion needs progressive 8-bit 4:2:0 video"
	}
	// Ordinary SDR AVC often leaves the Rec. 709 / limited range flags unset.
	for _, c := range []string{v.ColorSpace, v.ColorPrimaries, v.ColorTransfer} {
		switch c {
		case "", "unknown", "bt709", "smpte170m", "bt470bg":
		default:
			return "HDR or unsupported colour signalling, original kept"
		}
	}
	if len(v.SideData) != 0 || v.Is("multilayer") || v.Is("still_image") || v.Tag("alpha_mode") != "" || v.Tag("stereo_mode") != "" {
		return "cannot preserve video side data, orientation or special format"
	}
	for _, s := range src.Streams {
		if !s.IsPicture() && s.CodecType != "audio" && s.CodecType != "subtitle" {
			return "cannot verify attachments, data or other extra tracks"
		}
	}
	if src.Duration() < 15*60 {
		return "too short to justify hardware sampling (under 15 minutes)"
	}
	return ""
}

func verifyHardware(src, out Info, enc string) error {
	if err := checkProfile(out, enc); err != nil {
		return err
	}
	if len(src.Streams) != len(out.Streams) || out.Format.FormatName != src.Format.FormatName || math.Abs(src.Duration()-out.Duration()) > .05 {
		return errors.New("container, duration or stream count changed")
	}
	if err := preservedTags(src.Format.Tags, out.Format.Tags, false); err != nil {
		return err
	}
	for i, a := range src.Streams {
		b := out.Streams[i]
		if a.CodecType != b.CodecType || !maps.Equal(a.Disposition, b.Disposition) {
			return fmt.Errorf("track %d type or flags changed", i)
		}
		if err := preservedTags(a.Tags, b.Tags, true); err != nil {
			return fmt.Errorf("track %d: %w", i, err)
		}
		if !a.IsPicture() {
			if a.CodecName != b.CodecName || a.Channels != b.Channels || a.ChannelLayout != b.ChannelLayout || a.SampleRate != b.SampleRate {
				return fmt.Errorf("copied track %d changed", i)
			}
			continue
		}
		for key := range b.Tags {
			if trackStatistic(key) && !strings.EqualFold(key, "duration") {
				return fmt.Errorf("unexpected video statistics tag %s", key)
			}
		}
		if a.Width != b.Width || a.Height != b.Height || a.FieldOrder != b.FieldOrder ||
			normalized(a.SAR, "1:1") != normalized(b.SAR, "1:1") ||
			normalized(a.ColorRange, "tv") != normalized(b.ColorRange, "tv") ||
			normalized(a.ChromaLocation, "left") != normalized(b.ChromaLocation, "left") ||
			a.ColorSpace != b.ColorSpace || a.ColorPrimaries != b.ColorPrimaries || a.ColorTransfer != b.ColorTransfer {
			return errors.New("picture dimensions, aspect, scan or colour changed")
		}
		if a.StartTime == "" || a.StartTime != b.StartTime || a.AvgFrameRate != b.AvgFrameRate {
			return errors.New("video timing changed")
		}
		// Matroska can round the last frame's end by one millisecond
		// even when every presentation timestamp is identical.
		if a.Tag("DURATION") != "" {
			before, after := a.TaggedDuration(), b.TaggedDuration()
			if !(before > 0 && after > 0 && math.Abs(before-after) <= .001001) {
				return errors.New("video duration changed")
			}
		}
	}
	for i, ch := range src.Chapters {
		type chapter struct {
			Start string            `json:"start_time"`
			End   string            `json:"end_time"`
			Tags  map[string]string `json:"tags"`
		}
		var a, b chapter
		if json.Unmarshal(ch, &a) != nil || json.Unmarshal(out.Chapters[i], &b) != nil ||
			a.Start == "" || a.End == "" || a.Start != b.Start || a.End != b.End || !maps.Equal(a.Tags, b.Tags) {
			return fmt.Errorf("chapter %d timing or tags changed", i+1)
		}
	}
	return nil
}

func normalized(value, fallback string) string {
	if value == "" || value == "unknown" {
		return fallback
	}
	return value
}

// mkvmerge statistics describe the old bitstream. FFmpeg versions differ
// on whether they copy or discard them. The muxer writes a fresh DURATION.
func trackStatistic(key string) bool {
	name, lang, localized := strings.Cut(strings.ToUpper(key), "-")
	if localized && len(lang) != 3 {
		return false
	}
	switch name {
	case "BPS", "NUMBER_OF_BYTES", "NUMBER_OF_FRAMES", "DURATION",
		"_STATISTICS_WRITING_APP", "_STATISTICS_WRITING_DATE_UTC", "_STATISTICS_TAGS":
		return true
	}
	return false
}

func preservedTags(before, after map[string]string, stream bool) error {
	for key, value := range before {
		if strings.EqualFold(key, "encoder") || (stream && trackStatistic(key)) {
			continue
		}
		if got, ok := after[key]; !ok || got != value {
			return fmt.Errorf("metadata changed: %s", key)
		}
	}
	return nil
}

// framecrc includes the copied packet data checksum, timestamps, duration,
// codec and extradata. Tee it out during the encode so we never reread the
// source. Only a result worth installing gets a second pass (no decoding).
var packetArgs = []string{"-map", "0:v:0", "-map", "0:a?", "-map", "0:s?", "-c", "copy", "-f", "framecrc", "pipe:1"}

type packetDigest struct {
	hash.Hash
	packets  int
	video    []int64
	timeBase string
	invalid  bool
}

func newPacketDigest() *packetDigest { return &packetDigest{Hash: sha256.New()} }

func (d *packetDigest) add(line string) bool {
	// Progress shares the pipe and always starts with a letter.
	if len(line) == 0 || (line[0] != '#' && (line[0] < '0' || line[0] > '9')) {
		return false
	}
	// Video is always stream zero in this output. Encoders reorder
	// packets differently, so compare picture times in presentation order.
	switch {
	case strings.HasPrefix(line, "#tb 0:"):
		d.timeBase = line
		return true
	case line[0] == '#' && strings.Contains(line, " 0:"):
		return true
	case strings.HasPrefix(line, "0,"):
		fields := strings.SplitN(line, ",", 4)
		if len(fields) < 4 {
			d.invalid = true
			return true
		}
		pts, err := strconv.ParseInt(strings.TrimSpace(fields[2]), 10, 64)
		if err != nil {
			d.invalid = true
		}
		d.video = append(d.video, pts)
		return true
	case line[0] != '#':
		d.packets++
	}
	d.Write([]byte(line))
	return true
}

func (d *packetDigest) matches(other *packetDigest) bool {
	slices.Sort(d.video)
	slices.Sort(other.video)
	return !d.invalid && !other.invalid && len(d.video) > 0 && d.timeBase != "" && d.timeBase == other.timeBase &&
		slices.Equal(d.video, other.video) && d.packets == other.packets && bytes.Equal(d.Sum(nil), other.Sum(nil))
}
