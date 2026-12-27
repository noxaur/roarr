// Package seerr talks to Seerr (the merged Overseerr/Jellyseerr). roarr uses
// it for fast TMDB-backed discovery and for the request inbox.
package seerr

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/httpx"
)

// Client is a Seerr API client.
type Client struct{ *httpx.Client }

// New returns a client.
func New(base, key string) *Client {
	h := http.Header{}
	h.Set("X-Api-Key", key)
	return &Client{httpx.New("seerr", base, h)}
}

// TMDB image base for posters.
const ImageBase = "https://image.tmdb.org/t/p/"

// Poster turns a TMDB path into a URL.
func Poster(path, size string) string {
	if path == "" {
		return ""
	}
	return ImageBase + size + path
}

// MediaInfo is Seerr's library/request state for a title.
type MediaInfo struct {
	TvdbID int `json:"tvdbId"`
	// 1 unknown, 2 pending, 3 processing, 4 partially available, 5 available
	Status int `json:"status"`
}

// Summary is the title metadata shared by discovery and the inbox.
type Summary struct {
	Title        string `json:"title"`
	Name         string `json:"name"`
	ReleaseDate  string `json:"releaseDate"`
	FirstAirDate string `json:"firstAirDate"`
	PosterPath   string `json:"posterPath"`
}

// Result is one search hit.
type Result struct {
	ID        int    `json:"id"` // TMDB id
	MediaType string `json:"mediaType"`
	Summary
	Overview    string     `json:"overview"`
	VoteAverage float64    `json:"voteAverage"`
	MediaInfo   *MediaInfo `json:"mediaInfo"`
}

// DisplayTitle returns title or name.
func (r Summary) DisplayTitle() string { return cmp.Or(r.Title, r.Name) }

// Year returns the release or first-air year.
func (r Summary) Year() int { return year(cmp.Or(r.ReleaseDate, r.FirstAirDate)) }

// Status pings Seerr.
func (c *Client) Status(ctx context.Context) (string, error) {
	var s struct {
		Version string `json:"version"`
	}
	err := c.Get(ctx, "/api/v1/status", nil, &s)
	return s.Version, err
}

// Search queries TMDB through Seerr. Seerr rejects '+' for spaces, so the
// query is percent-encoded by hand.
func (c *Client) Search(ctx context.Context, query string) ([]Result, error) {
	var res struct {
		Results []Result `json:"results"`
	}
	path := "/api/v1/search?query=" + strings.ReplaceAll(url.QueryEscape(query), "+", "%20") + "&page=1&language=en"
	err := c.Get(ctx, path, nil, &res)
	return res.Results, err
}

// TV is the subset of /tv/{id} roarr needs.
type TV struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	OriginalName string `json:"originalName"`
	FirstAirDate string `json:"firstAirDate"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"posterPath"`
	BackdropPath string `json:"backdropPath"`
	Status       string `json:"status"`
	// EpisodeRunTime is in minutes, the usual length first.
	EpisodeRunTime []int `json:"episodeRunTime"`
	Genres         []struct {
		Name string `json:"name"`
	} `json:"genres"`
	ExternalIDs struct {
		TvdbID int    `json:"tvdbId"`
		ImdbID string `json:"imdbId"`
	} `json:"externalIds"`
	Seasons []struct {
		SeasonNumber int    `json:"seasonNumber"`
		EpisodeCount int    `json:"episodeCount"`
		AirDate      string `json:"airDate"`
	} `json:"seasons"`
	Keywords []struct {
		Name string `json:"name"`
	} `json:"keywords"`
	// LastEpisodeToAir is the newest episode that aired; nil before the
	// first one.
	LastEpisodeToAir *struct {
		SeasonNumber  int `json:"seasonNumber"`
		EpisodeNumber int `json:"episodeNumber"`
	} `json:"lastEpisodeToAir"`
}

// TV fetches TV details by TMDB id.
func (c *Client) TV(ctx context.Context, tmdbID int) (TV, error) {
	var out TV
	err := c.Get(ctx, fmt.Sprintf("/api/v1/tv/%d", tmdbID), nil, &out)
	return out, err
}

// Year is the first-air year.
func (t TV) Year() int { return year(t.FirstAirDate) }

func year(d string) int {
	if len(d) >= 4 {
		y, _ := strconv.Atoi(d[:4])
		return y
	}
	return 0
}

// SeasonEpisode is one episode of a TMDB season.
type SeasonEpisode struct {
	EpisodeNumber int    `json:"episodeNumber"`
	Name          string `json:"name"`
	AirDate       string `json:"airDate"`
}

