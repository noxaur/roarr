package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/seerr"
)

// ErrNotConfigured means a needed upstream is missing.
var ErrNotConfigured = errors.New("not configured")

// EpisodeDetail is an episode row on a show page.
type EpisodeDetail struct {
	ID        int       `json:"id"`
	Season    int       `json:"season"`
	Number    int       `json:"number"`
	Absolute  int       `json:"absolute,omitempty"`
	Title     string    `json:"title"`
	AirDate   string    `json:"airDate,omitempty"`
	Aired     bool      `json:"aired"`
	HasFile   bool      `json:"hasFile"`
	Monitored bool      `json:"monitored"`
	Queued    bool      `json:"queued,omitempty"`
	Runtime   int       `json:"runtime,omitempty"`
	File      *FileInfo `json:"file,omitempty"`
	fileID    int       // also available from Sonarr without loading file details
}

// FileInfo describes a file on disk.
type FileInfo struct {
	DownloadID string `json:"downloadId,omitempty"`
	ID         int    `json:"id"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	Quality    string `json:"quality,omitempty"`
	Resolution int    `json:"resolution,omitempty"`
	Group      string `json:"group,omitempty"`
	Codec      string `json:"codec,omitempty"`
	HDR        string `json:"hdr,omitempty"`
	Audio      string `json:"audio,omitempty"`
	Languages  string `json:"languages,omitempty"`
	Subtitles  string `json:"subtitles,omitempty"`
	Added      string `json:"added,omitempty"`
}

func fileInfo(f *arr.MediaFile) *FileInfo {
	if f == nil || f.ID == 0 {
		return nil
	}
	fi := &FileInfo{ID: f.ID, Path: f.RelativePath, Size: f.Size, Quality: f.Quality.Quality.Name, Resolution: f.Quality.Quality.Resolution, Group: f.ReleaseGroup, Added: f.DateAdded}
	if fi.Path == "" {
		fi.Path = f.Path
	}
	if m := f.MediaInfo; m != nil {
		fi.Codec, fi.Audio, fi.Languages, fi.Subtitles = m.VideoCodec, m.AudioCodec, m.AudioLanguages, m.Subtitles
		if m.VideoDynamicRange != "" && m.VideoDynamicRange != "SDR" {
			fi.HDR = m.VideoDynamicRange
		}
		if m.AudioChannels > 0 {
			fi.Audio = strings.TrimSpace(fmt.Sprintf("%s %.1f", fi.Audio, m.AudioChannels))
		}
	}
	return fi
}

type SeasonDetail struct {
	Number    int             `json:"number"`
	Monitored bool            `json:"monitored"`
	Episodes  []EpisodeDetail `json:"episodes"`
}

// SeriesDetail is everything a show page needs.
type SeriesDetail struct {
	LibraryItem
	InLibrary bool           `json:"inLibrary"`
	Overview  string         `json:"overview,omitempty"`
	Fanart    string         `json:"fanart,omitempty"`
	Genres    []string       `json:"genres,omitempty"`
	Runtime   int            `json:"runtime,omitempty"`
	Seasons   []SeasonDetail `json:"seasons"`
	Path      string         `json:"path,omitempty"`
	ProfileID int            `json:"qualityProfileId,omitempty"`
	Languages
	// Synthetic is true when episodes come from TMDB counts rather than
	// Sonarr (title not in the library yet). Episode IDs are then negative.
	Synthetic bool `json:"synthetic,omitempty"`
	// A search with the resolved IDs should retry missing Seerr episodes.
	incompleteSeasons bool
	// queueErr is set when the queue could not be loaded: Queued is then
	// unknown, not false.
	queueErr error
}

// MovieDetail is everything a movie page needs.
type MovieDetail struct {
	LibraryItem
	InLibrary  bool            `json:"inLibrary"`
	HasFile    bool            `json:"hasFile"`
	Queued     bool            `json:"queued,omitempty"`
	Overview   string          `json:"overview,omitempty"`
	Fanart     string          `json:"fanart,omitempty"`
	Genres     []string        `json:"genres,omitempty"`
	Runtime    int             `json:"runtime,omitempty"`
	Collection *CollectionInfo `json:"collection,omitempty"`
	File       *FileInfo       `json:"file,omitempty"`
	Path       string          `json:"path,omitempty"`
	ProfileID  int             `json:"qualityProfileId,omitempty"`
	Languages
	// queueErr is set when the queue could not be loaded: Queued is then
	// unknown, not false.
	queueErr error
}

type CollectionInfo struct {
	TmdbID int               `json:"tmdbId"`
	Title  string            `json:"title"`
	Movies []CollectionMovie `json:"movies"`
}

type CollectionMovie struct {
	TmdbID    int    `json:"tmdbId"`
	ImdbID    string `json:"imdbId,omitempty"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	Poster    string `json:"poster,omitempty"`
	Runtime   int    `json:"runtime,omitempty"`
	InLibrary bool   `json:"inLibrary"`
	LibraryID int    `json:"libraryId,omitempty"`
	HasFile   bool   `json:"hasFile"`
}

