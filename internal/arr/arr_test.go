package arr

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestMoviesWithPreviewRequiresCompleteList(t *testing.T) {
	const pair = `[{"id":1},{"id":2}`
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	z.Write([]byte(pair + `,{"id":3}]`))
	z.Close()
	for _, tc := range []struct {
		name, body string
		want       int // -1 for invalid responses
	}{
		{"empty", "[]", 0},
		{"short", `[{"id":1}]`, 1},
		{"exact", pair + " ]\n", 2},
		{"long", pair + `,{"id":3}]`, 3},
		{"null", "null", -1},
		{"object", "{}", -1},
		{"missing end", pair + `,{"id":3}`, -1},
		{"bad field", pair + `,{"id":"bad"}]`, -1},
		{"extra value", pair + "] []", -1},
		{"short body", pair + `,{"id":3}]`, -1},
		{"truncated gzip", compressed.String()[:compressed.Len()-1], -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 || r.URL.Path != "/api/v3/movie" || r.Header.Get("X-Api-Key") != "k" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				switch tc.name {
				case "truncated gzip":
					w.Header().Set("Content-Encoding", "gzip")
				case "short body":
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+1))
				}
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			var previews int
			movies, err := NewRadarr(srv.URL, "k").MoviesWithPreview(t.Context(), 2, func(rows []Movie) {
				previews++
				if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 2 {
					t.Errorf("unexpected preview: %+v", rows)
				}
			})
			if tc.want < 0 {
				if err == nil || movies != nil {
					t.Fatalf("accepted %d movies from an invalid response: %v", len(movies), err)
				}
				return
			}
			if err != nil || movies == nil || len(movies) != tc.want {
				t.Fatalf("got %d movies, error %v", len(movies), err)
			}
			if previews > 1 || (previews == 1) != (tc.want > 2) {
				t.Errorf("got %d previews for %d movies", previews, len(movies))
			}
		})
	}
}

func TestMapRemotePath(t *testing.T) {
	ms := []RemotePathMapping{
		{Host: "qbittorrent", RemotePath: "/downloads/", LocalPath: "/data/torrents/"},
		{Host: "qbittorrent", RemotePath: "/downloads/tv", LocalPath: "/tv-dl"},
		{Host: "other", RemotePath: "/downloads/", LocalPath: "/wrong/"},
		{Host: "qbittorrent", RemotePath: `D:\Torrents\`, LocalPath: "/mnt/t/"},
	}
	cases := []struct{ host, in, want string }{
		{"qbittorrent", "/downloads/movies/X", "/data/torrents/movies/X"},
		{"qbittorrent", "/downloads/tv/Show S01", "/tv-dl/Show S01"},
		{"qbittorrent", "/downloadsx/a", "/downloadsx/a"},
		{"other", "/downloads/a", "/wrong/a"},
		{"unknown", "/downloads/tv/a", "/tv-dl/a"},
		{"qbittorrent", `d:\torrents\Show S01`, "/mnt/t/Show S01"}, // drive letters ignore case
	}
	for _, c := range cases {
		if got := MapRemotePath(ms, c.host, c.in); got != c.want {
			t.Errorf("MapRemotePath(%q, %q) = %q, want %q", c.host, c.in, got, c.want)
		}
	}
}

func TestMatchCached(t *testing.T) {
	rs := []CachedRelease{
		{GUID: "g1", Title: "Show.S01E01.1080p.WEB-DL", Size: 1000},
		{GUID: "g2", Title: "Show.S01E01.720p", InfoHash: "ABCDEF", Size: 500},
		{GUID: "g3", Title: "Show S01E01 2160p", Size: 9000},
	}
	cases := []struct {
		guid, hash, title string
		size              int64
		want              string
	}{
		{"g3", "", "", 0, "g3"},
		{"x", "abcdef", "", 0, "g2"},
		{"x", "", "show s01e01 1080p web dl", 1010, "g1"},
		{"x", "", "Show.S01E01.2160p", 5000, ""}, // size too far off
	}
	for _, c := range cases {
		got, ok := MatchCached(rs, c.guid, c.hash, c.title, c.size)
		if (c.want == "") == ok || ok && got.GUID != c.want {
			t.Errorf("MatchCached(%q,%q,%q) = %q,%v want %q", c.guid, c.hash, c.title, got.GUID, ok, c.want)
		}
	}
}

func TestQueueReadsPastFiveThousand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 || page > 21 || r.URL.Query().Get("pageSize") != "250" {
			t.Errorf("unexpected page %s", r.URL)
			http.Error(w, "bad page", 400)
			return
		}
		var rows []map[string]int
		for i := (page-1)*250 + 1; i <= min(5001, page*250); i++ {
			rows = append(rows, map[string]int{"id": i})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"totalRecords": 5001, "records": rows})
	}))
	defer srv.Close()
	rows, err := NewSonarr(srv.URL, "k").Queue(t.Context(), "")
	if err != nil || len(rows) != 5001 || rows[5000].ID != 5001 {
		t.Fatalf("read %d of 5001 queue records, err = %v", len(rows), err)
	}
}

func TestQueueRejectsIncompletePages(t *testing.T) {
	for name, pages := range map[string][]string{
		"no total":       {`{"records":[]}`},
		"no records":     {`{"totalRecords":0}`},
		"early end":      {`{"totalRecords":1,"records":[]}`},
		"excess records": {`{"totalRecords":0,"records":[{"id":1}]}`},
		"endless pages":  {`{"totalRecords":101,"records":[{"id":1}]}`},
		"repeated page":  {`{"page":1,"totalRecords":2,"records":[{"id":1}]}`},
		// Removing row 1 shifts row 3 onto the page we already read.
		"shrinking queue": {
			`{"page":1,"totalRecords":4,"records":[{"id":1},{"id":2}]}`,
			`{"page":2,"totalRecords":3,"records":[{"id":4}]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				w.Write([]byte(pages[min(page, len(pages))-1]))
			}))
			defer srv.Close()
			if rows, err := NewRadarr(srv.URL, "k").Queue(t.Context(), ""); err == nil {
				t.Fatalf("confirmed incomplete queue with %d rows", len(rows))
			}
		})
	}
}

