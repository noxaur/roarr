package verify

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/noxaur/roarr/internal/extract"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// File is one file of a download.
type File struct {
	Name string `json:"name"` // relative to the download, "/"-separated
	Path string `json:"path"` // where roarr can open it ("" when not visible)
	Size int64  `json:"size"`
}

var (
	videoExts = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".ts": true, ".m2ts": true, ".wmv": true, ".mov": true, ".webm": true, ".mpg": true, ".mpeg": true, ".ogv": true, ".flv": true}
	// Nothing in a TV or movie release needs to run.
	dangerExts = map[string]bool{".exe": true, ".scr": true, ".lnk": true, ".bat": true, ".cmd": true, ".pif": true, ".msi": true, ".vbs": true, ".vbe": true, ".js": true, ".jse": true, ".wsf": true, ".wsh": true, ".ps1": true, ".jar": true, ".hta": true, ".cpl": true, ".dll": true, ".apk": true, ".dmg": true, ".sh": true}
	discExts   = map[string]bool{".iso": true, ".img": true, ".bin": true}
	// split archives that extract does not name: .001, .002 ...
	splitArchive = regexp.MustCompile(`(?i)\.\d{3}$`)
	sampleWord   = regexp.MustCompile(`(?i)(^|[^a-z])sample([^a-z]|$)`)
	trailerEnd   = regexp.MustCompile(`(?i)(^|[^a-z])(trailer|teaser|promo)\d?$`)
	extraDirs    = map[string]bool{"sample": true, "samples": true, "trailer": true, "trailers": true, "extras": true, "featurettes": true, "behind the scenes": true, "deleted scenes": true, "interviews": true, "shorts": true}
)

// IsExtra reports a sample, trailer or bonus file: by a "sample" word in its
// name, a name ending in "trailer", or an extras folder. Titles such as
// "Trailer Park Boys" are not extras.
func IsExtra(name string) bool {
	parts := strings.Split(name, "/")
	for _, d := range parts[:len(parts)-1] {
		if extraDirs[strings.ToLower(d)] {
			return true
		}
	}
	base := parts[len(parts)-1]
	base = strings.TrimSuffix(base, path.Ext(base))
	// After an episode number a trailing marker can be the episode's title.
	return sampleWord.MatchString(base) || trailerEnd.MatchString(base) && len(release.Parse(base).Episodes) == 0
}

func IsVideo(name string) bool {
	return videoExts[strings.ToLower(path.Ext(name))]
}

func IsExecutable(name string) bool {
	// Old RARBG releases include a harmless marker.
	return dangerExts[strings.ToLower(path.Ext(name))] && !strings.EqualFold(path.Base(name), "RARBG_DO_NOT_MIRROR.exe")
}

// CheckPayload judges the file list of a download and returns the video
// files worth probing (no samples or trailers).
func CheckPayload(files []File) (Check, []File) {
	var videos []File
	var danger, archives, discs, extras []string
	for _, f := range files {
		name := strings.TrimSuffix(f.Name, ".!qB")
		switch {
		case IsExecutable(name):
			danger = append(danger, path.Base(name))
		case IsVideo(name):
			if IsExtra(name) {
				extras = append(extras, path.Base(f.Name))
			} else {
				videos = append(videos, f)
			}
		case extract.IsArchive(name) || extract.IsVolume(name) || splitArchive.MatchString(name):
			archives = append(archives, path.Base(name))
		case discExts[strings.ToLower(path.Ext(name))]:
			discs = append(discs, path.Base(name))
		}
	}
	c := Check{Name: "payload", Level: Pass}
	switch {
	case len(danger) > 0:
		c.Level, c.Reason = Fail, "contains executable files ("+list(danger)+"); real releases never do"
	case len(videos) == 0 && len(extras) > 0:
		c.Level, c.Reason = Fail, "only a sample or trailer, no full video ("+list(extras)+")"
	case len(videos) == 0 && len(archives) > 0:
		c.Level, c.Reason = Fail, "only archives, no video file ("+list(archives)+")"
	case len(videos) == 0 && len(discs) > 0:
		c.Level, c.Reason = Warn, "a disc image, not a video file ("+list(discs)+"); Sonarr/Radarr cannot import it"
	case len(videos) == 0:
		c.Level, c.Reason = Fail, "no video file in the download"
	default:
		c.Reason = fmt.Sprintf("%d video file(s)", len(videos))
		if len(extras) > 0 {
			c.Reason += fmt.Sprintf(", %d sample/extra ignored", len(extras))
		}
	}
	// A "video" much smaller than its siblings is a sample even when the
	// name does not say so; keep only files within 1/20 of the largest.
	var biggest int64
	for _, v := range videos {
		biggest = max(biggest, v.Size)
	}
	kept := videos[:0:0]
	for _, v := range videos {
		if biggest == 0 || v.Size*20 >= biggest {
			kept = append(kept, v)
		}
	}
	return c, kept
}

// PickPrimary chooses the file to examine closely: the first episode of a
// pack (lowest season, then episode; specials last), or the largest file
// for a movie.
func PickPrimary(videos []File, kind media.Kind) (File, bool) {
	if len(videos) == 0 {
		return File{}, false
	}
	if len(videos) == 1 {
		return videos[0], true
	}
	if kind == media.Movie {
		return slices.MaxFunc(videos, func(a, b File) int { return cmp.Compare(a.Size, b.Size) }), true
	}
	type key struct{ s, e int }
	keyOf := func(f File) key {
		info := release.Parse(path.Base(f.Name))
		k := key{1 << 20, 1 << 20}
		if len(info.Seasons) > 0 && len(info.Episodes) > 0 {
			k = key{info.Seasons[0], info.Episodes[0]}
			if k.s == 0 {
				k.s = 1 << 19 // specials after regular seasons
			}
		} else if len(info.Absolute) > 0 {
			k = key{1, info.Absolute[0]}
		}
		return k
	}
	best := videos[0]
	bestKey := keyOf(best)
	for _, f := range videos[1:] {
		k := keyOf(f)
		if cmp.Or(cmp.Compare(k.s, bestKey.s), cmp.Compare(k.e, bestKey.e), strings.Compare(f.Name, best.Name)) < 0 {
			best, bestKey = f, k
		}
	}
	return best, true
}

func list(xs []string) string {
	if len(xs) > 3 {
		return strings.Join(xs[:3], ", ") + fmt.Sprintf(" and %d more", len(xs)-3)
	}
	return strings.Join(xs, ", ")
}