type cachedDetail struct {
	searchOnly bool
	at         time.Time
	series     *SeriesDetail
	movie      *MovieDetail
}

func (d cachedDetail) hasSeries(read seriesRead) bool {
	return d.series != nil && (!d.searchOnly || read == seriesSearch) && time.Since(d.at) < 20*time.Second
}

func (a *App) cacheDetail(source *Clients, entry cachedDetail, keys ...string) {
	a.detailMu.Lock()
	defer a.detailMu.Unlock()
	// setClientsLocked takes both locks before replacing the clients.
	if a.clients != source {
		return
	}
	entry.at = time.Now()
	for _, key := range keys {
		if entry.searchOnly && a.details[key].hasSeries(seriesPage) {
			continue // A complete page finished while the search was loading.
		}
		a.details[key] = entry
	}
}

// SyntheticID encodes season/episode for shows not yet in Sonarr.
func SyntheticID(season, ep int) int { return -(season*10000 + ep) }

// In mixed mode the library belongs to Sonarr or Radarr, but the
// download goes straight to roarr and never appears in their queues.
func (a *App) nativeQueue(it LibraryItem) map[[2]int]bool {
	if a.Native == nil || !a.Settings.Get().Import.Native() {
		return nil
	}
	t := importer.Title{Kind: it.Kind, TmdbID: it.TmdbID, TvdbID: it.TvdbID, ImdbID: it.ImdbID, Title: it.Title, Year: it.Year}
	a.Native.keepShowKey(&t)
	return a.Native.queued(t.Key())
}

func (it LibraryItem) matchesNative(owner importer.Title) bool {
	if owner.Kind != it.Kind {
		return false
	}
	if it.TvdbID != 0 && owner.TvdbID != 0 {
		return it.TvdbID == owner.TvdbID
	}
	return it.TmdbID != 0 && it.TmdbID == owner.TMDB()
}

// In mixed libraries the Arr file ID says nothing about who imported it.
// Only a path owned by this title can identify the native download.
func (a *App) linkNativeFiles(it LibraryItem, folder string, files ...*FileInfo) {
	if a.Native == nil || len(files) == 0 || !a.Settings.Get().Import.Native() {
		return
	}
	maps := a.arrPathMaps()
	for _, f := range files {
		p := normClientPath(f.Path)
		if filepath.IsLocal(p) && !(len(p) > 2 && p[1:3] == ":/") {
			p = joinClientPath(folder, p)
		}
		for _, m := range maps {
			if local, ok := m.Match(p); ok {
				p = local
				break
			}
		}
		r, ok := a.Native.store.Record(p)
		if !ok || r.Hash == "" {
			continue
		}
		if owner, ok := a.Native.store.Title(r.TitleKey); ok && it.matchesNative(owner) {
			f.DownloadID = r.Hash
		}
	}
}

type seriesRead int

const (
	seriesPage seriesRead = iota
	seriesRefresh
	seriesSearch
	seriesGrab
)

// Series loads a library show with episodes and queue state.
func (a *App) Series(ctx context.Context, id int, fresh bool) (*SeriesDetail, error) {
	if fresh {
		return a.series(ctx, id, seriesRefresh)
	}
	return a.series(ctx, id, seriesPage)
}

// SeriesTarget keeps the episode IDs and HasFile flags needed for matching
// without waiting for Sonarr's download queue or individual file details.
func (a *App) SeriesTarget(ctx context.Context, id, tvdbID, tmdbID int) (*SeriesDetail, error) {
	if id > 0 {
		return a.series(ctx, id, seriesSearch)
	}
	return a.seriesByTvdb(ctx, tvdbID, tmdbID, seriesSearch)
}

