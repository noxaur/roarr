package transcode

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"github.com/noxaur/roarr/internal/verify"
)

// Info is a probed file with its size on disk.
type Info struct {
	*verify.Probe
	Size int64
	mdta bool
}

// MainVideo returns the real video streams.
func (i Info) MainVideo() []verify.Stream {
	var out []verify.Stream
	for _, s := range i.Streams {
		if s.IsPicture() {
			out = append(out, s)
		}
	}
	return out
}

// Probe runs ffprobe on a file.
func Probe(ctx context.Context, r Runner, ffprobe, path string) (Info, error) {
	p, err := verify.RunProbe(ctx, r, ffprobe, path)
	if err != nil {
		return Info{}, fmt.Errorf("ffprobe: %w", err)
	}
	return Info{Probe: p, mdta: containerFor(path) == "mp4" && usesMDTA(path)}, nil
}

// ffprobe reports the same tag names for iTunes and keyed MP4 metadata.
// Read just the box headers on the path to the metadata handler, skipping
// the media payload even when it precedes the movie header.
func usesMDTA(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return false
	}
	var pos int64
	var buf [8]byte
	for _, want := range []string{"moov", "udta", "meta", "hdlr"} {
		for {
			if end-pos < 8 {
				return false
			}
			if _, err := f.ReadAt(buf[:], pos); err != nil {
				return false
			}
			match := string(buf[4:]) == want
			size, header := int64(binary.BigEndian.Uint32(buf[:])), int64(8)
			switch size {
			case 0:
				size = end - pos
			case 1:
				if _, err := f.ReadAt(buf[:], pos+8); err != nil {
					return false
				}
				size, header = int64(binary.BigEndian.Uint64(buf[:])), 16
			}
			if size < header || size > end-pos {
				return false
			}
			if match {
				end = pos + size
				pos += header
				if want == "meta" {
					pos += 4 // version and flags
				}
				break
			}
			pos += size
		}
	}
	if end-pos < 12 {
		return false
	}
	_, err = f.ReadAt(buf[:4], pos+8)
	return err == nil && string(buf[:4]) == "mdta"
}
