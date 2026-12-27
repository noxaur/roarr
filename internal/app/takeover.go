package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/seerr"
)

// Taking over the library from Sonarr and Radarr. One pass copies every
// series and movie they manage into library.json (ids, names, the folder
// as it is, monitoring, and a record of each file so roarr can upgrade and
// delete it), adds title folders on disk that neither knows (identified
// through Seerr), and then switches roarr to run the library itself
// (IMPORT_MODE=native, standalone). Nothing on disk moves.

// TakeoverState is the progress of a takeover.
type TakeoverState struct {
	Running  bool      `json:"running"`
	Started  time.Time `json:"started,omitzero"`
	Finished time.Time `json:"finished,omitzero"`
	Step     string    `json:"step,omitempty"`
	Shows    int       `json:"shows"`
	Movies   int       `json:"movies"`
	Files    int       `json:"files"`
	// Skipped lists titles that were not taken over, or were taken over with
	// a gap, with the reason.
	Skipped []string `json:"skipped,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// TakeoverCheck is one thing roarr needs before it can run the library.
type TakeoverCheck struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Need  bool   `json:"need"` // false: a warning, the takeover can run anyway
	Label string `json:"label"`
	Hint  string `json:"hint,omitempty"`
}

// TakeoverSource is what Sonarr or Radarr would hand over.
type TakeoverSource struct {
	Titles int           `json:"titles"`
	Roots  []TakeoverDir `json:"roots"`
	Error  string        `json:"error,omitempty"`
}

// TakeoverDir is an *arr root folder and where roarr sees it.
type TakeoverDir struct {
	Path  string `json:"path"`
	Local string `json:"local,omitempty"`
	OK    bool   `json:"ok"`
}

// TakeoverPlan is the takeover page: what would move and what is missing.
type TakeoverPlan struct {
	Standalone bool            `json:"standalone"`
	Sonarr     *TakeoverSource `json:"sonarr,omitempty"`
	Radarr     *TakeoverSource `json:"radarr,omitempty"`
	Checks     []TakeoverCheck `json:"checks"`
	Ready      bool            `json:"ready"`
	State      TakeoverState   `json:"state"`
}

// arrSources returns Sonarr and Radarr to read from: the running clients,
// or (once roarr stopped using them) the configured or discovered ones.
func (a *App) arrSources() (*arr.Sonarr, *arr.Radarr) {
	c, s := a.C(), a.Settings.Get()
	son, rad := c.Sonarr, c.Radarr
	if son == nil && s.Sonarr.URL != "" {
		son = arr.NewSonarr(s.Sonarr.URL, s.Sonarr.APIKey)
	}
	if rad == nil && s.Radarr.URL != "" {
		rad = arr.NewRadarr(s.Radarr.URL, s.Radarr.APIKey)
	}
	if (son == nil || rad == nil) && c.Prowlarr != nil {
		s.Import.Standalone, s.QBit.Password = false, ""
		d, _ := discoverOnce(&Clients{Prowlarr: c.Prowlarr, Sonarr: son, Radarr: rad}, s)
		son, rad = d.Sonarr, d.Radarr
	}
	return son, rad
}

// Only an explicit [] means the library is empty. A missing or null
// response must not let the takeover skip the checks for that library.
func takeoverList[T any](items []T, err error) ([]T, error) {
	if err == nil && items == nil {
		return nil, errors.New("expected a list from the server")
	}
	return items, err
}

// TakeoverPlan checks what a takeover needs and counts what it would move.
func (a *App) TakeoverPlan(ctx context.Context) TakeoverPlan {
	s := a.Settings.Get()
	c := a.C()
	p := TakeoverPlan{Standalone: s.Import.OwnsLibrary(), State: a.Native.takeoverState()}
	son, rad := a.arrSources()
	maps := a.arrPathMaps()
	if son != nil {
		p.Sonarr = &TakeoverSource{}
		series, err := takeoverList(son.AllSeries(ctx))
		if err != nil {
			p.Sonarr.Error = err.Error()
		} else {
			p.Sonarr.Titles = len(series)
		}
		paths := make([]string, len(series))
		for i, title := range series {
			paths[i] = title.Path
		}
		p.Sonarr.Roots = rootsView(ctx, son.Client, s.Import.TVRoot, maps, paths)
	}
	if rad != nil {
		p.Radarr = &TakeoverSource{}
		movies, err := takeoverList(rad.Movies(ctx))
		if err != nil {
			p.Radarr.Error = err.Error()
		} else {
			p.Radarr.Titles = len(movies)
		}
		paths := make([]string, len(movies))
		for i, title := range movies {
			paths[i] = title.Path
		}
		p.Radarr.Roots = rootsView(ctx, rad.Client, s.Import.MovieRoot, maps, paths)
	}
	add := func(id string, ok, need bool, label, hint string) {
		ck := TakeoverCheck{ID: id, OK: ok, Need: need, Label: label}
		if !ok {
			ck.Hint = hint
		}
		p.Checks = append(p.Checks, ck)
	}
	add("library", a.Native.store.Persistent(), true, "roarr can use library.json", "Repair library.json and restart roarr before taking over.")
	qok := false
	qhint := "roarr downloads through qBittorrent: set its URL and password under Connections."
	if c.QBit != nil {
		_, err := c.QBit.Version(ctx)
		qok = err == nil
		if err != nil {
			qhint = err.Error()
		}
	}
	add("qbit", qok, true, "qBittorrent is connected", qhint)
	seerrOK := false
	if c.Seerr != nil {
		_, err := c.Seerr.PendingCount(ctx) // requires authentication, unlike /status
		seerrOK = err == nil
	}
	add("seerr", seerrOK, true, "Seerr is connected", "Check the Seerr URL and API key. Without Sonarr and Radarr, show and movie details come from TMDB through Seerr.")
	wantTV := p.Sonarr != nil && p.Sonarr.Titles > 0
	wantMovies := p.Radarr != nil && p.Radarr.Titles > 0
	tvOK := writableDir(s.Import.TVRoot)
	add("tvRoot", tvOK, wantTV || p.Sonarr == nil, "The TV library folder is writable", "Set the TV library folder to where Sonarr keeps shows, as roarr sees it.")
	movieOK := writableDir(s.Import.MovieRoot)
	add("movieRoot", movieOK, wantMovies || p.Radarr == nil, "The movie library folder is writable", "Set the movie library folder to where Radarr keeps movies, as roarr sees it.")
	if p.Sonarr != nil {
		add("sonarr", p.Sonarr.Error == "", true, "roarr can read the Sonarr library", p.Sonarr.Error)
		add("sonarrRoots", allOK(p.Sonarr.Roots), wantTV, "roarr sees every Sonarr root folder inside the TV library folder",
			"Sonarr's folders must be inside the TV library folder. If roarr mounts them elsewhere, add the mapping to the AV1 path map (Sonarr/Radarr path = roarr path).")
	}
	if p.Radarr != nil {
		add("radarr", p.Radarr.Error == "", true, "roarr can read the Radarr library", p.Radarr.Error)
		add("radarrRoots", allOK(p.Radarr.Roots), wantMovies, "roarr sees every Radarr root folder inside the movie library folder",
			"Radarr's folders must be inside the movie library folder. If roarr mounts them elsewhere, add the mapping to the AV1 path map.")
	}
	dl, dlErr := a.downloadDir(ctx)
	add("downloads", dlErr == nil, true, "roarr sees qBittorrent's download folder", fmt.Sprint(dlErr))
	if dlErr == nil && s.Import.Transfer == "hardlink" {
		root := s.Import.TVRoot
		if !tvOK {
			root = s.Import.MovieRoot
		}
		err := canHardlink(dl, root)
		add("hardlink", err == nil, false, "Downloads can be hardlinked into the library", "Imports copy instead, which takes time and space: "+fmt.Sprint(err)+". Put downloads and the library on one filesystem and one Docker mount.")
	}
	add("jellyfin", c.Jellyfin != nil && s.Jellyfin.APIKey != "", false, "Jellyfin is connected", "Without Jellyfin, new files show up at its next library scan.")
	locked := a.Settings.Locked()
	if locked["IMPORT_MODE"] && !s.Import.Native() || locked["IMPORT_STANDALONE"] && !s.Import.Standalone {
		add("mode", false, true, "roarr can switch to running the library", "IMPORT_MODE=arr or IMPORT_STANDALONE=false is set in the environment; remove it.")
	}
	p.Ready = true
	for _, ck := range p.Checks {
		if ck.Need && !ck.OK {
			p.Ready = false
		}
	}
	return p
}

// allOK reports whether roarr sees every root folder; no root folders (or
// none that could be listed) is not OK.
func allOK(ds []TakeoverDir) bool {
	if len(ds) == 0 {
		return false
	}
	for _, d := range ds {
		if !d.OK {
			return false
		}
	}
	return true
}

func rootsView(ctx context.Context, c *arr.Client, local string, maps []importer.PathMap, titles []string) []TakeoverDir {
	out := []TakeoverDir{} // never null: the UI lists them
	roots, err := rootPaths(ctx, c, len(titles))
	if err != nil {
		return out
	}
	for _, r := range roots {
		p, ok := mapArrPath(r, nil, local, maps)
		out = append(out, TakeoverDir{Path: r, Local: p, OK: ok})
	}
	// An unmapped root needs a visible title underneath it. The local
	// library folder alone would appear to match every remote root.
	for _, title := range titles {
		i, rel := relativeTitle(roots, title)
		if i < 0 || out[i].Local != "" || local == "" {
			continue
		}
		if p, ok := mapArrPath(title, roots, local, maps); ok && p == filepath.Join(local, rel) {
			out[i].Local, out[i].OK = local, true
		}
	}
	return out
}

// A title under nested roots belongs to the most specific one.
func relativeTitle(roots []string, title string) (int, string) {
	best, rel := -1, ""
	p := filepath.FromSlash(normClientPath(title))
	for i, root := range roots {
		if root == "" || best >= 0 && len(root) <= len(roots[best]) {
			continue
		}
		if r, ok := inside(filepath.FromSlash(normClientPath(root)), p); ok && r != "." {
			best, rel = i, r
		}
	}
	return best, rel
}

// arrPathMaps are the maps from Sonarr/Radarr paths to roarr's.
func (a *App) arrPathMaps() []importer.PathMap {
	s := a.Settings.Get()
	return []importer.PathMap{pathMap("TRANSCODE_PATH_MAP", s.Transcode.PathMap), pathMap("VERIFY_PATH_MAP", s.Verify.PathMap)}
}

// mapArrPath finds where roarr sees a Sonarr/Radarr path inside its local
// library root: the same path, a path map, or the path relative to one of
// the *arr's root folders. It reports false when no candidate exists on
// disk, and then returns the first candidate inside the root, if any.
func mapArrPath(p string, roots []string, local string, maps []importer.PathMap) (string, bool) {
	if local == "" {
		return "", false
	}
	p = normClientPath(p)
	cands := []string{filepath.Clean(filepath.FromSlash(p))}
	for _, m := range maps {
		if q, ok := m.Match(p); ok {
			cands = append(cands, filepath.Clean(filepath.FromSlash(q)))
		}
	}
	// A missing mapped folder must not resolve to another title with
	// the same name directly under the library root.
	if len(cands) == 1 {
		if i, rel := relativeTitle(roots, p); i >= 0 {
			cands = append(cands, filepath.Join(local, rel))
		}
	}
	fallback := ""
	for _, c := range cands {
		if _, ok := inside(local, c); !ok {
			continue
		}
		if dirExists(c) {
			if !resolvedInside(local, c) {
				return "", false
			}
			return c, true
		}
		if fallback == "" {
			fallback = c
		}
	}
	return fallback, false
}

func resolvedInside(root, p string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return false
	}
	_, ok := inside(realRoot, real)
	return ok
}

// inside reports whether p is root or below it, and p relative to root.
func inside(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func writableDir(p string) bool {
	if p == "" || !dirExists(p) {
		return false
	}
	f, err := os.CreateTemp(p, ".roarr-write-*")
	if err != nil {
		return false
	}
	f.Close()
	_ = os.Remove(f.Name())
	return true
}

// downloadDir is qBittorrent's folder for roarr's downloads, as roarr sees
// it.
func (a *App) downloadDir(ctx context.Context) (string, error) {
	c, s := a.C(), a.Settings.Get().Import
	if c.QBit == nil {
		return "", errors.New("qBittorrent is not connected")
	}
	p := s.SavePath
	if p == "" {
		var err error
		if p, err = c.QBit.DefaultSavePath(ctx); err != nil {
			return "", err
		}
	}
	pm := pathMap("QBIT_PATH_MAP", s.PathMap)
	local := filepath.FromSlash(normClientPath(pm.Map(p)))
	if !dirExists(local) {
		return "", fmt.Errorf("qBittorrent saves to %s, which roarr cannot see at %s: set the path map (qBittorrent path = roarr path)", p, local)
	}
	return local, nil
}

// canHardlink tries one link from the download folder into the library.
func canHardlink(from, to string) error {
	if to == "" {
		return errors.New("no library folder")
	}
	f, err := os.CreateTemp(from, ".roarr-link-*")
	if err != nil {
		return err
	}
	f.Close()
	defer os.Remove(f.Name())
	dst := filepath.Join(to, filepath.Base(f.Name()))
	if err := os.Link(f.Name(), dst); err != nil {
		return err
	}
	return os.Remove(dst)
}

// TakeoverState is the progress of the latest takeover.
func (a *App) TakeoverState() TakeoverState { return a.Native.takeoverState() }

func (n *Native) takeoverState() TakeoverState {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := n.takeover
	st.Skipped = append([]string(nil), st.Skipped...)
	return st
}

func (n *Native) setTakeover(fn func(*TakeoverState)) {
	n.mu.Lock()
	fn(&n.takeover)
	n.mu.Unlock()
}

// claimTakeover marks a takeover running, unless one already is.
func (n *Native) claimTakeover() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.takeover.Running {
		return false
	}
	n.takeover = TakeoverState{Running: true, Started: time.Now(), Step: "Starting"}
	return true
}

// StartTakeover runs a takeover in the background. It refuses while one
// runs or while a needed check fails.
func (a *App) StartTakeover(ctx context.Context) (TakeoverPlan, error) {
	p := a.TakeoverPlan(ctx)
	if p.State.Running {
		return p, errors.New("a takeover is already running")
	}
	if !p.Ready {
		for _, ck := range p.Checks {
			if ck.Need && !ck.OK {
				return p, errors.New(ck.Hint)
			}
		}
	}
	n := a.Native
	if !n.claimTakeover() { // the plan took a while: another start may have claimed it since
		return p, errors.New("a takeover is already running")
	}
	p.State = n.takeoverState()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		err := a.runTakeover(ctx)
		n.setTakeover(func(st *TakeoverState) {
			st.Running, st.Finished, st.Step = false, time.Now(), ""
			if err != nil {
				st.Error = err.Error()
			}
		})
		st := n.takeoverState()
		slog.Info("takeover done", "shows", st.Shows, "movies", st.Movies, "files", st.Files, "skipped", len(st.Skipped), "err", err)
	}()
	return p, nil
}

func (n *Native) skipTakeover(what string, err error) {
	slog.Warn("takeover: skipped", "title", what, "err", err)
	n.setTakeover(func(st *TakeoverState) { st.Skipped = append(st.Skipped, what+": "+err.Error()) })
}

func (a *App) runTakeover(ctx context.Context) error {
	n := a.Native
	s := a.Settings.Get().Import
	son, rad := a.arrSources()
	maps := a.arrPathMaps()
	if son != nil {
		if err := a.takeOverSonarr(ctx, son, s.TVRoot, maps); err != nil {
			return fmt.Errorf("sonarr: %w", err)
		}
	}
	if rad != nil {
		if err := a.takeOverRadarr(ctx, rad, s.MovieRoot, maps); err != nil {
			return fmt.Errorf("radarr: %w", err)
		}
	}
	n.setTakeover(func(st *TakeoverState) { st.Step = "Looking for folders on disk" })
	if err := a.takeOverFolders(ctx); err != nil {
		return err
	}
	qb, q := a.C().QBit, a.Settings.Get().QBit
	st, err := a.Settings.Update(func(cs *config.Settings) {
		// Standalone mode drops the clients that discovered this address.
		if q.URL == "" && qb != nil {
			cs.QBit.URL = qb.Base
			if q.Username == "" {
				cs.QBit.Username = qb.Username
			}
		}
		cs.Import.Mode, cs.Import.Standalone = "native", true
	})
	if err != nil {
		return err
	}
	if !st.Import.OwnsLibrary() {
		return errors.New("the library is copied, but the environment (IMPORT_MODE or IMPORT_STANDALONE) keeps Sonarr and Radarr in charge")
	}
	n.forgetShows()
	return nil
}

func (a *App) takeOverSonarr(ctx context.Context, son *arr.Sonarr, root string, maps []importer.PathMap) error {
	n := a.Native
	series, err := takeoverList(son.AllSeries(ctx))
	if err != nil {
		return err
	}
	roots, err := rootPaths(ctx, son.Client, len(series))
	if err != nil {
		return err
	}
	batch := takeoverBatch{n: n}
	for i, sr := range series {
		if ctx.Err() != nil {
			break
		}
		n.setTakeover(func(st *TakeoverState) { st.Step = fmt.Sprintf("Sonarr: %s (%d of %d)", sr.Title, i+1, len(series)) })
		if sr.TmdbID == 0 { // Sonarr v3 has no TMDB ids, and roarr reloads episode lists from TMDB
			sr.TmdbID = a.tmdbForTvdb(ctx, sr.Title, sr.TvdbID)
		}
		t, files, err := a.takeOverShow(ctx, son, sr, roots, root, maps)
		if err != nil {
			n.skipTakeover(sr.Title, err)
			continue
		}
		if t.TMDB() == 0 {
			n.skipTakeover(sr.Title, errors.New("taken over, but TMDB does not know its TVDB id, so roarr will not learn of new episodes"))
		}
		if err := batch.add(ctx, t, files); err != nil {
			return err
		}
	}
	return batch.save(ctx)
}

func (a *App) takeOverShow(ctx context.Context, son *arr.Sonarr, sr arr.Series, roots []string, root string, maps []importer.PathMap) (importer.Title, []importer.FileRecord, error) {
	if sr.TmdbID == 0 && sr.TvdbID == 0 {
		return importer.Title{}, nil, errors.New("no TMDB or TVDB id")
	}
	eps, err := takeoverList(son.Episodes(ctx, sr.ID))
	if err != nil {
		return importer.Title{}, nil, err
	}
	files, err := takeoverList(son.EpisodeFiles(ctx, sr.ID))
	if err != nil {
		return importer.Title{}, nil, err
	}
	folder, seen := mapArrPath(sr.Path, roots, root, maps)
	if folder == "" || folder == root || !seen && len(files) > 0 {
		return importer.Title{}, nil, fmt.Errorf("roarr cannot see its folder %s inside %s", sr.Path, root)
	}
	t := importer.Title{Kind: media.TV, Title: sr.Title, Year: sr.Year, TmdbID: sr.TmdbID, TvdbID: sr.TvdbID, ImdbID: sr.ImdbID,
		Anime: sr.SeriesType == "anime", Poster: arr.Poster(sr.Images), MetaAt: time.Now().UTC().Format(time.RFC3339), Unmonitored: !sr.Monitored}
	a.Native.keepShowKey(&t)
	t.Folder = folderName(root, folder, t)
	for _, alt := range sr.AlternateTitles {
		t.Aliases = append(t.Aliases, alt.Title)
	}
	byFile := map[int][]arr.Episode{}
	for _, e := range eps {
		ep := importer.Episode{Season: e.SeasonNumber, Number: e.EpisodeNumber, Absolute: e.AbsoluteEpisodeNumber, Title: e.Title}
		if !e.AirDateUTC.IsZero() {
			ep.AirDate = e.AirDateUTC.Local().Format(time.DateOnly)
		}
		t.Episodes = append(t.Episodes, ep)
		id := importer.EpisodeID(e.SeasonNumber, e.EpisodeNumber)
		if e.Monitored {
			t.Monitor = append(t.Monitor, id)
		} else {
			t.Ignore = append(t.Ignore, id)
		}
		if e.EpisodeFileID > 0 {
			byFile[e.EpisodeFileID] = append(byFile[e.EpisodeFileID], e)
		} else if e.HasFile {
			a.Native.skipTakeover(sr.Title, fmt.Errorf("Sonarr omitted the file ID for S%02dE%02d", e.SeasonNumber, e.EpisodeNumber))
		}
	}
	sort.Slice(t.Episodes, func(i, k int) bool {
		if t.Episodes[i].Season != t.Episodes[k].Season {
			return t.Episodes[i].Season < t.Episodes[k].Season
		}
		return t.Episodes[i].Number < t.Episodes[k].Number
	})
	var recs []importer.FileRecord
	for _, f := range files {
		cov := byFile[f.ID]
		if len(cov) == 0 {
			a.Native.skipTakeover(sr.Title, fmt.Errorf("Sonarr lists no episodes for %s", cmp.Or(f.Path, f.RelativePath)))
			continue
		}
		delete(byFile, f.ID)
		p, ok := arrFile(folder, sr.Path, f, root, maps)
		if !ok {
			a.Native.skipTakeover(sr.Title, fmt.Errorf("roarr cannot see file %s inside %s", cmp.Or(f.Path, f.RelativePath), root))
			continue
		}
		var nums []int
		for _, e := range cov {
			nums = append(nums, e.EpisodeNumber)
		}
		sort.Ints(nums)
		recs = append(recs, adoptedRecord(t, f, p, cov[0].SeasonNumber, nums))
	}
	for id, cov := range byFile {
		a.Native.skipTakeover(sr.Title, fmt.Errorf("Sonarr omitted file %d for S%02dE%02d", id, cov[0].SeasonNumber, cov[0].EpisodeNumber))
	}
	return t, recs, nil
}

func (a *App) takeOverRadarr(ctx context.Context, rad *arr.Radarr, root string, maps []importer.PathMap) error {
	n := a.Native
	movies, err := takeoverList(rad.Movies(ctx))
	if err != nil {
		return err
	}
	roots, err := rootPaths(ctx, rad.Client, len(movies))
	if err != nil {
		return err
	}
	// Radarr returns every file with the movies. There are no more upstream
	// requests to checkpoint between, so save the list once.
	batch := takeoverBatch{n: n, titles: make([]importer.Title, 0, len(movies))}
	for i, m := range movies {
		if ctx.Err() != nil {
			break
		}
		n.setTakeover(func(st *TakeoverState) { st.Step = fmt.Sprintf("Radarr: %s (%d of %d)", m.Title, i+1, len(movies)) })
		if m.TmdbID == 0 {
			n.skipTakeover(m.Title, errors.New("no TMDB id"))
			continue
		}
		folder, seen := mapArrPath(m.Path, roots, root, maps)
		if folder == "" || folder == root || !seen && m.MovieFile != nil {
			n.skipTakeover(m.Title, fmt.Errorf("roarr cannot see its folder %s inside %s", m.Path, root))
			continue
		}
		t := importer.Title{Kind: media.Movie, Title: m.Title, Year: m.Year, TmdbID: m.TmdbID, ImdbID: m.ImdbID, Poster: arr.Poster(m.Images), Unmonitored: !m.Monitored}
		t.Folder = folderName(root, folder, t)
		for _, alt := range m.AlternateTitles {
			t.Aliases = append(t.Aliases, alt.Title)
		}
		batch.titles = append(batch.titles, t)
		if f := m.MovieFile; f != nil {
			if p, ok := arrFile(folder, m.Path, *f, root, maps); ok {
				batch.files = append(batch.files, adoptedRecord(t, *f, p, 0, nil))
			} else {
				n.skipTakeover(m.Title, fmt.Errorf("roarr cannot see file %s inside %s", cmp.Or(f.Path, f.RelativePath), root))
			}
		} else if m.HasFile {
			n.skipTakeover(m.Title, errors.New("Radarr omitted the movie file details"))
		}
	}
	return batch.save(ctx)
}

// rootPaths lists an *arr's root folders. Titles without a root folder
// cannot be placed, so the takeover stops (and roarr keeps using the *arr)
// rather than finish without them.
func rootPaths(ctx context.Context, c *arr.Client, titles int) ([]string, error) {
	rs, err := c.RootFolders(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing root folders: %w", err)
	}
	if len(rs) == 0 && titles > 0 {
		return nil, errors.New("it has titles but no root folders")
	}
	var out []string
	for _, r := range rs {
		out = append(out, r.Path)
	}
	return out, nil
}

// tmdbForTvdb finds the TMDB id of a show by its TVDB id: a Seerr search
// for its name, checked against each hit's TVDB id. 0 when none matches.
func (a *App) tmdbForTvdb(ctx context.Context, name string, tvdbID int) int {
	sc := a.C().Seerr
	if sc == nil || tvdbID == 0 {
		return 0
	}
	res, err := sc.Search(ctx, name)
	if err != nil {
		return 0
	}
	checked := 0
	for _, r := range res {
		if r.MediaType != "tv" || checked == 5 { // the show is among the first hits for its own name
			continue
		}
		checked++
		if tv, err := sc.TV(ctx, r.ID); err == nil && tv.ExternalIDs.TvdbID == tvdbID {
			return tv.ID
		}
	}
	return 0
}

// arrFile is where roarr sees a Sonarr/Radarr file: in the title folder
// under its relative path, or its own path mapped.
func arrFile(folder, arrFolder string, f arr.MediaFile, root string, maps []importer.PathMap) (string, bool) {
	usable := func(p string) bool {
		st, err := os.Lstat(p)
		if err != nil || importer.InsideRoot(root, p) != nil {
			return false
		}
		if st.Mode()&os.ModeSymlink == 0 {
			return st.Mode().IsRegular()
		}
		// InsideRoot allows deleting a link. Adoption follows its target.
		return resolvedInside(root, p) && fileExists(p)
	}
	rel := filepath.FromSlash(normClientPath(f.RelativePath))
	if f.Path != "" {
		if r, ok := inside(filepath.FromSlash(normClientPath(arrFolder)), filepath.FromSlash(normClientPath(f.Path))); ok {
			rel = r
		}
	}
	if filepath.IsLocal(rel) {
		if p := filepath.Join(folder, rel); usable(p) {
			return p, true
		}
	}
	if f.Path != "" {
		for _, m := range maps {
			if p, ok := m.Match(f.Path); ok && usable(p) {
				return p, true
			}
		}
	}
	return "", false
}

// folderName is the title's folder relative to the library root, or ""
// when it is the name roarr would give it anyway.
func folderName(root, folder string, t importer.Title) string {
	rel, ok := inside(root, folder)
	if !ok || rel == "." || rel == importer.TitleWithYear(t.Title, t.Year) {
		return ""
	}
	return rel
}

// adoptedRecord records a file Sonarr or Radarr placed. Its quality comes
// from the release it was grabbed as (sceneName) or the *arr's quality, so
// roarr upgrades it only to something better.
func adoptedRecord(t importer.Title, f arr.MediaFile, p string, season int, eps []int) importer.FileRecord {
	name := f.SceneName
	if name == "" {
		name = strings.TrimSpace(filepath.Base(f.RelativePath) + " " + f.Quality.Quality.Name)
	}
	at, _ := time.Parse(time.RFC3339, f.DateAdded)
	size := f.Size
	if st, err := os.Stat(p); err == nil {
		size = st.Size()
	}
	return importer.FileRecord{TitleKey: t.Key(), Season: season, Episodes: eps, Path: p, Size: size, Release: name,
		Rank: importer.QualityRank(name), Method: "adopted", ImportedAt: at}
}

const takeoverBatchSize = 64

// Collect complete titles outside the store lock. Checkpoint long passes
// and save each source before the next one needs to see its titles.
type takeoverBatch struct {
	n      *Native
	titles []importer.Title
	files  []importer.FileRecord
}

func (b *takeoverBatch) add(ctx context.Context, t importer.Title, files []importer.FileRecord) error {
	b.titles = append(b.titles, t)
	b.files = append(b.files, files...)
	if len(b.titles) < takeoverBatchSize {
		return nil
	}
	return b.save(ctx)
}

func (b *takeoverBatch) save(ctx context.Context) error {
	if err := b.n.store.Adopt(b.titles, b.files); err != nil {
		return fmt.Errorf("saving library: %w", err)
	}
	b.n.setTakeover(func(st *TakeoverState) {
		for _, t := range b.titles {
			if t.Kind == media.TV {
				st.Shows++
			} else {
				st.Movies++
			}
		}
		st.Files += len(b.files)
	})
	b.titles, b.files = nil, nil
	return ctx.Err()
}

// idTag reads the ids some tools put in folder names: "[tmdbid-123]",
// "{tmdb-123}", "[tvdbid-456]", "{imdb-tt789}".
var idTag = regexp.MustCompile(`(?i)[\[{](tmdb|tvdb|imdb)(?:id)?[-=]((?:tt)?\d+)[\]}]`)

// folderYear is "Name (2019)".
var folderYear = regexp.MustCompile(`^(.*?)\s*\((\d{4})\)\s*$`)

// takeOverFolders adds title folders in the library roots that no tracked
// title owns. Folders Seerr cannot identify by ID, name and optional year
// are listed as skipped.
func (a *App) takeOverFolders(ctx context.Context) error {
	n, c, s := a.Native, a.C(), a.Settings.Get().Import
	im := n.Importer()
	batch := takeoverBatch{n: n}
	claimed := map[string]bool{}
	owned := map[string]bool{}
	for _, t := range n.store.Titles() {
		owned[filepath.Clean(im.TitleFolder(t))] = true
	}
	for _, kind := range media.Kinds {
		root := s.TVRoot
		if kind == media.Movie {
			root = s.MovieRoot
		}
		ents, _ := os.ReadDir(root)
		for _, e := range ents {
			dir := filepath.Join(root, e.Name())
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || owned[dir] {
				continue
			}
			if ctx.Err() != nil {
				return batch.save(ctx)
			}
			if c.Seerr == nil {
				n.skipTakeover(e.Name(), errors.New("Seerr is needed to identify a folder"))
				continue
			}
			t, err := a.identifyFolder(ctx, c.Seerr, kind, e.Name())
			if ctx.Err() != nil {
				return batch.save(ctx)
			}
			if err != nil {
				n.skipTakeover(e.Name(), err)
				continue
			}
			n.keepShowKey(&t)
			t.Folder = folderName(root, dir, t)
			if _, ok := n.store.Title(t.Key()); ok || claimed[t.Key()] {
				n.skipTakeover(e.Name(), errors.New("another folder already holds "+importer.TitleWithYear(t.Title, t.Year)))
				continue
			}
			var recs []importer.FileRecord
			for _, f := range im.OnDisk(t) {
				if f.Record == nil {
					name := filepath.Base(f.Path)
					recs = append(recs, importer.FileRecord{TitleKey: t.Key(), Season: f.Season, Episodes: f.Episodes, Path: f.Path, Size: f.Size,
						Release: name, Rank: importer.QualityRank(name), Method: "adopted", ImportedAt: time.Now().UTC()})
				}
			}
			if kind == media.Movie && len(recs) > 1 {
				sort.Slice(recs, func(i, k int) bool { return recs[i].Size > recs[k].Size })
				recs = recs[:1] // the largest video is the movie; the rest are extras
			}
			claimed[t.Key()] = true
			if err := batch.add(ctx, t, recs); err != nil {
				return err
			}
		}
	}
	return batch.save(ctx)
}

// identifyFolder finds the TMDB title of a library folder.
func (a *App) identifyFolder(ctx context.Context, sc *seerr.Client, kind media.Kind, name string) (importer.Title, error) {
	tmdbID := 0
	for _, m := range idTag.FindAllStringSubmatch(name, -1) {
		if strings.EqualFold(m[1], "tmdb") {
			tmdbID, _ = strconv.Atoi(m[2])
		}
	}
	clean := strings.TrimSpace(idTag.ReplaceAllString(name, ""))
	title, year := clean, 0
	if m := folderYear.FindStringSubmatch(clean); m != nil {
		title = m[1]
		year, _ = strconv.Atoi(m[2])
	}
	if tmdbID == 0 {
		res, err := sc.Search(ctx, title)
		if err != nil {
			return importer.Title{}, err
		}
		// Without a year in the folder name, the name alone must be
		// unambiguous: "The Office" is two shows.
		var hits []int
		for _, r := range res {
			if r.MediaType == string(kind) && release.Normalize(r.DisplayTitle()) == release.Normalize(title) && (year == 0 || r.Year() == year) {
				hits = append(hits, r.ID)
			}
		}
		switch {
		case len(hits) == 0:
			return importer.Title{}, errors.New("no TMDB title has this name and year")
		case len(hits) > 1 && year == 0:
			return importer.Title{}, errors.New("several TMDB titles have this name; add the year to the folder name, as in \"Name (2005)\"")
		}
		tmdbID = hits[0]
	}
	if kind == media.Movie {
		m, err := sc.Movie(ctx, tmdbID)
		if err != nil {
			return importer.Title{}, err
		}
		imdb := m.ImdbID
		if imdb == "" {
			imdb = m.ExternalIDs.ImdbID
		}
		return importer.Title{Kind: media.Movie, Title: m.Title, Year: m.Year(), TmdbID: m.ID, ImdbID: imdb, Poster: seerr.Poster(m.PosterPath, "w342")}, nil
	}
	tv, err := sc.TV(ctx, tmdbID)
	if err != nil {
		return importer.Title{}, err
	}
	var seasons []int
	for _, s := range tv.Seasons {
		seasons = append(seasons, s.SeasonNumber)
	}
	eps, err := seerrEpisodes(ctx, sc, tv.ID, seasons)
	t := importer.Title{Kind: media.TV, Title: tv.Name, Year: tv.Year(), TmdbID: tv.ID, TvdbID: tv.ExternalIDs.TvdbID, ImdbID: tv.ExternalIDs.ImdbID,
		Anime: tv.IsAnime(), Episodes: eps, Partial: err != nil, Poster: seerr.Poster(tv.PosterPath, "w342")}
	if err == nil {
		t.MetaAt = time.Now().UTC().Format(time.RFC3339)
	}
	return t, nil
}
