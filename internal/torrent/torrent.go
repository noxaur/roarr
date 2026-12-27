// Package torrent reads the IDs qBittorrent uses to track a .torrent file.
package torrent

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
)

var errBad = errors.New("malformed torrent")

// IDs returns the v1 and/or truncated BEP 52 identifiers. A hybrid can
// be listed under either ID depending on qBittorrent's libtorrent build.
func IDs(b []byte) ([]string, error) {
	if len(b) == 0 || b[0] != 'd' {
		return nil, errBad
	}
	i := 1
	for i < len(b) && b[i] != 'e' {
		key, next, err := readString(b, i)
		if err != nil {
			return nil, err
		}
		end, err := skip(b, next, 0)
		if err != nil {
			return nil, err
		}
		if key == "info" {
			if b[next] != 'd' {
				return nil, errBad
			}
			var v2, pieces bool
			for pos := next + 1; pos < end-1; {
				field, value, err := readString(b, pos)
				if err != nil {
					return nil, err
				}
				pos, err = skip(b, value, 1)
				if err != nil {
					return nil, err
				}
				switch field {
				case "meta version":
					v2 = string(b[value:pos]) == "i2e"
				case "pieces":
					pieces = true
				}
			}
			var ids []string
			if !v2 || pieces {
				sum := sha1.Sum(b[next:end])
				ids = append(ids, hex.EncodeToString(sum[:]))
			}
			if v2 {
				sum := sha256.Sum256(b[next:end])
				ids = append(ids, hex.EncodeToString(sum[:20]))
			}
			return ids, nil
		}
		i = end
	}
	return nil, errors.New("torrent has no info dictionary")
}

func readString(b []byte, i int) (string, int, error) {
	j := i
	for j < len(b) && b[j] != ':' {
		if b[j] < '0' || b[j] > '9' {
			return "", 0, errBad
		}
		j++
	}
	if j >= len(b) {
		return "", 0, errBad
	}
	n, err := strconv.Atoi(string(b[i:j]))
	if err != nil || n < 0 || n > len(b)-j-1 { // j+1+n overflows for a huge n
		return "", 0, errBad
	}
	return string(b[j+1 : j+1+n]), j + 1 + n, nil
}

// maxDepth bounds nesting: real torrents nest a few levels, and a crafted
// file of nothing but "l" would otherwise recurse once per byte.
const maxDepth = 64

// skip returns the index just past the bencoded value starting at i.
func skip(b []byte, i, depth int) (int, error) {
	if i >= len(b) || depth > maxDepth {
		return 0, errBad
	}
	switch c := b[i]; {
	case c == 'i':
		for j := i + 1; j < len(b); j++ {
			if b[j] == 'e' {
				return j + 1, nil
			}
		}
		return 0, errBad
	case c == 'l' || c == 'd':
		j := i + 1
		for j < len(b) && b[j] != 'e' {
			var err error
			j, err = skip(b, j, depth+1)
			if err != nil {
				return 0, err
			}
		}
		if j >= len(b) {
			return 0, errBad
		}
		return j + 1, nil
	case c >= '0' && c <= '9':
		_, next, err := readString(b, i)
		return next, err
	}
	return 0, errBad
}
