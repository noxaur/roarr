// Package qbit is a small qBittorrent WebUI API v2 client covering what
// roarr needs for watch-first downloads: per-file progress and priorities,
// sequential mode, and adding torrents.
package qbit

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/noxaur/roarr/internal/httpx"
)

// File priorities.
const (
	PrioSkip   = 0
	PrioNormal = 1
	PrioHigh   = 6
	PrioMax    = 7
)

// Client talks to one qBittorrent instance.
type Client struct {
	Base     string
	Username string
	Password string

	mu         sync.Mutex
	http       *http.Client
	loggedIn   bool
	session    uint64
	apiVersion string
	// A refused login is not retried for a while: qBittorrent bans an IP after
	// a few failed logins, and roarr polls often enough to cause that itself.
	failErr error
	failAt  time.Time
}

const loginBackoff = 60 * time.Second

// New returns a client. Login happens lazily.
func New(base, user, pass string) *Client {
	jar, _ := cookiejar.New(nil)
	return &Client{
		Base:     strings.TrimRight(base, "/"),
		Username: user,
		Password: pass,
		http: &http.Client{Transport: httpx.Transport, Jar: jar, Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Configured reports whether a URL is set.
func (c *Client) Configured() bool { return c != nil && c.Base != "" }

func (c *Client) login(ctx context.Context) error {
	if c.failErr != nil && time.Since(c.failAt) < loginBackoff {
		return c.failErr
	}
	err := c.tryLogin(ctx)
	if he, ok := err.(*httpx.Error); ok && he.Status != 0 {
		c.failErr, c.failAt = err, time.Now()
	} else if err == nil {
		c.failErr = nil
	}
	return err
}

func (c *Client) tryLogin(ctx context.Context) error {
	if c.Password == "" {
		// No password: rely on qBittorrent's "bypass authentication" for
		// localhost / whitelisted subnets.
		c.loggedIn = true
		return nil
	}
	form := url.Values{"username": {c.Username}, "password": {c.Password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Referer only: the login that is known to work sends no Origin header.
	req.Header.Set("Referer", c.Base)
	res, err := c.http.Do(req)
	if err != nil {
		return httpx.TransportError("qbittorrent", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 512))
	if err != nil {
		return fmt.Errorf("qbittorrent login: %w", err)
	}
	if res.StatusCode != http.StatusNoContent && !(res.StatusCode == http.StatusOK && strings.TrimSpace(string(b)) == "Ok.") {
		msg := "login failed (check QBIT_USERNAME / QBIT_PASSWORD and Web UI host and CSRF settings)"
		switch res.StatusCode {
		case http.StatusForbidden:
			msg = "login refused (check whether roarr's IP is banned after failed logins, or blocked by Web UI host or CSRF settings)"
		case http.StatusOK:
			if strings.TrimSpace(string(b)) != "Fails." {
				msg = "unexpected login response (check QBIT_URL and reverse proxy)"
			}
		}
		return &httpx.Error{Service: "qbittorrent", Status: res.StatusCode, Message: msg}
	}
	c.session++
	c.loggedIn = true
	return nil
}

func (c *Client) do(ctx context.Context, method, path string, form url.Values, payload []byte, contentType string, out any) (err error) {
	add := path == "/api/v2/torrents/add"
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", strings.TrimPrefix(path, "/api/v2/"), err)
		}
	}()
	if !c.Configured() {
		return &httpx.Error{Service: "qbittorrent", Message: "not configured"}
	}
	multi := path == "/api/v2/torrents/info" || path == "/api/v2/torrents/start" || path == "/api/v2/torrents/resume"
	for _, key := range []string{"hash", "hashes"} {
		if !form.Has(key) {
			continue
		}
		h := strings.TrimSpace(form.Get(key))
		if h == "" || strings.EqualFold(h, "all") || (!multi && strings.Contains(h, "|")) {
			return errors.New("invalid single torrent identifier")
		}
	}
	for attempt := 0; ; attempt++ {
		c.mu.Lock()
		if !c.loggedIn {
			if err := c.login(ctx); err != nil {
				c.mu.Unlock()
				return err
			}
		}
		session := c.session
		c.mu.Unlock()

		u := c.Base + path
		var rd io.Reader
		ct := contentType
		if payload != nil {
			rd = bytes.NewReader(payload)
		} else if method == http.MethodPost {
			rd = strings.NewReader(form.Encode())
			ct = "application/x-www-form-urlencoded"
		} else if len(form) > 0 {
			u += "?" + form.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return err
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Referer", c.Base)
		var submitted *atomic.Bool
		if add {
			// A failed login or dial never submitted a torrent.
			submitted = new(atomic.Bool)
			req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				WroteRequest: func(info httptrace.WroteRequestInfo) { submitted.Store(info.Err == nil) },
			}))
		}
		res, err := c.http.Do(req)
		if err != nil {
			err = httpx.TransportError("qbittorrent", err)
			if add && submitted.Load() {
				return fmt.Errorf("%w: %w", ErrAddUnconfirmed, err)
			}
			return err
		}
		denied := res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized
		if denied && attempt == 0 && c.Password != "" {
			res.Body.Close()
			c.mu.Lock()
			// A concurrent request may have renewed this session already.
			if session == c.session {
				c.loggedIn = false
			}
			c.mu.Unlock()
			continue
		}
		defer res.Body.Close()
		if denied && c.Password == "" {
			return &httpx.Error{Service: "qbittorrent", Status: res.StatusCode, Message: "qBittorrent wants a login: set QBIT_PASSWORD, or whitelist roarr's network under Web UI → Bypass authentication"}
		}
		if res.StatusCode >= 300 {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
			msg := strings.TrimSpace(string(b))
			if msg == "" || strings.HasPrefix(msg, "<") || add {
				msg = http.StatusText(res.StatusCode)
			}
			failure := &httpx.Error{Service: "qbittorrent", Status: res.StatusCode, Message: msg}
			switch {
			case add && (res.StatusCode == http.StatusConflict || res.StatusCode == http.StatusUnsupportedMediaType):
				return fmt.Errorf("%w: %w", ErrRejected, failure)
			case add && (res.StatusCode >= 500 || res.StatusCode == http.StatusRequestTimeout):
				return fmt.Errorf("%w: %w", ErrAddUnconfirmed, failure)
			case path == "/api/v2/torrents/start" && res.StatusCode == http.StatusNotFound:
				return c.do(ctx, http.MethodPost, "/api/v2/torrents/resume", form, nil, "", nil)
			}
			return failure
		}
		err = decodeResponse(res.Body, out)
		if add && err != nil {
			return fmt.Errorf("%w: %w", ErrAddUnconfirmed, err)
		}
		return err
	}
}

func decodeResponse(body io.Reader, out any) error {
	if out == nil {
		b, err := io.ReadAll(io.LimitReader(body, 512))
		if err != nil {
			return err
		}
		if reply := strings.TrimSpace(string(b)); reply != "" && reply != "Ok." {
			return errors.New("qbittorrent: unexpected command response")
		}
		return nil
	}
	if o, ok := out.(*string); ok {
		b, err := io.ReadAll(io.LimitReader(body, 4097))
		if err != nil {
			return err
		}
		*o = strings.TrimSpace(string(b))
		if len(b) > 4096 || strings.HasPrefix(*o, "<") {
			return errors.New("qbittorrent: unexpected response (check QBIT_URL and reverse proxy)")
		}
		return nil
	}
	dec := json.NewDecoder(body)
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("qbittorrent: invalid response: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("qbittorrent: unexpected data after response")
	}
	return nil
}

var versionPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+[a-zA-Z0-9.+_-]*$`)

// Version returns the application version.
func (c *Client) Version(ctx context.Context) (string, error) {
	var v string
	err := c.do(ctx, http.MethodGet, "/api/v2/app/version", nil, nil, "", &v)
	if err == nil && !versionPattern.MatchString(v) {
		return "", errors.New("qbittorrent: invalid app/version response")
	}
	return v, err
}

// Torrent is a subset of /torrents/info.
type Torrent struct {
	Hash         string  `json:"hash"`
	Name         string  `json:"name"`
	State        string  `json:"state"`
	Progress     float64 `json:"progress"`
	Size         int64   `json:"size"`
	DLSpeed      int64   `json:"dlspeed"`
	Category     string  `json:"category"`
	SavePath     string  `json:"save_path"`
	ContentPath  string  `json:"content_path"`
	DownloadPath string  `json:"download_path"` // incomplete-files folder, when qBittorrent uses one
	SeqDL        bool    `json:"seq_dl"`
	AddedOn      int64   `json:"added_on"`
}

// Stopped covers both the 4.x and 5.x names.
func (t Torrent) Stopped() bool {
	switch t.State {
	case "pausedDL", "pausedUP", "stoppedDL", "stoppedUP":
		return true
	}
	return false
}

// StorageError identifies local failures that a replacement cannot fix.
func (t Torrent) StorageError() error {
	switch t.State {
	case "error":
		return errors.New("qBittorrent reports a torrent error. Check disk space and permissions. roarr retries interrupted downloads every minute.")
	case "missingFiles":
		return errors.New("qBittorrent cannot find the downloaded files. Check the download folder.")
	}
	return nil
}

// Torrents returns torrents by hash (lowercase or uppercase accepted).
func (c *Client) Torrents(ctx context.Context, hashes ...string) ([]Torrent, error) {
	form := url.Values{}
	var hs []string
	if len(hashes) > 0 {
		hs = make([]string, len(hashes))
		for i, h := range hashes {
			if strings.Contains(h, "|") || strings.TrimSpace(h) == "" {
				return nil, errors.New("qbittorrent: invalid torrent hash")
			}
			hs[i] = strings.ToLower(h)
		}
		form.Set("hashes", strings.Join(hs, "|"))
	}
	return c.torrents(ctx, form, hs)
}

// Errored limits recovery polls to errors and missing files.
func (c *Client) Errored(ctx context.Context) ([]Torrent, error) {
	return c.torrents(ctx, url.Values{"filter": {"errored"}}, nil)
}

func (c *Client) torrents(ctx context.Context, form url.Values, hs []string) ([]Torrent, error) {
	var out []Torrent
	err := c.do(ctx, http.MethodGet, "/api/v2/torrents/info", form, nil, "", &out)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("qbittorrent: torrents/info expected a list")
	}
	// 4.1.0 ignores the hashes parameter and sends every torrent.
	matched := out[:0]
	for _, t := range out {
		if t.Hash == "" {
			return nil, errors.New("qbittorrent: torrents/info returned an unexpected hash")
		}
		if len(hs) == 0 || slices.Contains(hs, strings.ToLower(t.Hash)) {
			matched = append(matched, t)
		}
	}
	return matched, nil
}

// File is one file inside a torrent.
type File struct {
	Index    int     `json:"index"`
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	Progress float64 `json:"progress"`
	Priority int     `json:"priority"`
}

// Files lists a torrent's files.
func (c *Client) Files(ctx context.Context, hash string) ([]File, error) {
	var rows []struct {
		File
		ID *int `json:"index"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v2/torrents/files", url.Values{"hash": {strings.ToLower(hash)}}, nil, "", &rows)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New("qbittorrent: torrents/files expected a list")
	}
	out := make([]File, len(rows))
	seen := make(map[int]bool, len(rows))
	for i, row := range rows {
		out[i] = row.File
		// Older versions omit index; it equals the position.
		out[i].Index = i
		if row.ID != nil {
			out[i].Index = *row.ID
		}
		if out[i].Index < 0 || seen[out[i].Index] || row.Name == "" {
			return nil, errors.New("qbittorrent: invalid torrents/files entry")
		}
		seen[out[i].Index] = true
	}
	return out, nil
}

