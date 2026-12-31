package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Sonarr is a Sonarr v4 (API v3) client.
type Sonarr struct{ *Client }

// NewSonarr returns a Sonarr client.
func NewSonarr(base, key string) *Sonarr { return &Sonarr{newClient("sonarr", base, key, "/api/v3")} }

// Series is a Sonarr series.
type Series struct {
	ID              int      `json:"id"`
	Title           string   `json:"title"`
	SortTitle       string   `json:"sortTitle"`
	Year            int      `json:"year"`
	TvdbID          int      `json:"tvdbId"`
	TmdbID          int      `json:"tmdbId"`
	ImdbID          string   `json:"imdbId"`
	Overview        string   `json:"overview"`
	Network         string   `json:"network"`
	Status          string   `json:"status"`
	SeriesType      string   `json:"seriesType"`
	Monitored       bool     `json:"monitored"`
	Runtime         int      `json:"runtime"`
	Path            string   `json:"path"`
	QualityProfile  int      `json:"qualityProfileId"`
	Images          []Image  `json:"images"`
	Genres          []string `json:"genres"`
	AlternateTitles []struct {
		Title        string `json:"title"`
		SeasonNumber *int   `json:"seasonNumber"`
	} `json:"alternateTitles"`
	Seasons []struct {
		SeasonNumber int  `json:"seasonNumber"`
		Monitored    bool `json:"monitored"`
		Statistics   *struct {
			EpisodeFileCount  int   `json:"episodeFileCount"`
			EpisodeCount      int   `json:"episodeCount"`
			TotalEpisodeCount int   `json:"totalEpisodeCount"`
			SizeOnDisk        int64 `json:"sizeOnDisk"`
		} `json:"statistics"`
	} `json:"seasons"`
	Statistics *struct {
		EpisodeFileCount  int   `json:"episodeFileCount"`
		EpisodeCount      int   `json:"episodeCount"`
		TotalEpisodeCount int   `json:"totalEpisodeCount"`
		SizeOnDisk        int64 `json:"sizeOnDisk"`
	} `json:"statistics"`
	Ratings *struct {
		Value float64 `json:"value"`
	} `json:"ratings"`
}

func (s Series) Rating() float64 {
	if s.Ratings == nil {
		return 0
	}
	return s.Ratings.Value
}

// Episode is a Sonarr episode.
type Episode struct {
	ID                    int       `json:"id"`
	SeriesID              int       `json:"seriesId"`
	SeasonNumber          int       `json:"seasonNumber"`
	EpisodeNumber         int       `json:"episodeNumber"`
	AbsoluteEpisodeNumber int       `json:"absoluteEpisodeNumber"`
	Title                 string    `json:"title"`
	AirDateUTC            time.Time `json:"airDateUtc"`
	HasFile               bool      `json:"hasFile"`
	Monitored             bool      `json:"monitored"`
	Runtime               int       `json:"runtime"`
	EpisodeFileID         int       `json:"episodeFileId"`
}

// Aired reports whether the episode has aired.
func (e Episode) Aired() bool { return !e.AirDateUTC.IsZero() && e.AirDateUTC.Before(time.Now()) }

// AllSeries lists the library.
func (s *Sonarr) AllSeries(ctx context.Context) ([]Series, error) {
	var out []Series
	err := s.get(ctx, "/series", nil, &out)
	return out, err
}

// Series fetches one series.
func (s *Sonarr) Series(ctx context.Context, id int) (Series, error) {
	var out Series
	err := s.get(ctx, "/series/"+strconv.Itoa(id), nil, &out)
	return out, err
}

// Episodes lists every episode of a series.
func (s *Sonarr) Episodes(ctx context.Context, seriesID int) ([]Episode, error) {
	var out []Episode
	err := s.get(ctx, "/episode", url.Values{"seriesId": {strconv.Itoa(seriesID)}}, &out)
	return out, err
}

