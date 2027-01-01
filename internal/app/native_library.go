package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/seerr"
)

// The native library: with IMPORT_MODE=native and no Sonarr (shows) or
// Radarr (movies), the library list, the title pages and the management
// actions come from roarr's own library.json, with metadata from TMDB
// through Seerr. The API shapes are the same as in arr mode:
//
//   - The library id is set at first import to the TMDB id if known,
//     otherwise tvdbIDBase plus the TVDB id.
//   - An episode's id is season*10000 + number (importer.EpisodeID).
//   - Monitoring: a title is monitored unless switched off. Its monitored
//     episodes are the ones grabbed or monitored on purpose, and every
//     episode that airs after roarr started to track the title.

// ErrNotFound means a title or file is not known.
var ErrNotFound = errors.New("not found")

// ErrUnknownKind is a request for a kind of title roarr does not get.
var ErrUnknownKind = errors.New("unknown kind")

// tvdbIDBase offsets the library id of a title that has no TMDB id.
const tvdbIDBase = 1 << 30

// metaMaxAge is how long a stored episode list is used before it is loaded
// again.
const metaMaxAge = 6 * time.Hour

// nativeLib reports whether the library of a kind comes from roarr's
// library.json.
func (a *App) nativeLib(kind media.Kind) bool {
	if a.Native == nil || a.Settings == nil || !a.Settings.Get().Import.Native() {
		return false
	}
	return a.C().Arr(kind) == nil
}

// NativeID is the library id of a title in the native library, 0 when it
// has neither a TMDB nor a TVDB id.
func NativeID(t importer.Title) int {
	switch {
	case t.TmdbID > 0:
		return t.TmdbID
	case t.TvdbID > 0:
		return tvdbIDBase + t.TvdbID
	}
	return 0
}

// titleByID finds a tracked title by its library id.
func (n *Native) titleByID(kind media.Kind, id int) (importer.Title, error) {
	if id > 0 {
		t, ok := n.store.Title(importer.Title{Kind: kind, TmdbID: id}.Key())
		if !ok && id > tvdbIDBase {
			t, ok = n.store.Title(importer.Title{Kind: kind, TvdbID: id - tvdbIDBase}.Key())
		}
		if ok && t.Kind == kind && NativeID(t) == id {
			return t, nil
		}
	}
	return importer.Title{}, fmt.Errorf("%s %d is not in roarr's library: %w", kind, id, ErrNotFound)
}

// aired reports whether an air date is today or earlier. An unknown date
// counts as not aired.
func aired(date string) bool { return date != "" && date <= importer.Today() }

// episodeMonitored applies the monitoring rules of a title to one episode.
func episodeMonitored(t importer.Title, season, number int, airDate string) bool {
	if t.Unmonitored {
		return false
	}
	id := importer.EpisodeID(season, number)
	if slices.Contains(t.Ignore, id) {
		return false
	}
	if slices.Contains(t.Monitor, id) {
		return true
	}
	return season > 0 && t.Added != "" && airDate != "" && airDate > t.Added
}

// stillMonitored keeps the ids (episode ids, or the movie's own id) that
// the native library title with this library id monitors now.
func (n *Native) stillMonitored(kind media.Kind, id int, ids []int) []int {
	t, err := n.titleByID(kind, id)
	if err != nil || t.Unmonitored {
		return nil
	}
	if kind == media.Movie {
		return ids
	}
	airs := map[int]string{}
	for _, e := range t.Episodes {
		airs[importer.EpisodeID(e.Season, e.Number)] = e.AirDate
	}
	var out []int
	for _, id := range ids {
		if episodeMonitored(t, id/10000, id%10000, airs[id]) {
			out = append(out, id)
		}
	}
	return out
}

// queued returns the episodes (season, number) of a title that a native
// job is still downloading or importing.
func (n *Native) queued(key string) map[[2]int]bool {
	out := map[[2]int]bool{}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, j := range n.jobs {
		if j.TitleKey != key || j.final() || j.replacing {
			continue
		}
		if j.Kind == media.Movie {
			out[[2]int{}] = true
			continue
		}
		// Until we can see the videos, the assignment is our only
		// evidence. A mapped pack can omit an episode it promised.
		if !j.Planned && len(j.Files) == 0 || len(j.Archives) > 0 && !j.Unpacked {
			for _, w := range j.Wanted {
				out[w] = true
			}
		}
		for _, f := range j.Files {
			if !f.Skipped && !f.Imported && f.Error == "" {
				for _, e := range f.Placement.Episodes {
					out[[2]int{f.Placement.Season, e}] = true
				}
			}
		}
	}
	return out
}

// Files from a pack share the release name, but each has its own path and source.
func nativeFileRelease(f importer.LibraryFile, parsed *titleCache) release.Info {
	if f.Record != nil && f.Record.Release != "" {
		return parsed.parse(f.Record.Release)
	}
	return release.Parse(filepath.Base(f.Path))
}

// nativeFileInfo describes a library video for the title pages.
func nativeFileInfo(f importer.LibraryFile, parsed *titleCache) *FileInfo {
	fi := &FileInfo{Path: f.Path, Size: f.Size}
	if f.Record != nil {
		fi.DownloadID = f.Record.Hash
		fi.Added = f.Record.ImportedAt.Format(time.RFC3339)
	}
	i := nativeFileRelease(f, parsed)
	if i.Resolution == 0 && f.Record != nil && f.Record.Source != "" {
		i = release.Parse(filepath.Base(f.Record.Source))
	}
	q := string(i.Source)
	if i.Resolution > 0 {
		q = strings.TrimPrefix(q+"-"+strconv.Itoa(i.Resolution)+"p", "-")
	}
	fi.Quality, fi.Resolution, fi.Group, fi.Codec, fi.HDR, fi.Audio = q, i.Resolution, i.Group, i.Codec, i.HDR, i.Audio
	return fi
}

// showState is a native show's episodes with their disk, queue and
// monitoring state.
type showState struct {
	seasons []SeasonDetail
	have    int
	total   int
	size    int64
}

type showView int

const (
	showCounts showView = iota
	showEpisodes
	showDetails
)