func (a *App) series(ctx context.Context, id int, read seriesRead) (*SeriesDetail, error) {
	if read != seriesRefresh {
		key := "tv:" + strconv.Itoa(id)
		a.detailMu.Lock()
		d := a.details[key]
		a.detailMu.Unlock()
		if d.hasSeries(read) {
			return d.series, nil
		}
	}
	if a.nativeLib(media.TV) {
		return a.nativeSeriesDetail(ctx, id, read == seriesRefresh)
	}
	return a.sonarrSeries(ctx, id, read)
}

func (a *App) sonarrSeries(ctx context.Context, id int, read seriesRead) (*SeriesDetail, error) {
	c := a.C()
	if c.Sonarr == nil {
		return nil, fmt.Errorf("sonarr %w", ErrNotConfigured)
	}
	var (
		s     arr.Series
		eps   []arr.Episode
		queue []arr.QueueRecord
		files []arr.MediaFile
		errS  error
		errE  error
		errQ  error
		errF  error
		wg    sync.WaitGroup
	)
	wg.Add(2)
	go func() { defer wg.Done(); s, errS = c.Sonarr.Series(ctx, id) }()
	go func() { defer wg.Done(); eps, errE = c.Sonarr.Episodes(ctx, id) }()
	full := read == seriesPage || read == seriesRefresh
	if full {
		wg.Add(2)
		go func() { defer wg.Done(); files, errF = c.Sonarr.EpisodeFiles(ctx, id) }()
		go func() { defer wg.Done(); queue, errQ = c.Sonarr.SeriesQueue(ctx, id) }()
	}
	wg.Wait()
	if errS != nil {
		return nil, errS
	}
	if errE != nil {
		return nil, errE
	}
	queued := map[int]bool{}
	for _, q := range queue {
		if q.SeriesID == id && q.EpisodeID != 0 {
			queued[q.EpisodeID] = true
		}
	}
	// A pack sent straight to qBittorrent can be absent from Sonarr.
	if full && a.Watch != nil {
		a.Watch.addQueued(id, queued)
	}
	byFile := map[int]*arr.MediaFile{}
	for i := range files {
		byFile[files[i].ID] = &files[i]
	}
	d := &SeriesDetail{LibraryItem: seriesItem(s), InLibrary: true, Overview: s.Overview, Fanart: arr.Fanart(s.Images), Genres: s.Genres, Runtime: s.Runtime, Path: s.Path, ProfileID: s.QualityProfile, queueErr: errQ}
	d.Source = c.librarySource(media.TV)
	native := a.nativeQueue(d.LibraryItem)
	seasonMon := map[int]bool{}
	for _, sn := range s.Seasons {
		seasonMon[sn.SeasonNumber] = sn.Monitored
	}
	var onDisk []*FileInfo
	bySeason := map[int][]EpisodeDetail{}
	for _, e := range eps {
		ed := EpisodeDetail{ID: e.ID, Season: e.SeasonNumber, Number: e.EpisodeNumber, Absolute: e.AbsoluteEpisodeNumber, Title: e.Title,
			Aired: e.Aired(), HasFile: e.HasFile, Monitored: e.Monitored, Queued: queued[e.ID] || native[[2]int{e.SeasonNumber, e.EpisodeNumber}], Runtime: e.Runtime}
		if e.HasFile {
			ed.fileID = e.EpisodeFileID
			ed.File = fileInfo(byFile[e.EpisodeFileID])
			if ed.File != nil {
				onDisk = append(onDisk, ed.File)
			}
		}
		if !e.AirDateUTC.IsZero() {
			ed.AirDate = e.AirDateUTC.Format("2006-01-02")
		}
		bySeason[e.SeasonNumber] = append(bySeason[e.SeasonNumber], ed)
	}
	a.linkNativeFiles(d.LibraryItem, d.Path, onDisk...)
	for n, list := range bySeason {
		sort.Slice(list, func(i, j int) bool { return list[i].Number < list[j].Number })
		d.Seasons = append(d.Seasons, SeasonDetail{Number: n, Monitored: seasonMon[n], Episodes: list})
	}
	sortSeasons(d.Seasons)
	if read == seriesGrab {
		// A grab may be declined, leaving the old page cached despite newer episodes.
		a.forget(GrabRequest{SeriesID: id})
		return d, nil
	}
	// The page still renders without queue state or file details, but that
	// answer is not kept.
	if errQ != nil || errF != nil {
		slog.Warn("sonarr: show loaded without its queue or files", "series", id, "queue", errQ, "files", errF)
		return d, nil
	}
	a.cacheDetail(c, cachedDetail{series: d, searchOnly: read == seriesSearch}, d.Key)
	return d, nil
}