// Lookup searches TVDB through Sonarr's metadata proxy.
func (s *Sonarr) Lookup(ctx context.Context, term string) ([]Series, error) {
	var out []Series
	err := s.get(ctx, "/series/lookup", url.Values{"term": {term}}, &out)
	return out, err
}

// LookupRaw returns the raw lookup JSON (needed verbatim to add a series).
func (s *Sonarr) LookupRaw(ctx context.Context, term string) ([]map[string]any, error) {
	var out []map[string]any
	err := s.get(ctx, "/series/lookup", url.Values{"term": {term}}, &out)
	return out, err
}

// AddSeries specifies where to add a new show.
type AddSeries struct {
	TvdbID           int
	QualityProfileID int
	RootFolder       string
}

// Add adds a series to Sonarr without triggering a Sonarr search (roarr does
// the searching).
func (s *Sonarr) Add(ctx context.Context, a AddSeries) (Series, error) {
	hits, err := s.LookupRaw(ctx, fmt.Sprintf("tvdb:%d", a.TvdbID))
	if err != nil {
		return Series{}, err
	}
	if len(hits) == 0 || hits[0] == nil {
		return Series{}, fmt.Errorf("sonarr: no series with tvdb id %d", a.TvdbID)
	}
	body := hits[0]
	if id, _ := body["id"].(float64); id > 0 {
		return s.Series(ctx, int(id))
	}
	body["qualityProfileId"] = a.QualityProfileID
	body["rootFolderPath"] = a.RootFolder
	body["monitored"] = true
	body["seasonFolder"] = true
	body["addOptions"] = map[string]any{"monitor": "none", "searchForMissingEpisodes": false, "searchForCutoffUnmetEpisodes": false}
	var out Series
	err = s.send(ctx, http.MethodPost, "/series", body, &out)
	return out, err
}

// MonitorEpisodes sets monitored state for episodes.
func (s *Sonarr) MonitorEpisodes(ctx context.Context, ids []int, monitored bool) error {
	if len(ids) == 0 {
		return nil
	}
	return s.send(ctx, http.MethodPut, "/episode/monitor", map[string]any{"episodeIds": ids, "monitored": monitored}, nil)
}

// MonitorSelection needs the episode list from before any monitoring changes.
func (s *Sonarr) MonitorSelection(ctx context.Context, seriesID int, ids []int, episodes []Episode) error {
	if len(ids) == 0 {
		return nil
	}
	selected := make(map[int]bool, len(ids))
	for _, id := range ids {
		selected[id] = true
	}
	seasons := map[int]bool{}
	found := 0
	for _, ep := range episodes {
		if selected[ep.ID] {
			seasons[ep.SeasonNumber] = true
			found++
		}
	}
	if found != len(selected) {
		return fmt.Errorf("sonarr: selected episodes are missing from series %d", seriesID)
	}

	var raw map[string]any
	if err := s.get(ctx, "/series/"+strconv.Itoa(seriesID), nil, &raw); err != nil {
		return err
	}
	if raw == nil {
		return fmt.Errorf("sonarr: missing series %d", seriesID)
	}
	monitored, _ := raw["monitored"].(bool)
	raw["monitored"] = true
	changed := map[int]bool{}
	list, _ := raw["seasons"].([]any)
	for _, it := range list {
		sn, _ := it.(map[string]any)
		n, ok := sn["seasonNumber"].(float64)
		if !ok || !seasons[int(n)] {
			continue
		}
		delete(seasons, int(n))
		if on, _ := sn["monitored"].(bool); !on {
			sn["monitored"] = true
			changed[int(n)] = true
		}
	}
	if len(seasons) > 0 {
		return fmt.Errorf("sonarr: selected season missing from series %d", seriesID)
	}
	if err := s.MonitorEpisodes(ctx, ids, true); err != nil {
		return err
	}
	if monitored && len(changed) == 0 {
		return nil
	}
	// Sonarr applies changed season flags to every episode. A disconnect
	// during that write must not prevent us from restoring the exceptions.
	var restore []int
	for _, ep := range episodes {
		if changed[ep.SeasonNumber] && !ep.Monitored && !selected[ep.ID] {
			restore = append(restore, ep.ID)
		}
	}
	if len(restore) > 0 {
		ctx = context.WithoutCancel(ctx)
	}
	if err := s.Do(ctx, http.MethodPut, s.prefix+"/series/"+strconv.Itoa(seriesID), url.Values{"moveFiles": {"false"}}, raw, nil); err != nil {
		return fmt.Errorf("episode monitoring saved, but updating the series failed: %w", err)
	}
	if err := s.MonitorEpisodes(ctx, restore, false); err != nil {
		return fmt.Errorf("season enabled, but restoring unmonitored episodes failed: %w", err)
	}
	return nil
}