// SetFilePriority sets priority for file indexes.
func (c *Client) SetFilePriority(ctx context.Context, hash string, ids []int, prio int) error {
	if len(ids) == 0 {
		return nil
	}
	switch prio {
	case PrioSkip, PrioNormal, PrioHigh, PrioMax:
	default:
		return errors.New("qbittorrent: invalid file priority")
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		if id < 0 {
			return errors.New("qbittorrent: invalid file index")
		}
		parts[i] = strconv.Itoa(id)
	}
	if len(parts) > 1 {
		// Before Web API 2.2, "1|2" silently targets file zero.
		c.mu.Lock()
		v := c.apiVersion
		c.mu.Unlock()
		if v == "" {
			if err := c.do(ctx, http.MethodGet, "/api/v2/app/webapiVersion", nil, nil, "", &v); err != nil {
				return err
			}
			if !versionPattern.MatchString(v) && !versionPattern.MatchString(v+".0") {
				return errors.New("qbittorrent: invalid Web API version")
			}
			c.mu.Lock()
			c.apiVersion = v
			c.mu.Unlock()
		}
		if strings.HasPrefix(v+".", "2.0.") || strings.HasPrefix(v+".", "2.1.") {
			for _, id := range ids {
				if err := c.SetFilePriority(ctx, hash, []int{id}, prio); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return c.do(ctx, http.MethodPost, "/api/v2/torrents/filePrio", url.Values{"hash": {strings.ToLower(hash)}, "id": {strings.Join(parts, "|")}, "priority": {strconv.Itoa(prio)}}, nil, "", nil)
}

// SetSequential turns sequential download on or off (the API only toggles,
// so current state is read first).
func (c *Client) SetSequential(ctx context.Context, hash string, on bool) error {
	ts, err := c.Torrents(ctx, hash)
	if err != nil {
		return err
	}
	if len(ts) == 0 {
		return errors.New("qbittorrent: torrent missing while setting sequential mode")
	}
	if ts[0].SeqDL == on {
		return nil
	}
	return c.do(ctx, http.MethodPost, "/api/v2/torrents/toggleSequentialDownload", url.Values{"hashes": {strings.ToLower(hash)}}, nil, "", nil)
}

// Add adds a torrent by URL/magnet or raw .torrent bytes.
type Add struct {
	URL      string
	Torrent  []byte
	Category string
	SavePath string
	Paused   bool
}

// ErrRejected means the add was explicitly refused. A duplicate may already exist.
var ErrRejected = errors.New("qBittorrent refused the torrent (invalid, unreachable link, or already added)")

// ErrAddUnconfirmed means an add reached the wire but its outcome is unknown.
var ErrAddUnconfirmed = errors.New("could not confirm the add to qBittorrent")

// SetCategory moves torrents into a category (created on the fly by add, but
// not by this call, so create it first when needed).
func (c *Client) SetCategory(ctx context.Context, hash, category string) error {
	return c.do(ctx, http.MethodPost, "/api/v2/torrents/setCategory", url.Values{"hashes": {strings.ToLower(hash)}, "category": {category}}, nil, "", nil)
}

// AddTorrent adds a torrent. qBittorrent answers 200 "Fails." for a torrent
// it did not accept, which is reported as ErrRejected.
func (c *Client) AddTorrent(ctx context.Context, a Add) error {
	_, err := c.AddWithID(ctx, a)
	return err
}

// AddWithID returns the server's torrent ID when available (WebUI 5.2+).
func (c *Client) AddWithID(ctx context.Context, a Add) (string, error) {
	if (a.URL == "") == (len(a.Torrent) == 0) || strings.ContainsAny(a.URL, "\r\n") {
		return "", errors.New("qbittorrent: expected one torrent")
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if a.URL != "" {
		_ = w.WriteField("urls", a.URL)
	}
	if len(a.Torrent) > 0 {
		fw, _ := w.CreateFormFile("torrents", "release.torrent")
		_, _ = fw.Write(a.Torrent)
	}
	if a.Category != "" {
		_ = w.WriteField("category", a.Category)
	}
	if a.SavePath != "" {
		_ = w.WriteField("savepath", a.SavePath)
	}
	// Set both generations explicitly so the WebUI's default cannot
	// leave an ordinary grab stopped.
	_ = w.WriteField("paused", strconv.FormatBool(a.Paused))
	_ = w.WriteField("stopped", strconv.FormatBool(a.Paused))
	_ = w.Close()
	var reply string
	if err := c.do(ctx, http.MethodPost, "/api/v2/torrents/add", nil, buf.Bytes(), w.FormDataContentType(), &reply); err != nil {
		return "", err
	}
	if strings.EqualFold(reply, "Fails.") {
		return "", ErrRejected
	}
	if reply == "Ok." {
		return "", nil
	}
	var result struct {
		IDs     []string `json:"added_torrent_ids"`
		Pending int      `json:"pending_count"`
		Failed  int      `json:"failure_count"`
	}
	if json.Unmarshal([]byte(reply), &result) == nil {
		if len(result.IDs) == 1 && len(result.IDs[0]) == 40 {
			if _, err := hex.DecodeString(result.IDs[0]); err == nil {
				return strings.ToLower(result.IDs[0]), nil
			}
		}
		if len(result.IDs) == 0 && result.Pending == 1 {
			return "", nil
		}
		if len(result.IDs) == 0 && result.Failed == 1 {
			return "", ErrRejected
		}
	}
	return "", fmt.Errorf("%w: unexpected torrents/add response", ErrAddUnconfirmed)
}

// DefaultSavePath is where qBittorrent saves torrents added without a
// save path.
func (c *Client) DefaultSavePath(ctx context.Context) (string, error) {
	var out string
	err := c.do(ctx, http.MethodGet, "/api/v2/app/defaultSavePath", nil, nil, "", &out)
	if err == nil && out == "" {
		return "", errors.New("qbittorrent: empty default save path")
	}
	return out, err
}

// IsSingleHash excludes empty and bulk selectors in the WebUI API.
func IsSingleHash(h string) bool {
	return h != "" && strings.TrimSpace(h) == h && !strings.EqualFold(h, "all") && !strings.Contains(h, "|")
}

// Start resumes the specified torrents (qBittorrent 5 renamed resume -> start).
func (c *Client) Start(ctx context.Context, hashes ...string) error {
	for _, h := range hashes {
		if !IsSingleHash(h) {
			return errors.New("torrents/start: invalid single torrent identifier")
		}
	}
	form := url.Values{"hashes": {strings.ToLower(strings.Join(hashes, "|"))}}
	return c.do(ctx, http.MethodPost, "/api/v2/torrents/start", form, nil, "", nil)
}

// Delete removes a torrent, and its downloaded files when deleteFiles is set.
// An unknown hash is not an error: qBittorrent ignores it.
func (c *Client) Delete(ctx context.Context, hash string, deleteFiles bool) error {
	return c.do(ctx, http.MethodPost, "/api/v2/torrents/delete", url.Values{"hashes": {strings.ToLower(hash)}, "deleteFiles": {strconv.FormatBool(deleteFiles)}}, nil, "", nil)
}