func sortSeasons(ss []SeasonDetail) {
	// Specials last, everything else ascending.
	sort.Slice(ss, func(i, j int) bool {
		a, b := ss[i].Number, ss[j].Number
		if a == 0 || b == 0 {
			return b == 0 && a != 0
		}
		return a < b
	})
}

// SeriesByTvdb returns the library show if present, else a preview built
// from Sonarr's lookup plus TMDB episode counts from Seerr when available.
func (a *App) SeriesByTvdb(ctx context.Context, tvdbID, tmdbID int) (*SeriesDetail, error) {
	return a.seriesByTvdb(ctx, tvdbID, tmdbID, seriesPage)
}

func (a *App) seriesByTvdb(ctx context.Context, tvdbID, tmdbID int, read seriesRead) (*SeriesDetail, error) {
	if it, ok := a.Library.FindTvdb(tvdbID); ok && tvdbID != 0 {
		return a.series(ctx, it.ID, read)
	}
	if it, ok := a.Library.FindTmdbShow(tmdbID); ok && tmdbID != 0 {
		return a.series(ctx, it.ID, read)
	}
	if id := a.nativeTitleID(media.TV, tvdbID, tmdbID); id != 0 {
		return a.series(ctx, id, read) // tracked, but not in the library list yet
	}
	previewKey := func(tvdb int) string { return fmt.Sprintf("tvdb:%d:%d", tvdb, tmdbID) }
	key := previewKey(tvdbID)
	a.detailMu.Lock()
	if d, ok := a.details[key]; ok && d.series != nil && time.Since(d.at) < 10*time.Minute {
		a.detailMu.Unlock()
		return d.series, nil
	}
	a.detailMu.Unlock()

	c := a.C()
	var tv *seerr.TV
	resolved := false
	if c.Seerr != nil && tmdbID != 0 {
		if t, err := c.Seerr.TV(ctx, tmdbID); err == nil {
			tv = &t
			if tvdbID == 0 {
				tvdbID = t.ExternalIDs.TvdbID
				resolved = tvdbID > 0 && tmdbID > 0 && t.ID == tmdbID
			}
		}
	}
	if tvdbID != 0 {
		if it, ok := a.Library.FindTvdb(tvdbID); ok {
			return a.series(ctx, it.ID, read)
		}
	}
	cachePreview := func(d *SeriesDetail) *SeriesDetail {
		keys := []string{key}
		// Discovery can supply only TMDB. The page searches with both IDs.
		if resolved && !d.incompleteSeasons && d.TvdbID == tvdbID && d.TmdbID == tmdbID {
			keys = append(keys, previewKey(tvdbID))
		}
		a.cacheDetail(c, cachedDetail{series: d}, keys...)
		return d
	}
	if c.Sonarr == nil {
		if tv == nil {
			return nil, fmt.Errorf("sonarr %w (or Seerr, for TMDB metadata)", ErrNotConfigured)
		}
		return cachePreview(a.seriesFromSeerr(ctx, tv, tvdbID)), nil
	}
	if tvdbID == 0 {
		return nil, errors.New("this show has no TVDB id yet, so Sonarr cannot track it")
	}
	hits, err := c.Sonarr.Lookup(ctx, fmt.Sprintf("tvdb:%d", tvdbID))
	if err != nil {
		return nil, err
	}
	if len(hits) == 0 {
		return nil, fmt.Errorf("sonarr found nothing for tvdb:%d", tvdbID)
	}
	s := hits[0]
	d := &SeriesDetail{LibraryItem: seriesItem(s), InLibrary: false, Overview: s.Overview, Fanart: arr.Fanart(s.Images), Genres: s.Genres, Runtime: s.Runtime, Synthetic: true}
	d.Key = fmt.Sprintf("tvdb:%d", tvdbID)
	if tv != nil && tv.IsAnime() {
		d.Anime = true
	}
	// Sonarr supplies the season numbering. TMDB counts include announced
	// episodes, so limit eligibility with dates already in the lookup.
	counts := map[int]int{}
	future := map[int]bool{}
	futurePremiere := tv != nil && tv.FirstAirDate != "" && !aired(tv.FirstAirDate)
	if tv != nil {
		for _, sn := range tv.Seasons {
			counts[sn.SeasonNumber] = sn.EpisodeCount
			future[sn.SeasonNumber] = sn.AirDate != "" && !aired(sn.AirDate)
		}
	}
	for _, sn := range s.Seasons {
		season := sn.SeasonNumber
		sd := SeasonDetail{Number: season, Episodes: []EpisodeDetail{}}
		n := counts[season]
		if n == 0 && sn.Statistics != nil {
			n = sn.Statistics.TotalEpisodeCount
		}
		airedCount := n
		if future[season] || season > 0 && futurePremiere {
			airedCount = 0
		} else if tv != nil && tv.LastEpisodeToAir != nil && season > 0 {
			last := tv.LastEpisodeToAir
			if season == last.SeasonNumber {
				airedCount = last.EpisodeNumber
			} else if last.SeasonNumber > 0 && season > last.SeasonNumber {
				airedCount = 0
			}
		}
		for e := 1; e <= n; e++ {
			sd.Episodes = append(sd.Episodes, EpisodeDetail{ID: SyntheticID(season, e), Season: season, Number: e, Title: fmt.Sprintf("Episode %d", e), Aired: e <= airedCount})
		}
		d.Seasons = append(d.Seasons, sd)
	}
	sortSeasons(d.Seasons)
	if tv != nil && d.TmdbID == 0 {
		d.TmdbID = tv.ID
	}
	a.Native.markOnDisk(d)
	return cachePreview(d), nil
}