// Monitoring and searches need ordered episodes. Only the show page
// needs parsed file quality.
func (n *Native) showSeasons(t importer.Title) []SeasonDetail {
	return n.scanShow(t, n.Importer().OnDisk(t), showEpisodes).seasons
}

func (n *Native) scanShow(t importer.Title, files []importer.LibraryFile, view showView) showState {
	type ep struct {
		importer.Episode
		file *importer.LibraryFile
	}
	eps := make(map[[2]int]ep, len(t.Episodes))
	for _, e := range t.Episodes {
		eps[[2]int{e.Season, e.Number}] = ep{Episode: e}
	}
	var st showState
	for i := range files {
		f := &files[i]
		st.size += f.Size
		for _, number := range f.Episodes {
			se := [2]int{f.Season, number}
			e := eps[se]
			e.file = f
			eps[se] = e
		}
	}
	var queued map[[2]int]bool
	if view != showCounts {
		queued = n.queued(t.Key())
	}
	var parsed *titleCache
	if view == showDetails {
		parsed = &titleCache{}
	}
	bySeason := map[int][]EpisodeDetail{}
	for se, e := range eps {
		has := e.file != nil
		isAired := has || aired(e.AirDate)
		monitored := episodeMonitored(t, se[0], se[1], e.AirDate)
		if has {
			st.have++
		}
		if has || (monitored && isAired) {
			st.total++
		}
		if view == showCounts {
			continue
		}
		d := EpisodeDetail{ID: importer.EpisodeID(se[0], se[1]), Season: se[0], Number: se[1], Absolute: e.Absolute, Title: e.Title, AirDate: e.AirDate,
			Aired: isAired, HasFile: has, Monitored: monitored, Queued: queued[se]}
		if view == showDetails {
			if d.Title == "" {
				d.Title = fmt.Sprintf("Episode %d", se[1])
			}
			if has {
				d.File = nativeFileInfo(*e.file, parsed)
			}
		}
		bySeason[se[0]] = append(bySeason[se[0]], d)
	}
	if view == showCounts {
		return st
	}
	for num, list := range bySeason {
		sort.Slice(list, func(i, j int) bool { return list[i].Number < list[j].Number })
		sd := SeasonDetail{Number: num, Episodes: list}
		for _, e := range list {
			sd.Monitored = sd.Monitored || e.Monitored
		}
		st.seasons = append(st.seasons, sd)
	}
	sortSeasons(st.seasons)
	return st
}

// movieFile returns the largest video of a native movie that is on disk.
func (n *Native) movieFile(t importer.Title) (importer.LibraryFile, bool) {
	return bestMovieFile(n.Importer().OnDisk(t))
}

func bestMovieFile(files []importer.LibraryFile) (importer.LibraryFile, bool) {
	var best importer.LibraryFile
	ok := false
	for _, f := range files {
		if !ok || f.Size > best.Size || (best.Record == nil && f.Record != nil) {
			best, ok = f, true
		}
	}
	return best, ok
}

func nativeItem(t importer.Title) LibraryItem {
	id := NativeID(t)
	return LibraryItem{Source: "roarr", Key: string(t.Kind) + ":" + strconv.Itoa(id), Kind: t.Kind, ID: id, Title: t.Title, Year: t.Year, Poster: t.Poster,
		Monitored: !t.Unmonitored, TvdbID: t.TvdbID, TmdbID: t.TMDB(), ImdbID: t.ImdbID, Aliases: t.Aliases, Anime: t.Anime}
}

func (st showState) libraryItem(t importer.Title) LibraryItem {
	it := nativeItem(t)
	it.Have, it.Total, it.SizeOnDisk = st.have, st.total, st.size
	return it
}

func movieLibraryItem(t importer.Title, files []importer.LibraryFile) (LibraryItem, importer.LibraryFile) {
	it := nativeItem(t)
	it.Total = 1
	f, ok := bestMovieFile(files)
	if ok {
		it.Have, it.SizeOnDisk = 1, f.Size
	}
	return it, f
}

// libraryItem is a native title as a library list entry.
func (n *Native) libraryItem(t importer.Title, files []importer.LibraryFile) LibraryItem {
	if t.Kind == media.Movie {
		it, _ := movieLibraryItem(t, files)
		return it
	}
	return n.scanShow(t, files, showCounts).libraryItem(t)
}

// LibraryApp is who keeps titles of kind: "roarr" (the native library),
// "sonarr" or "radarr".
func (a *App) LibraryApp(kind media.Kind) string {
	switch {
	case a.nativeLib(kind):
		return "roarr"
	case kind == media.Movie:
		return "radarr"
	}
	return "sonarr"
}

// nativeTitleID is the library id of a title roarr's own library tracks,
// or 0.
func (a *App) nativeTitleID(kind media.Kind, tvdbID, tmdbID int) int {
	if !a.nativeLib(kind) || a.Native == nil || (tvdbID == 0 && tmdbID == 0) {
		return 0
	}
	t, _ := a.Native.store.FindTitle(kind, tvdbID, tmdbID)
	return NativeID(t)
}

