package server

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
	for _, k := range []string{"SONARR_URL", "SONARR_API_KEY", "RADARR_URL", "RADARR_API_KEY", "PROWLARR_URL", "PROWLARR_API_KEY", "SEERR_URL", "JELLYFIN_URL", "QBIT_URL", "QBIT_PASSWORD", "AUTH_MODE", "AUTH_PASSWORD", "IMPORT_MODE", "TRANSCODE"} {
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
		s.Sonarr = s.Radarr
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

func TestColdSeriesSearch(t *testing.T) {
	indexers := make(chan struct{})
	var metadata, extra, lists, queries atomic.Int32
	roarr := newSearchServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series/7":
			metadata.Add(1)
			io.WriteString(w, `{"id":7,"title":"The Expanse","tvdbId":280619,"runtime":45}`)
		case "/api/v3/episode":
			metadata.Add(1)
			// The indexer list is independent of Sonarr's episode IDs.
			select {
			case <-indexers:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `[{"id":91,"seasonNumber":2,"episodeNumber":1}]`)
		case "/api/v3/episodefile", "/api/v3/queue":
			extra.Add(1)
			io.WriteString(w, `[]`)
		case "/api/v1/indexer":
			if lists.Add(1) == 1 {
				close(indexers)
			}
			io.WriteString(w, `[{"id":1,"enable":true,"name":"fast","capabilities":{"tvSearchParams":["tvdbId"]}}]`)
		case "/api/v1/search":
			queries.Add(1)
			switch q := r.URL.Query().Get("query"); q {
			case "{TvdbId:280619}{Season:02}{Episode:01}":
				io.WriteString(w, `[{"title":"The.Expanse.S02E01.1080p.WEB-DL.H264-GRP","tvdbId":280619,"seeders":10,"size":1073741824,"protocol":"torrent","infoHash":"abc","downloadUrl":"https://fixture.invalid/episode"}]`)
			case "{TvdbId:280619}{Season:02}":
				io.WriteString(w, "[]")
			default:
				t.Errorf("unexpected query %q", q)
			}
		default:
			io.WriteString(w, "[]")
		}
	})
	for i := range 2 {
		res, err := roarr.Client().Get(roarr.URL + "/api/search?kind=tv&id=7&episodes=91")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || !strings.Contains(string(body), `"rejected":false`) || !strings.Contains(string(body), `"covers":[91]`) || !strings.Contains(string(body), `"type":"done"`) || strings.Count(string(body), `"cached":true`) != 2*i {
			t.Fatalf("search %d: %s, %v", i, body, err)
		}
	}
	if metadata.Load() != 2 || extra.Load() != 0 || lists.Load() != 1 || queries.Load() != 2 {
		t.Fatalf("metadata=%d queue/files=%d lists=%d searches=%d", metadata.Load(), extra.Load(), lists.Load(), queries.Load())
	}
}

func TestSearchReportsColdIndexerFailureOnce(t *testing.T) {
	var lists atomic.Int32
	statusStarted, statusCanceled := make(chan struct{}), make(chan struct{})
	roarr := newSearchServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie/lookup":
			io.WriteString(w, `[{"title":"The Matrix","tmdbId":603}]`)
		case "/api/v1/indexer":
			lists.Add(1)
			select {
			case <-statusStarted:
			case <-t.Context().Done():
				return
			}
			http.Error(w, "catalog unavailable", http.StatusServiceUnavailable)
		case "/api/v1/indexerstatus":
			close(statusStarted)
			select {
			case <-r.Context().Done():
				close(statusCanceled)
			case <-t.Context().Done():
			}
		default:
			io.WriteString(w, "[]")
		}
	})
	res, err := roarr.Client().Get(roarr.URL + "/api/search?kind=movie&tmdb=603")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || !strings.Contains(string(body), "prowlarr: HTTP 503: catalog unavailable") || lists.Load() != 1 {
		t.Fatalf("%d indexer reads, response %s, %v", lists.Load(), body, err)
	}
	select {
	case <-statusCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("failed indexer list left the status request running")
	}
}

func TestSearchUsesCurrentProwlarrAfterMetadataLookup(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie/lookup":
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `[{"title":"The Matrix","tmdbId":603}]`)
		case "/api/v1/indexer":
			if r.Header.Get("X-Api-Key") == "old" {
				close(started)
				<-r.Context().Done()
				return
			}
			io.WriteString(w, `[{"id":1,"name":"new","enable":true}]`)
		default:
			io.WriteString(w, "[]")
		}
	}))
	defer upstream.Close()
	a, roarr := startLiveTestServer(t, func(s *config.Settings) {
		s.AuthMode = "none"
		s.Prowlarr = config.Service{URL: upstream.URL, APIKey: "old"}
		s.Radarr, s.Sonarr = s.Prowlarr, s.Prowlarr
	})
	defer a.C().Search.Close()
	roarr.Client().Timeout = 3 * time.Second
	res, err := roarr.Client().Get(roarr.URL + "/api/search?kind=movie&tmdb=603")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("cold indexer lookup did not start")
	}
	_, err = a.Settings.Update(func(s *config.Settings) { s.Prowlarr.APIKey = "new" })
	close(resume)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil || !strings.Contains(string(body), `"name":"new"`) || !strings.Contains(string(body), `"type":"done"`) {
		t.Fatalf("stream after Prowlarr change: %s, %v", body, err)
	}
}
