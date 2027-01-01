package arr

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
)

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

func TestRemoveQueueDownloadLegacy(t *testing.T) {
	for _, tc := range []struct {
		name                string
		bulk, first, next   int
		requireAll, wantErr bool
	}{
		{"stale ID", 404, 200, 404, true, false},
		{"method unsupported", 405, 200, 200, false, false},
		{"client refused", 405, 500, 0, false, true},
		{"best effort cleanup", 404, 200, 500, false, false},
		{"verification needs every row", 404, 200, 500, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/api/v3/queue" {
					w.Write([]byte(`{"totalRecords":3,"records":[{"id":1,"downloadId":"other"},{"id":2,"downloadId":"PACK"},{"id":3,"downloadId":"pack"}]}`))
					return
				}
				calls = append(calls, r.Method+" "+r.URL.RequestURI())
				switch r.URL.Path {
				case "/api/v3/queue/bulk":
					w.WriteHeader(tc.bulk)
				case "/api/v3/queue/2":
					w.WriteHeader(tc.first)
				case "/api/v3/queue/3":
					if tc.next != 0 {
						w.WriteHeader(tc.next)
					}
				default:
					t.Errorf("unexpected removal %s", r.URL)
				}
			}))
			c := NewRadarr(srv.URL, "k")
			err := c.RemoveQueueDownload(t.Context(), "pack", []int{1, 2, 3}, true, tc.requireAll)
			srv.Close()
			want := []string{
				"DELETE /api/v3/queue/bulk?blocklist=true&removeFromClient=true",
				"DELETE /api/v3/queue/2?blocklist=true&removeFromClient=true",
			}
			if tc.next != 0 {
				want = append(want, "DELETE /api/v3/queue/3?blocklist=false&removeFromClient=false")
			}
			if (err != nil) != tc.wantErr || !slices.Equal(calls, want) {
				t.Fatalf("calls %v, err %v", calls, err)
			}
		})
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