// appendNativeItems lists only the kinds roarr manages itself.
func (a *App) appendNativeItems(items []LibraryItem) []LibraryItem {
	var kinds []media.Kind
	for _, kind := range media.Kinds {
		if a.nativeLib(kind) {
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) == 0 {
		return items
	}
	n := a.Native
	titles := n.store.Titles()
	onDisk := n.Importer().LibraryScan()
	items = slices.Grow(items, len(titles))
	for _, t := range titles {
		if !slices.Contains(kinds, t.Kind) || NativeID(t) == 0 {
			continue
		}
		items = append(items, n.libraryItem(t, onDisk(t)))
	}
	return items
}

func freshEpisodes(t importer.Title) bool {
	return len(t.Episodes) > 0 && !t.Partial && !metaStale(t.MetaAt)
}

func (a *App) nativeSeriesMeta(ctx context.Context, t importer.Title, fresh bool) (importer.Title, *seerr.TV) {
	tv, update := a.lookupSeriesMeta(ctx, t, fresh)
	if update != nil {
		_, err := a.Native.store.UpdateTitle(t.Key(), func(x *importer.Title) {
			update(x)
			t = *x
		})
		if err != nil {
			slog.Warn("native library: could not save library.json", "err", err)
		}
	}
	return t, tv
}

func (a *App) nativeSeriesDetail(ctx context.Context, id int, read seriesRead) (*SeriesDetail, error) {
	source := a.C()
	n := a.Native
	t, err := n.titleByID(media.TV, id)
	if err != nil {
		return nil, err
	}
	view := showDetails
	if read == seriesSearch {
		view = showEpisodes
	}
	var tv *seerr.TV
	if read != seriesSearch || !freshEpisodes(t) {
		t, tv = a.nativeSeriesMeta(ctx, t, read == seriesRefresh)
	}
	im := n.Importer()
	st := n.scanShow(t, im.OnDisk(t), view)
	d := &SeriesDetail{LibraryItem: st.libraryItem(t), InLibrary: true, Seasons: st.seasons, Path: im.TitleFolder(t), incompleteSeasons: t.Partial}
	if tv != nil {
		d.Overview, d.Fanart, d.Status = tv.Overview, seerr.Poster(tv.BackdropPath, "w1280"), tv.Status
		if d.Poster == "" {
			d.Poster = seerr.Poster(tv.PosterPath, "w342")
		}
		for _, g := range tv.Genres {
			d.Genres = append(d.Genres, g.Name)
		}
	}
	if d.Seasons == nil {
		d.Seasons = []SeasonDetail{}
	}
	// A fallback page must not mask episodes recovered by a concurrent search.
	if source.Sonarr == nil && (source.Seerr == nil || t.TMDB() == 0 || freshEpisodes(t)) {
		a.cacheDetail(source, cachedDetail{series: d, searchOnly: read == seriesSearch}, d.Key)
	}
	return d, nil
}

// keepNumbering guards a show's episode numbers when TMDB loads a new
// list. TMDB can number a show differently from the scene/TVDB numbers its
// files carry (a list taken over from Sonarr, some anime, re-split
// seasons). When the new list lacks an episode that has a file, the stored
// numbers stay, and only episodes that air after the last stored one are
// added from TMDB; otherwise the files would go to other episodes and the
// missing search would grab the same episodes again under the new numbers.
func (n *Native) keepNumbering(t importer.Title, fresh []importer.Episode) []importer.Episode {
	if len(t.Episodes) == 0 {
		return fresh
	}
	have := map[[2]int]bool{}
	for _, e := range fresh {
		have[[2]int{e.Season, e.Number}] = true
	}
	lost := 0
	for _, f := range n.store.Files(t.Key()) {
		for _, e := range f.Episodes {
			if !have[[2]int{f.Season, e}] {
				lost++
			}
		}
	}
	if lost == 0 {
		return fresh
	}
	out := append([]importer.Episode(nil), t.Episodes...)
	last, known := "", map[[2]int]bool{}
	for _, e := range out {
		known[[2]int{e.Season, e.Number}] = true
		if e.Season > 0 { // a special can be dated far ahead
			last = max(last, e.AirDate)
		}
	}
	added := 0
	for _, e := range fresh {
		if last != "" && e.AirDate > last && !known[[2]int{e.Season, e.Number}] {
			out = append(out, e)
			added++
		}
	}
	slog.Info("native library: TMDB numbers this show differently; kept its episode numbers", "title", t.Title, "filesNotInTMDB", lost, "newEpisodes", added)
	return out
}

func metaStale(at string) bool {
	t, err := time.Parse(time.RFC3339, at)
	return err != nil || time.Since(t) > metaMaxAge
}

// lookupSeriesMeta does the network work before the caller updates the
// current title under the store lock. Only the background pass batches saves.
func (a *App) lookupSeriesMeta(ctx context.Context, t importer.Title, fresh bool) (*seerr.TV, func(*importer.Title)) {
	c := a.C().Seerr
	if c == nil || t.TMDB() == 0 {
		return nil, nil
	}
	tv, err := c.TV(ctx, t.TMDB())
	if err != nil {
		slog.Warn("native library: TMDB lookup failed; using stored metadata", "title", t.Title, "err", err)
		return nil, nil
	}
	if !fresh && freshEpisodes(t) {
		return &tv, nil
	}
	var seasons []int
	for _, s := range tv.Seasons {
		seasons = append(seasons, s.SeasonNumber)
	}
	eps, err := seerrEpisodes(ctx, c, t.TMDB(), seasons)
	if err != nil {
		slog.Warn("native library: episode list not refreshed", "title", t.Title, "err", err)
		return &tv, nil
	}
	eps = a.Native.keepNumbering(t, eps)
	poster := seerr.Poster(tv.PosterPath, "w342")
	return &tv, func(x *importer.Title) {
		x.Episodes, x.Partial, x.MetaAt = eps, false, time.Now().UTC().Format(time.RFC3339)
		if x.TvdbID == 0 {
			x.TvdbID = tv.ExternalIDs.TvdbID
		}
		if poster != "" {
			x.Poster = poster
		}
	}
}

func (a *App) nativeMovieMeta(ctx context.Context, t importer.Title, fresh bool) *seerr.Movie {
	c := a.C()
	if c.Seerr == nil || t.TmdbID == 0 {
		return nil
	}
	m, err := c.Seerr.Movie(ctx, t.TmdbID)
	if err != nil {
		slog.Warn("native library: TMDB lookup failed; using stored metadata", "title", t.Title, "err", err)
		return nil
	}
	poster := seerr.Poster(m.PosterPath, "w342")
	if (fresh || t.Poster == "") && poster != "" && poster != t.Poster {
		if _, err := a.Native.store.UpdateTitle(t.Key(), func(x *importer.Title) { x.Poster = poster }); err != nil {
			slog.Warn("native library: could not save library.json", "err", err)
		}
	}
	return &m
}

func (a *App) nativeMovieDetail(ctx context.Context, id int, withCollection bool) (*MovieDetail, error) {
	n := a.Native
	t, err := n.titleByID(media.Movie, id)
	if err != nil {
		return nil, err
	}
	d := &MovieDetail{}
	if m := a.nativeMovieMeta(ctx, t, false); m != nil {
		d = a.movieFromSeerr(ctx, *m, withCollection)
	}
	it, f := movieLibraryItem(t, n.Importer().OnDisk(t))
	if it.Poster == "" {
		it.Poster = d.Poster
	}
	it.Status, it.Network = d.Status, d.Network
	d.LibraryItem, d.InLibrary, d.Path = it, true, n.Importer().TitleFolder(t)
	d.HasFile, d.File = it.Have > 0, nil
	if d.HasFile {
		d.File = nativeFileInfo(f, nil)
	}
	d.Queued = !d.HasFile && n.queued(t.Key())[[2]int{}]
	return d, nil
}

// ---------------------------------------------------------------------------
// Management actions

func (a *App) nativeEpisodes(ctx context.Context, id int, act EpisodeAction) (ActionResult, error) {
	n := a.Native
	t, err := n.titleByID(media.TV, id)
	if err != nil {
		return ActionResult{}, err
	}
	ids := positive(act.EpisodeIDs)
	if len(ids) == 0 {
		return ActionResult{}, errors.New("no episodes given")
	}
	defer a.touched(ctx, media.TV, id)
	want := set(ids)
	switch act.Action {
	case "delete":
		var paths []string
		var notOurs int
		for _, f := range n.Importer().OnDisk(t) {
			hit := false
			for _, e := range f.Episodes {
				hit = hit || want[importer.EpisodeID(f.Season, e)]
			}
			switch {
			case !hit:
			case f.Record == nil:
				notOurs++
			default:
				paths = append(paths, f.Path)
			}
		}
		if len(paths) == 0 {
			if act.RemoveTorrent {
				if result, err := n.retryCleanup(ctx, t, want); result.OK || err != nil {
					return result, err
				}
			}
			if notOurs > 0 {
				return ActionResult{}, fmt.Errorf("roarr did not import %s, so it does not delete them", plural(notOurs, "file"))
			}
			return ActionResult{OK: true, Message: "Nothing to delete; none of those are on disk."}, nil
		}
		res, err := n.deleteFiles(ctx, t, paths, act.RemoveTorrent, !act.KeepMonitored)
		if err != nil {
			return ActionResult{}, err
		}
		if notOurs > 0 {
			res.Message += fmt.Sprintf("; %s not imported by roarr stayed", plural(notOurs, "file"))
		}
		return res, nil
	case "monitor", "unmonitor":
		on := act.Action == "monitor"
		if _, err := n.store.UpdateTitle(t.Key(), func(x *importer.Title) { monitorEpisodes(x, ids, on) }); err != nil {
			return ActionResult{}, err
		}
		return monitoringResult(on, len(ids)), nil
	case "search":
		req := AutoRequest{Kind: media.TV, SeriesID: id, TvdbID: t.TvdbID, TmdbID: t.TMDB(), EpisodeIDs: ids}
		if !n.startSearch(t.Key(), func(ctx context.Context) { a.logAuto(ctx, t, req) }) {
			return ActionResult{OK: true, Message: "roarr is already searching for " + t.Title}, nil
		}
		return ActionResult{OK: true, Count: len(ids), Message: "roarr is searching for " + plural(len(ids), "episode")}, nil
	}
	return ActionResult{}, fmt.Errorf("unknown action %q", act.Action)
}

// nativePatch changes the monitoring of a native library title.
func (a *App) nativePatch(kind media.Kind, id int, p TitlePatch) error {
	n := a.Native
	t, err := n.titleByID(kind, id)
	if err != nil {
		return err
	}
	if p.ProfileID != nil {
		return errors.New("quality profiles are a Sonarr/Radarr feature; native mode uses the release preferences in Settings")
	}
	if p.Monitored == nil {
		return nil
	}
	defer a.touched(context.Background(), kind, id)
	on := *p.Monitored
	if p.Season == nil || kind == media.Movie {
		_, err = n.store.UpdateTitle(t.Key(), func(x *importer.Title) { x.Unmonitored = !on })
		return err
	}
	season := *p.Season
	var ids []int
	for _, s := range n.showSeasons(t) {
		if s.Number != season {
			continue
		}
		for _, e := range s.Episodes {
			ids = append(ids, e.ID)
		}
	}
	_, err = n.store.UpdateTitle(t.Key(), func(x *importer.Title) { monitorEpisodes(x, ids, on) })
	return err
}

// monitorEpisodes turns monitoring of episodes on or off. Monitoring one
// episode monitors its show too.
func monitorEpisodes(x *importer.Title, ids []int, on bool) {
	for _, id := range ids {
		if on {
			x.Monitor, x.Ignore = addInt(x.Monitor, id), removeInt(x.Ignore, id)
		} else {
			x.Monitor, x.Ignore = removeInt(x.Monitor, id), addInt(x.Ignore, id)
		}
	}
	if on {
		x.Unmonitored = false
	}
}

// nativeCommand runs "refresh" (metadata and a Jellyfin rescan) or
// "search" (a search for what is missing) for a native library title.
func (a *App) nativeCommand(ctx context.Context, kind media.Kind, id int, name string) (ActionResult, error) {
	n := a.Native
	t, err := n.titleByID(kind, id)
	if err != nil {
		return ActionResult{}, err
	}
	defer a.touched(ctx, kind, id)
	switch name {
	case "refresh":
		if kind == media.TV {
			t, _ = a.nativeSeriesMeta(ctx, t, true)
		} else {
			a.nativeMovieMeta(ctx, t, true)
		}
		n.refreshTitle(t, 0, false)
		return ActionResult{OK: true, Message: "Refresh started."}, nil
	case "search":
		return a.SearchMissing(ctx, t, true)
	}
	return ActionResult{}, fmt.Errorf("unknown command %q", name)
}

// nativeDeleteMovieFile deletes the movie files roarr imported.
func (a *App) nativeDeleteMovieFile(ctx context.Context, id int, removeTorrent, keepMonitored bool) (ActionResult, error) {
	n := a.Native
	t, err := n.titleByID(media.Movie, id)
	if err != nil {
		return ActionResult{}, err
	}
	defer a.touched(ctx, media.Movie, id)
	var paths []string
	notOurs := 0
	for _, f := range n.Importer().OnDisk(t) {
		if f.Record == nil {
			notOurs++
		} else {
			paths = append(paths, f.Path)
		}
	}
	if len(paths) == 0 {
		if removeTorrent {
			if result, err := n.retryCleanup(ctx, t, nil); result.OK || err != nil {
				return result, err
			}
		}
		if notOurs > 0 {
			return ActionResult{}, errors.New("roarr did not import the file on disk, so it does not delete it")
		}
		return ActionResult{OK: true, Message: "Nothing on disk to delete."}, nil
	}
	return n.deleteFiles(ctx, t, paths, removeTorrent, !keepMonitored)
}

// nativeRemoveTitle stops tracking a title. Downloads of the title that are
// not finished are removed from qBittorrent with their data. With
// deleteFiles, the library files roarr imported are deleted; with
// removeTorrent, the finished torrents of the title are removed too.
func (a *App) nativeRemoveTitle(ctx context.Context, kind media.Kind, id int, deleteFiles, removeTorrent bool) error {
	n := a.Native
	t, err := n.titleByID(kind, id)
	if err != nil {
		return err
	}
	key := t.Key()
	var torrents []importer.FileRecord
	if removeTorrent {
		// The library still names torrents whose jobs aged out.
		torrents = n.store.Files(key)
	}
	var forget []string
	for _, j := range n.Jobs() {
		if j.TitleKey != key {
			continue
		}
		forget = append(forget, j.Hash)
		if !j.final() || removeTorrent {
			torrents = append(torrents, importer.FileRecord{Hash: j.Hash})
		}
	}
	if _, _, err := n.removeTorrents(ctx, torrents, key); err != nil {
		return err
	}
	for _, h := range forget {
		n.Remove(h)
	}
	if deleteFiles {
		// A partial deletion must not trigger a missing search for the files
		// that were successfully removed.
		if _, err := n.store.UpdateTitle(key, func(x *importer.Title) { x.Unmonitored = true }); err != nil {
			return err
		}
		n.libMu.Lock() // an import that is running finishes first
		var paths []string
		for _, f := range n.store.Files(key) {
			paths = append(paths, f.Path)
		}
		var res importer.DeleteResult
		res, err = n.deleteLibraryFiles(paths)
		if err == nil {
			var gone []string
			for p, why := range res.Refused {
				// A former root may be outside the current library. Never
				// delete there, but allow a retry after manual removal.
				if _, statErr := os.Lstat(p); errors.Is(statErr, os.ErrNotExist) {
					gone = append(gone, p)
					continue
				}
				err = errors.Join(err, fmt.Errorf("could not delete %s: %s", p, why))
			}
			if len(gone) > 0 {
				err = errors.Join(err, n.store.Forget(gone...))
			}
		}
		n.libMu.Unlock()
	}
	// Keep the title reachable for a retry if any file was refused.
	if err == nil {
		err = n.store.RemoveTitle(key)
	}
	if err == nil {
		slog.Info("native library: title removed", "title", t.Title, "deleteFiles", deleteFiles, "removeTorrent", removeTorrent)
	}
	n.forgetShows()
	n.refreshTitle(t, 0, deleteFiles)
	a.touched(ctx, kind, id)
	if a.Library != nil {
		a.Library.Load(ctx)
	}
	if err != nil {
		return fmt.Errorf("title still tracked: %w", err)
	}
	return nil
}

// Called under libMu so a later native import at the same path queues after removal.
func (n *Native) deleteLibraryFiles(paths []string) (importer.DeleteResult, error) {
	res, err := n.Importer().Delete(paths)
	if n.app.Transcode != nil && len(res.Removed) > 0 {
		n.app.Transcode.SourcesRemoved(res.Removed)
	}
	return res, err
}

// deleteFiles deletes library files of a title (see importer.Delete),
// optionally removes their torrents, and asks Jellyfin to rescan. With
// unmonitor, what was deleted stops being monitored, so the missing search
// does not get it again; Get and Replace monitor it again.
func (n *Native) deleteFiles(ctx context.Context, t importer.Title, paths []string, removeTorrent, unmonitor bool) (ActionResult, error) {
	n.libMu.Lock()
	res, err := n.deleteLibraryFiles(paths)
	n.libMu.Unlock()
	if err != nil {
		return ActionResult{}, err
	}
	for p, why := range res.Refused {
		slog.Warn("native library: file not deleted", "path", p, "reason", why)
	}
	if len(res.Deleted) == 0 {
		for _, why := range res.Refused {
			return ActionResult{}, errors.New("nothing deleted: " + why)
		}
	}
	slog.Info("native library: files deleted", "title", t.Title, "files", len(res.Deleted), "subtitles", len(res.Subtitles))
	msg := plural(len(res.Deleted), "file") + " deleted"
	if len(res.Refused) > 0 {
		msg += fmt.Sprintf("; %d not deleted (see the log)", len(res.Refused))
	}
	if unmonitor {
		var ids []int
		for _, r := range res.Deleted {
			for _, e := range r.Episodes {
				ids = append(ids, importer.EpisodeID(r.Season, e))
			}
		}
		// Saved before qBittorrent is asked, so no search sees the files gone
		// and still monitored. The files are gone either way, so a failed
		// save is reported, not returned as a failed delete.
		if _, err := n.store.UpdateTitle(t.Key(), func(x *importer.Title) {
			if t.Kind == media.Movie {
				x.Unmonitored = true
			} else {
				monitorEpisodes(x, ids, false)
			}
		}); err != nil {
			slog.Warn("native library: could not stop monitoring deleted files", "title", t.Title, "err", err)
			msg += "; could not stop monitoring them, so the missing search may get them again"
		}
	}
	if removeTorrent {
		removed, kept, err := n.removeTorrents(ctx, res.Deleted, "")
		if err != nil {
			msg += ". Torrent cleanup failed. " + err.Error()
		}
		if removed > 0 {
			msg += "; " + plural(removed, "torrent") + " removed"
		}
		if kept > 0 {
			msg += "; " + plural(kept, "torrent") + " kept because still in use"
		}
	}
	n.forgetShows()
	full := false
	if dir := n.Importer().TitleFolder(t); dir != "" && !dirExists(dir) {
		full = true
	}
	n.refreshTitle(t, 0, full)
	return ActionResult{OK: true, Count: len(res.Deleted), Message: msg}, nil
}

func (n *Native) recordCleanup(hash string, deleted []importer.FileRecord, failure error) {
	j := NativeJob{Hash: hash, Cleanup: true, State: "failed", Created: time.Now(), Message: "Torrent cleanup failed. " + failure.Error()}
	for _, r := range deleted {
		if !strings.EqualFold(r.Hash, hash) || r.TitleKey == "" {
			continue
		}
		title, ok := n.store.Title(r.TitleKey)
		if !ok {
			continue
		}
		j.Kind, j.TitleKey, j.TitleName, j.Release = title.Kind, r.TitleKey, title.Title, r.Release
		for _, e := range r.Episodes {
			j.Wanted = append(j.Wanted, [2]int{r.Season, e})
		}
	}
	if j.TitleKey == "" {
		return
	}
	n.mu.Lock()
	if old := n.jobs[hash]; old == nil || old.final() {
		n.jobs[hash] = &j
	}
	n.mu.Unlock()
	n.save()
}

// A failed cleanup stays in Downloads even if the original job aged out.
// A repeated delete can then finish without touching a new library file.
func (n *Native) retryCleanup(ctx context.Context, t importer.Title, want map[int]bool) (ActionResult, error) {
	var pending []importer.FileRecord
	for _, j := range n.Jobs() {
		if !j.Cleanup || j.TitleKey != t.Key() {
			continue
		}
		if t.Kind == media.TV && !slices.ContainsFunc(j.Wanted, func(ep [2]int) bool { return want[importer.EpisodeID(ep[0], ep[1])] }) {
			continue
		}
		pending = append(pending, importer.FileRecord{Hash: j.Hash})
	}
	if len(pending) == 0 {
		return ActionResult{}, nil
	}
	removed, kept, err := n.removeTorrents(ctx, pending, "")
	if err != nil {
		return ActionResult{}, err
	}
	if kept > 0 {
		return ActionResult{OK: true, Message: "Torrent still in use."}, nil
	}
	return ActionResult{OK: true, Message: plural(removed, "torrent") + " removed"}, nil
}

// removeTorrents removes the torrents the given files came from, with
// their data, unless another library file or job still needs them.
func (n *Native) removeTorrents(ctx context.Context, deleted []importer.FileRecord, retiringTitle string) (removed, kept int, err error) {
	hashes := map[string]bool{}
	for _, r := range deleted {
		if r.Hash != "" {
			hashes[strings.ToLower(r.Hash)] = true
		}
	}
	if len(hashes) == 0 {
		return 0, 0, nil
	}
	c := n.app.C()
	inUse := map[string]bool{}
	for _, r := range n.store.TorrentRefs(hashes, retiringTitle) {
		if inUse[r.Hash] {
			continue
		}
		// Only definite absence releases a reference. An inaccessible
		// library must not turn a permission failure into data loss.
		if _, statErr := os.Stat(r.Path); !errors.Is(statErr, os.ErrNotExist) {
			inUse[r.Hash] = true
		}
	}
	n.mu.Lock()
	for _, j := range n.jobs {
		if retiringTitle != "" && j.TitleKey == retiringTitle {
			continue
		}
		if !hashes[j.Hash] && !hashes[j.AlternateID] {
			continue
		}
		// A failed pack can still hold the only copy of a finished
		// episode, including one awaiting the stall worker's recheck.
		if !j.final() || j.unresolvedStall() || j.hasPendingImport() {
			inUse[j.Hash] = true
			if j.AlternateID != "" {
				inUse[j.AlternateID] = true
			}
		}
	}
	n.mu.Unlock()
	for h := range hashes {
		if inUse[h] {
			kept++
			continue
		}
		var failure error
		if c.QBit == nil {
			failure = fmt.Errorf("qbittorrent %w", ErrNotConfigured)
		} else {
			failure = c.QBit.Delete(ctx, h, true)
		}
		if failure != nil {
			slog.Warn("native library: could not remove torrent", "hash", h, "err", failure)
			err = errors.Join(err, fmt.Errorf("removing torrent %s: %w", h, failure))
			if retiringTitle == "" {
				n.recordCleanup(h, deleted, failure)
			}
			continue
		}
		if retiringTitle == "" {
			n.Remove(h)
		}
		removed++
	}
	return removed, kept, err
}

// ---------------------------------------------------------------------------
// Missing search

// missingRequest is the auto-grab request for what a native title misses:
// monitored, aired episodes that are not on disk and not downloading, or
// the movie when it is not on disk. all includes a movie that is not
// monitored (a search the user asked for).
func (a *App) missingRequest(ctx context.Context, t importer.Title, all bool) (AutoRequest, int, error) {
	cur, tracked := a.Native.store.Title(t.Key())
	if tracked {
		t = cur
	}
	id := NativeID(t)
	if t.Kind == media.Movie {
		if t.Unmonitored && !all {
			return AutoRequest{}, 0, nil
		}
		if _, ok := a.Native.movieFile(t); ok || a.Native.queued(t.Key())[[2]int{}] {
			return AutoRequest{}, 0, nil
		}
		return AutoRequest{Kind: media.Movie, MovieTmdb: []int{t.TmdbID}, Monitored: !all}, 1, nil
	}
	var seasons []SeasonDetail
	if tracked && t.Kind == media.TV && id > 0 && freshEpisodes(t) {
		seasons = a.Native.showSeasons(t)
	} else {
		d, err := a.nativeSeriesDetail(ctx, id, seriesPage)
		if err != nil {
			return AutoRequest{}, 0, err
		}
		seasons = d.Seasons
		t.TvdbID, t.TmdbID = d.TvdbID, d.TmdbID
	}
	var ids []int
	for _, s := range seasons {
		for _, e := range s.Episodes {
			if e.Monitored && e.Aired && !e.HasFile && !e.Queued {
				ids = append(ids, e.ID)
			}
		}
	}
	if len(ids) == 0 {
		return AutoRequest{}, 0, nil
	}
	return AutoRequest{Kind: media.TV, SeriesID: id, TvdbID: t.TvdbID, TmdbID: t.TMDB(), EpisodeIDs: ids, Monitored: !all}, len(ids), nil
}

// SearchMissing starts a search for what a native library title misses
// and grabs the best releases (the same planner as "Get"). It returns at
// once; grabs show in the activity feed.
func (a *App) SearchMissing(ctx context.Context, t importer.Title, manual bool) (ActionResult, error) {
	if t.Kind == media.Movie && t.TmdbID == 0 {
		return ActionResult{}, errors.New("this movie has no TMDB id, so roarr cannot search for it")
	}
	req, count, err := a.missingRequest(ctx, t, manual)
	if err != nil {
		return ActionResult{}, err
	}
	if count == 0 {
		return ActionResult{OK: true, Message: "Nothing monitored is missing."}, nil
	}
	if !a.Native.startSearch(t.Key(), func(ctx context.Context) { a.logAuto(ctx, t, req) }) {
		return ActionResult{OK: true, Message: "roarr is already searching for " + t.Title}, nil
	}
	what := t.Title
	if t.Kind == media.TV {
		what = plural(count, "missing episode") + " of " + t.Title
	}
	return ActionResult{OK: true, Count: count, Message: "roarr is searching for " + what}, nil
}

// startSearch runs fn in the background unless a search for key is running.
func (n *Native) startSearch(key string, fn func(ctx context.Context)) bool {
	if !n.claimSearch(key) {
		return false
	}
	go func() {
		defer n.releaseSearch(key)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		fn(ctx)
	}()
	return true
}

func (a *App) logAuto(ctx context.Context, t importer.Title, req AutoRequest) {
	res, err := a.runAuto(ctx, req)
	if err != nil {
		slog.Warn("missing search failed", "title", t.Title, "err", err)
		return
	}
	slog.Info("missing search", "title", t.Title, "result", res.Message)
}

// missingLoop searches every MissingSearchHours for what the monitored
// native titles miss. One title at a time, so indexers are not flooded.
// The first search runs 10 minutes after the start.
func (n *Native) missingLoop(ctx context.Context) {
	last := time.Now().Add(-24 * time.Hour * 365)
	start := time.Now()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		hours := n.app.Settings.Get().Import.MissingSearchHours
		if hours <= 0 || !n.app.Settings.Get().Import.Native() || time.Since(start) < 10*time.Minute || time.Since(last) < time.Duration(hours)*time.Hour {
			continue
		}
		last = time.Now()
		n.searchAllMissing(ctx)
	}
}

