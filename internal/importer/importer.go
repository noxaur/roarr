package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// Config is where the library lives and how files get there.
type Config struct {
	TVRoot    string
	MovieRoot string
	Mode      Mode
}

// Root returns the library folder of a kind, and the setting that names it.
func (c Config) Root(k media.Kind) (dir, setting string) {
	switch k {
	case media.TV:
		return c.TVRoot, "TV_ROOT"
	case media.Movie:
		return c.MovieRoot, "MOVIES_ROOT"
	}
	return "", ""
}

// Request asks for one placement to be imported.
type Request struct {
	Title     Title
	Placement Placement
	Release   string // torrent / release name, for quality and history
	Hash      string // torrent info-hash
	// Replace lets the file take the place of what is already in the
	// library even when it is not better: the user picked this release
	// for these episodes.
	Replace bool
	// Subtitles are every subtitle file of the download that belongs to the
	// video, downloaded or not, for before-import hooks. Nil means the
	// placement's.
	Subtitles []SubtitleRef
}

// Result is what an import did.
type Result struct {
	ImportedAt time.Time `json:"-"`
	Path       string    `json:"path,omitempty"`
	Subtitles  []string  `json:"subtitles,omitempty"`
	Method     string    `json:"method,omitempty"` // hardlink | copy | move
	Replaced   []string  `json:"replaced,omitempty"`
	Skipped    bool      `json:"skipped,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	// SubtitleErrors lists subtitles that could not be placed, by their
	// path in the torrent. The video is imported regardless.
	SubtitleErrors map[string]string `json:"subtitleErrors,omitempty"`
}

// Importer places download files into the library.
type Importer struct {
	cfg   Config
	store *Store
	hooks *Hooks
	mu    sync.Mutex // one import at a time: destinations are checked then written
}

// New returns an importer. hooks may be nil.
func New(cfg Config, store *Store, hooks *Hooks) *Importer {
	if hooks == nil {
		hooks = &Hooks{}
	}
	return &Importer{cfg: cfg, store: store, hooks: hooks}
}

// Store returns the importer's store.
func (im *Importer) Store() *Store { return im.store }

// Destination returns the library path (with extension) a placement goes to.
func (im *Importer) Destination(t Title, p Placement) (string, error) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSuffix(p.Video.Rel, ".!qB")))
	if root, setting := im.cfg.Root(t.Kind); root == "" {
		return "", fmt.Errorf("no %s library folder configured (%s)", t.Kind, setting)
	}
	if t.Kind == media.Movie {
		return filepath.Join(im.TitleFolder(t), TitleWithYear(t.Title, t.Year)) + ext, nil
	}
	if len(p.Episodes) == 0 {
		return "", errors.New("the file is not mapped to an episode")
	}
	base := CleanName(t.Title) + " - " + EpisodeToken(p.Season, p.Episodes)
	return filepath.Join(SeasonDir(im.TitleFolder(t), p.Season), base) + ext, nil
}

// QualityRank orders releases by resolution, then source, then
// proper/repack. -1 means the name says nothing about quality (a file
// already renamed to "Show - S01E02.mkv").
func QualityRank(name string) int {
	i := release.Parse(name)
	src := release.SourceRank(i.Source)
	if i.Resolution == 0 && src == 0 {
		return -1
	}
	r := i.Resolution*100 + src*10
	if i.Proper || i.Repack {
		r++
	}
	return r
}

// Existing lists the library videos that already hold any of the given
// episodes (TV) or the movie: what roarr imported and still exists, plus
// anything else in the target folder (placed by hand, Sonarr or Radarr).
func (im *Importer) Existing(t Title, season int, episodes []int) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if !seen[p] {
			if _, err := os.Stat(p); err == nil {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	key := t.Key()
	if t.Kind == media.Movie {
		for _, f := range im.store.Files(key) {
			add(f.Path)
		}
		if dir := im.TitleFolder(t); dir != "" {
			for _, p := range im.unrecordedVideos(dir) {
				if Classify(filepath.Base(p)) == ClassVideo {
					add(p)
				}
			}
		}
		return out
	}
	want := map[int]bool{}
	for _, e := range episodes {
		want[e] = true
		for _, f := range im.store.ForEpisode(key, season, e) {
			add(f.Path)
		}
	}
	im.seasonVideos(t, season, func(path string, eps []int) {
		for _, e := range eps {
			if want[e] {
				add(path)
				break
			}
		}
	})
	return out
}

// ExistingEpisodes checks a pack's unrequested episodes once per season.
// Import checks the paths afresh with Existing before replacing anything.
func (im *Importer) ExistingEpisodes(t Title, episodes map[int][]int) map[[2]int]bool {
	have := map[[2]int]bool{}
	for season, eps := range episodes {
		for _, e := range eps {
			have[[2]int{season, e}] = false
		}
	}
	add := func(path string, season int, eps []int) {
		checked := false
		for _, e := range eps {
			key := [2]int{season, e}
			if found, needed := have[key]; !needed || found {
				continue
			}
			if !checked {
				if _, err := os.Stat(path); err != nil {
					return
				}
				checked = true
			}
			have[key] = true
		}
	}
	for _, f := range im.store.Files(t.Key()) {
		if _, ok := episodes[f.Season]; ok {
			add(f.Path, f.Season, f.Episodes)
		}
	}
	for season := range episodes {
		im.seasonVideos(t, season, func(path string, eps []int) {
			add(path, season, eps)
		})
	}
	return have
}

func (im *Importer) seasonVideos(t Title, season int, visit func(string, []int)) {
	show := im.TitleFolder(t)
	if show == "" {
		return
	}
	for _, path := range im.unrecordedVideos(SeasonDir(show, season)) {
		i := release.Parse(filepath.Base(path))
		if len(i.Seasons) > 0 && i.Seasons[0] == season {
			visit(path, i.Episodes)
		}
	}
}

// Sonarr can assign different episodes than the filename suggests. A mapped
// folder can also name the very same directory through a different path.
func (im *Importer) unrecordedVideos(dir string) []string {
	paths := videosIn(dir)
	unrecorded := map[string]bool{}
	im.store.mu.RLock()
	for _, path := range paths {
		if _, ok := im.store.d.Files[path]; !ok {
			unrecorded[filepath.Base(path)] = true
		}
	}
	var possibleAliases []string
	if len(unrecorded) > 0 {
		for path := range im.store.d.Files {
			if unrecorded[filepath.Base(path)] {
				possibleAliases = append(possibleAliases, path)
			}
		}
	}
	im.store.mu.RUnlock()
	if len(possibleAliases) > 0 {
		folder, err := os.Stat(dir)
		if err != nil {
			return nil
		}
		for _, path := range possibleAliases {
			if other, err := os.Stat(filepath.Dir(path)); err == nil && os.SameFile(folder, other) {
				delete(unrecorded, filepath.Base(path))
			}
		}
	}
	return slices.DeleteFunc(paths, func(p string) bool { return !unrecorded[filepath.Base(p)] })
}

func videosIn(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && IsVideo(e.Name()) && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// Import places one video and its subtitles. A file that would not improve
// on what is already there comes back as Skipped with a reason, not an
// error. ErrRetryLater leaves a file pending while the download becomes
// visible or a before-import hook needs more time.
func (im *Importer) Import(ctx context.Context, req Request) (Result, error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	t, p := req.Title, req.Placement
	dest, err := im.Destination(t, p)
	if err != nil {
		return Result{}, err
	}
	tx, err := im.pending(dest)
	if err != nil {
		return Result{}, err
	}
	cand := Candidate{Title: t, Season: p.Season, Episodes: slices.Clone(p.Episodes), Source: p.Video.Path, Dest: dest, Release: req.Release, Hash: req.Hash, Subtitles: req.Subtitles}
	if cand.Subtitles == nil {
		cand.Subtitles = p.Subtitles
	}
	cand.Subtitles = slices.Clone(cand.Subtitles)
	if tx != nil {
		if !tx.Record.matches(req, dest) {
			return Result{}, fmt.Errorf("another import is pending for %s", dest)
		}
		cand.Source, cand.Replacing = tx.Record.Source, tx.Replaced
		if err := im.commit(tx, &p); err != nil {
			return Result{}, err
		}
	}
	// The library can be ahead of native.json. Check the installed file
	// before looking for a source that a move may already have removed.
	if rec, ok := im.store.Record(dest); ok && rec.matches(req, dest) {
		if err := InsideRoot(im.rootOf(rec.TitleKey), dest); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		err := (placedFile{dest, rec.Origin.Video}).check()
		if err == nil {
			res := Result{Path: dest, Method: rec.Method, ImportedAt: rec.ImportedAt}
			res.Subtitles, res.SubtitleErrors, err = im.addSubtitles(rec, p.Subtitles)
			if tx != nil && tx.Install[0].To == dest {
				res.Replaced = tx.Replaced
				im.afterImport(ctx, cand, tx, &res)
			}
			return res, err
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
	}
	src := p.Video.Path
	if _, err := os.Stat(src + ".!qB"); err == nil {
		return Result{}, fmt.Errorf("%w: waiting for the final name of %s", ErrRetryLater, src)
	}
	si, err := os.Stat(src)
	if err != nil {
		err = fmt.Errorf("download file is not readable from roarr (check QBIT_PATH_MAP): %w", err)
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, fmt.Errorf("%w: %w", ErrRetryLater, err)
		}
		return Result{}, err
	}
	if p.Video.Size > 0 && si.Size() != p.Video.Size {
		return Result{}, fmt.Errorf("%w: %s has %d bytes, expected %d", ErrRetryLater, src, si.Size(), p.Video.Size)
	}

	newRank := QualityRank(filepath.Base(p.Video.Rel))
	if newRank < 0 {
		newRank = QualityRank(req.Release)
	}
	root, _ := im.cfg.Root(t.Kind)
	existing := im.Existing(t, p.Season, p.Episodes)
	var replace []string
	var keeps string // a file left alone because it holds more episodes
	for _, old := range existing {
		if oi, err := os.Stat(old); err == nil && os.SameFile(si, oi) {
			return Result{Path: old, Skipped: true, Reason: "already in the library"}, nil
		}
		// The planner already chose between the files of one download. Two
		// of them overlap only when a multi-episode file is the sole copy of
		// one of its episodes, and then both belong in the library.
		if r, ok := im.store.Record(old); ok && req.Hash != "" && r.Hash == req.Hash && old != dest {
			continue
		}
		if t.Kind == media.TV {
			if extra := im.extraEpisodes(old, p.Episodes); extra != "" {
				keeps = fmt.Sprintf("%s also holds %s; not replacing it", filepath.Base(old), extra)
				continue
			}
		}
		oldRank := im.rankOf(old)
		switch {
		case req.Replace:
		case oldRank < 0:
			return Result{Skipped: true, Reason: filepath.Base(old) + " is already there and its quality is unknown"}, nil
		case newRank <= oldRank:
			return Result{Skipped: true, Reason: filepath.Base(old) + " is already there and is as good or better"}, nil
		}
		if err := InsideRoot(root, old); err != nil {
			return Result{}, fmt.Errorf("cannot replace %s: %w", old, err)
		}
		replace = append(replace, old)
	}
	if keeps != "" && len(replace) == 0 {
		return Result{Skipped: true, Reason: keeps}, nil
	}

	// The season folder may not exist yet. Check through the deepest
	// existing parent before creating anything or moving an original.
	for path := dest; path != filepath.Clean(root); path = filepath.Dir(path) {
		err := InsideRoot(root, path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Result{}, err
		}
		break
	}

	cand.Replacing = replace
	if err := im.hooks.runBefore(ctx, cand); err != nil {
		return Result{}, err
	}

	tx = &pendingImport{Replaced: replace, journal: im.journal(dest)}
	for _, old := range replace {
		if err := tx.backup(old); err != nil {
			return Result{}, err
		}
	}
	if !slices.Contains(replace, dest) {
		if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return Result{}, err
			}
			return Result{}, fmt.Errorf("%w: %s", ErrExists, dest)
		}
	}
	method, id, err := tx.stage(p.Video, dest, im.cfg.Mode)
	if err != nil {
		return Result{}, errors.Join(err, tx.discard(filepath.Dir(dest)))
	}
	var follow []FileRecord
	for _, old := range replace {
		// Use the original episode assignments before replacing the records.
		prev, known := im.store.Record(old)
		if !known || prev.Path != old {
			prev = FileRecord{Path: old}
			info := release.Parse(filepath.Base(old))
			if len(info.Seasons) > 0 {
				prev.Season, prev.Episodes = info.Seasons[0], info.Episodes
			}
		}
		if t.Kind == media.Movie || sameEpisodes(prev, p) {
			follow = append(follow, prev)
		}
	}
	tx.Record = FileRecord{TitleKey: t.Key(), Season: p.Season, Episodes: p.Episodes, Path: dest, Size: id.Size,
		Release: req.Release, Hash: req.Hash, Source: src, Rank: newRank, Method: method, ImportedAt: time.Now().UTC(),
		Origin: &importOrigin{Rel: p.Video.Rel, Video: id}}
	if t.Kind == media.Movie {
		tx.Record.Season, tx.Record.Episodes = 0, nil
	}
	res := Result{Path: dest, Replaced: replace, ImportedAt: tx.Record.ImportedAt}
	if len(p.Subtitles) > 0 || len(follow) > 0 {
		tx.reserveSubtitles(im.store)
	}
	res.Subtitles, res.SubtitleErrors = tx.stageSubtitles(p.Subtitles, im.cfg.Mode)
	tx.keepSidecars(follow, strings.TrimSuffix(dest, filepath.Ext(dest)))
	if err := im.commit(tx, nil); err != nil {
		return Result{}, err
	}
	im.afterImport(ctx, cand, tx, &res)
	return res, nil
}

func (im *Importer) afterImport(ctx context.Context, cand Candidate, tx *pendingImport, res *Result) {
	res.Method = tx.Record.Method
	im.hooks.runAfter(ctx, Event{Candidate: cand, Path: res.Path, Subtitles: res.Subtitles, Method: res.Method, Replaced: res.Replaced, At: tx.Record.ImportedAt})
}

// ErrVideoReplaced means the library video is no longer the one the
// subtitles were downloaded with: another release took its place.
var ErrVideoReplaced = errors.New("the video was replaced by another release")

// AddSubtitles places subtitles next to a video roarr already imported:
// subtitles whose download finished after the video, or whose first
// transfer failed. hash and release identify the import the subtitles
// belong to; when the library record at video is from another import,
// nothing is placed and ErrVideoReplaced is returned. It returns the
// placed paths and, by subtitle path in the torrent, the ones that failed.
func (im *Importer) AddSubtitles(video, hash, release string, subs []SubtitleRef) ([]string, map[string]string, error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	rec, ok := im.store.Record(video)
	if !ok || rec.Path != video || !strings.EqualFold(rec.Hash, hash) || rec.Release != release {
		return nil, nil, ErrVideoReplaced
	}
	if rec.Origin != nil {
		if err := (placedFile{video, rec.Origin.Video}).check(); err != nil {
			// The conversion callback can still be saving the new identity.
			return nil, nil, err
		}
	}
	tx, err := im.pending(video)
	if err != nil {
		return nil, nil, err
	}
	if tx != nil {
		if !tx.Record.ImportedAt.Equal(rec.ImportedAt) || tx.Record.Hash != rec.Hash {
			return nil, nil, ErrVideoReplaced
		}
		if err := im.commit(tx, &Placement{Subtitles: subs}); err != nil {
			return nil, nil, err
		}
		rec = tx.Record
	}
	return im.addSubtitles(rec, subs)
}

func (im *Importer) addSubtitles(rec FileRecord, subs []SubtitleRef) ([]string, map[string]string, error) {
	if len(subs) == 0 {
		return nil, nil, nil
	}
	if rec.Origin == nil {
		id, err := identify(rec.Path)
		if err != nil {
			return nil, nil, err
		}
		rec.Origin = &importOrigin{Video: id}
	} else {
		origin := *rec.Origin
		origin.Subs = maps.Clone(origin.Subs)
		rec.Origin = &origin
	}
	rec.Subtitles = slices.Clone(rec.Subtitles)
	tx := &pendingImport{Record: rec, journal: im.journal(rec.Path)}
	tx.reserveSubtitles(im.store)
	placed, errs := tx.stageSubtitles(subs, im.cfg.Mode)
	if len(tx.Install) > 0 {
		if err := im.commit(tx, nil); err != nil {
			return nil, nil, err
		}
	} else if err := tx.discard(filepath.Dir(rec.Path)); err != nil {
		return nil, nil, err
	}
	return placed, errs, nil
}

// A video with a different extension can hold other episodes under the
// same base name. Its subtitle names stay reserved even if temporarily missing.
func (tx *pendingImport) reserveSubtitles(store *Store) {
	tx.reserved = map[string]bool{}
	for _, r := range store.Files(tx.Record.TitleKey) {
		if r.Path == tx.Record.Path || slices.Contains(tx.Replaced, r.Path) {
			continue
		}
		for _, path := range r.Subtitles {
			tx.reserved[path] = true
		}
	}
}

func (tx *pendingImport) stageSubtitles(subs []SubtitleRef, mode Mode) ([]string, map[string]string) {
	var placed []string
	errs := map[string]string{}
	rec := &tx.Record
	base := strings.TrimSuffix(rec.Path, filepath.Ext(rec.Path))
	for _, s := range subs {
		if old, ok := rec.Origin.Subs[s.File.Rel]; ok {
			if err := old.check(); err == nil {
				placed = append(placed, old.Path)
				continue
			} else if !errors.Is(err, os.ErrNotExist) {
				errs[s.File.Rel] = err.Error()
				continue
			}
			rec.Subtitles = slices.DeleteFunc(rec.Subtitles, func(p string) bool { return p == old.Path })
		}
		ext := filepath.Ext(s.File.Rel)
		name := SubtitleName(base, s.Info, ext)
		// Only an upgrade can replace an earlier track of the same name.
		for n := 2; ; n++ {
			_, err := os.Lstat(name)
			if !tx.reserved[name] && !slices.Contains(rec.Subtitles, name) && (len(tx.Replaced) > 0 || err != nil) {
				break
			}
			name = SubtitleName(base, s.Info, "."+fmt.Sprint(n)+ext)
		}
		count := len(tx.Backup)
		if err := tx.backup(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs[s.File.Rel] = err.Error()
			continue
		}
		_, id, err := tx.stage(s.File, name, mode)
		if err != nil {
			tx.Backup = tx.Backup[:count]
			slog.Warn("import: subtitle not placed", "file", s.File.Rel, "err", err)
			errs[s.File.Rel] = err.Error()
			continue
		}
		if rec.Origin.Subs == nil {
			rec.Origin.Subs = map[string]placedFile{}
		}
		rec.Origin.Subs[s.File.Rel] = placedFile{name, id}
		rec.Subtitles = append(rec.Subtitles, name)
		placed = append(placed, name)
	}
	return placed, errs
}

func sameEpisodes(old FileRecord, p Placement) bool {
	if old.Season != p.Season {
		return false
	}
	a, b := slices.Clone(old.Episodes), slices.Clone(p.Episodes)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// Decide ownership before moving any sidecar. A manual subtitle might
// otherwise move to a missing subtitle's old path and inherit its record.
func (tx *pendingImport) keepSidecars(videos []FileRecord, newBase string) {
	taken := map[string]bool{}
	for _, p := range tx.Record.Subtitles {
		taken[p] = true
	}
	for _, old := range videos {
		dir := filepath.Dir(old.Path)
		stem := strings.TrimSuffix(filepath.Base(old.Path), filepath.Ext(old.Path))
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			name := e.Name()
			if !e.Type().IsRegular() || !strings.HasPrefix(name, stem+".") || IsVideo(name) {
				continue
			}
			from, to := filepath.Join(dir, name), newBase+name[len(stem):]
			if taken[to] || tx.reserved[from] || tx.reserved[to] {
				continue
			}
			if from != to {
				if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
					continue
				}
				id, err := identify(from)
				if err != nil {
					continue
				}
				tx.Carry = append(tx.Carry, fileRename{from, to, id})
			}
			taken[to] = true
			if IsSubtitle(name) && old.ownsSubtitle(from) {
				tx.Record.Subtitles = append(tx.Record.Subtitles, to)
			}
		}
	}
}

func (r FileRecord) ownsSubtitle(path string) bool {
	if !slices.Contains(r.Subtitles, path) {
		return false
	}
	if r.Origin != nil {
		for _, sub := range r.Origin.Subs {
			if sub.Path == path {
				return sub.check() == nil
			}
		}
	}
	return true // older or inherited subtitle
}

// rankOf is the quality rank of a library file: what roarr recorded when
// it imported it, else what its name says.
func (im *Importer) rankOf(p string) int {
	if r, ok := im.store.Record(p); ok {
		return r.Rank
	}
	return QualityRank(filepath.Base(p))
}

// extraEpisodes names episodes an existing file holds beyond the new
// placement ("S01E03"), or "" when it holds nothing more. A recorded file
// holds the episodes its record lists: a file taken over from Sonarr can
// hold two episodes under a name that says one, or none.
func (im *Importer) extraEpisodes(old string, eps []int) string {
	i := release.Parse(filepath.Base(old))
	if r, ok := im.store.Record(old); ok && len(r.Episodes) > 0 {
		i.Seasons, i.Episodes = []int{r.Season}, r.Episodes
	}
	if len(i.Seasons) == 0 || len(i.Episodes) <= 1 {
		return ""
	}
	have := map[int]bool{}
	for _, e := range eps {
		have[e] = true
	}
	var more []int
	for _, e := range i.Episodes {
		if !have[e] {
			more = append(more, e)
		}
	}
	if len(more) == 0 {
		return ""
	}
	return EpisodeToken(i.Seasons[0], more)
}