// ManualImportItem is one file Sonarr can see in a download folder.
type ManualImportItem struct {
	ID           int             `json:"id"`
	Path         string          `json:"path"`
	RelativePath string          `json:"relativePath"`
	FolderName   string          `json:"folderName"`
	Name         string          `json:"name"`
	Size         int64           `json:"size"`
	Series       *Series         `json:"series"`
	SeasonNumber *int            `json:"seasonNumber"`
	Episodes     []Episode       `json:"episodes"`
	Quality      json.RawMessage `json:"quality"`
	Languages    json.RawMessage `json:"languages"`
	ReleaseGroup string          `json:"releaseGroup"`
	DownloadID   string          `json:"downloadId"`
	IndexerFlags int             `json:"indexerFlags"`
	ReleaseType  string          `json:"releaseType"`
	Rejections   []struct {
		Reason string `json:"reason"`
		Type   string `json:"type"`
	} `json:"rejections"`
}

// ManualImportCandidates lists files Sonarr could import right now, either
// from a download it tracks (downloadID) or from a folder. Do not pass a
// series id: with one, Sonarr scans the series' library folder instead.
func (s *Sonarr) ManualImportCandidates(ctx context.Context, downloadID, folder string) ([]ManualImportItem, error) {
	q := url.Values{"filterExistingFiles": {"true"}}
	if downloadID != "" {
		q.Set("downloadId", downloadID)
	}
	if folder != "" {
		q.Set("folder", folder)
	}
	var out []ManualImportItem
	err := s.get(ctx, "/manualimport", q, &out)
	return out, err
}

// ImportFiles runs a ManualImport command in copy mode (hardlink when the
// filesystem allows) so a torrent that is still downloading keeps seeding.
func (s *Sonarr) ImportFiles(ctx context.Context, items []ManualImportItem, seriesID int) (Command, error) {
	files := make([]map[string]any, 0, len(items))
	for _, it := range items {
		ids := make([]int, 0, len(it.Episodes))
		for _, e := range it.Episodes {
			ids = append(ids, e.ID)
		}
		f := map[string]any{
			"path":         it.Path,
			"folderName":   it.FolderName,
			"seriesId":     seriesID,
			"episodeIds":   ids,
			"quality":      it.Quality,
			"languages":    it.Languages,
			"releaseGroup": it.ReleaseGroup,
			"downloadId":   it.DownloadID,
			"indexerFlags": it.IndexerFlags,
			"releaseType":  it.ReleaseType,
		}
		files = append(files, f)
	}
	return s.RunCommand(ctx, map[string]any{"name": "ManualImport", "files": files, "importMode": "copy"})
}

// RescanSeries asks Sonarr to rescan a series folder.
func (s *Sonarr) RescanSeries(ctx context.Context, seriesID int) error {
	_, err := s.RunCommand(ctx, map[string]any{"name": "RescanSeries", "seriesId": seriesID})
	return err
}

// SetQualityProfile moves series to a quality profile.
func (s *Sonarr) SetQualityProfile(ctx context.Context, seriesID, profileID int) error {
	return s.send(ctx, http.MethodPut, "/series/editor", map[string]any{"seriesIds": []int{seriesID}, "qualityProfileId": profileID}, nil)
}