// searchAllMissing runs one missing search over every monitored title of
// the native library. A title with files below the quality cutoff is also
// searched for upgrades, at most once every upgradeEvery.
func (n *Native) searchAllMissing(ctx context.Context) {
	a := n.app
	slog.Info("missing search: start")
	flush := func() {
		if err := n.store.FlushUpgradeChecks(); err != nil {
			slog.Warn("native library: could not save upgrade checks", "err", err)
		}
	}
	for _, t := range n.store.Titles() {
		if ctx.Err() != nil {
			break
		}
		if t.Unmonitored || NativeID(t) == 0 || !a.nativeLib(t.Kind) {
			continue
		}
		key := t.Key()
		run := func(req AutoRequest) {
			flush()
			tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			a.logAuto(tctx, t, req)
			cancel()
			n.releaseSearch(key)
			select {
			case <-ctx.Done():
			case <-time.After(missingPause):
			}
		}
		mctx, cancel := context.WithTimeout(ctx, time.Minute)
		req, count, err := a.missingRequest(mctx, t, false)
		cancel()
		if err != nil {
			slog.Warn("missing search", "title", t.Title, "err", err)
		} else if count > 0 && n.claimSearch(key) {
			run(req)
		}
		if ctx.Err() != nil {
			break
		}
		if at, err := time.Parse(time.RFC3339, t.UpgradeAt); err == nil && time.Since(at) < upgradeEvery {
			continue
		}
		// A busy title must not lose its weekly check.
		if !n.claimSearch(key) {
			continue
		}
		if cur, ok := n.store.BeginUpgradeCheck(key, t.UpgradeAt); ok {
			if req, count := a.upgradeRequest(cur); count > 0 {
				run(req)
				continue
			}
		}
		n.releaseSearch(key)
	}
	flush()
	if ctx.Err() == nil {
		slog.Info("missing search: done")
	}
}

