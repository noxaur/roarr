// Package slskd covers the slskd calls roarr needs to get music and
// audiobooks from Soulseek: search, queue a folder's files, and follow the
// downloads. slskd holds the Soulseek account and does the transfers.
package slskd

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/noxaur/roarr/internal/httpx"
)

// Client is an slskd API client.
type Client struct {
	*httpx.Client

	dirMu    sync.Mutex
	dir      string // slskd's download folder, once known
	searchMu sync.Mutex
}

// New returns a client for an API key with the administrator role: only
// that role may read where slskd saves downloads.
func New(base, apiKey string) *Client {
	h := http.Header{}
	h.Set("X-API-Key", apiKey)
	return &Client{Client: httpx.New("slskd", base, h)}
}

// File is a file a peer shares, as a search lists it.
type File struct {
	Filename   string `json:"filename"` // the peer's path, with backslashes
	Size       int64  `json:"size"`
	BitRate    int    `json:"bitRate,omitempty"`
	BitDepth   int    `json:"bitDepth,omitempty"`
	SampleRate int    `json:"sampleRate,omitempty"`
	Length     int    `json:"length,omitempty"` // seconds
	IsLocked   bool   `json:"isLocked,omitempty"`
}

// Response is one peer's answer to a search.
type Response struct {
	Username          string `json:"username"`
	Files             []File `json:"files"`
	HasFreeUploadSlot bool   `json:"hasFreeUploadSlot"`
	QueueLength       int    `json:"queueLength"`
	UploadSpeed       int64  `json:"uploadSpeed"` // bytes a second
}

// Search starts a search under id that runs for at most timeout. slskd
// starts one search at a time and refuses another meanwhile (429), so
// starts wait their turn here.
func (c *Client) Search(ctx context.Context, id, text string, timeout time.Duration) error {
	c.searchMu.Lock()
	defer c.searchMu.Unlock()
	body := map[string]any{"id": id, "searchText": text, "searchTimeout": timeout.Milliseconds(), "responseLimit": 200, "filterResponses": true}
	for try := 0; ; try++ {
		err := c.Do(ctx, http.MethodPost, "/api/v0/searches", nil, body, nil)
		if he := (*httpx.Error)(nil); try < 5 && errors.As(err, &he) && he.Status == http.StatusTooManyRequests {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
			continue
		}
		return err
	}
}

// SearchState is how far a search is: whether it ended, and how many
// peers answered so far.
type SearchState struct {
	IsComplete    bool `json:"isComplete"`
	ResponseCount int  `json:"responseCount"`
}

// State reads a search's state.
func (c *Client) State(ctx context.Context, id string) (SearchState, error) {
	var st SearchState
	err := c.Get(ctx, "/api/v0/searches/"+url.PathEscape(id), nil, &st)
	return st, err
}

// Stop ends a search early. Its answers are readable once it is complete.
func (c *Client) Stop(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodPut, "/api/v0/searches/"+url.PathEscape(id), nil, nil, nil)
}

// Responses returns a search's answers. slskd lists them only once the
// search is complete.
func (c *Client) Responses(ctx context.Context, id string) ([]Response, error) {
	var rs []Response
	err := c.Get(ctx, "/api/v0/searches/"+url.PathEscape(id)+"/responses", nil, &rs)
	return rs, err
}

// DeleteSearch forgets a search.
func (c *Client) DeleteSearch(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/api/v0/searches/"+url.PathEscape(id), nil, nil, nil)
}

// Enqueue asks user for files.
func (c *Client) Enqueue(ctx context.Context, user string, files []File) error {
	req := make([]map[string]any, len(files))
	for i, f := range files {
		req[i] = map[string]any{"filename": f.Filename, "size": f.Size}
	}
	return c.Do(ctx, http.MethodPost, "/api/v0/transfers/downloads/"+url.PathEscape(user), nil, req, nil)
}

// Transfer is one file being downloaded from a peer.
type Transfer struct {
	ID               string  `json:"id"`
	Filename         string  `json:"filename"`
	Size             int64   `json:"size"`
	State            string  `json:"state"` // "Queued, Remotely", "InProgress", "Completed, Succeeded", ...
	BytesTransferred int64   `json:"bytesTransferred"`
	AverageSpeed     float64 `json:"averageSpeed"`
}

// Done reports whether the transfer ended, and whether it got the file.
func (t Transfer) Done() (ended, ok bool) {
	return strings.HasPrefix(t.State, "Completed"), t.State == "Completed, Succeeded"
}

// Downloads lists the files downloaded, or being downloaded, from user.
func (c *Client) Downloads(ctx context.Context, user string) ([]Transfer, error) {
	var res struct {
		Directories []struct {
			Files []Transfer `json:"files"`
		} `json:"directories"`
	}
	err := c.Get(ctx, "/api/v0/transfers/downloads/"+url.PathEscape(user), nil, &res)
	if he := (*httpx.Error)(nil); errors.As(err, &he) && he.Status == http.StatusNotFound {
		return nil, nil // nothing from user (any more)
	}
	var out []Transfer
	for _, d := range res.Directories {
		out = append(out, d.Files...)
	}
	return out, err
}

// Cancel stops a download and drops it from slskd's list.
func (c *Client) Cancel(ctx context.Context, user, id string) error {
	q := url.Values{"remove": {"true"}}
	return c.Do(ctx, http.MethodDelete, "/api/v0/transfers/downloads/"+url.PathEscape(user)+"/"+url.PathEscape(id), q, nil, nil)
}

// DownloadDir is the folder slskd saves downloads in, as slskd sees it.
// A file lands in a folder named after the peer's folder that held it.
func (c *Client) DownloadDir(ctx context.Context) (string, error) {
	c.dirMu.Lock()
	defer c.dirMu.Unlock()
	if c.dir != "" {
		return c.dir, nil
	}
	var o struct {
		Directories struct {
			Downloads string `json:"downloads"`
		} `json:"directories"`
	}
	if err := c.Get(ctx, "/api/v0/options", nil, &o); err != nil {
		return "", err
	}
	c.dir = o.Directories.Downloads
	return c.dir, nil
}

// Status reports slskd's version, and fails while it is not logged in to
// Soulseek.
func (c *Client) Status(ctx context.Context) (string, error) {
	var a struct {
		Version struct {
			Current string `json:"current"`
		} `json:"version"`
		Server struct {
			State string `json:"state"`
		} `json:"server"`
	}
	if err := c.Get(ctx, "/api/v0/application", nil, &a); err != nil {
		return "", err
	}
	if !strings.Contains(a.Server.State, "LoggedIn") {
		return a.Version.Current, errors.New("not logged in to Soulseek: " + a.Server.State)
	}
	return a.Version.Current, nil
}
