package transcode

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// Encoder names as ffmpeg knows them.
const (
	EncNVENC = "av1_nvenc"
	EncHEVC  = "hevc_vaapi"
	EncAVC   = "h264_vaapi"
	EncSVT   = "libsvtav1"
	EncAOM   = "libaom-av1"
)

// Options is the converter's tuning.
type Options struct {
	Enabled      bool
	Mode         string
	Concurrency  int
	Nice         int
	CRF          int // 0 = automatic from the resolution
	Preset       int
	FilmGrain    int      // 0 = off
	MinSavings   int      // percent
	Schedule     []Window // when conversion may run; empty = any time
	LibraryRoots []string // possible mount points, in local paths
}

// AutoCRF picks a quality level for a picture size. SVT-AV1's CRF scale is
// 0-63 (lower is better); about 30 suits 1080p. The height is taken from the
// width as well, so cropped 2.39:1 "1080p" (1920x800) counts as 1080p.
func AutoCRF(width, height int) int {
	h := max(height, width*9/16)
	switch {
	case h <= 0:
		return 30
	case h <= 480:
		return 26
	case h <= 720:
		return 28
	case h <= 1080:
		return 30
	case h <= 1440:
		return 32
	default:
		return 34
	}
}

// containerFor returns the ffmpeg muxer for a file name, or "" when roarr
// does not convert that container.
func containerFor(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mkv":
		return "matroska"
	case ".mp4", ".m4v":
		return "mp4"
	}
	return ""
}

// BuildArgs uses the same decoder, encoder and muxer for trials and full jobs.
func BuildArgs(opts Options, enc string, info Info, in, out string) []string {
	mux := containerFor(in)
	args := []string{"-hide_banner", "-nostdin", "-y", "-loglevel", "error", "-nostats", "-progress", "pipe:1"}
	switch enc {
	case EncNVENC:
		args = append(args, "-xerror", "-copyts", "-hwaccel", "cuda", "-hwaccel_output_format", "cuda")
	case EncHEVC, EncAVC:
		args = append(args, "-xerror", "-copyts", "-hwaccel", "vaapi", "-hwaccel_device", "/dev/dri/renderD128", "-hwaccel_output_format", "vaapi")
	}
	args = append(args, "-i", in)
	if mux == "mp4" {
		// MP4 cannot hold attachments, data tracks or most subtitle formats.
		args = append(args, "-map", "0:v", "-map", "0:a?", "-map", "0:s?", "-c", "copy", "-c:s", "mov_text")
	} else {
		args = append(args, "-map", "0", "-c", "copy")
	}
	args = append(args, "-map_chapters", "0", "-map_metadata", "0")
	if enc == EncNVENC || enc == EncHEVC || enc == EncAVC {
		args = append(args, "-avoid_negative_ts", "disabled", "-fps_mode:v", "passthrough", "-enc_time_base:v", "demux")
		if v, ok := info.Video(); ok {
			for key := range v.Tags {
				if trackStatistic(key) {
					args = append(args, "-metadata:s:v:0", key+"=")
				}
			}
		}
	}

	cover := false
	ord := 0
	for _, s := range info.Streams {
		if s.CodecType != "video" {
			continue
		}
		i := strconv.Itoa(ord)
		ord++
		if !s.IsPicture() {
			cover = true
			continue
		}
		sp := ":v:" + i
		args = append(args, "-c"+sp, enc)
		if enc == EncAOM || enc == EncSVT {
			args = append(args, "-crf"+sp, strconv.Itoa(opts.crf(s.Width, s.Height)), "-pix_fmt"+sp, "yuv420p10le")
		}
		switch enc {
		case EncNVENC:
			args = append(args, "-highbitdepth", "1", "-preset", "p5", "-tune", "hq", "-rc", "vbr", "-b:v", "0", "-cq", "33", "-g", "240", "-bf", "3")
		case EncHEVC:
			args = append(args, "-rc_mode", "CQP", "-global_quality", "23", "-g", "240", "-bf", "3", "-compression_level", "7")
		case EncAVC:
			args = append(args, "-rc_mode", "CQP", "-global_quality", "24", "-g", "240", "-bf", "3", "-low_power", "1")
		case EncAOM:
			args = append(args, "-b"+sp, "0", "-cpu-used"+sp, strconv.Itoa(min(max(opts.Preset-2, 1), 8)), "-row-mt"+sp, "1")
			if opts.FilmGrain > 0 {
				args = append(args, "-aom-params"+sp, fmt.Sprintf("denoise-noise-level=%d", opts.FilmGrain*2))
			}
		case EncSVT:
			params := "tune=0:enable-qm=1"
			if opts.FilmGrain > 0 {
				params += fmt.Sprintf(":film-grain=%d:film-grain-denoise=0", opts.FilmGrain)
			}
			args = append(args, "-preset"+sp, strconv.Itoa(opts.Preset), "-svtav1-params"+sp, params)
		}
		// Keep HDR / wide-gamut signalling exactly as the source has it.
		for _, c := range [][2]string{
			{"color_primaries", s.ColorPrimaries}, {"color_trc", s.ColorTransfer},
			{"colorspace", s.ColorSpace}, {"color_range", s.ColorRange},
		} {
			if c[1] != "" && c[1] != "unknown" {
				args = append(args, "-"+c[0]+sp, c[1])
			}
		}
	}
	if mux == "mp4" {
		// FFmpeg's mdta writer keeps custom tags but drops attached covers.
		flags := "+faststart"
		if info.mdta && !cover {
			flags += "+use_metadata_tags"
		}
		args = append(args, "-movflags", flags)
	}
	return append(args, "-f", mux, out)
}

func (o Options) crf(width, height int) int {
	if o.CRF > 0 {
		return o.CRF
	}
	return AutoCRF(width, height)
}
