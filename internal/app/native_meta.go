package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

// Metadata for native imports. roarr needs a title, a year, ids and (for
// shows) the episode list. The sources, in order:
//
//  1. Sonarr/Radarr, when still configured: their TVDB episode numbering
//     is what release names follow, so matching is most reliable.
//  2. TMDB through Seerr, which roarr already uses for discovery. TMDB
//     episode order can differ from scene numbering for some shows.
//
// Once a title is imported its name and year are kept in library.json so
// the library folder never changes under Jellyfin.

type nativeTarget struct {
	Title  importer.Title
	Wanted [][2]int // season, episode the user asked for
	Href   string
	ArrID  int // Sonarr/Radarr id, for a rescan after imports
}

func (a *App) nativeTarget(ctx context.Context, g GrabRequest) (*nativeTarget, error) {
	if g.Kind == media.Movie {
		return a.nativeMovie(ctx, g)
	}
	return a.nativeShow(ctx, g)
}

func (a *App) nativeShow(ctx context.Context, g GrabRequest) (*nativeTarget, error) {
	c := a.C()
	var d *SeriesDetail
	var err error
	if a.nativeLib(media.TV) {
		d, err = a.SeriesTarget(ctx, g.SeriesID, g.TvdbID, g.TmdbID)
	} else if g.SeriesID > 0 && c.Sonarr != nil {
		d, err = a.Series(ctx, g.SeriesID, false)
	} else {
		d, err = a.SeriesByTvdb(ctx, g.TvdbID, g.TmdbID)
	}
	if err != nil {
		return nil, fmt.Errorf("looking up the show: %w", err)
	}
	wanted, covers := realEpisodes(d, g)
	if err := g.checkSelection(d, wanted, covers); err != nil {
		return nil, err
	}
	t := importer.Title{Kind: media.TV, Title: d.Title, Poster: d.Poster, Year: d.Year, TmdbID: d.TmdbID, TvdbID: d.TvdbID, ImdbID: d.ImdbID, Aliases: d.Aliases, Anime: d.Anime}
	if t.TmdbID == 0 {
		t.TmdbID = g.TmdbID
	}
	if t.TvdbID == 0 {
		t.TvdbID = g.TvdbID
	}
	a.Native.keepShowKey(&t)
	if !d.Synthetic {
		t.Episodes = episodesOf(d)
		if old, ok := a.Native.store.Title(t.Key()); ok && a.nativeLib(media.TV) {
			t.Partial = old.Partial // the native page lists the stored episodes
		}
	} else if c.Seerr != nil && t.TMDB() != 0 {
		var seasons []int
		for _, s := range d.Seasons {
			seasons = append(seasons, s.Number)
		}
		eps, err := seerrEpisodes(ctx, c.Seerr, t.TMDB(), seasons)
		if err != nil {
			slog.Warn("native: TMDB episode lists incomplete; using episode counts", "title", t.Title, "err", err)
		}
		t.Episodes = eps
	}
	if len(t.Episodes) == 0 {
		t.Episodes = episodesOf(d)
		// Episode counts can be missing for a season (Sonarr preview with
		// no TMDB data): then the list is not safe for absolute numbers.
		for _, s := range d.Seasons {
			if s.Number > 0 && len(s.Episodes) == 0 {
				t.Partial = true
			}
		}
	}
	a.Native.keepName(&t)

	tg := &nativeTarget{Title: t}
	switch {
	case a.nativeLib(media.TV) && NativeID(t) != 0:
		tg.Href = fmt.Sprintf("/tv/%d", NativeID(t))
	case d.InLibrary:
		tg.ArrID, tg.Href = d.ID, fmt.Sprintf("/tv/%d", d.ID)
	default:
		tg.Href = fmt.Sprintf("/tv/tvdb/%d?tmdb=%d", t.TvdbID, t.TMDB())
	}
	byID := map[int][2]int{}
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			byID[e.ID] = [2]int{e.Season, e.Number}
		}
	}
	for _, id := range g.EpisodeIDs {
		if id < 0 {
			tg.Wanted = append(tg.Wanted, [2]int{-id / 10000, -id % 10000})
		} else if se, ok := byID[id]; ok {
			tg.Wanted = append(tg.Wanted, se)
		}
	}
	return tg, nil
}