func TestRemoveQueueDownloadStaleRow(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == "GET" {
			w.Write([]byte(`{"totalRecords":3,"records":[{"id":2,"downloadId":"other"},{"id":3,"downloadId":"PACK"},{"id":4,"downloadId":"pack"}]}`))
			return
		}
		if r.URL.Query().Get("removeFromClient") != "true" || r.URL.Query().Get("blocklist") != "true" {
			t.Errorf("pack removal %s", r.URL)
		}
		if r.URL.Path == "/api/v3/queue/1" {
			http.NotFound(w, r)
		}
	}))
	err := NewRadarr(srv.URL, "k").RemoveQueueDownload(t.Context(), "pack", []int{1, 2}, true)
	srv.Close()
	want := []string{"DELETE /api/v3/queue/1", "GET /api/v3/queue", "DELETE /api/v3/queue/3"}
	if err != nil || !slices.Equal(calls, want) {
		t.Fatalf("calls %v, err %v", calls, err)
	}
}

func TestEmptyResponsesAndMissingTitles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/series":
			w.WriteHeader(http.StatusOK)
		case "GET /api/v3/series/lookup":
			w.Write([]byte(`[null]`))
		case "GET /api/v3/movie/lookup/tmdb", "GET /api/v3/series/9":
			w.Write([]byte("null"))
		case "PUT /api/v3/episode/monitor":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	s := NewSonarr(srv.URL, "k")
	ctx := t.Context()
	if _, err := s.AllSeries(ctx); err == nil {
		t.Error("treated a missing body as an empty library")
	}
	if err := s.MonitorEpisodes(ctx, []int{2}, true); err != nil {
		t.Error(err)
	}
	t.Run("series", func(t *testing.T) {
		if _, err := s.Add(ctx, AddSeries{TvdbID: 9}); err == nil {
			t.Error("added null series")
		}
	})
	t.Run("movie", func(t *testing.T) {
		if _, err := NewRadarr(srv.URL, "k").AddMovie(ctx, 1, 2, "/movies"); err == nil {
			t.Error("added null movie")
		}
	})
	t.Run("monitor", func(t *testing.T) {
		if err := s.MonitorSelection(ctx, 9, []int{2}, []Episode{{ID: 2, SeasonNumber: 1}}); err == nil {
			t.Error("updated null series")
		}
	})
}

func TestPushDecisionPreservesDelayAndRejectionDetails(t *testing.T) {
	decisions, err := decodeDecisions(json.RawMessage(`{
		"temporarilyRejected":true, "downloadAllowed":true,
		"rejections":["one", {"message":"two","reason":"fallback"}, {"reason":"three"}]
	}`))
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions=%+v err=%v", decisions, err)
	}
	d := decisions[0]
	if d.Approved || d.Rejected || !d.TemporarilyRejected || !d.DownloadAllowed || !slices.Equal(d.Rejections, []string{"one", "two", "three"}) {
		t.Fatalf("lost decision fields: %+v", d)
	}
	decisions, err = decodeDecisions(json.RawMessage(`[{"approved":true},{"rejected":true}]`))
	if err != nil || len(decisions) != 2 || !decisions[0].Approved || !decisions[1].Rejected {
		t.Fatalf("decisions=%+v err=%v", decisions, err)
	}
}

func TestArtworkUsesTheFirstMatchingCover(t *testing.T) {
	imgs := []Image{
		{CoverType: "fanart", URL: "local"},
		{CoverType: "poster", URL: "poster", RemoteURL: "https://image.tmdb.org/t/p/original/a.jpg"},
		{CoverType: "fanart", RemoteURL: "other"},
	}
	if got := Poster(imgs); got != "https://image.tmdb.org/t/p/w342/a.jpg" {
		t.Errorf("poster %q", got)
	}
	if got := Fanart(imgs); got != "local" {
		t.Errorf("fanart %q", got)
	}
	imgs[0].RemoteURL = imgs[1].RemoteURL
	if got := Fanart(imgs); got != "https://image.tmdb.org/t/p/w1280/a.jpg" {
		t.Errorf("fanart %q", got)
	}
}
