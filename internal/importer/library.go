package importer

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// LibraryFile is one video of a title that is on disk.
type LibraryFile struct {
	Path     string
	Size     int64
	Season   int
	Episodes []int
	// Record is roarr's import record; nil for a video that roarr did not
	// import (placed by hand, by Sonarr or by Radarr). Only recorded
	// videos can be deleted through roarr.
	Record *FileRecord
}

// OnDisk lists the videos of a title that exist: the files roarr imported
// and, in the title's library folder, other videos (for shows: videos in
// the season folders whose names give an episode).
func (im *Importer) OnDisk(t Title) []LibraryFile {
	return im.onDisk(t, im.store.Files(t.Key()))
}

// LibraryScan returns an OnDisk lookup for one library refresh. Group the
// records once, then release the store lock before reading any directories.
func (im *Importer) LibraryScan() func(Title) []LibraryFile {
	im.store.mu.RLock()
	byTitle := make(map[string][]FileRecord, len(im.store.d.Titles))
	for _, r := range im.store.d.Files {
		byTitle[r.TitleKey] = append(byTitle[r.TitleKey], *r)
	}
	im.store.mu.RUnlock()
	return func(t Title) []LibraryFile {
		return im.onDisk(t, byTitle[t.Key()])
	}
}

func (im *Importer) onDisk(t Title, records []FileRecord) []LibraryFile {
	seen := make(map[string]bool, len(records))
	out := make([]LibraryFile, 0, len(records))
	for i := range records {
		r := &records[i]
		st, err := os.Stat(r.Path)
		if err != nil {
			continue
		}
		seen[r.Path] = true
		out = append(out, LibraryFile{Path: r.Path, Size: st.Size(), Season: r.Season, Episodes: r.Episodes, Record: r})
	}
	dir := im.TitleFolder(t)
	// Shows are sorted after discovery. Movies keep recorded files first,
	// in path order, so equal-sized copies have a consistent winner.
	if (dir == "" || t.Kind == media.Movie) && len(out) > 1 {
		sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	}
	if dir == "" {
		return out
	}
	add := func(p string, season int, eps []int) {
		st, err := os.Stat(p)
		if err != nil {
			return
		}
		seen[p] = true
		out = append(out, LibraryFile{Path: p, Size: st.Size(), Season: season, Episodes: eps})
	}
	if t.Kind == media.Movie {
		for _, p := range videosIn(dir) {
			if !seen[p] && Classify(filepath.Base(p)) == ClassVideo {
				add(p, 0, nil)
			}
		}
		return out
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if _, ok := SeasonNumber(e.Name()); !e.IsDir() || !ok {
			continue
		}
		for _, p := range videosIn(filepath.Join(dir, e.Name())) {
			if seen[p] {
				continue
			}
			i := release.Parse(filepath.Base(p))
			if len(i.Seasons) == 0 || len(i.Episodes) == 0 {
				continue
			}
			add(p, i.Seasons[0], i.Episodes)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