func episodesOf(d *SeriesDetail) []importer.Episode {
	var out []importer.Episode
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			out = append(out, importer.Episode{Season: e.Season, Number: e.Number, Absolute: e.Absolute, Title: e.Title, AirDate: e.AirDate})
		}
	}
	return out
}

// seerrEpisodes fetches TMDB episode lists for the given seasons. It is
// all or nothing: absolute numbers are derived from the whole list, so one
// missing season would shift every later episode.
func seerrEpisodes(ctx context.Context, s *seerr.Client, tmdbID int, seasons []int) ([]importer.Episode, error) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		out  []importer.Episode
		errs []error
	)
	sem := make(chan struct{}, 4)
	for _, n := range seasons {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			eps, err := s.Season(ctx, tmdbID, n)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			for _, e := range eps {
				out = append(out, importer.Episode{Season: n, Number: e.EpisodeNumber, Title: e.Name, AirDate: e.AirDate})
			}
		}(n)
	}
	wg.Wait()
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Number < out[j].Number
	})
	return out, nil
}

func (a *App) nativeMovie(ctx context.Context, g GrabRequest) (*nativeTarget, error) {
	c := a.C()
	var d *MovieDetail
	var err error
	if g.MovieID > 0 && (c.Radarr != nil || a.nativeLib(media.Movie)) {
		d, err = a.movie(ctx, g.MovieID, false, nil)
	} else {
		d, err = a.movieByTmdb(ctx, g.TmdbID, false, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("looking up the movie: %w", err)
	}
	t := importer.Title{Kind: media.Movie, Title: d.Title, Poster: d.Poster, Year: d.Year, TmdbID: d.TmdbID, ImdbID: d.ImdbID, Aliases: d.Aliases}
	if t.TmdbID == 0 {
		t.TmdbID = g.TmdbID
	}
	a.Native.keepName(&t)
	tg := &nativeTarget{Title: t}
	switch {
	case a.nativeLib(media.Movie) && NativeID(t) != 0:
		tg.Href = fmt.Sprintf("/movie/%d", NativeID(t))
	case d.InLibrary:
		tg.ArrID, tg.Href = d.ID, fmt.Sprintf("/movie/%d", d.ID)
	default:
		tg.Href = fmt.Sprintf("/movie/tmdb/%d", t.TmdbID)
	}
	return tg, nil
}

// seriesFromSeerr builds a show page from TMDB when Sonarr is not
// configured (native mode). Episode ids are synthetic, as for any show
// that is not in Sonarr; episodes roarr imported count as on disk.
func (a *App) seriesFromSeerr(ctx context.Context, tv *seerr.TV, tvdbID int) *SeriesDetail {
	it := LibraryItem{Key: fmt.Sprintf("tvdb:%d", tvdbID), Kind: media.TV, Title: tv.Name, Year: tv.Year(), Poster: seerr.Poster(tv.PosterPath, "w342"),
		Status: tv.Status, TvdbID: tvdbID, TmdbID: tv.ID, ImdbID: tv.ExternalIDs.ImdbID, Anime: tv.IsAnime()}
	if tv.OriginalName != "" && tv.OriginalName != tv.Name {
		it.Aliases = []string{tv.OriginalName}
	}
	d := &SeriesDetail{LibraryItem: it, Overview: tv.Overview, Fanart: seerr.Poster(tv.BackdropPath, "w1280"), Synthetic: true}
	for _, g := range tv.Genres {
		d.Genres = append(d.Genres, g.Name)
	}
	// TMDB counts announced episodes too, and nothing may grab a fake of
	// one that has not aired. Seasons before the latest one that premiered
	// have aired; that season's episodes go by their own air dates, and so
	// do those of a season TMDB left undated (common for anime).
	current := 0
	for _, sn := range tv.Seasons {
		if sn.SeasonNumber > current && aired(sn.AirDate) {
			current = sn.SeasonNumber
		}
	}
	needsDates := func(season int, premiere string) bool { return premiere == "" || season == current }
	var dated []int
	for _, sn := range tv.Seasons {
		if sn.EpisodeCount > 0 && needsDates(sn.SeasonNumber, sn.AirDate) {
			dated = append(dated, sn.SeasonNumber)
		}
	}
	known := map[[2]int]importer.Episode{}
	if c := a.C().Seerr; c != nil && len(dated) > 0 {
		eps, _ := seerrEpisodes(ctx, c, tv.ID, dated)
		for _, e := range eps {
			known[[2]int{e.Season, e.Number}] = e
		}
	}
	last := tv.LastEpisodeToAir
	hasAired := func(season, ep int, premiere string) bool {
		if e, ok := known[[2]int{season, ep}]; ok {
			return aired(e.AirDate)
		}
		switch {
		case premiere == "" && season > 0 && last != nil:
			return season < last.SeasonNumber || season == last.SeasonNumber && ep <= last.EpisodeNumber
		case season == 0 || season > current:
			return aired(premiere)
		case season < current:
			return true
		case last != nil && last.SeasonNumber == current:
			return ep <= last.EpisodeNumber
		}
		return false // unknown: wait for the next look rather than grab a fake
	}
	for _, sn := range tv.Seasons {
		sd := SeasonDetail{Number: sn.SeasonNumber, Episodes: []EpisodeDetail{}}
		for e := 1; e <= sn.EpisodeCount; e++ {
			ep := EpisodeDetail{ID: SyntheticID(sn.SeasonNumber, e), Season: sn.SeasonNumber, Number: e, Title: fmt.Sprintf("Episode %d", e),
				Aired: hasAired(sn.SeasonNumber, e, sn.AirDate)}
			if k, ok := known[[2]int{sn.SeasonNumber, e}]; ok {
				ep.AirDate = k.AirDate
				if k.Title != "" {
					ep.Title = k.Title
				}
			} else if needsDates(sn.SeasonNumber, sn.AirDate) {
				d.incompleteSeasons = true
			}
			sd.Episodes = append(sd.Episodes, ep)
		}
		d.Seasons = append(d.Seasons, sd)
	}
	sortSeasons(d.Seasons)
	a.Native.markOnDisk(d)
	return d
}

// movieFromSeerr builds a movie page from TMDB when Radarr is not
// configured (native mode).
func (a *App) movieFromSeerr(ctx context.Context, m seerr.Movie, withCollection bool) *MovieDetail {
	imdb := m.ImdbID
	if imdb == "" {
		imdb = m.ExternalIDs.ImdbID
	}
	it := LibraryItem{Key: fmt.Sprintf("tmdb:%d", m.ID), Kind: media.Movie, Title: m.Title, Year: m.Year(), Poster: seerr.Poster(m.PosterPath, "w342"),
		Status: m.Status, TmdbID: m.ID, ImdbID: imdb, Total: 1}
	if m.OriginalTitle != "" && m.OriginalTitle != m.Title {
		it.Aliases = []string{m.OriginalTitle}
	}
	d := &MovieDetail{LibraryItem: it, Overview: m.Overview, Fanart: seerr.Poster(m.BackdropPath, "w1280"), Runtime: m.Runtime}
	for _, g := range m.Genres {
		d.Genres = append(d.Genres, g.Name)
	}
	if a.Native.hasMovie(m.ID) {
		d.HasFile, d.Have = true, 1
	}
	if withCollection && m.Collection != nil && m.Collection.ID != 0 {
		d.Collection = a.collection(ctx, m.Collection.ID, m.Collection.Name)
	}
	return d
}
