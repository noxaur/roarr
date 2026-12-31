package transcode

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (o Options) hardware() bool { return o.Mode != "" && o.Mode != "software" }

func (o Options) concurrency() int {
	if o.hardware() {
		return 1
	}
	return max(1, o.Concurrency)
}

// Trial the same AVC decoder, hardware frames, profile and encoder options
// that a job will use. Listing an encoder doesn't establish device access.
func (m *Manager) detectHardware(ctx context.Context, opts Options) (string, error) {
	encoders := []string{EncNVENC, EncHEVC, EncAVC}
	switch opts.Mode {
	case "auto":
	case "hevc":
		encoders = encoders[1:]
	case "h264":
		encoders = encoders[2:]
	default:
		return "", errors.New("unknown TRANSCODE_MODE (use software, auto, hevc or h264)")
	}
	if m.tools.FFmpeg == "" || m.tools.FFprobe == "" {
		return "", errors.New("hardware conversion needs ffmpeg and ffprobe")
	}
	dir, err := os.MkdirTemp("", "roarr-trial-")
	if err != nil {
		return "", fmt.Errorf("cannot create hardware trial: %w", err)
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	run := func(args []string) error {
		return m.run.Run(ctx, opts.Nice, m.tools.FFmpeg, args, nil, nil)
	}
	src, dst := filepath.Join(dir, "input.mkv"), filepath.Join(dir, "output.mkv")
	if err := run([]string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24",
		"-frames:v", "12", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", src}); err != nil {
		return "", fmt.Errorf("cannot generate AVC trial (need FFmpeg with libx264): %w", err)
	}
	info, err := Probe(ctx, m.run, m.tools.FFprobe, src)
	if err != nil {
		return "", err
	}

	for _, enc := range encoders {
		err := run(BuildArgs(opts, enc, info, src, dst))
		if err == nil {
			var out Info
			out, err = Probe(ctx, m.run, m.tools.FFprobe, dst)
			if err == nil {
				err = checkProfile(out, enc)
			}
		}
		if err == nil {
			err = run(decodeArgs(dst, 0))
		}
		if err == nil {
			return enc, nil
		}
		slog.Warn("transcode: hardware trial failed", "encoder", enc, "err", err)
	}
	return "", fmt.Errorf("No working hardware encoder (%s). Check the hardware image, GPU drivers and device permissions. See logs for details.", strings.Join(encoders, ", "))
}

func decodeArgs(path string, at float64) []string {
	return []string{"-nostdin", "-v", "error", "-xerror", "-abort_on", "empty_output", "-threads", "2",
		"-ss", strconv.FormatFloat(at, 'f', 3, 64), "-i", path, "-map", "0:v:0", "-frames:v", "1", "-f", "null", "-"}
}

func checkProfile(info Info, enc string) error {
	v, ok := info.Video()
	if !ok {
		return errors.New("missing output video")
	}
	codec, profile, pix := "av1", "Main", "yuv420p10le"
	switch enc {
	case EncHEVC:
		codec, pix = "hevc", "yuv420p"
	case EncAVC:
		codec, profile, pix = "h264", "High", "yuv420p"
	}
	if v.CodecName != codec || v.Profile != profile || v.PixFmt != pix {
		return fmt.Errorf("expected %s %s %s, got %s %s %s", codec, profile, pix, v.CodecName, v.Profile, v.PixFmt)
	}
	return nil
}

// No session details leave the Jellyfin client. A configured server that
// cannot report playback is a hold, so the next poll can release it.
func (m *Manager) checkPlayback(ctx context.Context) {
	if m.Playback == nil {
		return
	}
	m.mu.Lock()
	check := false
	if m.opts.hardware() && m.opts.Enabled {
		for _, j := range m.jobs {
			if j.State == Running || j.State == Queued {
				check = true
				break
			}
		}
	}
	m.mu.Unlock()
	reason := ""
	if check {
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if busy, err := m.Playback(ctx); err != nil {
			reason = "Cannot check Jellyfin playback. Check the server and API key."
		} else if busy {
			reason = "Waiting for Jellyfin playback to finish"
		}
	}
	m.mu.Lock()
	if m.opts.hardware() {
		m.playbackHold = reason
	}
	m.mu.Unlock()
}
