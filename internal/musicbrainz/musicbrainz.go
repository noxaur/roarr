// Package musicbrainz reads artists and their albums from MusicBrainz, the
// open music database, and album covers from the Cover Art Archive. Neither
// needs an account or a key.
package musicbrainz

import (
	"context"
	"errors"
	"hash/fnv"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/httpx"
)

// Base is MusicBrainz's web service.
const Base = "https://musicbrainz.org/ws/2"

// Client is a MusicBrainz client. MusicBrainz serves one request per second
// per client and answers 503 to more, so requests take turns.
type Client struct {
	*httpx.Client
	gap  time.Duration
	mu   sync.Mutex
	next time.Time
}

// New returns a client for base (Base in production).
func New(base string) *Client {
	return &Client{Client: httpx.New("musicbrainz", base, nil), gap: time.Second}
}

// busyTries is how often a request is sent while MusicBrainz answers 503
// ("busy"), which it does to everyone at peak hours, not only to clients
// over the limit. Each retry waits its turn and a gap longer than the last.
const busyTries = 3

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	q.Set("fmt", "json")
	var err error
	for try := range busyTries {
		// A retry backs off on its own first, so a cancelled one holds
		// no turn that another lookup would wait for.
		if err := sleep(ctx, time.Duration(try)*2*c.gap); err != nil {
			return err
		}
		c.mu.Lock()
		wait := max(time.Until(c.next), 0)
		c.next = time.Now().Add(wait + c.gap)
		c.mu.Unlock()
		if err := sleep(ctx, wait); err != nil {
			return err
		}
		var he *httpx.Error
		if err = c.Get(ctx, path, q, out); !errors.As(err, &he) || he.Status != http.StatusServiceUnavailable {
			return err
		}
	}
	return err
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Artist is a MusicBrainz artist.
type Artist struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	SortName       string `json:"sort-name"`
	Disambiguation string `json:"disambiguation"`
	Type           string `json:"type"`
	Country        string `json:"country"`
	Score          int    `json:"score"`
	LifeSpan       struct {
		Begin string `json:"begin"`
	} `json:"life-span"`
	Aliases []struct {
		Name string `json:"name"`
	} `json:"aliases"`
}

// Year is the year the artist began, 0 when unknown.
func (a Artist) Year() int { return yearOf(a.LifeSpan.Begin) }

// AliasNames are the artist's other names.
func (a Artist) AliasNames() []string {
	var out []string
	for _, al := range a.Aliases {
		if al.Name != "" && !strings.EqualFold(al.Name, a.Name) {
			out = append(out, al.Name)
		}
	}
	return out
}

// SearchArtists finds artists by name, best match first.
func (c *Client) SearchArtists(ctx context.Context, q string) ([]Artist, error) {
	var out struct {
		Artists []Artist `json:"artists"`
	}
	err := c.get(ctx, "/artist", url.Values{"query": {q}, "limit": {"10"}}, &out)
	return out.Artists, err
}

// Artist looks up one artist with its aliases.
func (c *Client) Artist(ctx context.Context, mbid string) (Artist, error) {
	var out Artist
	err := c.get(ctx, "/artist/"+url.PathEscape(mbid), url.Values{"inc": {"aliases"}}, &out)
	return out, err
}

// Album is a release group: an album or EP in all its editions.
type Album struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	PrimaryType    string   `json:"primary-type"`
	SecondaryTypes []string `json:"secondary-types"`
	FirstRelease   string   `json:"first-release-date"`
	Credits        []struct {
		Artist Artist `json:"artist"`
	} `json:"artist-credit"`
}

// Year is the year of the album's first release, 0 when unknown.
func (a Album) Year() int { return yearOf(a.FirstRelease) }

// Kind is what the album is: "Album" or "EP", or its first secondary type
// ("Live", "Compilation") when it has one.
func (a Album) Kind() string {
	if len(a.SecondaryTypes) > 0 {
		return a.SecondaryTypes[0]
	}
	return a.PrimaryType
}

// Studio reports an album or EP that is not a compilation, live recording,
// soundtrack, remix or demo: what "the discography" means.
func (a Album) Studio() bool { return len(a.SecondaryTypes) == 0 }

// maxAlbumPages bounds the albums read for one artist (100 per page, a
// second each). The list is not sorted by date, so a lower bound would
// drop studio albums of an artist with many live releases.
const maxAlbumPages = 10

// Discography is an artist and its albums and EPs, oldest first. One
// request answers both: each album names its artists.
func (c *Client) Discography(ctx context.Context, artistID string) (Artist, []Album, error) {
	albums, err := c.albums(ctx, artistID)
	if err != nil {
		return Artist{}, nil, err
	}
	for _, al := range albums {
		for _, cr := range al.Credits {
			if cr.Artist.ID == artistID {
				return cr.Artist, albums, nil
			}
		}
	}
	a, err := c.Artist(ctx, artistID) // no albums to read the name from
	return a, albums, err
}

func (c *Client) albums(ctx context.Context, artistID string) ([]Album, error) {
	var all []Album
	for page := 0; page < maxAlbumPages; page++ {
		var out struct {
			Count  int     `json:"release-group-count"`
			Groups []Album `json:"release-groups"`
		}
		q := url.Values{"artist": {artistID}, "type": {"album|ep"}, "inc": {"artist-credits"}, "limit": {"100"}, "offset": {strconv.Itoa(len(all))}}
		if err := c.get(ctx, "/release-group", q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Groups...)
		if len(out.Groups) == 0 || len(all) >= out.Count {
			break
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i].FirstRelease, all[j].FirstRelease
		if a == "" || b == "" {
			return a != "" // undated last
		}
		return a < b
	})
	return all, nil
}

// Cover is the Cover Art Archive's front cover of a release group, 250 px
// wide. The archive answers 404 when it has none.
func Cover(albumID string) string {
	if albumID == "" {
		return ""
	}
	return "https://coverartarchive.org/release-group/" + albumID + "/front-250"
}

// AlbumID is the number roarr gives an album: the planner and the library
// count items by int. It is stable, so it needs no stored mapping.
func AlbumID(mbid string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(mbid))
	return int(h.Sum32()&0x7fffffff) | 1
}

func yearOf(date string) int {
	if len(date) < 4 {
		return 0
	}
	y, _ := strconv.Atoi(date[:4])
	return y
}
