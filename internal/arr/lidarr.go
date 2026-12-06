package arr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Lidarr is a Lidarr (API v1) client.
type Lidarr struct{ *Client }

// NewLidarr returns a Lidarr client.
func NewLidarr(base, key string) *Lidarr { return &Lidarr{newClient("lidarr", base, key, "/api/v1")} }

// Artist is a Lidarr artist. ForeignArtistID is its MusicBrainz id.
type Artist struct {
	ID                int     `json:"id"`
	ArtistName        string  `json:"artistName"`
	SortName          string  `json:"sortName"`
	ForeignArtistID   string  `json:"foreignArtistId"`
	Disambiguation    string  `json:"disambiguation"`
	Overview          string  `json:"overview"`
	Monitored         bool    `json:"monitored"`
	Path              string  `json:"path"`
	QualityProfileID  int     `json:"qualityProfileId"`
	MetadataProfileID int     `json:"metadataProfileId"`
	Images            []Image `json:"images"`
	Statistics        struct {
		AlbumCount     int   `json:"albumCount"`
		TrackFileCount int   `json:"trackFileCount"`
		SizeOnDisk     int64 `json:"sizeOnDisk"`
	} `json:"statistics"`
}

// Album is a Lidarr album. ForeignAlbumID is its MusicBrainz release group.
type Album struct {
	ID             int       `json:"id"`
	ArtistID       int       `json:"artistId"`
	Title          string    `json:"title"`
	ForeignAlbumID string    `json:"foreignAlbumId"`
	AlbumType      string    `json:"albumType"`
	SecondaryTypes Names     `json:"secondaryTypes"`
	ReleaseDate    time.Time `json:"releaseDate"`
	Monitored      bool      `json:"monitored"`
	Images         []Image   `json:"images"`
	Statistics     struct {
		TrackFileCount  int   `json:"trackFileCount"`
		TrackCount      int   `json:"trackCount"`      // of the monitored tracks
		TotalTrackCount int   `json:"totalTrackCount"` // of every track
		SizeOnDisk      int64 `json:"sizeOnDisk"`
	} `json:"statistics"`
}

// Names is a list of names that Lidarr versions send either as strings or
// as {"name": ...} objects.
type Names []string

func (n *Names) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	*n = (*n)[:0]
	for _, r := range raw {
		var s string
		if json.Unmarshal(r, &s) != nil {
			var o struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(r, &o); err != nil {
				return err
			}
			s = o.Name
		}
		*n = append(*n, s)
	}
	return nil
}

// Artists lists the library.
func (l *Lidarr) Artists(ctx context.Context) ([]Artist, error) {
	var out []Artist
	err := l.get(ctx, "/artist", nil, &out)
	return out, err
}

// Artist fetches one artist.
func (l *Lidarr) Artist(ctx context.Context, id int) (Artist, error) {
	var out Artist
	err := l.get(ctx, "/artist/"+strconv.Itoa(id), nil, &out)
	return out, err
}

// Albums lists an artist's albums, or with artistID 0 every album.
func (l *Lidarr) Albums(ctx context.Context, artistID int) ([]Album, error) {
	var q url.Values
	if artistID > 0 {
		q = url.Values{"artistId": {strconv.Itoa(artistID)}}
	}
	var out []Album
	err := l.get(ctx, "/album", q, &out)
	return out, err
}

// MetadataProfile is which kinds of release Lidarr lists for an artist.
type MetadataProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// MetadataProfiles lists the metadata profiles.
func (l *Lidarr) MetadataProfiles(ctx context.Context) ([]MetadataProfile, error) {
	var out []MetadataProfile
	err := l.get(ctx, "/metadataprofile", nil, &out)
	return out, err
}

// AddArtist adds an artist by MusicBrainz id. Nothing is monitored and
// Lidarr does not search: roarr monitors the albums it grabs.
func (l *Lidarr) AddArtist(ctx context.Context, mbid string, profileID, metadataID int, root string) (Artist, error) {
	var found []map[string]any
	if err := l.get(ctx, "/artist/lookup", url.Values{"term": {"lidarr:" + mbid}}, &found); err != nil {
		return Artist{}, err
	}
	var body map[string]any
	for _, a := range found {
		if a["foreignArtistId"] == mbid {
			body = a
		}
	}
	if body == nil {
		return Artist{}, &lookupError{mbid}
	}
	if id, _ := body["id"].(float64); id > 0 {
		return l.Artist(ctx, int(id))
	}
	body["qualityProfileId"] = profileID
	body["metadataProfileId"] = metadataID
	body["rootFolderPath"] = root
	body["monitored"] = true
	body["monitorNewItems"] = "none"
	body["addOptions"] = map[string]any{"monitor": "none", "searchForMissingAlbums": false}
	var out Artist
	err := l.send(ctx, http.MethodPost, "/artist", body, &out)
	return out, err
}

type lookupError struct{ mbid string }

func (e *lookupError) Error() string { return "Lidarr does not know the artist " + e.mbid }

// MonitorAlbums sets albums monitored.
func (l *Lidarr) MonitorAlbums(ctx context.Context, ids []int, monitored bool) error {
	return l.send(ctx, http.MethodPut, "/album/monitor", map[string]any{"albumIds": ids, "monitored": monitored}, nil)
}

// SetQualityProfile moves an artist to a quality profile.
func (l *Lidarr) SetQualityProfile(ctx context.Context, artistID, profileID int) error {
	return l.send(ctx, http.MethodPut, "/artist/editor", map[string]any{"artistIds": []int{artistID}, "qualityProfileId": profileID}, nil)
}

// SetMonitored sets an artist's monitored flag.
func (l *Lidarr) SetMonitored(ctx context.Context, artistID int, monitored bool) error {
	return l.send(ctx, http.MethodPut, "/artist/editor", map[string]any{"artistIds": []int{artistID}, "monitored": monitored}, nil)
}

// DeleteArtist removes an artist from Lidarr, optionally with its files.
func (l *Lidarr) DeleteArtist(ctx context.Context, id int, deleteFiles bool) error {
	q := url.Values{"deleteFiles": {strconv.FormatBool(deleteFiles)}, "addImportListExclusion": {"false"}}
	return l.Do(ctx, http.MethodDelete, l.prefix+"/artist/"+strconv.Itoa(id), q, nil, nil)
}

// RefreshArtist reloads an artist's metadata and rescans its folder.
func (l *Lidarr) RefreshArtist(ctx context.Context, id int) error {
	_, err := l.RunCommand(ctx, map[string]any{"name": "RefreshArtist", "artistId": id})
	return err
}

// SearchArtist has Lidarr search for the artist's monitored albums.
func (l *Lidarr) SearchArtist(ctx context.Context, id int) error {
	_, err := l.RunCommand(ctx, map[string]any{"name": "ArtistSearch", "artistId": id})
	return err
}
