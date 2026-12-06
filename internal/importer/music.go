package importer

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/noxaur/roarr/internal/release"
)

// Album is one album of an artist (a MusicBrainz release group). Its files
// are recorded with Episodes = [ID], so the store's episode lookups find
// them.
type Album struct {
	ID     int    `json:"id"`
	MBID   string `json:"mbid"`
	Title  string `json:"title"`
	Year   int    `json:"year,omitempty"`
	Type   string `json:"type,omitempty"`   // Album, EP, Live, Compilation, ...
	Studio bool   `json:"studio,omitempty"` // not a compilation, live album, soundtrack or remix
}

var audioExts = map[string]bool{".flac": true, ".mp3": true, ".m4a": true, ".m4b": true, ".aac": true, ".ogg": true, ".oga": true, ".opus": true,
	".wav": true, ".ape": true, ".wv": true, ".aiff": true, ".aif": true, ".alac": true, ".dsf": true, ".dff": true, ".wma": true}

// albumExtras are files that belong in an album folder next to its tracks:
// cover art, lyrics and the cue sheet (which names the tracks as they are).
var albumExtras = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".lrc": true, ".cue": true}

// IsAudio reports whether name has an audio extension.
func IsAudio(name string) bool { return audioExts[strings.ToLower(path.Ext(name))] }

// Artist converts the title into the release package's matching model.
func (t Title) Artist() release.Artist {
	a := release.Artist{Names: append([]string{t.Title}, t.Aliases...)}
	for _, al := range t.Albums {
		a.Albums = append(a.Albums, release.Album{ID: al.ID, Title: al.Title, Year: al.Year, Studio: al.Studio})
	}
	return a
}

// Album returns the album with id.
func (t Title) Album(id int) (Album, bool) {
	for _, a := range t.Albums {
		if a.ID == id {
			return a, true
		}
	}
	return Album{}, false
}

// AlbumFolder is the folder of an album: "OK Computer (1997)".
func AlbumFolder(a Album) string { return TitleWithYear(a.Title, a.Year) }

// PlanMusic maps the files of a download to albums of the artist t. A file
// belongs to the album its nearest folder names ("Radiohead - OK Computer
// (1997)", "1997 - OK Computer", "OK Computer"), and keeps its path below
// that folder ("CD1/01 - Airbag.flac"). When no folder names an album and
// the release itself is one album, every file is that album's. Tracks keep
// their names: players read the tags, not the file name.
func PlanMusic(files []SourceFile, releaseTitle string, t Title) ([]Placement, []Skip) {
	artist := t.Artist()
	whole := artist.AlbumsOf(release.ParseMusic(releaseTitle))
	var out []Placement
	var skips []Skip
	for _, f := range files {
		rel := strings.TrimSuffix(f.Rel, ".!qB")
		ext := strings.ToLower(path.Ext(rel))
		if !audioExts[ext] && !albumExtras[ext] {
			continue
		}
		parts := strings.Split(rel, "/")
		id, within := 0, ""
		for i := len(parts) - 2; i >= 0 && id == 0; i-- {
			if id = albumOfFolder(artist, parts[i]); id != 0 {
				within = strings.Join(parts[i+1:], "/")
			}
		}
		if id == 0 && len(whole) == 1 {
			id, within = whole[0], strings.Join(parts[min(1, len(parts)-1):], "/")
		}
		if id == 0 {
			if audioExts[ext] {
				skips = append(skips, Skip{f, "matches no album of " + t.Title})
			}
			continue
		}
		out = append(out, Placement{Video: f, Episodes: []int{id}, Within: within})
	}
	// Art and lyrics travel with their album's tracks only.
	tracks := map[int]bool{}
	for _, p := range out {
		tracks[p.Episodes[0]] = tracks[p.Episodes[0]] || IsAudio(p.Video.Rel)
	}
	kept := out[:0]
	for _, p := range out {
		if tracks[p.Episodes[0]] {
			kept = append(kept, p)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Video.Rel < kept[j].Video.Rel })
	return kept, skips
}

// albumOfFolder is the album a folder name gives, 0 when none.
func albumOfFolder(a release.Artist, name string) int {
	m := release.ParseMusic(name)
	// "2001 - Weezer": the year before the album tells two self-titled
	// albums apart.
	if y, err := strconv.Atoi(m.Artist); err == nil && m.Year == 0 && m.Album != "" && y > 1900 && y < 2100 {
		m.Year = y
	}
	// A discography folder names no one album. In "Artist - Album" the
	// album is the album: the whole name would match a self-titled album
	// by its start. A folder with no "Artist - " part parses as an artist
	// ("OK Computer (1997)").
	var cands []string
	switch {
	case m.Discography:
		return 0
	case m.Album != "":
		cands = []string{m.Album}
	default:
		cands = []string{m.Artist, name}
	}
	for _, cand := range cands {
		if id := a.AlbumNamed(cand, m.Year); id != 0 {
			return id
		}
	}
	return 0
}

// musicDestination is where a placement of artist t goes:
// root/Artist/Album (Year)/<path below the album folder>.
func (im *Importer) musicDestination(t Title, p Placement) (string, bool) {
	if len(p.Episodes) != 1 || p.Within == "" {
		return "", false
	}
	al, ok := t.Album(p.Episodes[0])
	if !ok {
		return "", false
	}
	dest := filepath.Join(im.TitleFolder(t), AlbumFolder(al))
	for _, part := range strings.Split(p.Within, "/") {
		c := CleanName(part)
		if c == "" || c == "." || c == ".." {
			return "", false
		}
		dest = filepath.Join(dest, c)
	}
	return dest, true
}

// albumFiles lists the audio files in an album's folder and its disc
// folders: what is on disk for it, imported by roarr or not.
func (im *Importer) albumFiles(t Title, al Album) []string {
	dir := filepath.Join(im.TitleFolder(t), AlbumFolder(al))
	var out []string
	var walk func(string, int)
	walk = func(d string, depth int) {
		ents, err := os.ReadDir(d)
		if err != nil {
			return
		}
		for _, e := range ents {
			p := filepath.Join(d, e.Name())
			switch {
			case strings.HasPrefix(e.Name(), "."):
			case e.IsDir() && depth == 0:
				walk(p, 1)
			case e.Type().IsRegular() && IsAudio(e.Name()):
				out = append(out, p)
			}
		}
	}
	walk(dir, 0)
	return out
}