// Movie loads a library movie with its queue state and collection.
func (a *App) Movie(ctx context.Context, id int) (*MovieDetail, error) {
	return a.movie(ctx, id, true, nil)
}

func (a *App) movie(ctx context.Context, id int, withCollection bool, batch *movieBatch) (*MovieDetail, error) {
	if a.nativeLib(media.Movie) {
		return a.nativeMovieDetail(ctx, id, withCollection)
	}
	key := "movie:" + strconv.Itoa(id)
	a.detailMu.Lock()
	cd, ok := a.details[key]
	a.detailMu.Unlock()
	if ok && cd.movie != nil && time.Since(cd.at) < 20*time.Second {
		return a.withNativeMovieQueue(cd.movie), nil
	}
	c := a.C()
	if c.Radarr == nil {
		return nil, fmt.Errorf("radarr %w", ErrNotConfigured)
	}
	var (
		errQ  error
		queue []arr.QueueRecord
		wg    sync.WaitGroup
	)
	wg.Go(func() {
		queue, errQ = movieRequest(ctx, batch, func() ([]arr.QueueRecord, error) {
			q, err := c.Radarr.MovieQueue(ctx, id)
			if err != nil && batch != nil {
				return nil, fmt.Errorf("%w: %w", errQueueUnknown, err)
			}
			return q, err
		})
	})
	m, err := movieRequest(ctx, batch, func() (arr.Movie, error) {
		return c.Radarr.Movie(ctx, id)
	})
	wg.Wait()
	if err != nil {
		return nil, err
	}
	if errQ != nil && batch != nil {
		return nil, errQ
	}
	d := movieDetail(m, true)
	if d.File != nil {
		a.linkNativeFiles(d.LibraryItem, d.Path, d.File)
	}
	d.Source = c.librarySource(media.Movie)
	d.queueErr = errQ
	for _, q := range queue {
		if q.MovieID == id {
			d.Queued = true
		}
	}
	hasCollection := m.Collection != nil && m.Collection.TmdbID != 0
	if hasCollection && withCollection {
		d.Collection = a.collection(ctx, m.Collection.TmdbID, m.Collection.Title)
		// The library snapshot lags right after a change; this movie is fresh.
		if d.Collection != nil {
			for i := range d.Collection.Movies {
				if d.Collection.Movies[i].TmdbID == m.TmdbID {
					d.Collection.Movies[i].HasFile = m.HasFile
				}
			}
		}
	}
	if errQ != nil {
		slog.Warn("radarr: movie loaded without its queue", "movie", id, "err", errQ)
	} else if !hasCollection || withCollection {
		a.cacheDetail(c, cachedDetail{movie: d}, key)
	}
	return a.withNativeMovieQueue(d), nil
}

