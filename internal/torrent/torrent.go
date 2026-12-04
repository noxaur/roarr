// Package torrent reads the one thing roarr needs from a .torrent file: its
// v1 (SHA-1) info-hash, to track the download in qBittorrent.
package torrent

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"strconv"
)

var errBad = errors.New("malformed torrent")

// InfoHash returns the lowercase hex v1 info-hash of a .torrent file.
func InfoHash(b []byte) (string, error) {
	if len(b) == 0 || b[0] != 'd' {
		return "", errBad
	}
	i := 1
	for i < len(b) && b[i] != 'e' {
		key, next, err := readString(b, i)
		if err != nil {
			return "", err
		}
		end, err := skip(b, next, 0)
		if err != nil {
			return "", err
		}
		if key == "info" {
			sum := sha1.Sum(b[next:end])
			return hex.EncodeToString(sum[:]), nil
		}
		i = end
	}
	return "", errors.New("torrent has no info dictionary")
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