// upgradeEvery is how often a title is searched for upgrades. Upgrades
// are rarely urgent, and a library taken over from Sonarr can hold
// hundreds of titles below the cutoff: once a week keeps indexers calm.
const upgradeEvery = 7 * 24 * time.Hour

// upgradeRequest is the upgrade search of a native title: its monitored
// episodes (or the movie) whose file is below the quality cutoff. A file
// of unknown quality (renamed, no release recorded) is left alone, so
// roarr never replaces it in a loop.
func (a *App) upgradeRequest(t importer.Title) (AutoRequest, int) {
	n := a.Native
	prefs := a.Settings.Get().Prefs
	below := func(f importer.LibraryFile, parsed *titleCache) bool {
		i := nativeFileRelease(f, parsed)
		return i.Resolution > 0 && !prefs.AtCutoff(i)
	}
	queued := n.queued(t.Key())
	if t.Unmonitored {
		return AutoRequest{}, 0
	}
	if t.Kind == media.Movie {
		if f, ok := n.movieFile(t); ok && t.TmdbID != 0 && below(f, nil) && !queued[[2]int{}] {
			return AutoRequest{Kind: media.Movie, MovieTmdb: []int{t.TmdbID}, Upgrade: true, Monitored: true}, 1
		}
		return AutoRequest{}, 0
	}
	airs := map[[2]int]string{}
	for _, e := range t.Episodes {
		airs[[2]int{e.Season, e.Number}] = e.AirDate
	}
	var ids []int
	var parsed titleCache
	for _, f := range n.Importer().OnDisk(t) {
		if !below(f, &parsed) {
			continue
		}
		for _, e := range f.Episodes {
			se := [2]int{f.Season, e}
			if episodeMonitored(t, f.Season, e, airs[se]) && !queued[se] {
				ids = append(ids, importer.EpisodeID(f.Season, e))
			}
		}
	}
	if len(ids) == 0 {
		return AutoRequest{}, 0
	}
	sort.Ints(ids)
	ids = slices.Compact(ids) // two files can hold one episode
	return AutoRequest{Kind: media.TV, SeriesID: NativeID(t), TvdbID: t.TvdbID, TmdbID: t.TMDB(), EpisodeIDs: ids, Upgrade: true, Monitored: true}, len(ids)
}

