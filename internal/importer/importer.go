package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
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
	Path      string   `json:"path,omitempty"`
	Subtitles []string `json:"subtitles,omitempty"`
	Method    string   `json:"method,omitempty"` // hardlink | copy | move
	Replaced  []string `json:"replaced,omitempty"`
	Skipped   bool     `json:"skipped,omitempty"`
	Reason    string   `json:"reason,omitempty"`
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
	if cfg.Mode == "" {
		cfg.Mode = ModeHardlink
	}
	return &Importer{cfg: cfg, store: store, hooks: hooks}
}

// Store returns the importer's store.
func (im *Importer) Store() *Store { return im.store }

// Config returns the importer's configuration.
func (im *Importer) Config() Config { return im.cfg }

// Destination returns the library path (with extension) a placement goes to.
func (im *Importer) Destination(t Title, p Placement) (string, error) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSuffix(p.Video.Rel, ".!qB")))
	if root, setting := im.cfg.Root(t.Kind); root == "" {
		return "", fmt.Errorf("no %s library folder configured (%s)", t.Kind, setting)
	}
	switch t.Kind {
	case media.Movie:
		return filepath.Join(im.TitleFolder(t), TitleWithYear(t.Title, t.Year)) + ext, nil
	case media.TV:
	default:
		return "", fmt.Errorf("cannot import a %q title", t.Kind)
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
// error. Errors wrapping ErrRetryLater mean a before-import hook asked to
// try again later.
func (im *Importer) Import(ctx context.Context, req Request) (Result, error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	t, p := req.Title, req.Placement
	dest, err := im.Destination(t, p)
	if err != nil {
		return Result{}, err
	}
	src := p.Video.Path
	si, err := os.Stat(src)
	if err != nil {
		return Result{}, fmt.Errorf("download file is not readable from roarr (check QBIT_PATH_MAP): %w", err)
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

	cand := Candidate{Title: t, Season: p.Season, Episodes: slices.Clone(p.Episodes), Source: src, Dest: dest, Release: req.Release, Hash: req.Hash, Replacing: replace, Subtitles: req.Subtitles}
	if cand.Subtitles == nil {
		cand.Subtitles = p.Subtitles
	}
	cand.Subtitles = slices.Clone(cand.Subtitles)
	if err := im.hooks.runBefore(ctx, cand); err != nil {
		return Result{}, err
	}

	// Move the videos being replaced out of the way first (one may have
	// the very name the new file needs), and put them back if placing
	// fails. Their sidecars (subtitles someone may have added by hand)
	// are not touched until the new video is in place.
	type moved struct{ from, to string }
	var aside []moved
	restore := func() {
		for _, m := range aside {
			_ = os.Rename(m.to, m.from)
		}
	}
	for _, old := range replace {
		bak := filepath.Join(filepath.Dir(old), ".roarr-replaced-"+filepath.Base(old))
		if err := os.Rename(old, bak); err != nil {
			restore()
			return Result{}, fmt.Errorf("moving %s aside: %w", old, err)
		}
		aside = append(aside, moved{old, bak})
	}
	// Transfer accepts a hardlink to src, but an occupied name that
	// wasn't moved aside can belong to a different episode.
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		restore()
		if err != nil {
			return Result{}, err
		}
		return Result{}, fmt.Errorf("%w: %s", ErrExists, dest)
	}
	method, err := Transfer(src, dest, im.cfg.Mode)
	if err != nil {
		restore()
		return Result{}, err
	}
	var follow []string
	for _, old := range replace {
		// Use the original episode assignments before replacing the records.
		if t.Kind == media.Movie || im.sameEpisodes(old, p.Season, p.Episodes) {
			follow = append(follow, old)
		}
	}
	rec := FileRecord{TitleKey: t.Key(), Season: p.Season, Episodes: p.Episodes, Path: dest, Size: si.Size(),
		Release: req.Release, Hash: req.Hash, Source: src, Rank: newRank, Method: method, ImportedAt: time.Now().UTC()}
	if t.Kind == media.Movie {
		rec.Season, rec.Episodes = 0, nil
	}
	if err := im.store.replaceVideo(rec, replace); err != nil {
		var undo error
		if method == "move" {
			_, undo = Transfer(dest, src, ModeMove)
		} else {
			undo = os.Remove(dest)
		}
		if undo != nil {
			return Result{}, errors.Join(err, fmt.Errorf("undoing import of %s: %w", dest, undo))
		}
		restore()
		return Result{}, fmt.Errorf("saving library.json: %w", err)
	}
	for _, m := range aside {
		if err := os.Remove(m.to); err != nil {
			slog.Warn("import: could not delete replaced file", "path", m.to, "err", err)
		}
	}
	res := Result{Path: dest, Method: method, Replaced: replace}

	destBase := strings.TrimSuffix(dest, filepath.Ext(dest))
	for _, old := range follow {
		keepSidecars(old, destBase)
	}
	res.Subtitles, res.SubtitleErrors = im.placeSubtitles(destBase, p.Subtitles, map[string]bool{})
	if len(res.Subtitles) > 0 {
		rec.Subtitles = res.Subtitles
		if err := im.store.Put(rec); err != nil {
			slog.Warn("import: could not save subtitle records", "err", err)
		}
	}
	im.hooks.runAfter(ctx, Event{Candidate: cand, Path: dest, Subtitles: res.Subtitles, Method: method, Replaced: replace, At: rec.ImportedAt})
	return res, nil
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
	if _, err := os.Stat(video); err != nil {
		return nil, nil, err
	}
	im.store.mu.RLock()
	r, ok := im.store.d.Files[video]
	var rec FileRecord
	if ok {
		rec = *r
	}
	im.store.mu.RUnlock()
	if !ok || !strings.EqualFold(rec.Hash, hash) || rec.Release != release {
		return nil, nil, ErrVideoReplaced
	}
	ours := map[string]bool{}
	for _, p := range rec.Subtitles {
		ours[p] = true
	}
	placed, errs := im.placeSubtitles(strings.TrimSuffix(video, filepath.Ext(video)), subs, ours)
	if len(placed) > 0 && rec.Path != "" {
		rec.Subtitles = append(rec.Subtitles, placed...)
		if err := im.store.Put(rec); err != nil {
			slog.Warn("import: could not save library.json", "err", err)
		}
	}
	return placed, errs, nil
}

// placeSubtitles puts subtitles next to the video at destBase. ours holds
// subtitles this import already placed: a second English subtitle gets
// "<base>.en.2.srt" instead of overwriting the first. An older subtitle
// with the same name is replaced only once the new one is fully in place.
func (im *Importer) placeSubtitles(destBase string, subs []SubtitleRef, ours map[string]bool) ([]string, map[string]string) {
	var placed []string
	errs := map[string]string{}
	for _, s := range subs {
		ext := filepath.Ext(s.File.Rel)
		name := SubtitleName(destBase, s.Info, ext)
		for n := 2; ours[name]; n++ {
			name = SubtitleName(destBase, s.Info, "."+fmt.Sprint(n)+ext)
		}
		var err error
		if _, statErr := os.Stat(name); statErr == nil {
			tmp := filepath.Join(filepath.Dir(name), ".roarr-new-"+filepath.Base(name))
			_ = os.Remove(tmp)
			if _, err = Transfer(s.File.Path, tmp, im.cfg.Mode); err == nil {
				if err = os.Rename(tmp, name); err != nil {
					_ = os.Remove(tmp)
				}
			}
		} else {
			_, err = Transfer(s.File.Path, name, im.cfg.Mode)
		}
		if err != nil {
			slog.Warn("import: subtitle not placed", "file", s.File.Rel, "err", err)
			errs[s.File.Rel] = err.Error()
			continue
		}
		ours[name] = true
		placed = append(placed, name)
	}
	return placed, errs
}

// sameEpisodes reports whether the library video old holds exactly the
// given episodes, by roarr's record or else by its name.
func (im *Importer) sameEpisodes(old string, season int, eps []int) bool {
	im.store.mu.RLock()
	r, ok := im.store.d.Files[old]
	var oldSeason int
	var oldEps []int
	if ok {
		oldSeason, oldEps = r.Season, append([]int(nil), r.Episodes...)
	}
	im.store.mu.RUnlock()
	if !ok {
		i := release.Parse(filepath.Base(old))
		if len(i.Seasons) == 0 {
			return false
		}
		oldSeason, oldEps = i.Seasons[0], i.Episodes
	}
	if oldSeason != season {
		return false
	}
	a, b := append([]int(nil), oldEps...), append([]int(nil), eps...)
	sort.Ints(a)
	sort.Ints(b)
	return slices.Equal(a, b)
}

// keepSidecars moves the sidecars of a replaced video (subtitles added by
// hand, for example) to the new video's name, so they stay with it. A
// sidecar whose new name is taken stays where it is.
func keepSidecars(oldVideo, newBase string) {
	oldStem := strings.TrimSuffix(filepath.Base(oldVideo), filepath.Ext(oldVideo))
	for _, sc := range sidecars(oldVideo) {
		to := newBase + strings.TrimPrefix(filepath.Base(sc), oldStem)
		if to == sc {
			continue
		}
		if _, err := os.Stat(to); err == nil {
			continue
		}
		if err := os.Rename(sc, to); err != nil {
			slog.Warn("import: could not move sidecar to the new video", "path", sc, "err", err)
		}
	}
}

// rankOf is the quality rank of a library file: what roarr recorded when
// it imported it, else what its name says.
func (im *Importer) rankOf(p string) int {
	im.store.mu.RLock()
	r, ok := im.store.d.Files[p]
	im.store.mu.RUnlock()
	if ok {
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

// sidecars lists subtitle (and other) files next to a video that share its
// name: "Show - S01E02.en.srt" for "Show - S01E02.mkv".
func sidecars(video string) []string {
	dir := filepath.Dir(video)
	stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if e.Type().IsRegular() && n != filepath.Base(video) && strings.HasPrefix(n, stem+".") && !IsVideo(n) {
			out = append(out, filepath.Join(dir, n))
		}
	}
	return out
}
