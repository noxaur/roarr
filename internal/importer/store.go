package importer

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/media"
)

// FileRecord is one video roarr placed in the library.
type FileRecord struct {
	TitleKey   string    `json:"titleKey"`
	Season     int       `json:"season,omitempty"`
	Episodes   []int     `json:"episodes,omitempty"`
	Path       string    `json:"path"`
	Subtitles  []string  `json:"subtitles,omitempty"`
	Size       int64     `json:"size"`
	Release    string    `json:"release,omitempty"`
	Hash       string    `json:"hash,omitempty"`
	Source     string    `json:"source,omitempty"`
	Rank       int       `json:"rank"`
	Method     string    `json:"method,omitempty"`
	ImportedAt time.Time `json:"importedAt"`

	Origin *importOrigin `json:"origin,omitempty"`
}

type storeData struct {
	Version int                    `json:"version"`
	Titles  map[string]Title       `json:"titles"`
	Files   map[string]*FileRecord `json:"files"` // by library path

	linkedShows map[string]int // only shows that learned their TMDB id after takeover
}

func (d *storeData) setTitle(key string, t Title) {
	d.Titles[key] = t
	if t.LinkedTmdbID != 0 {
		d.linkedShows[key] = t.LinkedTmdbID
	} else {
		delete(d.linkedShows, key)
	}
}

// Store is roarr's small library database: the titles it tracks and every
// file it imported, as one JSON file (/config/library.json). It is the
// importer's memory for duplicates and upgrades; the library folders stay
// the source of truth and are checked before anything is replaced.
type Store struct {
	path string
	mu   sync.RWMutex
	d    storeData

	filesByTitle         map[string]map[string]*FileRecord
	episodeNames         episodeNameCache
	episodesPending      bool
	upgradeChecksPending bool
}

// OpenStore loads (or starts) the store at path.
func OpenStore(path string) (*Store, error) {
	s := &Store{
		path:         path,
		d:            storeData{Version: 1, Titles: map[string]Title{}, Files: map[string]*FileRecord{}, linkedShows: map[string]int{}},
		filesByTitle: make(map[string]map[string]*FileRecord),
	}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &s.d); err != nil {
			return nil, errors.New(filepath.Base(path) + " is not valid JSON: " + err.Error())
		}
		if s.d.Titles == nil {
			s.d.Titles = map[string]Title{}
		}
		if s.d.Files == nil {
			s.d.Files = map[string]*FileRecord{}
		}
		for name, file := range s.d.Files {
			if file == nil {
				return nil, errors.New(filepath.Base(path) + " contains a null file record for " + name)
			}
			kind, _, _ := strings.Cut(file.TitleKey, ":")
			if _, ok := media.Parse(kind); !ok {
				delete(s.d.Files, name)
				continue
			}
			s.indexFile(name, nil)
		}
		for key, title := range s.d.Titles {
			if !title.Kind.Valid() {
				delete(s.d.Titles, key)
			} else if title.LinkedTmdbID != 0 {
				s.d.linkedShows[key] = title.LinkedTmdbID
			}
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return s, nil
}

// Index the current record by its owner, even if the title is no longer
// tracked. Writes that can roll back update the index only after saving.
func (s *Store) indexFile(path string, old *FileRecord) {
	f := s.d.Files[path]
	if old != nil && (f == nil || old.TitleKey != f.TitleKey) {
		files := s.filesByTitle[old.TitleKey]
		delete(files, path)
		if len(files) == 0 {
			delete(s.filesByTitle, old.TitleKey)
		}
	}
	if f != nil {
		if s.filesByTitle[f.TitleKey] == nil {
			s.filesByTitle[f.TitleKey] = make(map[string]*FileRecord)
		}
		s.filesByTitle[f.TitleKey][path] = f
	}
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(s.d, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.episodesPending = false
	s.upgradeChecksPending = false
	return nil
}

// Today is the local date, the form of Title.Added and Episode.AirDate.
func Today() string { return time.Now().Format(time.DateOnly) }

// PutTitle remembers (or refreshes) a tracked title. The management
// fields (Added, monitoring) of a title already stored stay; an empty
// Poster, MetaAt or Folder keeps the stored one.
func (s *Store) PutTitle(t Title) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putTitleLocked(t, false, nil)
	return s.saveLocked()
}

// PutGrabbedTitle applies the grab's monitoring choices after merging the
// title. A failed save gets one retry and never stops the download.
func (s *Store) PutGrabbedTitle(t Title, monitor func(*Title)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putTitleLocked(t, false, monitor)
	var err error
	for range 2 {
		err = s.saveLocked()
		if err == nil {
			return nil
		}
		slog.Warn("native import: could not save library.json", "err", err)
	}
	return err
}