// Season fetches the episode list of one season.
func (c *Client) Season(ctx context.Context, tmdbID, season int) ([]SeasonEpisode, error) {
	var out struct {
		Episodes []SeasonEpisode `json:"episodes"`
	}
	err := c.Get(ctx, fmt.Sprintf("/api/v1/tv/%d/season/%d", tmdbID, season), nil, &out)
	return out.Episodes, err
}

// IsAnime uses TMDB keywords to detect anime.
func (t TV) IsAnime() bool {
	for _, k := range t.Keywords {
		if strings.EqualFold(k.Name, "anime") {
			return true
		}
	}
	return false
}

// Movie is the subset of /movie/{id} roarr needs.
type Movie struct {
	ID            int    `json:"id"`
	Title         string `json:"title"`
	OriginalTitle string `json:"originalTitle"`
	ReleaseDate   string `json:"releaseDate"`
	Overview      string `json:"overview"`
	PosterPath    string `json:"posterPath"`
	BackdropPath  string `json:"backdropPath"`
	Runtime       int    `json:"runtime"`
	Status        string `json:"status"`
	Genres        []struct {
		Name string `json:"name"`
	} `json:"genres"`
	ImdbID      string `json:"imdbId"`
	ExternalIDs struct {
		ImdbID string `json:"imdbId"`
	} `json:"externalIds"`
	Collection *struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"collection"`
}

// Year is the release year.
func (m Movie) Year() int { return year(m.ReleaseDate) }

// Movie fetches movie details by TMDB id.
func (c *Client) Movie(ctx context.Context, tmdbID int) (Movie, error) {
	var out Movie
	err := c.Get(ctx, fmt.Sprintf("/api/v1/movie/%d", tmdbID), nil, &out)
	return out, err
}

// Collection is a TMDB collection.
type Collection struct {
	Name  string   `json:"name"`
	Parts []Result `json:"parts"`
}

// Collection fetches a collection by TMDB id.
func (c *Client) Collection(ctx context.Context, id int) (Collection, error) {
	var out Collection
	err := c.Get(ctx, fmt.Sprintf("/api/v1/collection/%d", id), nil, &out)
	return out, err
}

// Request is a user request.
type Request struct {
	ID        int       `json:"id"`
	Status    int       `json:"status"` // 1 pending, 2 approved, 3 declined, 4 failed, 5 completed
	Type      string    `json:"type"`   // movie | tv
	Is4K      bool      `json:"is4k"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Media     struct {
		TmdbID   int `json:"tmdbId"`
		TvdbID   int `json:"tvdbId"`
		Status   int `json:"status"`
		Status4K int `json:"status4k"`
	} `json:"media"`
	Seasons []struct {
		SeasonNumber int `json:"seasonNumber"`
	} `json:"seasons"`
	RequestedBy struct {
		DisplayName string `json:"displayName"`
	} `json:"requestedBy"`
}

// Requests returns a page and the total number of requests matching the filter.
func (c *Client) Requests(ctx context.Context, filter, sort string, take, skip int) ([]Request, int, error) {
	var res struct {
		Results  []Request `json:"results"`
		PageInfo struct {
			Results int `json:"results"`
		} `json:"pageInfo"`
	}
	q := url.Values{"take": {strconv.Itoa(take)}, "skip": {strconv.Itoa(skip)}, "filter": {filter}, "sort": {sort}}
	err := c.Get(ctx, "/api/v1/request", q, &res)
	return res.Results, res.PageInfo.Results, err
}

// PendingCount is how many requests wait for approval.
func (c *Client) PendingCount(ctx context.Context) (int, error) {
	var res struct {
		Pending *int `json:"pending"`
	}
	if err := c.Get(ctx, "/api/v1/request/count", nil, &res); err != nil {
		return 0, err
	}
	if res.Pending == nil {
		return 0, fmt.Errorf("seerr: missing pending request count")
	}
	return *res.Pending, nil
}

// Approve approves a request (Seerr then adds it to Sonarr/Radarr).
func (c *Client) Approve(ctx context.Context, id int) error {
	return c.Do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/request/%d/approve", id), nil, nil, nil)
}

// Decline declines a request.
func (c *Client) Decline(ctx context.Context, id int) error {
	return c.Do(ctx, http.MethodPost, fmt.Sprintf("/api/v1/request/%d/decline", id), nil, nil, nil)
}