// Cache Radarr's answer alone. A replacement must stop counting the job
// it just retired even when the movie page is still warm.
func (a *App) withNativeMovieQueue(d *MovieDetail) *MovieDetail {
	if d.Queued || !a.nativeQueue(d.LibraryItem)[[2]int{}] {
		return d
	}
	queued := *d
	queued.Queued = true
	return &queued
}

func movieDetail(m arr.Movie, inLib bool) *MovieDetail {
	it := movieItem(m)
	if !inLib {
		it.Key = fmt.Sprintf("tmdb:%d", m.TmdbID)
		it.ID = 0
	}
	d := &MovieDetail{LibraryItem: it, InLibrary: inLib, HasFile: m.HasFile, Overview: m.Overview, Fanart: arr.Fanart(m.Images), Genres: m.Genres, Runtime: m.Runtime}
	if inLib {
		d.File, d.Path, d.ProfileID = fileInfo(m.MovieFile), m.Path, m.QualityProfileID
	}
	return d
}

// MovieByTmdb returns the library movie or a lookup preview.
func (a *App) MovieByTmdb(ctx context.Context, tmdbID int) (*MovieDetail, error) {
	return a.movieByTmdb(ctx, tmdbID, true, nil)
}

func (a *App) movieByTmdb(ctx context.Context, tmdbID int, withCollection bool, batch *movieBatch) (*MovieDetail, error) {
	c := a.C()
	if c.Radarr == nil {
		return a.movieWithoutRadarr(ctx, tmdbID, withCollection)
	}
	if it, ok := a.Library.FindTmdbMovie(tmdbID); ok {
		return a.movie(ctx, it.ID, withCollection, batch)
	}
	m, err := movieRequest(ctx, batch, func() (arr.Movie, error) {
		return lookupMovie(ctx, c.Radarr, tmdbID)
	})
	if err != nil {
		return nil, err
	}
	d := movieDetail(m, false)
	if withCollection && m.Collection != nil && m.Collection.TmdbID != 0 {
		d.Collection = a.collection(ctx, m.Collection.TmdbID, m.Collection.Title)
	}
	return a.withNativeMovieQueue(d), nil
}

func (a *App) movieWithoutRadarr(ctx context.Context, tmdbID int, withCollection bool) (*MovieDetail, error) {
	if it, ok := a.Library.FindTmdbMovie(tmdbID); ok {
		if !a.nativeLib(media.Movie) {
			return a.movie(ctx, it.ID, withCollection, nil)
		}
		return a.nativeMovieDetail(ctx, it.ID, withCollection)
	}
	if id := a.nativeTitleID(media.Movie, 0, tmdbID); id != 0 {
		return a.nativeMovieDetail(ctx, id, withCollection) // tracked, but not in the library list yet
	}
	s := a.C().Seerr
	if s == nil {
		return nil, fmt.Errorf("radarr %w (or Seerr, for TMDB metadata)", ErrNotConfigured)
	}
	m, err := s.Movie(ctx, tmdbID)
	if err != nil {
		return nil, err
	}
	return a.withNativeMovieQueue(a.movieFromSeerr(ctx, m, withCollection)), nil
}

func lookupMovie(ctx context.Context, r *arr.Radarr, tmdbID int) (arr.Movie, error) {
	raw, err := r.Lookup(ctx, fmt.Sprintf("tmdb:%d", tmdbID))
	if err != nil {
		return arr.Movie{}, err
	}
	if len(raw) == 0 {
		return arr.Movie{}, fmt.Errorf("radarr found nothing for tmdb:%d", tmdbID)
	}
	return raw[0], nil
}

// MovieTarget loads what a search needs of a movie: its titles, ids and
// runtime. The queue and the collection a movie page shows are left out,
// because every request made here delays the first search result.
func (a *App) MovieTarget(ctx context.Context, tmdbID int) (*MovieDetail, error) {
	key := "search:movie:" + strconv.Itoa(tmdbID)
	a.detailMu.Lock()
	cd, ok := a.details[key]
	a.detailMu.Unlock()
	if ok && cd.movie != nil && time.Since(cd.at) < 10*time.Minute {
		return cd.movie, nil
	}
	c := a.C()
	var d *MovieDetail
	if c.Radarr == nil {
		var err error
		if d, err = a.movieWithoutRadarr(ctx, tmdbID, false); err != nil {
			return nil, err
		}
	} else if it, inLib := a.Library.FindTmdbMovie(tmdbID); inLib {
		m, err := c.Radarr.Movie(ctx, it.ID)
		if err != nil {
			return nil, err
		}
		d = movieDetail(m, true)
	} else {
		m, err := lookupMovie(ctx, c.Radarr, tmdbID)
		if err != nil {
			return nil, err
		}
		d = movieDetail(m, false)
	}
	a.cacheDetail(c, cachedDetail{movie: d}, key)
	return d, nil
}