func (s *Store) putTitleLocked(t Title, takeover bool, update func(*Title)) {
	key := t.Key()
	if old, ok := s.d.Titles[key]; ok {
		t.Added = old.Added
		// Older takeovers could stop between saving a title and its monitoring.
		if !takeover || old.Unmonitored || old.Monitor != nil || old.Ignore != nil {
			t.Unmonitored, t.Monitor, t.Ignore = old.Unmonitored, old.Monitor, old.Ignore
		}
		if t.Folder == "" {
			t.Folder = old.Folder
		}
		if t.UpgradeAt == "" {
			t.UpgradeAt = old.UpgradeAt
		}
		if t.Poster == "" {
			t.Poster = old.Poster
		}
		if t.MetaAt == "" {
			t.MetaAt = old.MetaAt
		}
	}
	if t.Added == "" {
		t.Added = Today() // local, like the air dates it is compared with
	}
	if update != nil {
		update(&t)
	}
	s.d.setTitle(key, t)
}

// Persistent reports whether the library is backed by a file.
func (s *Store) Persistent() bool { return s.path != "" }

// Adopt saves a takeover batch against the current library. Files already
// recorded by the importer keep their release, subtitles and torrent.
func (s *Store) Adopt(titles []Title, files []FileRecord) error {
	if !s.Persistent() {
		return errors.New("cannot take over while library.json is unavailable")
	}
	if len(titles) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	// Only map entries change. Keep the originals until the rename succeeds.
	old := s.d
	s.d.Titles = maps.Clone(old.Titles)
	s.d.linkedShows = maps.Clone(old.linkedShows)
	s.d.Files = maps.Clone(old.Files)
	for _, t := range titles {
		s.putTitleLocked(t, true, nil)
	}
	for _, r := range files {
		if _, ok := s.d.Files[r.Path]; !ok {
			s.d.Files[r.Path] = &r
		}
	}
	if err := s.saveLocked(); err != nil {
		s.d = old
		return err
	}
	for _, r := range files {
		s.indexFile(r.Path, old.Files[r.Path])
	}
	return nil
}

// UpdateTitle changes a stored title in place. It returns false when the
// title is not tracked.
func (s *Store) UpdateTitle(key string, fn func(*Title)) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.d.Titles[key]
	if !ok {
		return false, nil
	}
	fn(&t)
	s.d.setTitle(key, t)
	return true, s.saveLocked()
}

// RefreshEpisodes applies a background lookup only if its metadata is
// still current. Keep edits to monitoring and other fields on the live title.
func (s *Store) RefreshEpisodes(previous Title, update func(*Title)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := previous.Key()
	t, ok := s.d.Titles[key]
	if !ok || t.Unmonitored || t.TMDB() != previous.TMDB() || t.MetaAt != previous.MetaAt ||
		t.Poster != previous.Poster || t.Partial != previous.Partial || !slices.Equal(t.Episodes, previous.Episodes) {
		return
	}
	update(&t)
	s.d.setTitle(key, t)
	s.episodesPending = s.Persistent()
}

// FlushEpisodes checkpoints background refreshes. Any successful write
// also saves pending upgrade checks, but each loop controls its own cadence.
func (s *Store) FlushEpisodes() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.episodesPending {
		return nil
	}
	return s.saveLocked()
}

// BeginUpgradeCheck marks the current title unless it was removed,
// unmonitored or checked since the pass took its snapshot. Any library
// save includes the time, even if another operation saves first.
func (s *Store) BeginUpgradeCheck(key, previous string) (Title, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.d.Titles[key]
	if !ok || t.Unmonitored || t.UpgradeAt != previous {
		return Title{}, false
	}
	t.UpgradeAt = time.Now().UTC().Format(time.RFC3339)
	s.d.Titles[key] = t
	s.upgradeChecksPending = s.path != ""
	return t, true
}

// FlushUpgradeChecks saves the check times still pending since the last
// successful write. A failed write leaves them pending for the next save.
func (s *Store) FlushUpgradeChecks() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.upgradeChecksPending {
		return nil
	}
	return s.saveLocked()
}

// RemoveTitle stops tracking a title. Its file records stay until the
// files are deleted or forgotten.
func (s *Store) RemoveTitle(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.d.Titles[key]
	if !ok {
		return nil
	}
	delete(s.d.Titles, key)
	if err := s.saveLocked(); err != nil {
		s.d.Titles[key] = old
		return err
	}
	delete(s.d.linkedShows, key)
	return nil
}