// airLoop grabs new episodes soon after they air, and keeps the episode
// lists of monitored shows current so new episodes are known at all. Air
// dates are days and releases appear hours after a broadcast, so a missing
// episode is searched from its air date on: often at first, then less
// often (airedSearchEvery), for two weeks. After that the periodic missing
// search covers it. The schedule is in memory; after a restart every
// recent episode is searched once more.
func (n *Native) airLoop(ctx context.Context) {
	last := map[string]time.Time{}
	var metaAt time.Time
	t := time.NewTicker(airTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !n.app.nativeLib(media.TV) {
			continue
		}
		if time.Since(metaAt) > metaMaxAge {
			metaAt = time.Now()
			n.refreshShows(ctx)
			if ctx.Err() != nil {
				return
			}
		}
		n.searchAired(ctx, last, time.Now())
	}
}

// airTick is how often airLoop looks for new episodes; it searches only
// when airedSearchEvery says so.
const airTick = 15 * time.Minute

// airedSearchEvery is how often a show is searched for an episode that
// aired days ago and is missing; 0 means not any more.
func airedSearchEvery(days int) time.Duration {
	switch {
	case days <= 1:
		return time.Hour
	case days <= 6:
		return 4 * time.Hour
	case days <= 14:
		return 12 * time.Hour
	}
	return 0
}

