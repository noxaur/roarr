package server

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
)

type searchListener struct{ conn net.Conn }

func (l *searchListener) Accept() (net.Conn, error) {
	if l.conn == nil {
		return nil, net.ErrClosed
	}
	c := l.conn
	l.conn = nil
	return c, nil
}

func (*searchListener) Close() error   { return nil }
func (*searchListener) Addr() net.Addr { return nil }

func TestSearchStalledReader(t *testing.T) {
	for _, enc := range []string{"identity", "zstd"} {
		t.Run(enc, func(t *testing.T) { testSearchStalledReader(t, enc) })
	}
}

func testSearchStalledReader(t *testing.T, enc string) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		done := make(chan struct{})
		s := &Server{}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(done)
			s.search(w, r)
		})}
		go srv.Serve(&searchListener{server})

		// Read only the headers. The missing kind triggers an immediate SSE
		// error event, whose flush blocks on the unbuffered connection.
		req, _ := http.NewRequest("GET", "http://roarr/api/search", nil)
		req.Header.Set("Accept-Encoding", enc)
		if err := req.Write(client); err != nil {
			t.Fatal(err)
		}
		res, err := http.ReadResponse(bufio.NewReader(client), req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		start := time.Now()
		select {
		case <-done:
			if elapsed := time.Since(start); elapsed != liveWriteTime {
				t.Errorf("blocked event write lasted %v, want %v", elapsed, liveWriteTime)
			}
		case <-time.After(liveWriteTime + time.Second):
			t.Error("search still blocked on a client that stopped reading")
		}
	})
}

type failingSearchFlush struct {
	*httptest.ResponseRecorder
	flushesLeft, sizeAtFailure int
}

func (w *failingSearchFlush) FlushError() error {
	w.flushesLeft--
	if w.flushesLeft == 0 {
		w.sizeAtFailure = w.Body.Len()
		return io.ErrClosedPipe
	}
	return nil
}

func TestSearchStopsWritingAfterFlushError(t *testing.T) {
	for _, n := range []int{1, 2} { // headers, then the first event
		w := &failingSearchFlush{ResponseRecorder: httptest.NewRecorder(), flushesLeft: n}
		r := httptest.NewRequest("GET", "/api/search", nil)
		r.Header.Set("Accept-Encoding", "zstd")
		(&Server{}).search(w, r)
		if w.flushesLeft != 0 || w.Body.Len() != w.sizeAtFailure {
			t.Errorf("flush %d failed at %d bytes, stream ended at %d", n, w.sizeAtFailure, w.Body.Len())
		}
	}
}

func TestSearchEncoding(t *testing.T) {
	s := &Server{}
	h := s.middleware(http.HandlerFunc(s.search))
	zr, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, tc := range []struct{ accept, want string }{
		{"", ""},
		{"identity", ""},
		{"gzip", ""},
		{"gzip, deflate, br", ""},
		{"*", ""},
		{"gzip, zstd;q=0", ""},
		{"ZSTD;\tQ=0.000, *", ""},
		{"gzip, deflate, br, zstd", "zstd"},
		{"ZSTD; q=0.5", "zstd"},
	} {
		r := httptest.NewRequest("GET", "/api/search?kind=opera", nil)
		r.Header.Set("Accept-Encoding", tc.accept)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		header := w.Result().Header
		if w.Code != http.StatusOK || header.Get("Content-Type") != "text/event-stream" {
			t.Errorf("Accept-Encoding %q got %d %q, want an open event stream", tc.accept, w.Code, header.Get("Content-Type"))
			continue
		}
		if header.Get("Content-Encoding") != tc.want || header.Get("Vary") != "Accept-Encoding" {
			t.Errorf("Accept-Encoding %q got headers %v, want %q", tc.accept, header, tc.want)
			continue
		}
		body := w.Body.Bytes()
		if tc.want == "zstd" {
			body, err = zr.DecodeAll(body, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		if want := `data: {"type":"error","error":"unknown kind \"opera\""}` + "\n\n"; string(body) != want {
			t.Errorf("Accept-Encoding %q got %q, want %q", tc.accept, body, want)
		}
	}
}

func newSearchServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "RADARR_API_KEY", "PROWLARR_URL", "PROWLARR_API_KEY", "SEERR_URL", "JELLYFIN_URL", "QBIT_URL", "QBIT_PASSWORD", "AUTH_MODE", "AUTH_PASSWORD", "IMPORT_MODE", "TRANSCODE"} {
		t.Setenv(k, "")
	}
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Radarr = config.Service{URL: upstream.URL, APIKey: "k"}
		s.Prowlarr = s.Radarr
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{app: app.New(t.Context(), store, t.TempDir())}
	roarr := httptest.NewServer(s.middleware(http.HandlerFunc(s.search)))
	t.Cleanup(roarr.Close)
	roarr.Client().Timeout = 3 * time.Second
	return roarr
}

// The search stream must be open before roarr has heard from Radarr, and a
// failed lookup must arrive as the stream's error event.
func TestSearchOpensStreamBeforeUpstreamAnswers(t *testing.T) {
	release := make(chan struct{}, 1)
	defer close(release)
	roarr := newSearchServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/movie/lookup" {
			<-release
		}
		_, _ = io.WriteString(w, "[]")
	})
	res, err := roarr.Client().Get(roarr.URL + "/api/search?kind=movie&tmdb=603")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %q", res.StatusCode, res.Header.Get("Content-Type"))
	}

	release <- struct{}{}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if want := `data: {"type":"error","error":"radarr found nothing for tmdb:603"}` + "\n\n"; !strings.HasSuffix(string(body), want) {
		t.Fatalf("stream body = %q, want it to end with %q", body, want)
	}
}

func TestSearchFlushesCompressedBatchBeforeSlowIndexer(t *testing.T) {
	fast, slow := make(chan struct{}, 1), make(chan struct{}, 1)
	defer close(fast)
	defer close(slow)
	roarr := newSearchServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie/lookup":
			_, _ = io.WriteString(w, `[{"title":"The Matrix","tmdbId":603}]`)
		case "/api/v1/indexer":
			_, _ = io.WriteString(w, `[{"id":1,"enable":true,"name":"fast"},{"id":2,"enable":true,"name":"slow"}]`)
		case "/api/v1/search":
			if r.URL.Query().Get("indexerIds") == "2" {
				<-slow
			} else {
				<-fast
			}
			_, _ = io.WriteString(w, `[{"title":"The.Matrix.1999.1080p.WEB"}]`)
		default:
			_, _ = io.WriteString(w, "[]")
		}
	})
	req, _ := http.NewRequest("GET", roarr.URL+"/api/search?kind=movie&tmdb=603", nil)
	req.Header.Set("Accept-Encoding", "zstd")
	res, err := roarr.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	zr, err := zstd.NewReader(res.Body, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	stream := bufio.NewReader(zr)
	readEvent := func(want string) {
		t.Helper()
		line, err := stream.ReadString('\n')
		if err != nil || !strings.Contains(line, want) {
			t.Fatalf("got %q, %v, want %q before the next indexer answers", line, err, want)
		}
		if end, err := stream.ReadString('\n'); err != nil || end != "\n" {
			t.Fatalf("missing event terminator: %q, %v", end, err)
		}
	}
	readEvent(`"type":"plan"`)
	fast <- struct{}{}
	readEvent(`"title":"The.Matrix.1999.1080p.WEB"`)
	slow <- struct{}{}
	tail, err := io.ReadAll(stream)
	if err != nil || !strings.Contains(string(tail), `"type":"done"`) {
		t.Fatalf("incomplete stream %q, %v", tail, err)
	}
}
