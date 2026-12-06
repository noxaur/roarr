package importer

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// Album is one work of a creator: an album of an artist (a MusicBrainz
// release group), or a book of an author. Its files are recorded with
// Episodes = [ID], so the store's episode lookups find them.
type Album struct {
	ID int `json:"id"`
	// MBID is the work's id at its source: the MusicBrainz release group,
	// or the Audible ASIN of the edition that stands for the book.
	MBID   string `json:"mbid"`
	Title  string `json:"title"`
	Year   int    `json:"year,omitempty"`
	Type   string `json:"type,omitempty"`   // Album, EP, Live, Compilation, ...
	Studio bool   `json:"studio,omitempty"` // not a compilation, live album, soundtrack or remix; a book the author wrote alone
	// A book's series, narrators, length and cover.
	Series    []release.InSeries `json:"series,omitempty"`
	Narrators []string           `json:"narrators,omitempty"`
	Minutes   int                `json:"minutes,omitempty"`
	Cover     string             `json:"cover,omitempty"`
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
		a.Albums = append(a.Albums, release.Album{ID: al.ID, Title: al.Title, Year: al.Year, Studio: al.Studio, Series: al.Series})
	}
	return a
}

// workName is what one work of a kind is called.
func workName(k media.Kind) string {
	if k == media.Audiobook {
		return "book"
	}
	return "album"
}

// workRank is the quality of a release of works, 0 when its name says
// nothing.
func workRank(k media.Kind, rel string) int {
	if k == media.Audiobook {
		return release.AudiobookRank(release.ParseAudiobook(rel))
	}
	return release.MusicRank(release.ParseMusic(rel))
}

// worksIn lists the works of t a release or folder name holds.
func worksIn(t Title, a release.Artist, name string) []int {
	if t.Kind == media.Audiobook {
		return a.BooksIn(name)
	}
	return a.AlbumsOf(release.ParseMusic(name))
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

// PlanWorks maps the files of a download to works of the creator t. A
// file belongs to the work its nearest folder names ("Radiohead - OK
// Computer (1997)", "1997 - OK Computer", "OK Computer", "Mistborn 01 - The
// Final Empire"), and keeps its path below that folder ("CD1/01 -
// Airbag.flac"). When no folder names a work and the release itself is
// one work, every file is that work's. Files keep their names: players
// read the tags, not the file name.
func PlanWorks(files []SourceFile, releaseTitle string, t Title) ([]Placement, []Skip) {
	artist := t.Artist()
	whole := worksIn(t, artist, releaseTitle)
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
			if id = workOfFolder(t, artist, parts[i]); id != 0 {
				within = strings.Join(parts[i+1:], "/")
			}
		}
		if id == 0 && len(whole) == 1 {
			id, within = whole[0], strings.Join(parts[min(1, len(parts)-1):], "/")
		}
		if id == 0 {
			if audioExts[ext] {
				skips = append(skips, Skip{f, "matches no " + workName(t.Kind) + " of " + t.Title})
			}
			continue
		}
		out = append(out, Placement{Video: f, Episodes: []int{id}, Within: within})
	}
	// Art and lyrics travel with their work's audio only.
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

// workOfFolder is the work a folder name gives, 0 when none.
func workOfFolder(t Title, a release.Artist, name string) int {
	if t.Kind == media.Audiobook {
		// "Mistborn 1-3" names three books, so none of them.
		if ids := a.BooksIn(name); len(ids) == 1 {
			return ids[0]
		}
		return 0
	}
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

// workDestination is where a placement of creator t goes:
// root/Artist/Album (Year)/<path below the album folder>.
func (im *Importer) workDestination(t Title, p Placement) (string, bool) {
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
