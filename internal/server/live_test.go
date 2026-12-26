package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
)

type liveMessage struct {
	Type       string            `json:"type"`
	Items      json.RawMessage   `json:"items"`
	Errors     map[string]string `json:"errors"`
	Enabled    bool              `json:"enabled"`
	ImportMode string            `json:"importMode"`
	Pending    *int              `json:"pending"`
}

func newLiveTestServer(t *testing.T) (*app.App, *httptest.Server) {
	t.Helper()
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "SONARR_API_KEY", "RADARR_API_KEY", "PROWLARR_URL", "SEERR_URL", "JELLYFIN_URL", "QBIT_URL", "QBIT_PASSWORD", "AUTH_MODE", "AUTH_PASSWORD", "IMPORT_MODE", "TRANSCODE"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Import = config.Import{Mode: "native", TVRoot: filepath.Join(dir, "tv"), MovieRoot: filepath.Join(dir, "movies")}
	}); err != nil {
		t.Fatal(err)
	}
	a := app.New(t.Context(), store, filepath.Join(dir, "config"))
	a.Library.Load(t.Context())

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
			if string(m.Items) == "null" || m.Errors == nil {
				t.Fatalf("activity message has null items or errors: items %s errors %v", m.Items, m.Errors)
			}
			seen[m.Type] = true
		case "verify":
			if string(m.Items) == "null" {
				t.Fatalf("verify message has null items: %s", m.Items)
			}
			seen[m.Type] = true
		case "status":
			if m.ImportMode != "native" {
				t.Fatalf("status importMode = %q, want native", m.ImportMode)
			}
			seen[m.Type] = true
		case "requests":
			// Seerr is not configured, so Requests stays hidden.
			if m.Pending != nil {
				t.Fatalf("requests pending = %d without Seerr, want null", *m.Pending)
			}
			seen[m.Type] = true
		}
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