// collection resolves a collection's parts from Radarr, falling back to Seerr.
func (a *App) collection(ctx context.Context, tmdbID int, title string) *CollectionInfo {
	c := a.C()
	ci := &CollectionInfo{TmdbID: tmdbID, Title: title}
	if c.Radarr != nil {
		if col, err := c.Radarr.Collection(ctx, tmdbID); err == nil && col != nil {
			ci.Title = col.Title
			for _, m := range col.Movies {
				ci.Movies = append(ci.Movies, CollectionMovie{TmdbID: m.TmdbID, ImdbID: m.ImdbID, Title: m.Title, Year: m.Year, Poster: arr.Poster(m.Images), Runtime: m.Runtime})
			}
		}
	}
	if len(ci.Movies) == 0 && c.Seerr != nil {
		if col, err := c.Seerr.Collection(ctx, tmdbID); err == nil {
			ci.Title = col.Name
			for _, p := range col.Parts {
				ci.Movies = append(ci.Movies, CollectionMovie{TmdbID: p.ID, Title: p.DisplayTitle(), Year: p.Year(), Poster: seerr.Poster(p.PosterPath, "w342")})
			}
		}
	}
	if len(ci.Movies) == 0 {
		return nil
	}
	for i := range ci.Movies {
		if it, ok := a.Library.FindTmdbMovie(ci.Movies[i].TmdbID); ok {
			ci.Movies[i].InLibrary = true
			ci.Movies[i].LibraryID = it.ID
			ci.Movies[i].HasFile = it.Have > 0
			if ci.Movies[i].ImdbID == "" {
				ci.Movies[i].ImdbID = it.ImdbID
			}
		} else if a.Native.hasMovie(ci.Movies[i].TmdbID) {
			ci.Movies[i].HasFile = true
		}
	}
	sort.Slice(ci.Movies, func(i, j int) bool {
		yi, yj := ci.Movies[i].Year, ci.Movies[j].Year
		if yi == 0 {
			yi = 9999
		}
		if yj == 0 {
			yj = 9999
		}
		return yi < yj
	})
	return ci
}

// DiscoverItem is a search hit from outside the library.
type DiscoverItem struct {
	Kind      media.Kind `json:"kind"`
	Title     string     `json:"title"`
	Year      int        `json:"year,omitempty"`
	Poster    string     `json:"poster,omitempty"`
	Overview  string     `json:"overview,omitempty"`
	TmdbID    int        `json:"tmdbId,omitempty"`
	TvdbID    int        `json:"tvdbId,omitempty"`
	ImdbID    string     `json:"imdbId,omitempty"`
	Rating    float64    `json:"rating,omitempty"`
	InLibrary bool       `json:"inLibrary"`
	LibraryID int        `json:"libraryId,omitempty"`
	Requested bool       `json:"requested,omitempty"`
}