// Record returns the record of a library path.
func (s *Store) Record(path string) (FileRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.d.Files[path]
	if !ok {
		return FileRecord{}, false
	}
	return *r, true
}

// Title returns a tracked title by key.
func (s *Store) Title(key string) (Title, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.d.Titles[key]
	return t, ok
}

// FindTitle matches either external id. Keep the first match in key
// order without sorting the library or scanning it for every TMDB miss.
func (s *Store) FindTitle(kind media.Kind, tvdbID, tmdbID int) (Title, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var first string
	if tvdbID == 0 {
		t, ok := s.d.Titles[Title{Kind: kind, TmdbID: tmdbID}.Key()]
		if ok || kind != media.TV {
			return t, ok
		}
		for key, id := range s.d.linkedShows {
			if id == tmdbID && (first == "" || key < first) {
				first = key
			}
		}
	} else {
		for key, t := range s.d.Titles {
			if t.Kind == kind && (first == "" || key < first) &&
				(t.TvdbID == tvdbID || tmdbID != 0 && t.TMDB() == tmdbID) {
				first = key
			}
		}
	}
	t, ok := s.d.Titles[first]
	return t, ok
}

// Titles lists tracked titles.
func (s *Store) Titles() []Title {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Title, 0, len(s.d.Titles))
	for _, key := range slices.Sorted(maps.Keys(s.d.Titles)) {
		out = append(out, s.d.Titles[key])
	}
	return out
}

func (s *Store) FileCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.d.Files)
}

// Files lists the imported files of a title (all titles for "").
func (s *Store) Files(titleKey string) []FileRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	files := s.d.Files
	if titleKey != "" {
		files = s.filesByTitle[titleKey]
	}
	if len(files) == 0 {
		return nil
	}
	out := make([]FileRecord, 0, len(files))
	for _, f := range files {
		out = append(out, *f)
	}
	if len(out) > 1 {
		sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	}
	return out
}

// ForEpisode returns the records that hold season/episode of a title.
func (s *Store) ForEpisode(titleKey string, season, episode int) []FileRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []FileRecord
	for _, f := range s.filesByTitle[titleKey] {
		if f.Season == season && slices.Contains(f.Episodes, episode) {
			out = append(out, *f)
		}
	}
	return out
}

// HasEpisode reports whether roarr imported a file for the episode that is
// still on disk.
func (s *Store) HasEpisode(titleKey string, season, episode int) bool {
	for _, f := range s.ForEpisode(titleKey, season, episode) {
		if _, err := os.Stat(f.Path); err == nil {
			return true
		}
	}
	return false
}

// Put records an imported file.
func (s *Store) Put(rs ...FileRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rs {
		old := s.d.Files[r.Path]
		s.d.Files[r.Path] = &r
		s.indexFile(r.Path, old)
	}
	return s.saveLocked()
}

// replaceVideo commits ownership before the importer discards the old
// videos. A failed write must leave the previous records available.
func (s *Store) replaceVideo(rec FileRecord, old []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := map[string]*FileRecord{rec.Path: s.d.Files[rec.Path]}
	for _, p := range old {
		previous[p] = s.d.Files[p]
	}
	for p := range previous {
		delete(s.d.Files, p)
	}
	s.d.Files[rec.Path] = &rec
	if err := s.saveLocked(); err != nil {
		for p, r := range previous {
			if r == nil {
				delete(s.d.Files, p)
			} else {
				s.d.Files[p] = r
			}
		}
		return err
	}
	for p, r := range previous {
		s.indexFile(p, r)
	}
	return nil
}

// Forget drops ownership before deletion. A failed save leaves all records intact.
func (s *Store) Forget(paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.d.Files
	s.d.Files = maps.Clone(previous)
	for _, p := range paths {
		delete(s.d.Files, p)
	}
	if err := s.saveLocked(); err != nil {
		s.d.Files = previous
		return err
	}
	for _, p := range paths {
		s.indexFile(p, previous[p])
	}
	return nil
}

type TorrentRef struct {
	Hash string
	Path string
}

// TorrentRefs snapshots matching paths so cleanup can check the filesystem
// without holding the store lock. Hashes are lowercase.
func (s *Store) TorrentRefs(hashes map[string]bool, excludeTitle string) []TorrentRef {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var refs []TorrentRef
	for _, f := range s.d.Files {
		if f.Hash == "" || (excludeTitle != "" && f.TitleKey == excludeTitle) {
			continue
		}
		if h := strings.ToLower(f.Hash); hashes[h] {
			refs = append(refs, TorrentRef{Hash: h, Path: f.Path})
		}
	}
	return refs
}
