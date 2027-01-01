// Package arr talks to Sonarr, Radarr and Prowlarr. The three share the
// Servarr API conventions (X-Api-Key, /api/v3 or /api/v1, paged queue).
package arr

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/httpx"
	"github.com/noxaur/roarr/internal/importer"
)

type Client struct {
	*httpx.Client
	prefix string
}

func newClient(service, base, key, prefix string) *Client {
	h := http.Header{}
	h.Set("X-Api-Key", key)
	return &Client{Client: httpx.New(service, base, h), prefix: prefix}
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.Do(ctx, http.MethodGet, c.prefix+path, q, nil, out)
}

// A preview is provisional until the whole response succeeds.
func getList[T any](ctx context.Context, c *Client, path string, n int, preview func([]T)) ([]T, error) {
	var rows []T
	if n <= 0 || preview == nil {
		err := c.get(ctx, path, nil, &rows)
		return rows, err
	}
	err := c.GetStream(ctx, c.prefix+path, func(d *json.Decoder) error {
		start, err := d.Token()
		if err != nil {
			return err
		}
		if start != json.Delim('[') {
			return errors.New("expected a list from the server")
		}
		rows = make([]T, 0, n)
		for d.More() {
			var zero T
			rows = append(rows, zero)
			if err := d.Decode(&rows[len(rows)-1]); err != nil {
				return err
			}
			if len(rows) == n {
				// Skip a redundant preview if the list ends here. More would
				// block if the upstream paused right after this row.
				next, _ := io.ReadAll(d.Buffered())
				if !bytes.HasPrefix(bytes.TrimSpace(next), []byte("]")) {
					preview(rows)
				}
			}
		}
		if _, err := d.Token(); err != nil { // closing bracket
			return err
		}
		// Read to EOF to catch a broken transfer even after the final ']'.
		if _, err := d.Token(); err != io.EOF {
			if err != nil {
				return err
			}
			return errors.New("unexpected data after list")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *Client) send(ctx context.Context, method, path string, body, out any) error {
	return c.Do(ctx, method, c.prefix+path, nil, body, out)
}

// Status is /system/status.
type Status struct {
	Version string `json:"version"`
}

// Status pings the service.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.get(ctx, "/system/status", nil, &s)
	return s, err
}

// Image is an artwork reference.
type Image struct {
	CoverType string `json:"coverType"`
	URL       string `json:"url"`
	RemoteURL string `json:"remoteUrl"`
}

// Poster picks the best poster URL (remote TMDB/TVDB artwork when present).
func Poster(imgs []Image) string { return artwork(imgs, "poster", "w342") }

func Fanart(imgs []Image) string { return artwork(imgs, "fanart", "w1280") }

func artwork(imgs []Image, kind, size string) string {
	for _, img := range imgs {
		if img.CoverType == kind {
			if img.RemoteURL != "" {
				return smallTMDB(img.RemoteURL, size)
			}
			return img.URL
		}
	}
	return ""
}

// smallTMDB swaps TMDB's multi-megabyte "original" size for a thumbnail.
func smallTMDB(u, size string) string {
	return strings.Replace(u, "image.tmdb.org/t/p/original/", "image.tmdb.org/t/p/"+size+"/", 1)
}

// Command is a queued *arr command.
type Command struct {
	ID      int    `json:"id"`
	Status  string `json:"status"` // queued, started, completed, failed
	Message string `json:"message"`
}

// RunCommand posts a command.
func (c *Client) RunCommand(ctx context.Context, body map[string]any) (Command, error) {
	var cmd Command
	err := c.send(ctx, http.MethodPost, "/command", body, &cmd)
	return cmd, err
}

// GetCommand polls a command.
func (c *Client) GetCommand(ctx context.Context, id int) (Command, error) {
	var cmd Command
	err := c.get(ctx, "/command/"+strconv.Itoa(id), nil, &cmd)
	return cmd, err
}

// WaitCommand polls until a command finishes or ctx expires.
func (c *Client) WaitCommand(ctx context.Context, id int) (Command, error) {
	for {
		cmd, err := c.GetCommand(ctx, id)
		if err != nil {
			return cmd, err
		}
		switch cmd.Status {
		case "completed", "failed", "aborted", "cancelled", "orphaned":
			return cmd, nil
		}
		select {
		case <-ctx.Done():
			return cmd, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// Field is a provider settings field (indexers, download clients).
type Field struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

// Provider is an indexer / download client / application definition.
type Provider struct {
	ID             int     `json:"id"`
	Implementation string  `json:"implementation"`
	Enable         bool    `json:"enable"`
	Fields         []Field `json:"fields"`
}

func (p Provider) FieldString(name string) string {
	for _, f := range p.Fields {
		if f.Name == name {
			var s string
			if json.Unmarshal(f.Value, &s) == nil {
				return s
			}
			return strings.Trim(string(f.Value), `"`)
		}
	}
	return ""
}

func (p Provider) FieldBool(name string) bool {
	return p.FieldString(name) == "true"
}

// DownloadClients lists configured download clients.
func (c *Client) DownloadClients(ctx context.Context) ([]Provider, error) {
	var out []Provider
	err := c.get(ctx, "/downloadclient", nil, &out)
	return out, err
}

// Indexers lists configured indexers.
func (c *Client) Indexers(ctx context.Context) ([]Provider, error) {
	var out []Provider
	err := c.get(ctx, "/indexer", nil, &out)
	return out, err
}

type QualityProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func (c *Client) QualityProfiles(ctx context.Context) ([]QualityProfile, error) {
	var out []QualityProfile
	err := c.get(ctx, "/qualityprofile", nil, &out)
	return out, err
}

// RootFolder is a library root.
type RootFolder struct {
	Path string `json:"path"`
}

// RootFolders lists library roots.
func (c *Client) RootFolders(ctx context.Context) ([]RootFolder, error) {
	var out []RootFolder
	err := c.get(ctx, "/rootfolder", nil, &out)
	return out, err
}

// PushRelease is the body for POST /release/push.
type PushRelease struct {
	Title       string    `json:"title"`
	DownloadURL string    `json:"downloadUrl,omitempty"`
	MagnetURL   string    `json:"magnetUrl,omitempty"`
	InfoURL     string    `json:"infoUrl,omitempty"`
	GUID        string    `json:"guid,omitempty"`
	Protocol    string    `json:"protocol"`
	PublishDate time.Time `json:"publishDate"`
	Size        int64     `json:"size,omitempty"`
	Indexer     string    `json:"indexer,omitempty"`
	IndexerID   int       `json:"indexerId,omitempty"`
	Seeders     *int      `json:"seeders,omitempty"`
	Leechers    *int      `json:"leechers,omitempty"`
	InfoHash    string    `json:"infoHash,omitempty"`
	// Radarr/Sonarr accept these hints to skip parsing ambiguity.
	SeriesID int `json:"seriesId,omitempty"`
	TvdbID   int `json:"tvdbId,omitempty"`
	MovieID  int `json:"movieId,omitempty"`
	TmdbID   int `json:"tmdbId,omitempty"`
}

// PushDecision is one decision returned by /release/push.
type PushDecision struct {
	Approved        bool     `json:"approved"`
	Rejected        bool     `json:"rejected"`
	Rejections      []string `json:"rejections"`
	DownloadAllowed bool     `json:"downloadAllowed"`
	// TemporarilyRejected is a release a delay profile holds back.
	TemporarilyRejected bool `json:"temporarilyRejected"`
}

// Push returns the decisions for a release. History confirms the download.
func (c *Client) Push(ctx context.Context, r PushRelease) ([]PushDecision, error) {
	var raw json.RawMessage
	if err := c.send(ctx, http.MethodPost, "/release/push", r, &raw); err != nil {
		return nil, err
	}
	return decodeDecisions(raw)
}

func decodeDecisions(raw json.RawMessage) ([]PushDecision, error) {
	type wire struct {
		PushDecision
		// Sonarr and Radarr can mix plain text and objects in the same list.
		Rejections []json.RawMessage `json:"rejections"`
	}
	var list []wire
	if len(raw) > 0 && raw[0] == '{' {
		var one wire
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, err
		}
		list = []wire{one}
	} else if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	out := make([]PushDecision, 0, len(list))
	for _, w := range list {
		d := w.PushDecision
		for _, r := range w.Rejections {
			var s string
			if json.Unmarshal(r, &s) == nil {
				d.Rejections = append(d.Rejections, s)
				continue
			}
			var o struct {
				Reason  string `json:"reason"`
				Message string `json:"message"`
			}
			if json.Unmarshal(r, &o) == nil {
				d.Rejections = append(d.Rejections, cmp.Or(o.Message, o.Reason))
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// QueueRecord is one active download as the *arr sees it.
type QueueRecord struct {
	ID                    int     `json:"id"`
	SeriesID              int     `json:"seriesId"`
	EpisodeID             int     `json:"episodeId"`
	MovieID               int     `json:"movieId"`
	Title                 string  `json:"title"`
	Status                string  `json:"status"`
	TrackedDownloadStatus string  `json:"trackedDownloadStatus"`
	TrackedDownloadState  string  `json:"trackedDownloadState"`
	DownloadID            string  `json:"downloadId"`
	DownloadClient        string  `json:"downloadClient"`
	OutputPath            string  `json:"outputPath"`
	Size                  float64 `json:"size"`
	SizeLeft              float64 `json:"sizeleft"`
	TimeLeft              string  `json:"timeleft"`
	ErrorMessage          string  `json:"errorMessage"`
	StatusMessages        []struct {
		Title    string   `json:"title"`
		Messages []string `json:"messages"`
	} `json:"statusMessages"`
	Episode *struct {
		ID            int `json:"id"`
		SeasonNumber  int `json:"seasonNumber"`
		EpisodeNumber int `json:"episodeNumber"`
	} `json:"episode"`
	Series *struct {
		ID     int     `json:"id"`
		TvdbID int     `json:"tvdbId"`
		Title  string  `json:"title"`
		Images []Image `json:"images"`
	} `json:"series"`
	Movie *struct {
		ID     int     `json:"id"`
		TmdbID int     `json:"tmdbId"`
		Title  string  `json:"title"`
		Year   int     `json:"year"`
		Images []Image `json:"images"`
	} `json:"movie"`
}

// Queue returns all queue records (pages are merged).
func (c *Client) Queue(ctx context.Context, include string) ([]QueueRecord, error) {
	return c.queue(ctx, include, nil)
}

// SeriesQueue and MovieQueue ask for one title. Older versions can ignore
// the filter, so callers still check each record's library id.
func (s *Sonarr) SeriesQueue(ctx context.Context, seriesID int) ([]QueueRecord, error) {
	return s.queue(ctx, "", url.Values{"seriesIds": {strconv.Itoa(seriesID)}})
}

func (r *Radarr) MovieQueue(ctx context.Context, movieID int) ([]QueueRecord, error) {
	return r.queue(ctx, "", url.Values{"movieIds": {strconv.Itoa(movieID)}})
}

func (c *Client) queue(ctx context.Context, include string, filter url.Values) ([]QueueRecord, error) {
	q := url.Values{"pageSize": {"250"}, "includeUnknownSeriesItems": {"true"}, "includeUnknownMovieItems": {"true"}}
	maps.Copy(q, filter)
	for _, inc := range strings.Split(include, ",") {
		if inc != "" {
			q.Set(inc, "true")
		}
	}
	// Keep title reads bounded when an older server ignores the filter.
	limit := 20
	if filter == nil {
		limit = 100
	}
	var all []QueueRecord
	var total int
	for page := 1; page <= limit; page++ {
		q.Set("page", strconv.Itoa(page))
		var res struct {
			Page         *int          `json:"page"`
			TotalRecords *int          `json:"totalRecords"`
			Records      []QueueRecord `json:"records"`
		}
		if err := c.get(ctx, "/queue", q, &res); err != nil {
			return nil, err
		}
		if res.TotalRecords == nil || res.Records == nil || (res.Page != nil && *res.Page != page) {
			break
		}
		// A removal can shift an unread download onto an earlier page.
		if page == 1 {
			total = *res.TotalRecords
		} else if *res.TotalRecords != total {
			break
		}
		all = append(all, res.Records...)
		if len(all) == total {
			return all, nil
		}
		if len(res.Records) == 0 || len(all) > total {
			break
		}
	}
	return all, fmt.Errorf("%s: incomplete download queue", c.Service)
}

// DownloadQueueIDs returns the current queue rows for one download.
func (c *Client) DownloadQueueIDs(ctx context.Context, downloadID string) ([]int, error) {
	if downloadID == "" {
		return nil, errors.New("missing download ID")
	}
	rows, err := c.Queue(ctx, "")
	if err != nil {
		return nil, err
	}
	var ids []int
	for _, row := range rows {
		if strings.EqualFold(row.DownloadID, downloadID) {
			ids = append(ids, row.ID)
		}
	}
	return ids, nil
}

// RemoveQueueDownload removes a tracked download by one of its queue IDs.
// Sonarr stops tracking the whole pack on the first successful delete.
// Older bulk endpoints can delete and blocklist it once per episode.
func (c *Client) RemoveQueueDownload(ctx context.Context, downloadID string, ids []int, blocklist bool) error {
	pack := len(ids) > 1
	if pack && downloadID == "" {
		return errors.New("missing download ID")
	}
	q := url.Values{"removeFromClient": {"true"}, "blocklist": {strconv.FormatBool(blocklist)}}
	for attempt := 0; len(ids) > 0; attempt++ {
		path := fmt.Sprintf("%s/queue/%d", c.prefix, ids[0])
		err := c.Do(ctx, http.MethodDelete, path, q, nil, nil)
		var he *httpx.Error
		if !errors.As(err, &he) || he.Status != http.StatusNotFound {
			return err
		}
		if !pack {
			return nil
		}
		// An episode can disappear while the pack remains. Retry once
		// with a current ID, then accept a second 404 only if the pack is gone.
		current, readErr := c.DownloadQueueIDs(ctx, downloadID)
		if readErr != nil {
			return readErr
		}
		if attempt > 0 && len(current) > 0 {
			return fmt.Errorf("download is still in the queue: %w", err)
		}
		ids = current
	}
	return nil
}

// Grabs lists the newest "grabbed" history events (event type 1), newest
// first.
func (c *Client) Grabs(ctx context.Context, pageSize int) ([]HistoryRecord, error) {
	var res struct {
		Records []HistoryRecord `json:"records"`
	}
	q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(pageSize)}, "sortKey": {"date"}, "sortDirection": {"descending"}, "eventType": {"1"}}
	err := c.get(ctx, "/history", q, &res)
	return res.Records, err
}

// RemotePathMapping translates a download client's path to the *arr's.
type RemotePathMapping struct {
	Host       string `json:"host"`
	RemotePath string `json:"remotePath"`
	LocalPath  string `json:"localPath"`
}

// RemotePathMappings lists the configured mappings.
func (c *Client) RemotePathMappings(ctx context.Context) ([]RemotePathMapping, error) {
	var out []RemotePathMapping
	err := c.get(ctx, "/remotepathmapping", nil, &out)
	return out, err
}

// MapRemotePath rewrites a download client path (as qBittorrent reports it)
// to the path the *arr sees, using the longest matching mapping. Mappings
// for host are preferred; others apply when none of host's match.
func MapRemotePath(ms []RemotePathMapping, host, p string) string {
	var mine, all importer.PathMap
	for _, m := range ms {
		r := importer.PathRule{Remote: m.RemotePath, Local: m.LocalPath}
		all = append(all, r)
		if strings.EqualFold(m.Host, host) {
			mine = append(mine, r)
		}
	}
	if out, ok := mine.Match(p); ok {
		return out
	}
	return all.Map(p)
}

// BypassProfileName is the permissive quality profile roarr creates to get
// a release past the *arr's quality and custom format rules.
const BypassProfileName = "roarr: any quality"

// EnsureBypassProfile returns the id of a quality profile that allows every
// quality, scores every custom format 0 and allows upgrades, creating it
// from the *arr's profile schema the first time.
func (c *Client) EnsureBypassProfile(ctx context.Context) (int, error) {
	profiles, err := c.QualityProfiles(ctx)
	if err != nil {
		return 0, err
	}
	for _, p := range profiles {
		if p.Name == BypassProfileName {
			return p.ID, nil
		}
	}
	var schema map[string]any
	if err := c.get(ctx, "/qualityprofile/schema", nil, &schema); err != nil {
		return 0, err
	}
	body := BypassProfile(schema)
	var out struct {
		ID int `json:"id"`
	}
	if err := c.send(ctx, http.MethodPost, "/qualityprofile", body, &out); err != nil {
		return 0, fmt.Errorf("creating the %q quality profile: %w", BypassProfileName, err)
	}
	return out.ID, nil
}

// BypassProfile turns a /qualityprofile/schema answer into the permissive
// profile.
func BypassProfile(schema map[string]any) map[string]any {
	p := map[string]any{}
	for k, v := range schema {
		p[k] = v
	}
	delete(p, "id")
	p["name"] = BypassProfileName
	p["upgradeAllowed"] = true
	p["minFormatScore"] = 0
	p["cutoffFormatScore"] = 0
	if _, ok := p["minUpgradeFormatScore"]; ok {
		p["minUpgradeFormatScore"] = 1
	}
	if _, ok := p["language"]; ok {
		p["language"] = map[string]any{"id": -1, "name": "Any"} // Radarr
	}
	items, _ := p["items"].([]any)
	var allow func([]any)
	allow = func(list []any) {
		for _, it := range list {
			if m, ok := it.(map[string]any); ok {
				m["allowed"] = true
				if sub, ok := m["items"].([]any); ok {
					allow(sub)
				}
			}
		}
	}
	allow(items)
	// Cutoff at the top quality, so nothing counts as "already good enough".
	for i := len(items) - 1; i >= 0; i-- {
		m, _ := items[i].(map[string]any)
		if q, ok := m["quality"].(map[string]any); ok && q != nil {
			p["cutoff"] = q["id"]
			break
		}
		if id, ok := m["id"]; ok {
			p["cutoff"] = id
			break
		}
	}
	if fis, ok := p["formatItems"].([]any); ok {
		for _, fi := range fis {
			if m, ok := fi.(map[string]any); ok {
				m["score"] = 0
			}
		}
	}
	return p
}

// CachedRelease is one result of an interactive search, held in the *arr's
// release cache for 30 minutes.
type CachedRelease struct {
	GUID       string   `json:"guid"`
	IndexerID  int      `json:"indexerId"`
	Title      string   `json:"title"`
	Size       int64    `json:"size"`
	InfoHash   string   `json:"infoHash"`
	Protocol   string   `json:"protocol"`
	Rejections []string `json:"rejections"`
}

// InteractiveSearch runs the *arr's own indexer search (GET /release) with
// q, e.g. episodeId, seriesId+seasonNumber or movieId.
func (c *Client) InteractiveSearch(ctx context.Context, q url.Values) ([]CachedRelease, error) {
	var out []CachedRelease
	err := c.Get(ctx, c.prefix+"/release", q, &out)
	return out, err
}

// GrabCached downloads a release from the interactive search cache. This is
// the *arr UI's "grab anyway": it skips every decision engine rejection.
// extra is merged into the body (seriesId, episodeIds, movieId hints).
func (c *Client) GrabCached(ctx context.Context, r CachedRelease, extra map[string]any) error {
	body := map[string]any{"guid": r.GUID, "indexerId": r.IndexerID}
	for k, v := range extra {
		body[k] = v
	}
	return c.send(ctx, http.MethodPost, "/release", body, nil)
}

// MatchCached finds the release with the given guid, info hash or title.
func MatchCached(rs []CachedRelease, guid, infoHash, title string, size int64) (CachedRelease, bool) {
	norm := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r == '.' || r == '_' || r == '-' || r == ' ' {
				return -1
			}
			return r
		}, strings.ToLower(s))
	}
	tests := []func(CachedRelease) bool{
		func(r CachedRelease) bool { return guid != "" && r.GUID == guid },
		func(r CachedRelease) bool { return infoHash != "" && strings.EqualFold(r.InfoHash, infoHash) },
		func(r CachedRelease) bool {
			if norm(r.Title) != norm(title) {
				return false
			}
			if size <= 0 || r.Size <= 0 {
				return true
			}
			d := r.Size - size
			return d < 0 && -d < size/50 || d >= 0 && d < size/50
		},
	}
	for _, t := range tests {
		for _, r := range rs {
			if t(r) {
				return r, true
			}
		}
	}
	return CachedRelease{}, false
}