// Discover gives Seerr a head start for its ranking, ratings and request
// status. Only a successful search of both Arr services can beat it.
func (a *App) Discover(ctx context.Context, q string) ([]DiscoverItem, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, nil
	}
	c := a.C()
	var items []DiscoverItem
	var lookupErr error
	var ready chan struct{}
	if c.Seerr != nil {
		searchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var timer *time.Timer
		if c.Sonarr != nil && c.Radarr != nil {
			ready = make(chan struct{})
			timer = time.AfterFunc(350*time.Millisecond, func() {
				items, lookupErr = a.discoverArr(searchCtx, c, q)
				close(ready)
				if lookupErr == nil && len(items) > 0 {
					cancel()
				}
			})
		}
		res, err := c.Seerr.Search(searchCtx, q)
		// If the timer already fired, reuse that lookup on Seerr failure.
		if timer != nil && timer.Stop() {
			ready = nil
		}
		if err == nil {
			out := make([]DiscoverItem, 0, len(res))
			for _, r := range res {
				kind, ok := media.Parse(r.MediaType) // people are results too
				if !ok {
					continue
				}
				it := DiscoverItem{Kind: kind, Title: r.DisplayTitle(), Year: r.Year(), Poster: seerr.Poster(r.PosterPath, "w342"), Overview: r.Overview, TmdbID: r.ID, Rating: r.VoteAverage}
				if r.MediaInfo != nil {
					it.TvdbID = r.MediaInfo.TvdbID
					it.Requested = r.MediaInfo.Status == 2 || r.MediaInfo.Status == 3
				}
				a.markLibrary(&it)
				out = append(out, it)
			}
			return out, nil
		}
		if ready != nil {
			<-ready
			// A deadline can still leave useful hits from one service.
			if ctx.Err() == context.DeadlineExceeded && len(items) == 0 {
				return nil, err
			}
		} else if ctx.Err() != nil || (c.Sonarr == nil && c.Radarr == nil) {
			return nil, err
		}
	}
	if ready == nil {
		items, lookupErr = a.discoverArr(ctx, c, q)
	}
	if ctx.Err() == context.Canceled {
		return nil, context.Canceled
	}
	// Without Seerr, keep any hits even if one lookup failed.
	if len(items) > 0 {
		return items, nil
	}
	return nil, lookupErr
}

func (a *App) discoverArr(ctx context.Context, c *Clients, q string) ([]DiscoverItem, error) {
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		out    []DiscoverItem
		errs   []error
		series []arr.Series
		movies []arr.Movie
	)
	if c.Sonarr != nil {
		wg.Go(func() {
			s, err := c.Sonarr.Lookup(ctx, q)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			}
			series = s
		})
	}
	if c.Radarr != nil {
		wg.Go(func() {
			m, err := c.Radarr.Lookup(ctx, q)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
			}
			movies = m
		})
	}
	wg.Wait()
	// Interleave so the best show and best movie both appear near the top.
	for i := 0; i < len(series) || i < len(movies); i++ {
		if i < len(series) && i < 20 {
			s := series[i]
			it := DiscoverItem{Kind: media.TV, Title: s.Title, Year: s.Year, Poster: arr.Poster(s.Images), Overview: s.Overview, TvdbID: s.TvdbID, TmdbID: s.TmdbID, ImdbID: s.ImdbID}
			a.markLibrary(&it)
			out = append(out, it)
		}
		if i < len(movies) && i < 20 {
			m := movies[i]
			it := DiscoverItem{Kind: media.Movie, Title: m.Title, Year: m.Year, Poster: arr.Poster(m.Images), Overview: m.Overview, TmdbID: m.TmdbID, ImdbID: m.ImdbID}
			a.markLibrary(&it)
			out = append(out, it)
		}
	}
	if len(errs) > 0 {
		return out, errs[0]
	}
	return out, nil
}

func (a *App) markLibrary(it *DiscoverItem) LibraryItem {
	var li LibraryItem
	var ok bool
	if it.Kind == media.Movie && it.TmdbID > 0 {
		li, ok = a.Library.FindTmdbMovie(it.TmdbID)
	} else if it.Kind == media.TV {
		if it.TvdbID > 0 {
			li, ok = a.Library.FindTvdb(it.TvdbID)
		}
		if !ok && it.TmdbID > 0 {
			li, ok = a.Library.FindTmdbShow(it.TmdbID)
		}
	}
	if ok {
		it.InLibrary, it.LibraryID = true, li.ID
		if it.TvdbID == 0 {
			it.TvdbID = li.TvdbID
		}
	}
	return li
}

// showForMatching converts a detail into the release package's Show.
func showForMatching(d *SeriesDetail) release.Show {
	s := release.Show{Titles: append([]string{d.Title}, d.Aliases...), Year: d.Year, Anime: d.Anime, Partial: d.incompleteSeasons}
	for _, sn := range d.Seasons {
		if sn.Number > 0 && len(sn.Episodes) == 0 {
			s.Partial = true
		}
		for _, e := range sn.Episodes {
			s.Episodes = append(s.Episodes, release.Episode{ID: e.ID, Season: e.Season, Number: e.Number, Absolute: e.Absolute, HasFile: e.HasFile})
		}
	}
	return s
}