// MediaFile is the part of an episode or movie file roarr shows: what is on
// disk, how big, and in what quality.
type MediaFile struct {
	ID           int    `json:"id"`
	RelativePath string `json:"relativePath"`
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	ReleaseGroup string `json:"releaseGroup"`
	SceneName    string `json:"sceneName"` // the release the file came from, when known
	DateAdded    string `json:"dateAdded"`
	Quality      struct {
		Quality struct {
			Name       string `json:"name"`
			Resolution int    `json:"resolution"`
		} `json:"quality"`
	} `json:"quality"`
	MediaInfo *struct {
		VideoCodec        string  `json:"videoCodec"`
		VideoDynamicRange string  `json:"videoDynamicRangeType"`
		AudioCodec        string  `json:"audioCodec"`
		AudioChannels     float64 `json:"audioChannels"`
		AudioLanguages    string  `json:"audioLanguages"`
		Subtitles         string  `json:"subtitles"`
		RunTime           string  `json:"runTime"`
	} `json:"mediaInfo"`
}

// EpisodeFiles lists the files of a series.
func (s *Sonarr) EpisodeFiles(ctx context.Context, seriesID int) ([]MediaFile, error) {
	var out []MediaFile
	err := s.get(ctx, "/episodefile", url.Values{"seriesId": {strconv.Itoa(seriesID)}}, &out)
	return out, err
}

// DeleteEpisodeFiles removes files from disk (into Sonarr's recycle bin when
// one is configured).
func (s *Sonarr) DeleteEpisodeFiles(ctx context.Context, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	return s.send(ctx, http.MethodDelete, "/episodefile/bulk", map[string]any{"episodeFileIds": ids}, nil)
}

// DeleteSeries removes a series from Sonarr, optionally with its files.
func (s *Sonarr) DeleteSeries(ctx context.Context, id int, deleteFiles bool) error {
	q := url.Values{"deleteFiles": {strconv.FormatBool(deleteFiles)}, "addImportListExclusion": {"false"}}
	return s.Do(ctx, http.MethodDelete, s.prefix+"/series/"+strconv.Itoa(id), q, nil, nil)
}

// SetMonitored sets the series-level monitored flag.
func (s *Sonarr) SetMonitored(ctx context.Context, seriesID int, monitored bool) error {
	return s.send(ctx, http.MethodPut, "/series/editor", map[string]any{"seriesIds": []int{seriesID}, "monitored": monitored}, nil)
}

// Changing the season flag also changes every episode in it.
func (s *Sonarr) SetSeasonMonitored(ctx context.Context, seriesID, season int, monitored bool) error {
	var raw map[string]any
	if err := s.get(ctx, "/series/"+strconv.Itoa(seriesID), nil, &raw); err != nil {
		return err
	}
	list, _ := raw["seasons"].([]any)
	for _, it := range list {
		sn, _ := it.(map[string]any)
		if n, ok := sn["seasonNumber"].(float64); ok && int(n) == season {
			if current, ok := sn["monitored"].(bool); ok && current == monitored {
				return nil
			}
			sn["monitored"] = monitored
			return s.Do(ctx, http.MethodPut, s.prefix+"/series/"+strconv.Itoa(seriesID), url.Values{"moveFiles": {"false"}}, raw, nil)
		}
	}
	return fmt.Errorf("sonarr: no season %d in series %d", season, seriesID)
}

// SearchEpisodes has Sonarr run its own search for episodes.
func (s *Sonarr) SearchEpisodes(ctx context.Context, ids []int) error {
	_, err := s.RunCommand(ctx, map[string]any{"name": "EpisodeSearch", "episodeIds": ids})
	return err
}

// RefreshSeries refreshes metadata and rescans the series folder.
func (s *Sonarr) RefreshSeries(ctx context.Context, seriesID int) error {
	_, err := s.RunCommand(ctx, map[string]any{"name": "RefreshSeries", "seriesId": seriesID})
	return err
}
