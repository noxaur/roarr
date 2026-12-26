package importer

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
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
}

type storeData struct {
	Version int                    `json:"version"`
	Titles  map[string]Title       `json:"titles"`
	Files   map[string]*FileRecord `json:"files"` // by library path
}

// Store is roarr's small library database: the titles it tracks and every
// file it imported, as one JSON file (/config/library.json). It is the
// importer's memory for duplicates and upgrades; the library folders stay
// the source of truth and are checked before anything is replaced.
type Store struct {
	path string
	mu   sync.RWMutex
	d    storeData
}

// OpenStore loads (or starts) the store at path.
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, d: storeData{Version: 1, Titles: map[string]Title{}, Files: map[string]*FileRecord{}}}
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
		for path, file := range s.d.Files {
			kind, _, _ := strings.Cut(file.TitleKey, ":")
			if _, ok := media.Parse(kind); !ok {
				delete(s.d.Files, path)
			}
		}
		for key, title := range s.d.Titles {
			if !title.Kind.Valid() {
				delete(s.d.Titles, key)
			}
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return s, nil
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
	return os.Rename(tmp, s.path)
}

// Today is the local date, the form of Title.Added and Episode.AirDate.
func Today() string { return time.Now().Format(time.DateOnly) }

// PutTitle remembers (or refreshes) a tracked title. The management
// fields (Added, monitoring) of a title already stored stay; an empty
// Poster, MetaAt or Folder keeps the stored one.
func (s *Store) PutTitle(t Title) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putTitleLocked(t, false)
	return s.saveLocked()
}

func (s *Store) putTitleLocked(t Title, takeover bool) {
	if old, ok := s.d.Titles[t.Key()]; ok {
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
	s.d.Titles[t.Key()] = t
}

// Adopt saves a takeover batch against the current library. Files already
// recorded by the importer keep their release, subtitles and torrent.
func (s *Store) Adopt(titles []Title, files []FileRecord) error {
	if s.path == "" {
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
	s.d.Files = maps.Clone(old.Files)
	for _, t := range titles {
		s.putTitleLocked(t, true)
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
	s.d.Titles[key] = t
	return true, s.saveLocked()
}

// RemoveTitle stops tracking a title. Its file records stay until the
// files are deleted or forgotten.
func (s *Store) RemoveTitle(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.d.Titles, key)
	return s.saveLocked()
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

// Titles lists tracked titles.
func (s *Store) Titles() []Title {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Title, 0, len(s.d.Titles))
	for _, t := range s.d.Titles {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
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
	var out []FileRecord
	for _, f := range s.d.Files {
		if titleKey == "" || f.TitleKey == titleKey {
			out = append(out, *f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// ForEpisode returns the records that hold season/episode of a title.
func (s *Store) ForEpisode(titleKey string, season, episode int) []FileRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []FileRecord
	for _, f := range s.d.Files {
		if f.TitleKey != titleKey || f.Season != season {
			continue
		}
		for _, e := range f.Episodes {
			if e == episode {
				out = append(out, *f)
				break
			}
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
		cp := r
		s.d.Files[r.Path] = &cp
	}
	return s.saveLocked()
}

// Forget drops the records of library paths that were removed.
func (s *Store) Forget(paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range paths {
		delete(s.d.Files, p)
	}
	return s.saveLocked()
}