func airedSearchInterval(airDate string, now time.Time) time.Duration {
	aired, err := time.ParseInLocation(time.DateOnly, airDate, time.Local)
	if err != nil || aired.After(now) {
		return 0
	}
	return airedSearchEvery(int(now.Sub(aired).Hours() / 24))
}

func (n *Native) flushEpisodes() {
	if err := n.store.FlushEpisodes(); err != nil {
		slog.Warn("native library: could not save episode refreshes", "err", err)
	}
}

// refreshShows reloads the episode lists of monitored native shows whose
// list is older than metaMaxAge, one show at a time.
func (n *Native) refreshShows(ctx context.Context) {
	defer n.flushEpisodes()
	lookups := 0
	for _, t := range n.store.Titles() {
		if t.Kind != media.TV || t.Unmonitored || NativeID(t) == 0 || !metaStale(t.MetaAt) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if t.TMDB() == 0 || n.app.C().Seerr == nil {
			continue
		}
		if current, ok := n.store.Title(t.Key()); ok {
			tctx, cancel := context.WithTimeout(ctx, time.Minute)
			_, update := n.app.lookupSeriesMeta(tctx, current, false)
			cancel()
			if update != nil {
				n.store.RefreshEpisodes(current, update)
			}
			// Failed lookups also take time when Seerr is down.
			lookups++
			if lookups%32 == 0 {
				n.flushEpisodes()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(missingPause):
		}
	}
	n.forgetShows()
}

// searchAired searches every monitored native show for its recently aired,
// missing episodes that are due (airedSearchEvery). last holds when each
// show was last searched this way.
func (n *Native) searchAired(ctx context.Context, last map[string]time.Time, now time.Time) {
	a := n.app
	for _, t := range n.store.Titles() {
		if ctx.Err() != nil {
			return
		}
		if t.Kind != media.TV || t.Unmonitored || NativeID(t) == 0 {
			continue
		}
		key := t.Key()
		elapsed := now.Sub(last[key])
		// Only scan disk and the queue if a known episode could be due.
		// Episodes found only on disk already have a file.
		if !slices.ContainsFunc(t.Episodes, func(e importer.Episode) bool {
			d := airedSearchInterval(e.AirDate, now)
			return d > 0 && elapsed >= d
		}) {
			continue
		}
		var ids []int
		every := time.Duration(0)
		for _, s := range n.showSeasons(t) {
			for _, e := range s.Episodes {
				if !e.Monitored || e.HasFile || e.Queued {
					continue
				}
				if d := airedSearchInterval(e.AirDate, now); d > 0 {
					ids = append(ids, e.ID)
					if every == 0 || d < every {
						every = d
					}
				}
			}
		}
		if len(ids) == 0 || elapsed < every || !n.claimSearch(key) {
			continue
		}
		last[key] = now
		tctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		a.logAuto(tctx, t, AutoRequest{Kind: media.TV, SeriesID: NativeID(t), TvdbID: t.TvdbID, TmdbID: t.TMDB(), EpisodeIDs: ids, Monitored: true})
		cancel()
		n.releaseSearch(key)
		select {
		case <-ctx.Done():
			return
		case <-time.After(missingPause):
		}
	}
}

// missingPause is the wait between two titles of a missing search.
var missingPause = 5 * time.Second

func (n *Native) claimSearch(key string) bool {
	n.searchMu.Lock()
	defer n.searchMu.Unlock()
	if n.searching[key] {
		return false
	}
	n.searching[key] = true
	return true
}

func (n *Native) releaseSearch(key string) {
	n.searchMu.Lock()
	delete(n.searching, key)
	n.searchMu.Unlock()
}

// ---------------------------------------------------------------------------

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func addInt(xs []int, v int) []int {
	if slices.Contains(xs, v) {
		return xs
	}
	xs = append(xs, v)
	sort.Ints(xs)
	return xs
}

func removeInt(xs []int, v int) []int {
	return slices.DeleteFunc(xs, func(x int) bool { return x == v })
}
