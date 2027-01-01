package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
)

type liveMessage struct {
	Type       string            `json:"type"`
	Items      []json.RawMessage `json:"items"`
	Errors     map[string]string `json:"errors"`
	Enabled    *bool             `json:"enabled"`
	ImportMode string            `json:"importMode"`
	Pending    json.RawMessage   `json:"pending"`
}

func newLiveTestServer(t *testing.T) (*app.App, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	a, roarr := startLiveTestServer(t, func(s *config.Settings) {
		s.Import = config.Import{Mode: "native", TVRoot: filepath.Join(dir, "tv"), MovieRoot: filepath.Join(dir, "movies")}
	})
	a.Library.Load(t.Context())
	return a, roarr
}

func startLiveTestServer(t *testing.T, configure func(*config.Settings)) (*app.App, *httptest.Server) {
	t.Helper()
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "SONARR_API_KEY", "RADARR_API_KEY", "PROWLARR_URL", "SEERR_URL", "JELLYFIN_URL", "QBIT_URL", "QBIT_PASSWORD", "AUTH_MODE", "AUTH_PASSWORD", "IMPORT_MODE", "TRANSCODE"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(configure); err != nil {
		t.Fatal(err)
	}
	a := app.New(t.Context(), store, filepath.Join(dir, "config"))

	s, err := New(a, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	roarr := httptest.NewServer(s.Handler())
	t.Cleanup(roarr.Close)
	return a, roarr
}

func TestLiveCompression(t *testing.T) {
	a, roarr := newLiveTestServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for id := 1; id <= 20; id++ {
		if err := a.Native.Store().PutTitle(importer.Title{Kind: media.Movie, Title: "The Movie", TmdbID: id}); err != nil {
			t.Fatal(err)
		}
	}
	a.Library.Load(ctx)

	snapshot := func(mode websocket.CompressionMode) ([]byte, string) {
		t.Helper()
		conn, resp, err := websocket.Dial(ctx, roarr.URL+"/api/live", &websocket.DialOptions{
			CompressionMode: mode,
			HTTPHeader:      http.Header{"Origin": {roarr.URL}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		typ, b, err := conn.Read(ctx)
		if err != nil || typ != websocket.MessageText {
			t.Fatalf("read snapshot: type %v, error %v", typ, err)
		}
		return b, resp.Header.Get("Sec-WebSocket-Extensions")
	}
	plain, ext := snapshot(websocket.CompressionDisabled)
	if ext != "" {
		t.Fatalf("unexpected extension without an offer: %q", ext)
	}
	got, ext := snapshot(websocket.CompressionContextTakeover)
	for _, want := range []string{"permessage-deflate", "server_no_context_takeover", "client_no_context_takeover"} {
		if !strings.Contains(ext, want) {
			t.Fatalf("negotiated %q, want %s", ext, want)
		}
	}
	if len(plain) < 1024 || !bytes.Equal(got, plain) {
		t.Fatalf("want identical large snapshots, got %d and %d bytes", len(plain), len(got))
	}
}

func TestLiveRejectsCrossOrigin(t *testing.T) {
	_, roarr := newLiveTestServer(t)
	conn, resp, err := websocket.Dial(t.Context(), roarr.URL+"/api/live", &websocket.DialOptions{
		CompressionMode: websocket.CompressionContextTakeover,
		HTTPHeader:      http.Header{"Origin": {"https://other.example"}},
	})
	if err == nil {
		conn.CloseNow()
		t.Fatal("accepted a cross-origin connection")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("want 403 for cross-origin request, got %v", err)
	}
}

// The live socket opens with a snapshot and the activity, verify, status and
// requests feeds, then sends a patch for the next load that changes the library.
func TestLiveSnapshotThenPatch(t *testing.T) {
	a, roarr := newLiveTestServer(t)
	ctx := t.Context()
	wsURL := "ws" + strings.TrimPrefix(roarr.URL, "http") + "/api/live"
	dial := func(since string) *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, wsURL+"?since="+url.QueryEscape(since), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	read := func(conn *websocket.Conn, v any) {
		t.Helper()
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := wsjson.Read(rctx, conn, v); err != nil {
			t.Fatal(err)
		}
	}

	conn := dial("")
	var snap librarySnapshot
	read(conn, &snap)
	if snap.Type != "snapshot" || snap.Etag == "" {
		t.Fatalf("first message = %+v, want a snapshot", snap)
	}
	if snap.Items == nil || snap.Errors == nil {
		t.Fatalf("snapshot arrays are null: items %v errors %v", snap.Items, snap.Errors)
	}

	seen := map[string]bool{}
	for len(seen) < 4 {
		var m liveMessage
		read(conn, &m)
		switch m.Type {
		case "activity":
			if m.Items == nil || m.Errors == nil {
				t.Fatal("activity requires an items array and errors object")
			}
		case "verify":
			if m.Items == nil {
				t.Fatal("verify requires an items array")
			}
			if m.Enabled == nil || *m.Enabled != a.Verify.Enabled() {
				t.Fatalf("verify enabled flag missing or incorrect, want %t", a.Verify.Enabled())
			}
		case "status":
			if m.ImportMode != "native" {
				t.Fatalf("status importMode = %q, want native", m.ImportMode)
			}
		case "requests":
			// Seerr is not configured, so Requests stays hidden.
			if string(m.Pending) != "null" {
				t.Fatalf("requests pending = %q without Seerr, want null", string(m.Pending))
			}
		default:
			continue
		}
		seen[m.Type] = true
	}

	show := importer.Title{Kind: media.TV, Title: "The Show", Year: 2021, TmdbID: 7, TvdbID: 70, MetaAt: time.Now().UTC().Format(time.RFC3339)}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	a.Library.Load(ctx)

	for i := 0; i < 5; i++ {
		var p libraryPatch
		read(conn, &p)
		if p.Type != "patch" || p.From != snap.Etag {
			continue
		}
		if p.Etag == p.From || len(p.Upsert) != 1 || p.Upsert[0].Key != "tv:7" {
			continue
		}
		if p.Remove == nil || p.Errors == nil {
			t.Fatalf("patch arrays are null: remove %v errors %v", p.Remove, p.Errors)
		}
		conn.CloseNow()
		// Reconnect with the last saved etag, as if the patch never arrived.
		var replay libraryPatch
		read(dial(snap.Etag), &replay)
		if !reflect.DeepEqual(replay, p) {
			t.Fatalf("reconnect got %+v, want %+v", replay, p)
		}
		var current libraryCurrent
		read(dial(p.Etag), &current)
		if current.Type != "current" || current.Etag != p.Etag {
			t.Fatalf("current etag got %+v", current)
		}
		for _, since := range []string{"", "older"} {
			var full librarySnapshot
			read(dial(since), &full)
			if full.Type != "snapshot" || full.Etag != p.Etag || !reflect.DeepEqual(full.Items, p.Upsert) {
				t.Fatalf("since %q got %+v, want full snapshot", since, full)
			}
		}
		return
	}
	t.Fatal("no patch for the new show")
}

func TestLiveLibraryStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	load := make(chan struct{})
	late := make(chan struct{})
	var version atomic.Int32
	const count = 400
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/movie") {
			select {
			case <-late:
				fmt.Fprint(w, `[{"id":1,"title":"A Movie"}]`)
			case <-ctx.Done():
			}
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/series") {
			fmt.Fprint(w, `{"records":[]}`)
			return
		}
		select {
		case <-load:
		case <-ctx.Done():
			return
		}
		shows := make([]arr.Series, count)
		for i := range shows {
			shows[i] = arr.Series{ID: count - i, Title: fmt.Sprintf("Show %03d", count-i)}
		}
		switch version.Load() {
		case 1:
			shows[0].Monitored = true
		case 2:
			shows[0].Monitored = true
			shows[1].Monitored = true
		case 3:
			shows = shows[:count-1]
			for i := range 300 {
				shows[i].Monitored = true
			}
		}
		json.NewEncoder(w).Encode(shows)
	}))
	t.Cleanup(upstream.Close)
	a, roarr := startLiveTestServer(t, func(s *config.Settings) {
		s.Sonarr = config.Service{URL: upstream.URL, APIKey: "key"}
		s.Radarr = config.Service{URL: upstream.URL, APIKey: "key"}
	})
	read := func(c *websocket.Conn, v any) {
		t.Helper()
		if err := wsjson.Read(ctx, c, v); err != nil {
			t.Fatal(err)
		}
	}
	dial := func(query string) *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, roarr.URL+"/api/live"+query, &websocket.DialOptions{CompressionMode: websocket.CompressionContextTakeover})
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadLimit(1 << 20)
		t.Cleanup(func() { c.CloseNow() })
		if query != "" {
			var first struct {
				Type    string
				Library map[string]string
			}
			read(c, &first)
			if first.Type != "status" || first.Library["tv"] != "sonarr" {
				t.Fatalf("want status before any actionable title, got %+v", first)
			}
		}
		return c
	}
	next := func(c *websocket.Conn) libraryBatch {
		t.Helper()
		for {
			var b libraryBatch
			read(c, &b)
			if b.Type == "status" || b.Type == "activity" || b.Type == "verify" || b.Type == "requests" {
				continue
			}
			return b
		}
	}
	stream := func(c *websocket.Conn) libraryBatch {
		t.Helper()
		var items []app.LibraryItem
		for {
			b := next(c)
			if b.Type != "batch" || b.Offset != len(items) || len(b.Items) == 0 {
				t.Fatalf("unexpected %s at %d, got offset %d and %d titles", b.Type, len(items), b.Offset, len(b.Items))
			}
			items = append(items, b.Items...)
			if b.Etag != "" {
				if b.Offset == 0 || b.Errors == nil {
					t.Fatalf("bad final batch at %d, errors %v", b.Offset, b.Errors)
				}
				b.Items = items
				return b
			}
			if b.Errors != nil || b.From != "" || b.Remove != nil {
				t.Fatal("commit metadata arrived before the final batch")
			}
		}
	}

	// Reading the initial status proves registration before the first library load.
	const preview = "?stream=1&preview=1"
	first := dial(preview)
	older := dial("?stream=1")
	cached := dial(preview + "&since=older")
	close(load)
	early := next(first)
	if early.Type != "preview" || len(early.Items) != 64 || early.Etag != "" || early.Errors != nil ||
		early.Items[0].Source == "" || early.Items[0].Key != "tv:400" {
		t.Fatalf("unexpected preview: %s, %d titles, etag %q", early.Type, len(early.Items), early.Etag)
	}
	first.CloseNow()
	c := dial(preview)
	if !reflect.DeepEqual(next(c), early) {
		t.Fatal("reconnect missed the preview while Radarr was still loading")
	}
	close(late)
	cold := stream(c)
	if !reflect.DeepEqual(stream(older), cold) || !reflect.DeepEqual(stream(cached), cold) {
		t.Fatal("a cached or older streaming client received a different shelf")
	}
	var legacy librarySnapshot
	read(dial(""), &legacy)
	if legacy.Type != "snapshot" || len(legacy.Items) != count+1 || legacy.Items[0].Key != "movie:1" ||
		!reflect.DeepEqual(legacy.Items[count], early.Items[0]) ||
		cold.From != "" || cold.Etag != legacy.Etag || !reflect.DeepEqual(cold.Items, legacy.Items) {
		t.Fatal("first patch did not stream the same ordered snapshot as a legacy connection")
	}
	if stale := stream(dial("?stream=1&since=older")); !reflect.DeepEqual(stale, cold) {
		t.Fatal("stale reconnect changed the snapshot")
	}
	var current libraryCurrent
	read(dial("?stream=1&since="+url.QueryEscape(cold.Etag)), &current)
	if current.Type != "current" || current.Etag != cold.Etag {
		t.Fatalf("matching etag got %+v", current)
	}
	version.Store(1)
	a.Library.Load(ctx)
	var p libraryPatch
	for {
		read(c, &p)
		if p.Type == "patch" {
			if p.From != cold.Etag || len(p.Upsert) != 1 || !p.Upsert[0].Monitored {
				t.Fatalf("wrong patch after stream: %+v", p)
			}
			break
		}
	}
	c.CloseNow()
	version.Store(2)
	a.Library.Load(ctx)
	reconnect := "?stream=1&since=" + url.QueryEscape(cold.Etag)
	c = dial(reconnect)
	var replay libraryPatch
	read(c, &replay)
	if replay.Type != "patch" || replay.From != cold.Etag || replay.Etag == p.Etag ||
		len(replay.Upsert) != 2 || replay.Upsert[0].ID != 399 || replay.Upsert[1].ID != 400 ||
		!replay.Upsert[0].Monitored || !replay.Upsert[1].Monitored || replay.Remove == nil || replay.Errors == nil {
		t.Fatalf("missing combined patch after disconnect: %+v", replay)
	}
	version.Store(3)
	a.Library.Load(ctx)
	change := stream(c)
	if change.From != replay.Etag || !reflect.DeepEqual(change.Remove, []string{"tv:1"}) ||
		len(change.Items) != 298 || change.Items[0].ID != 101 || change.Items[297].ID != 398 {
		t.Fatalf("large patch from %q: %d upserts, removed %v", change.From, len(change.Items), change.Remove)
	}
	if stale := stream(dial(reconnect)); stale.From != "" || stale.Etag != change.Etag || len(stale.Items) != count {
		t.Fatal("reconnect across a large change did not get the current snapshot")
	}
}

func TestLibraryDeleteTargetsDisplayedServer(t *testing.T) {
	var deleted, edited atomic.Int32
	radarr := func(tmdb int) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			movie := fmt.Sprintf(`{"id":5,"tmdbId":%d,"hasFile":true,"movieFile":{"id":15}}`, tmdb)
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v3/movie":
				fmt.Fprintf(w, "[%s]", movie)
			case "GET /api/v3/movie/5":
				fmt.Fprint(w, movie)
			case "GET /api/v3/queue":
				fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
			case "PUT /api/v3/movie/editor", "POST /api/v3/command":
				edited.Store(int32(tmdb))
				fmt.Fprint(w, "{}")
			case "DELETE /api/v3/movie/5", "DELETE /api/v3/moviefile/15":
				deleted.Store(int32(tmdb))
				fmt.Fprint(w, "{}")
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	old, next := radarr(101), radarr(202)
	a, roarr := startLiveTestServer(t, func(s *config.Settings) {
		s.AuthMode, s.Radarr.URL, s.Radarr.APIKey = "none", old, "key"
	})
	request := func(method, url, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		r.Header.Set("X-Roarr", "1")
		w := httptest.NewRecorder()
		roarr.Config.Handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, url, w.Code, status, w.Body)
		}
		return w
	}
	detail := func(tmdb int) string {
		t.Helper()
		request("POST", "/api/library/refresh?wait=1", "", 200)
		row, ok := a.Library.Find("movie:5")
		var page app.MovieDetail
		w := request("GET", "/api/movie/5", "", 200)
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if !ok || row.TmdbID != tmdb || page.TmdbID != tmdb || page.Source == "" || row.Source != page.Source {
			t.Fatalf("want TMDB %d on shelf and page, got %+v and %+v", tmdb, row, page)
		}
		return page.Source
	}
	previous := detail(101)
	before, _, _, stop := a.Library.Subscribe()
	stop()
	settings := a.Settings.Get()
	settings.Radarr.URL = next
	b, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	request("PUT", "/api/settings", string(b), 200)
	current := detail(202)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, roarr.URL+"/api/live?since="+url.QueryEscape(before.Etag), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	var snap librarySnapshot
	if err := wsjson.Read(ctx, conn, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Type != "snapshot" || len(snap.Items) != 1 || snap.Items[0].Source != current {
		t.Fatalf("reused movie ID requires a snapshot to clear cached details: %+v", snap)
	}
	request("PATCH", "/api/movie/5", `{"monitored":false,"source":"`+previous+`"}`, 409)
	request("POST", "/api/movie/5/command/search?source="+previous, "{}", 409)
	if edited.Load() != 0 {
		t.Fatalf("stale page sent an action for TMDB %d", edited.Load())
	}
	request("DELETE", "/api/movie/5?deleteFiles=1&source="+previous, "", 409)
	request("DELETE", "/api/movie/5/file?source="+previous, "", 409)
	if deleted.Load() != 0 {
		t.Fatalf("stale page deleted TMDB %d", deleted.Load())
	}
	request("DELETE", "/api/movie/5?deleteFiles=1&source="+current, "", 200)
	if deleted.Load() != 202 {
		t.Fatalf("current page deleted TMDB %d", deleted.Load())
	}
}

func TestRequestsReportsEffectiveAutoFetch(t *testing.T) {
	t.Setenv("SEERR_AUTO_FETCH", "false")
	seerr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[]}`)
	}))
	defer seerr.Close()
	for _, mode := range []string{"native", "arr"} {
		_, roarr := startLiveTestServer(t, func(s *config.Settings) {
			s.Seerr.URL = seerr.URL
			s.Import.Mode, s.Import.Standalone = mode, true
		})
		res, err := http.Get(roarr.URL + "/api/requests")
		if err != nil {
			t.Fatal(err)
		}
		var inbox struct {
			Configured bool
			AutoFetch  *bool
			Items      []app.RequestItem
		}
		err = json.NewDecoder(res.Body).Decode(&inbox)
		res.Body.Close()
		if err != nil || !inbox.Configured || inbox.Items == nil || inbox.AutoFetch == nil || *inbox.AutoFetch != (mode == "native") {
			t.Errorf("%s inbox: %+v, %v", mode, inbox, err)
		}
	}
}
