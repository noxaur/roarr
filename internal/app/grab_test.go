package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
)

// fakeRadarr declines every push unless the movie sits on the bypass profile.
type fakeRadarr struct {
	mu       sync.Mutex
	profile  int
	created  map[string]any
	switches []int
	// alwaysReject declines every push (blocklist, file on disk, ...).
	alwaysReject bool
	grabbed      map[string]any
	// history holds "grabbed" events, oldest first. An approved push adds
	// one unless noHandoff is set (no new event during the poll).
	history    []map[string]any
	noHandoff  bool
	historyErr bool
	// noRestore refuses every profile change except the one to the bypass profile.
	noRestore bool
}

func (f *fakeRadarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v3/movie/5":
		send(map[string]any{"id": 5, "qualityProfileId": f.profile})
	case "PUT /api/v3/movie/editor":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if p, ok := body["qualityProfileId"].(float64); ok {
			if f.noRestore && int(p) != 99 {
				http.Error(w, "database is locked", 500)
				return
			}
			f.profile = int(p)
			f.switches = append(f.switches, int(p))
		}
		send(map[string]any{})
	case "GET /api/v3/indexer":
		send([]any{})
	case "GET /api/v3/rootfolder":
		send([]any{map[string]any{"id": 1, "path": "/movies"}})
	case "GET /api/v3/movie/lookup/tmdb":
		send(map[string]any{"title": "Movie", "tmdbId": 42})
	case "POST /api/v3/movie":
		send(map[string]any{"id": 5, "qualityProfileId": f.profile})
	case "GET /api/v3/qualityprofile":
		ps := []any{map[string]any{"id": 1, "name": "HD-1080p"}}
		if f.created != nil {
			ps = append(ps, map[string]any{"id": 99, "name": arr.BypassProfileName})
		}
		send(ps)
	case "GET /api/v3/qualityprofile/schema":
		w.Write([]byte(`{"id":0,"name":"","upgradeAllowed":false,"cutoff":0,"minFormatScore":0,"cutoffFormatScore":0,
			"language":{"id":1,"name":"English"},
			"items":[{"quality":{"id":1,"name":"SDTV"},"items":[],"allowed":false},
			         {"id":1001,"name":"WEB 1080p","items":[{"quality":{"id":3,"name":"WEBDL-1080p"},"items":[],"allowed":false}],"allowed":false},
			         {"quality":{"id":31,"name":"Remux-2160p"},"items":[],"allowed":false}],
			"formatItems":[{"format":7,"name":"x265","score":-10000}]}`))
	case "POST /api/v3/qualityprofile":
		_ = json.NewDecoder(r.Body).Decode(&f.created)
		send(map[string]any{"id": 99})
	case "POST /api/v3/release/push":
		if f.profile == 99 && !f.alwaysReject {
			var push struct{ Title string }
			_ = json.NewDecoder(r.Body).Decode(&push)
			if !f.noHandoff {
				f.history = append(f.history, map[string]any{"id": 100 + len(f.history), "sourceTitle": push.Title, "eventType": "grabbed", "date": time.Now().UTC()})
			}
			send([]any{map[string]any{"approved": true}})
		} else {
			send([]any{map[string]any{"approved": false, "rejected": true, "rejections": []string{"x265 is not wanted in profile"}}})
		}
	case "GET /api/v3/release":
		if r.URL.Query().Get("movieId") != "5" {
			http.Error(w, "bad query", 400)
			return
		}
		send([]any{
			map[string]any{"guid": "other", "indexerId": 3, "title": "Movie 2024 1080p", "rejected": true},
			map[string]any{"guid": "abc", "indexerId": 4, "title": "Movie 2024 2160p x265", "size": 1000, "rejected": true, "rejections": []string{"Release is blocklisted"}},
		})
	case "POST /api/v3/release":
		_ = json.NewDecoder(r.Body).Decode(&f.grabbed)
		send(f.grabbed)
	case "GET /api/v3/history":
		if f.historyErr {
			http.Error(w, "database is locked", 500)
			return
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
		records := []any{}
		for i := len(f.history) - 1; i >= 0 && len(records) < n; i-- {
			records = append(records, f.history[i])
		}
		send(map[string]any{"records": records})
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 404)
	}
}

func testApp(t *testing.T, c *Clients) *App {
	t.Helper()
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &App{Settings: store, clients: c, details: map[string]cachedDetail{}}
}

func TestGrabMovieBypassesQualityProfile(t *testing.T) {
	f := &fakeRadarr{profile: 1}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	g := GrabRequest{Kind: media.Movie, MovieID: 5, TmdbID: 42, Release: Release{Title: "Movie.2024.2160p.x265", DownloadURL: "http://prowlarr/1/download"}}

	res, err := a.Backend().GrabMovie(context.Background(), g)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !strings.Contains(res.Message, "bypassed") {
		t.Fatalf("bypass grab = %+v", res)
	}
	if f.profile != 1 {
		t.Fatalf("profile after grab = %d, want restored to 1 (switches %v)", f.profile, f.switches)
	}
	if f.created == nil || f.created["name"] != arr.BypassProfileName || f.created["cutoff"] != float64(31) {
		t.Fatalf("created profile = %v", f.created)
	}
	if lang := f.created["language"].(map[string]any); lang["id"] != float64(-1) {
		t.Fatalf("language = %v, want Any", lang)
	}
	group := f.created["items"].([]any)[1].(map[string]any)
	if group["allowed"] != true || group["items"].([]any)[0].(map[string]any)["allowed"] != true {
		t.Fatalf("group not fully allowed: %v", group)
	}
	if fi := f.created["formatItems"].([]any)[0].(map[string]any); fi["score"] != float64(0) {
		t.Fatalf("format score = %v, want 0", fi["score"])
	}
}

// A title left on the bypass profile changes what Radarr grabs for it from
// then on, so the user has to hear about it.
func TestGrabMovieReportsFailedProfileRestore(t *testing.T) {
	f := &fakeRadarr{profile: 1, noRestore: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	res, err := a.Backend().GrabMovie(context.Background(), GrabRequest{Kind: media.Movie, MovieID: 5, Release: Release{Title: "Movie.2024.2160p.x265", DownloadURL: "http://prowlarr/1/download"}})
	if err != nil || !res.OK || f.profile != 99 {
		t.Fatalf("res=%+v err=%v profile=%d", res, err, f.profile)
	}
	if !strings.Contains(res.Message, "still on") || !strings.Contains(res.Message, arr.BypassProfileName) || !strings.Contains(res.Message, "database is locked") {
		t.Fatalf("message = %q, want the failed restore", res.Message)
	}
	msg := summarize(AutoResult{Grabs: []AutoGrab{{Result: res}}})
	if !strings.Contains(msg, "still on") || !strings.Contains(msg, "database is locked") {
		t.Fatalf("auto hid failed restore: %q", msg)
	}
}

// Rejections a profile cannot fix are skipped the way Radarr's own "grab
// anyway" does: interactive search, then grab from the release cache.
func TestGrabMovieSkipsAllChecks(t *testing.T) {
	f := &fakeRadarr{profile: 1, alwaysReject: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	res, err := a.Backend().GrabMovie(context.Background(), GrabRequest{Kind: media.Movie, MovieID: 5, Release: Release{Title: "Movie.2024.2160p.x265", Size: 1001}})
	if err != nil || !res.OK || !strings.Contains(res.Message, "all Radarr checks skipped") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if f.grabbed["guid"] != "abc" || f.grabbed["indexerId"] != float64(4) {
		t.Fatalf("grabbed %v, want guid abc on indexer 4", f.grabbed)
	}
	if f.profile != 1 {
		t.Fatalf("profile = %d, want 1", f.profile)
	}
}

// An approved push is only a grab once Radarr records a new "grabbed" event
// for it: an earlier grab of the same release proves nothing.
func TestGrabConfirmsThroughNewHistoryRow(t *testing.T) {
	defer func(w, p time.Duration) { grabConfirmWait, grabConfirmPoll = w, p }(grabConfirmWait, grabConfirmPoll)
	grabConfirmWait, grabConfirmPoll = 50*time.Millisecond, time.Millisecond
	g := GrabRequest{Kind: media.Movie, MovieID: 5, Release: Release{Title: "Movie.2024.2160p.x265", DownloadURL: "http://prowlarr/1/download"}}
	earlier := map[string]any{"id": 7, "sourceTitle": g.Release.Title, "eventType": "grabbed", "date": time.Now().UTC().Add(-10 * time.Second)}

	for name, tc := range map[string]struct {
		f           *fakeRadarr
		unconfirmed bool
		want        string
	}{
		"earlier grab only": {&fakeRadarr{profile: 99, noHandoff: true, history: []map[string]any{earlier}}, true, "history"},
		"new row":           {&fakeRadarr{profile: 99, history: []map[string]any{earlier}}, false, "Radarr is downloading it."},
		// Radarr approved the push, so this is not a failure (a retry would
		// download it twice), but it must not be reported as downloading.
		"history unreadable": {&fakeRadarr{profile: 99, historyErr: true}, true, "could not check"},
	} {
		srv := httptest.NewServer(tc.f)
		res, err := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")}).Backend().GrabMovie(context.Background(), g)
		srv.Close()
		if err != nil || !res.OK || res.Unconfirmed != tc.unconfirmed || !strings.Contains(res.Message, tc.want) || (tc.unconfirmed && strings.Contains(res.Message, "is downloading")) {
			t.Errorf("%s: res=%+v err=%v, want unconfirmed=%v and %q", name, res, err, tc.unconfirmed, tc.want)
		}
	}
}

func TestSonarrAutoRetriesRefusalsOnly(t *testing.T) {
	defer func(w, p time.Duration) { grabConfirmWait, grabConfirmPoll = w, p }(grabConfirmWait, grabConfirmPoll)
	grabConfirmWait, grabConfirmPoll = 50*time.Millisecond, time.Millisecond
	for _, mode := range []string{"late", "unavailable", "wrong hash", "hybrid", "lost reply", "eventually confirmed", "refused"} {
		t.Run(mode, func(t *testing.T) {
			var pushes, polls atomic.Int32
			a := sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/indexer":
					fmt.Fprint(w, "[]")
				case "/api/v3/release/push":
					if pushes.Add(1) == 1 && mode == "refused" {
						http.Error(w, "expired", 422)
						return
					}
					if mode == "lost reply" {
						http.Error(w, "timeout", 504)
						return
					}
					fmt.Fprint(w, `[{"approved":true}]`)
				case "/api/v3/history":
					switch {
					case mode == "unavailable":
						http.Error(w, "history unavailable", 503)
					case pushes.Load() == 2:
						fmt.Fprint(w, `{"records":[{"id":8,"sourceTitle":"Show.S01E01-B"}]}`)
					case pushes.Load() == 1 && (mode == "wrong hash" || mode == "hybrid"):
						fmt.Fprintf(w, `{"records":[{"id":7,"sourceTitle":"Show.S01E01-A","downloadId":"%s"}]}`, goodHash)
					case pushes.Load() == 1 && mode == "eventually confirmed" && polls.Add(1) > 1:
						fmt.Fprint(w, `{"records":[{"id":7,"sourceTitle":"Show.S01E01-A"}]}`)
					default:
						fmt.Fprint(w, `{"records":[]}`)
					}
				default:
					http.NotFound(w, r)
				}
			})
			rels := []Release{{Key: "A", Title: "Show.S01E01-A", InfoHash: deadHash, Score: 100, Covers: []int{70}}, {Key: "B", Title: "Show.S01E01-B", Score: 90, Covers: []int{70}}}
			if mode == "hybrid" {
				rels[0].MagnetURL = "magnet:?xt=urn:btih:" + deadHash + "&xt=urn:btmh:1220" + goodHash + strings.Repeat("a", 24)
			}
			result := newSession().grabPlan(t.Context(), media.TV, []int{70}, rels, 0, func(r Release, ids []int) (GrabResult, error) {
				return a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: ids, Release: r})
			})
			wantPushes := 1
			if mode == "refused" {
				wantPushes++
			}
			pending := mode != "refused" && mode != "eventually confirmed" && mode != "hybrid"
			if len(result.Missing) != 0 || len(result.Grabs) != wantPushes || int(pushes.Load()) != wantPushes ||
				result.Grabs[0].Result.Retryable != (mode == "refused") || result.Grabs[0].Result.Unconfirmed != pending ||
				strings.Contains(result.Message, "Grabbed 1") == pending {
				t.Fatalf("%d pushes, %+v", pushes.Load(), result)
			}
			if mode == "hybrid" && result.Grabs[0].Result.Hash != goodHash {
				t.Errorf("did not track Sonarr's chosen hybrid ID: %+v", result)
			}
		})
	}
}

// An error listing the torrent says nothing about whether qBittorrent has it.
func TestAddToQBitListErrorIsNotPresence(t *testing.T) {
	defer func(w, p time.Duration) { qbitListWait, qbitListPoll = w, p }(qbitListWait, qbitListPoll)
	qbitListWait, qbitListPoll = 50*time.Millisecond, time.Millisecond
	magnet := "magnet:?xt=urn:btih:" + strings.Repeat("ab", 20)

	for name, failures := range map[string]int32{"always failing": 1 << 30, "failing once": 1} {
		var added atomic.Bool
		var lists int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/torrents/add":
				added.Store(true)
				_, _ = w.Write([]byte("Ok."))
			case "/api/v2/torrents/info":
				if !added.Load() {
					w.Write([]byte("[]"))
					return
				}
				if atomic.AddInt32(&lists, 1) <= failures {
					http.Error(w, "database is locked", 500)
					return
				}
				_, _ = w.Write([]byte(`[{"hash":"` + strings.Repeat("ab", 20) + `"}]`))
			}
		}))
		hash, err := testApp(t, &Clients{QBit: qbit.New(srv.URL, "", "")}).addToQBit(context.Background(), qbit.Add{}, Release{MagnetURL: magnet}, nil)
		srv.Close()
		if failures == 1 && (err != nil || hash != strings.Repeat("ab", 20)) {
			t.Errorf("%s: hash=%q err=%v, want the hash after a retry", name, hash, err)
		}
		if failures > 1 && (err == nil || !strings.Contains(err.Error(), "database is locked")) {
			t.Errorf("%s: hash=%q err=%v, want the list error", name, hash, err)
		}
	}
}

func TestSwapOrigin(t *testing.T) {
	link := "http://localhost:9696/1/download?apikey=k&link=abc"
	cases := []struct{ from, to, want string }{
		{"http://localhost:9696", "http://prowlarr:9696/1/", "http://prowlarr:9696/1/download?apikey=k&link=abc"},
		{"http://localhost:9696", "prowlarr:9696", "http://prowlarr:9696/1/download?apikey=k&link=abc"},
		{"http://other:9696", "http://prowlarr:9696", link}, // not a Prowlarr link
		{"http://localhost:9696", "", link},
		{"http://localhost:9696", "https://localhost:9696", "https://localhost:9696/1/download?apikey=k&link=abc"},
	}
	for _, c := range cases {
		if got := swapOrigin(link, c.from, c.to); got != c.want {
			t.Errorf("swapOrigin(%q, %q) = %q, want %q", c.from, c.to, got, c.want)
		}
	}
	if got := swapOrigin("magnet:?xt=urn:btih:abc", "http://localhost:9696", "http://prowlarr:9696"); got != "magnet:?xt=urn:btih:abc" {
		t.Errorf("magnet changed: %q", got)
	}
}

func TestEnsureSeriesUsesOneSonarrLookup(t *testing.T) {
	for _, tc := range []struct {
		name, seriesType string
		warm             bool
		lookupID         int
	}{
		{"cold anime", "anime", false, 0},
		{"cold daily", "daily", false, 0},
		{"cold standard", "standard", false, 0},
		{"warm anime", "anime", true, 0},
		{"already in Sonarr", "standard", false, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := `"tvdbId":42,"title":"Show","seriesType":"` + tc.seriesType + `","titleSlug":"show",
				"alternateTitles":[{"title":"Alias","seasonNumber":1}]`
			var want map[string]any
			if err := json.Unmarshal([]byte(`{"id":0,`+fields+`,"qualityProfileId":3,"rootFolderPath":"/tv",
				"monitored":true,"seasonFolder":true,"addOptions":{"monitor":"none",
				"searchForMissingEpisodes":false,"searchForCutoffUnmetEpisodes":false}}`), &want); err != nil {
				t.Fatal(err)
			}

			var calls, lookups, posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v3/qualityprofile":
					w.Write([]byte(`[{"id":3,"name":"HD-1080p"}]`))
				case "GET /api/v3/rootfolder":
					w.Write([]byte(`[{"path":"/tv"}]`))
				case "GET /api/v3/series/lookup":
					lookups.Add(1)
					if term := r.URL.Query().Get("term"); term != "tvdb:42" {
						t.Errorf("lookup term = %q", term)
					}
					w.Write([]byte(`[{"id":` + strconv.Itoa(tc.lookupID) + `,` + fields + `}]`))
				case "POST /api/v3/series":
					posts.Add(1)
					var got map[string]any
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
						t.Error(err)
					} else if !reflect.DeepEqual(got, want) {
						t.Errorf("series POST = %v, want %v", got, want)
					}
					fallthrough
				case "GET /api/v3/series/7":
					w.Write([]byte(`{"id":7,` + fields + `}`))
				case "GET /api/v3/episode":
					w.Write([]byte(`[{"id":11,"seasonNumber":1,"episodeNumber":1}]`))
				case "GET /api/v3/episodefile":
					w.Write([]byte(`[]`))
				case "GET /api/v3/queue":
					w.Write([]byte(`{"totalRecords":0,"records":[]}`))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")})
			a.Library = newLibrary(a)
			a.Native = newNative(a, t.TempDir())
			g := GrabRequest{Kind: media.TV, TvdbID: 42}
			if tc.warm {
				if _, err := a.SeriesByTvdb(t.Context(), g.TvdbID, 0); err != nil {
					t.Fatal(err)
				}
				calls.Store(0)
				lookups.Store(0)
			}
			d, err := a.ensureSeries(t.Context(), &g)
			t.Logf("Sonarr requests = %d, lookups = %d, series POSTs = %d", calls.Load(), lookups.Load(), posts.Load())
			if err != nil || g.SeriesID != 7 || d.ID != 7 || !hasEpisodes(d) {
				t.Fatalf("series ID = %d, detail = %+v, err = %v", g.SeriesID, d, err)
			}
			wantPosts := int32(1)
			if tc.lookupID != 0 {
				wantPosts = 0
			}
			if lookups.Load() != 1 || posts.Load() != wantPosts {
				t.Errorf("want 1 lookup and %d series POSTs", wantPosts)
			}
		})
	}
}

func TestSonarrSearchFor(t *testing.T) {
	d := testShow() // episode ids 1..30, ten per season
	q, _ := sonarrSearchFor(d, []int{25}, nil)
	if q.Get("episodeId") != "25" {
		t.Fatalf("single episode: %v", q)
	}
	q, extra := sonarrSearchFor(d, []int{21, 22, 23}, nil)
	if q.Get("seasonNumber") != "3" || q.Get("seriesId") != "2" || extra["seriesId"] != 2 {
		t.Fatalf("season pack: %v %v", q, extra)
	}
	q, _ = sonarrSearchFor(d, []int{15, 25}, nil)
	if q.Get("seasonNumber") != "2" {
		t.Fatalf("multi-season: %v", q)
	}
	if q, _ := sonarrSearchFor(d, nil, nil); q != nil {
		t.Fatalf("nothing to search: %v", q)
	}
}

func TestMagnetHash(t *testing.T) {
	hexHash := "0123456789abcdef0123456789abcdef01234567"
	if got := magnetHash("magnet:?xt=urn:btih:" + strings.ToUpper(hexHash) + "&dn=x"); got != hexHash {
		t.Fatalf("hex magnet = %q", got)
	}
	// base32 of the 20 bytes 0x00..0x13
	if got := magnetHash("magnet:?xt=urn:btih:AAAQEAYEAUDAOCAJBIFQYDIOB4IBCEQT"); got != "000102030405060708090a0b0c0d0e0f10111213" {
		t.Fatalf("base32 magnet = %q", got)
	}
	if got := magnetHash("magnet:?dn=x"); got != "" {
		t.Fatalf("no hash = %q", got)
	}
}

func TestEnsureSeriesReadsOnlySeriesAndEpisodes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		seriesID int
		polls    int
	}{
		{"known show", 7, 1},
		{"new show with delayed episodes", 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type reads struct{ series, episodes, files, queue int }
			var got reads
			sonarr := arr.NewSonarr("http://sonarr", "k")
			sonarr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/qualityprofile":
					w.Write([]byte(`[{"id":1,"name":"HD-1080p"}]`))
				case "/api/v3/rootfolder":
					w.Write([]byte(`[{"path":"/tv"}]`))
				case "/api/v3/series/lookup":
					w.Write([]byte(`[{"title":"Show","tvdbId":42}]`))
				case "/api/v3/series":
					w.Write([]byte(`{"id":7,"title":"Show","tvdbId":42}`))
				case "/api/v3/series/7":
					time.Sleep(time.Second)
					got.series++
					w.Write([]byte(`{"id":7,"title":"Show","tvdbId":42}`))
				case "/api/v3/episode":
					time.Sleep(time.Second)
					if r.URL.Query().Get("seriesId") != "7" {
						t.Errorf("episode query = %s", r.URL.RawQuery)
					}
					got.episodes++
					if got.episodes < tc.polls {
						w.Write([]byte(`[]`))
						return
					}
					w.Write([]byte(`[{"id":72,"seasonNumber":1,"episodeNumber":2},
						{"id":71,"seasonNumber":1,"episodeNumber":1,"hasFile":true,"episodeFileId":9}]`))
				case "/api/v3/episodefile":
					time.Sleep(time.Second)
					got.files++
					w.Write([]byte(`[{"id":9,"relativePath":"Show.S01E01.mkv"}]`))
				case "/api/v3/queue":
					time.Sleep(time.Second)
					got.queue++
					w.Write([]byte(`{"totalRecords":1,"records":[{"seriesId":7,"episodeId":72}]}`))
				default:
					http.NotFound(w, r)
				}
			})
			a := testApp(t, &Clients{Sonarr: sonarr})
			a.Library = newLibrary(a)
			synctest.Test(t, func(t *testing.T) {
				a.details["tv:7"] = cachedDetail{at: time.Now(), series: &SeriesDetail{}}
				g := GrabRequest{Kind: media.TV, SeriesID: tc.seriesID, TvdbID: 42,
					EpisodeIDs: []int{SyntheticID(1, 2)}, Release: Release{Title: "Show.S01.1080p"}}
				start := time.Now()
				d, err := a.ensureSeries(t.Context(), &g)
				if err != nil {
					t.Fatal(err)
				}
				wanted, covers := realEpisodes(d, g)
				if d.ID != 7 || !episode(d, 1, 1).HasFile || !reflect.DeepEqual(wanted, []int{72}) || !reflect.DeepEqual(covers, []int{71, 72}) {
					t.Fatalf("grab detail = %+v, wanted %v, covers %v", d, wanted, covers)
				}
				if want := time.Duration(tc.polls)*time.Second + time.Duration(tc.polls-1)*refreshPoll; time.Since(start) != want {
					t.Errorf("grab took %v, want %v with parallel reads", time.Since(start), want)
				}
				t.Logf("grab reads: %+v", got)
				if got != (reads{series: tc.polls, episodes: tc.polls}) {
					t.Errorf("want only series and episodes on each of %d reads", tc.polls)
				}

				// A declined grab never reaches Grab's success-only cache invalidation.
				start = time.Now()
				for range 2 {
					page, err := a.Series(t.Context(), 7, false)
					if err != nil || !episode(page, 1, 2).Queued || episode(page, 1, 1).File == nil {
						t.Fatalf("show page = %+v, err = %v", page, err)
					}
				}
				if time.Since(start) != time.Second || got != (reads{tc.polls + 1, tc.polls + 1, 1, 1}) {
					t.Errorf("want one parallel page load, got %v, total reads %+v", time.Since(start), got)
				}
			})
		})
	}
}

func TestEnsureSeriesRequiresBothReads(t *testing.T) {
	for _, path := range []string{"/api/v3/series/7", "/api/v3/episode"} {
		routes := map[string]string{"/api/v3/series/7": `{"id":7}`, "/api/v3/episode": `[]`}
		delete(routes, path)
		a := testApp(t, &Clients{Sonarr: arr.NewSonarr(fakeArr(t, routes), "k")})
		if _, err := a.ensureSeries(t.Context(), &GrabRequest{SeriesID: 7}); err == nil {
			t.Errorf("grab continued after %s failed", path)
		}
	}
}

func TestAwaitEpisodesWaitsForSonarrRefresh(t *testing.T) {
	defer func(w, p time.Duration) { refreshWait, refreshPoll = w, p }(refreshWait, refreshPoll)
	refreshWait, refreshPoll = time.Second, time.Millisecond

	calls := 0
	d, err := awaitEpisodes(context.Background(), func(context.Context) (*SeriesDetail, error) {
		calls++
		if calls < 3 {
			return &SeriesDetail{}, nil // just added: no episodes yet
		}
		return &SeriesDetail{Seasons: []SeasonDetail{{Number: 1, Episodes: []EpisodeDetail{{ID: 7, Season: 1, Number: 1}}}}}, nil
	})
	if err != nil || calls != 3 || !hasEpisodes(d) {
		t.Fatalf("calls=%d err=%v episodes=%v", calls, err, hasEpisodes(d))
	}

	// A show with no episodes at all gives up after refreshWait.
	refreshWait = 20 * time.Millisecond
	start := time.Now()
	d, err = awaitEpisodes(context.Background(), func(context.Context) (*SeriesDetail, error) { return &SeriesDetail{}, nil })
	if err != nil || d == nil || hasEpisodes(d) || time.Since(start) < refreshWait || time.Since(start) > time.Second {
		t.Fatalf("empty show: d=%v err=%v took=%v", d, err, time.Since(start))
	}
}

// A slow interactive search inside the *arr must not use up the caller's
// whole budget: an auto run grabs its other picks on the same deadline.
func TestGrabAnywayIsBounded(t *testing.T) {
	defer func(d time.Duration) { grabAnywayWait = d }(grabAnywayWait)
	grabAnywayWait = 50 * time.Millisecond
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(unblock)
	c := arr.NewSonarr(srv.URL, "k")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	err := testApp(t, &Clients{Sonarr: c}).grabAnyway(ctx, c.Client, url.Values{"seriesId": {"1"}}, nil, &Release{Title: "x"})
	if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) < grabAnywayWait || time.Since(start) > time.Second {
		t.Fatalf("err=%v took=%v, want a timeout after %v", err, time.Since(start), grabAnywayWait)
	}
	if ctx.Err() != nil {
		t.Fatal("the caller's deadline was spent")
	}
}

func TestBypassIsUndoneWhenTheSwitchIsCutShort(t *testing.T) {
	son := fakeArr(t, map[string]string{"/api/v3/qualityprofile": `[{"id":1,"name":"HD"},{"id":9,"name":"` + arr.BypassProfileName + `"}]`})
	c := arr.NewSonarr(son, "k").Client
	a := &App{}
	ctx, cancel := context.WithCancel(context.Background())
	var sets []int
	set := func(ctx context.Context, id int) error {
		if err := ctx.Err(); err != nil {
			t.Fatalf("cannot set profile %d: %v", id, err)
		}
		sets = append(sets, id)
		if id == 9 {
			cancel() // the grab is cancelled after Sonarr took the switch
			return ctx.Err()
		}
		return nil
	}
	_, _, err := a.withAnyQuality(ctx, c, func(context.Context) (int, error) { return 1, nil }, set,
		func(context.Context) ([]arr.PushDecision, error) {
			t.Fatal("pushed after a failed switch")
			return nil, nil
		})
	if err == nil {
		t.Fatal("no error for a cancelled switch")
	}
	if len(sets) < 2 || sets[len(sets)-1] != 1 {
		t.Fatalf("profile changes %v: the original profile was not put back", sets)
	}
}

func TestGrabThatAddsAMovieDropsItsCachedPage(t *testing.T) {
	f := &fakeRadarr{profile: 1}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = &Library{kick: make(chan struct{}, 1)}
	// The page of the new movie was loaded while the grab ran, before the push.
	a.details["movie:5"] = cachedDetail{at: time.Now(), movie: &MovieDetail{}}
	res, err := a.Grab(context.Background(), GrabRequest{Kind: media.Movie, TmdbID: 42, Release: Release{Title: "Movie.2024.2160p.x265", DownloadURL: "http://prowlarr/1/download"}})
	if err != nil || !res.OK || res.MovieID != 5 {
		t.Fatalf("grab = %+v, %v", res, err)
	}
	if _, ok := a.details["movie:5"]; ok {
		t.Fatal("the added movie's page stays cached after the grab")
	}
}

func TestDelayedPushIsNotApproved(t *testing.T) {
	if ok, _ := approved([]arr.PushDecision{{DownloadAllowed: true, TemporarilyRejected: true, Rejections: []string{"Waiting for better quality"}}}); ok {
		t.Fatal("a delayed release counted as approved")
	}
	if ok, _ := approved([]arr.PushDecision{{DownloadAllowed: true}}); !ok {
		t.Fatal("an allowed release without the approved flag was refused")
	}
}

func TestNativeGrabQBitConflictAndMissingTorrent(t *testing.T) {
	defer func(old time.Duration) { qbitListWait = old }(qbitListWait)
	qbitListWait = 0
	for _, tc := range []struct {
		name                   string
		addStatus              int
		list                   string
		ok, retry, unconfirmed bool
	}{
		{"conflict already present", 409, `[{"hash":"` + deadHash + `","category":"roarr"}]`, true, false, false},
		{"conflict absent", 409, "[]", false, true, false},
		{"bad release", 422, "[]", false, true, false},
		{"slow to appear", 200, "[]", true, false, true},
		{"lost list after conflict", 409, "", false, false, false},
		{"lost list after acceptance", 200, "", true, false, true},
		{"unknown submission", 502, "", false, false, true},
		{"preexisting torrent", 504, `[{"hash":"` + deadHash + `","category":"other"}]`, false, false, true},
		{"failed preflight", 504, `[{"hash":"` + deadHash + `","category":"other"}]`, false, false, true},
		{"late unrelated torrent", 504, `[{"hash":"` + deadHash + `","category":"other"}]`, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, show := replaceApp(t)
			var adds, lists atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/torrents/add":
					adds.Add(1)
					w.WriteHeader(tc.addStatus)
					if tc.addStatus == 200 {
						w.Write([]byte("Ok."))
					}
				case "/api/v2/torrents/info":
					attempt := lists.Add(1)
					if tc.list == "" || tc.name == "failed preflight" && attempt == 1 || tc.name == "late unrelated torrent" && attempt <= 2 {
						http.Error(w, "offline", 500)
						return
					}
					_, _ = w.Write([]byte(tc.list))
				}
			}))
			defer srv.Close()
			a.clients.QBit = qbit.New(srv.URL, "", "")
			res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}, Release: Release{Title: "Show.S01E01.1080p", InfoHash: deadHash,
				MagnetURL: "magnet:?xt=urn:btih:" + deadHash, AlternateLinks: []string{"magnet:?xt=urn:btih:" + deadHash + "&dn=other"}}})
			if adds.Load() != 1 {
				t.Fatalf("submitted %d times", adds.Load())
			}
			if tc.ok {
				if jobs := a.Native.Jobs(); len(jobs) != 1 || jobs[0].Hash != deadHash {
					t.Fatalf("untracked add: %+v", jobs)
				}
			}
			if (tc.name == "preexisting torrent" || tc.name == "failed preflight") && len(a.Native.Jobs()) != 0 {
				t.Fatal("took ownership of an existing torrent after a lost response")
			}
			if tc.name == "late unrelated torrent" {
				n := newNative(a, a.DataDir)
				n.tick(t.Context())
				if j := n.jobs[deadHash]; j == nil || j.Seen || j.State != "failed" || j.Bad || !strings.Contains(j.Message, "category") {
					t.Fatalf("claimed an unrelated torrent after reload: %+v", j)
				}
			}
			if res.OK != tc.ok || res.Retryable != tc.retry || res.Unconfirmed != tc.unconfirmed || (err != nil) != (!tc.ok && !tc.retry && !tc.unconfirmed) {
				t.Fatalf("result %+v, error %v", res, err)
			}
		})
	}
}

func TestWatchFirstReportsAndRetriesFailedSave(t *testing.T) {
	a := sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/downloadclient", "/api/v2/torrents/files":
			fmt.Fprint(w, "[]")
		case "/api/v2/torrents/add":
			fmt.Fprint(w, "Ok.")
		case "/api/v2/torrents/info":
			fmt.Fprintf(w, `[{"hash":"%s","state":"metaDL"}]`, goodHash)
		default:
			http.NotFound(w, r)
		}
	})
	tmp := a.Watch.path + ".tmp"
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: 7,
		Release: Release{Title: "Show.S01-S02.1080p", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}})
	if err != nil || !res.OK || !res.Unconfirmed || res.Retryable || !strings.Contains(res.Warning, "watch.json") {
		t.Fatalf("grab %+v, error %v", res, err)
	}
	a.Watch = newWatchFirst(a, filepath.Dir(a.Watch.path))
	if jobs := a.Watch.Jobs(); len(jobs) != 1 || jobs[0].Hash != goodHash {
		t.Fatalf("jobs before recovery: %+v", jobs)
	}
	a.Watch.tick(t.Context())
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	a.Watch.tick(t.Context())
	if jobs := newWatchFirst(a, filepath.Dir(a.Watch.path)).Jobs(); len(jobs) != 1 || jobs[0].Hash != goodHash {
		t.Fatalf("jobs after reload: %+v", jobs)
	}
}

func TestProfileRejectionAllowsAlternative(t *testing.T) {
	srv := httptest.NewServer(&fakeRadarr{profile: 1, alwaysReject: true})
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.Movie, MovieID: 5, Release: Release{Title: "Movie.2024.1080p.x265.OTHER"}})
	if err != nil || !res.Retryable || res.OK {
		t.Fatalf("profile rejection: %+v %v", res, err)
	}
}

func magnetHash(m string) string {
	ids := magnetIDs(m)
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

func TestRetryLinkMustMatchSelectedTorrent(t *testing.T) {
	a, q, _ := replaceApp(t)
	r := Release{InfoHash: goodHash, DownloadURL: "magnet:?xt=invalid", AlternateLinks: []string{
		"magnet:?xt=urn:btih:" + deadHash, "magnet:?xt=urn:btih:" + goodHash,
	}}
	if id, err := a.addToQBit(t.Context(), qbit.Add{}, r, nil); err != nil || id != goodHash || q.has(deadHash) {
		t.Fatalf("wrong torrent submitted: %q, %v", id, err)
	}
}

func TestHybridMagnetUsesListedID(t *testing.T) {
	link := "magnet:?xt=urn%3Abtih%3A" + deadHash + "&xt=urn:btmh:1220" + goodHash + strings.Repeat("a", 24)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download":
			http.Redirect(w, r, link, http.StatusFound)
		case "/api/v2/torrents/add":
			if r.FormValue("urls") != link {
				t.Errorf("submitted magnet = %q", r.FormValue("urls"))
			}
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			if h := r.FormValue("hashes"); h != deadHash+"|"+goodHash {
				t.Errorf("hashes=%s", h)
			}
			w.Write([]byte(`[{"hash":"` + goodHash + `"}]`))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{QBit: qbit.New(srv.URL, "", "")})
	for _, rel := range []Release{{MagnetURL: link}, {DownloadURL: srv.URL + "/download"}} {
		if id, err := a.addToQBit(t.Context(), qbit.Add{}, rel, nil); id != goodHash || err != nil {
			t.Fatalf("release=%+v id=%s err=%v", rel, id, err)
		}
	}
}

func TestDirectPackTracksAcceptedAddWhenListingFails(t *testing.T) {
	defer func(old time.Duration) { qbitListWait = old }(qbitListWait)
	qbitListWait = 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series/7":
			w.Write([]byte(`{"id":7,"title":"Show","monitored":true}`))
		case "/api/v3/episode":
			w.Write([]byte(`[{"id":1,"seasonNumber":1,"episodeNumber":1}]`))
		case "/api/v3/downloadclient":
			w.Write([]byte(`[{"implementation":"QBittorrent","enable":true,"fields":[{"name":"tvCategory","value":"tv"}]}]`))
		case "/api/v2/torrents/add":
			if r.FormValue("stopped") != "true" {
				t.Error("pack must be added stopped")
			}
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			http.Error(w, "offline", 503)
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), QBit: qbit.New(srv.URL, "", "")})
	a.Watch = newWatchFirst(a, t.TempDir())
	res, err := a.Backend().GrabEpisodes(t.Context(), GrabRequest{SeriesID: 7, Release: Release{Title: "Show.S01-S03.1080p", MagnetURL: "magnet:?xt=urn:btih:" + deadHash}})
	jobs := a.Watch.Jobs()
	if err != nil || !res.OK || len(jobs) != 1 || jobs[0].Hash != deadHash || !strings.Contains(jobs[0].Message, "offline") {
		t.Fatalf("res=%+v jobs=%+v err=%v", res, jobs, err)
	}
}

func TestPendingHybridSurvivesRestart(t *testing.T) {
	defer func(old time.Duration) { qbitListWait = old }(qbitListWait)
	qbitListWait = 0
	a, _, show := replaceApp(t)
	var online atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/add":
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			if !online.Load() {
				http.Error(w, "offline", 503)
				return
			}
			if !strings.Contains(r.FormValue("hashes"), goodHash) {
				w.Write([]byte("[]"))
				return
			}
			w.Write([]byte(`[{"hash":"` + goodHash + `","state":"metaDL"}]`))
		case "/api/v2/torrents/files":
			if r.FormValue("hash") != goodHash {
				t.Error("wrong torrent ID")
			}
			w.Write([]byte("[]"))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	defer srv.Close()
	a.clients.QBit = qbit.New(srv.URL, "", "")
	link := "magnet:?xt=urn:btih:" + deadHash + "&xt=urn:btmh:1220" + goodHash + strings.Repeat("a", 24)
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}, Release: Release{Title: "Show.S01E01", MagnetURL: link}})
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	online.Store(true)
	n := newNative(a, a.DataDir)
	// Another add found the same torrent under its second ID before
	// the pending job's first poll.
	if err := n.Track(NativeJob{Hash: goodHash, Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 2}}}); err != nil {
		t.Fatal(err)
	}
	n.tick(t.Context())
	got := newNative(a, a.DataDir).Jobs()
	if len(got) != 1 || got[0].Hash != goodHash || got[0].AlternateID != "" || !got[0].Seen ||
		!reflect.DeepEqual(got[0].Wanted, [][2]int{{1, 1}, {1, 2}}) {
		t.Fatalf("restored %+v", got)
	}
}

func sonarrPackApp(t *testing.T, handler http.HandlerFunc) *App {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v3/series/7", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":7,"title":"Show","monitored":true,"qualityProfileId":1,"seasons":[{"seasonNumber":1,"monitored":true},{"seasonNumber":2,"monitored":true}]}`))
	})
	mux.HandleFunc("GET /api/v3/episode", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"id":70,"seasonNumber":1,"episodeNumber":1},{"id":71,"seasonNumber":1,"episodeNumber":2},{"id":72,"seasonNumber":2,"episodeNumber":1}]`))
	})
	mux.HandleFunc("PUT /api/v3/episode/monitor", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("PUT /api/v3/series/editor", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/", handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), QBit: qbit.New(srv.URL, "", "")})
	a.Library = newLibrary(a)
	a.Watch = newWatchFirst(a, t.TempDir())
	return a
}

func TestWatchFirstTracksCachedCopy(t *testing.T) {
	for _, tc := range []struct {
		name, original, cached, hash string
		watch                        bool
	}{
		{"different hash", "torrent", "torrent", goodHash, true},
		{"queue lookup", "torrent", "torrent", "", true},
		{"cached usenet", "torrent", "usenet", "", false},
		{"cached torrent", "usenet", "torrent", goodHash, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRadarr{profile: 1, alwaysReject: true}
			var polled atomic.Value
			const title = "Show S01 1080p WEB DL GRP"
			a := sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v3/release":
					json.NewEncoder(w).Encode([]arr.CachedRelease{{GUID: "cached", IndexerID: 4, Title: title, Size: 123456789, InfoHash: tc.hash, Protocol: tc.cached}})
				case "GET /api/v3/queue":
					w.Write([]byte(`{"totalRecords":1,"records":[{"seriesId":7,"title":"` + title + `","downloadId":"` + goodHash + `"}]}`))
				case "GET /api/v2/torrents/info":
					polled.Store(r.URL.Query().Get("hashes"))
					w.Write([]byte("[]"))
				default:
					f.ServeHTTP(w, r)
				}
			})
			res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{70, 71}, WatchFirst: ptr(true),
				Release: Release{Title: "Show.S01.1080p.WEB-DL-GRP", GUID: "original", InfoHash: deadHash, Size: 123456789, Protocol: tc.original}})
			a.Watch.tick(t.Context())
			if err != nil || !res.OK || res.Hash != tc.hash || f.grabbed["guid"] != "cached" || res.WatchFirst != tc.watch {
				t.Fatalf("submitted %v, result %+v, error %v, watched %v", f.grabbed, res, err, polled.Load())
			}
			if got := polled.Load(); tc.watch && got != goodHash || !tc.watch && got != nil {
				t.Fatalf("polled qBittorrent for %v, accepted %s", got, tc.cached)
			}
		})
	}
}

func TestWatchFirstResumesLateMultiSeasonPack(t *testing.T) {
	defer func(old time.Duration) { qbitListWait = old }(qbitListWait)
	qbitListWait = 0
	var lists, starts atomic.Int32
	a := sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/downloadclient":
			w.Write([]byte(`[{"implementation":"QBittorrent","enable":true,"fields":[{"name":"tvCategory","value":"shows"}]}]`))
		case "/api/v2/torrents/add":
			if r.FormValue("stopped") != "true" || r.FormValue("paused") != "true" {
				t.Error("expected a paused add")
			}
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			if lists.Add(1) <= 2 { // preflight and first post-add lookup
				w.Write([]byte("[]"))
				return
			}
			w.Write([]byte(`[{"hash":"` + goodHash + `","state":"stoppedDL"}]`))
		case "/api/v2/torrents/files":
			w.Write([]byte("[]"))
		case "/api/v2/torrents/start":
			if r.FormValue("hashes") == goodHash {
				starts.Add(1)
			}
		default:
			http.NotFound(w, r)
		}
	})
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: 7, WatchFirst: ptr(false),
		Release: Release{Title: "Show.S01-S02.1080p.WEB-DL-GRP", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}})
	a.Watch.tick(t.Context())
	if err != nil || !res.OK || !res.WatchFirst || res.Retryable || res.Hash != goodHash || !strings.Contains(res.Message, "accepted") || starts.Load() != 1 {
		t.Fatalf("result %+v, error %v, starts %d", res, err, starts.Load())
	}
}

func TestDirectGrabRadarrClient(t *testing.T) {
	for _, tc := range []struct {
		name, clients, category string
		warn                    bool
	}{
		{"missing", `[]`, "", true},
		{"disabled", `[{"implementation":"QBittorrent","enable":false}]`, "", true},
		{"empty category", `[{"implementation":"QBittorrent","enable":true,"fields":[{"name":"movieCategory","value":""}]}]`, "", false},
		{"category", `[{"implementation":"QBittorrent","enable":true,"fields":[{"name":"movieCategory","value":"movies"}]}]`, "movies", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeRadarr{profile: 1}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/downloadclient":
					w.Write([]byte(tc.clients))
				case "/api/v2/torrents/add":
					if got := r.FormValue("category"); got != tc.category {
						t.Errorf("category %q, want %q", got, tc.category)
					}
					w.Write([]byte("Ok."))
				case "/api/v2/torrents/info":
					json.NewEncoder(w).Encode([]qbit.Torrent{{Hash: goodHash, State: "downloading"}})
				default:
					f.ServeHTTP(w, r)
				}
			}))
			defer srv.Close()
			a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k"), QBit: qbit.New(srv.URL, "", "")})
			g := GrabRequest{Kind: media.Movie, MovieID: 5, Force: true, Release: Release{Title: "Movie.2024.1080p", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}}
			res, err := a.Backend().GrabMovie(t.Context(), g)
			if err != nil || !res.OK || res.Hash != goodHash || strings.Contains(res.Message, "manual import") != tc.warn {
				t.Fatalf("grab %+v, error %v, want warning %t", res, err, tc.warn)
			}
		})
	}
}

func TestDirectGrabReportsCategoryFailure(t *testing.T) {
	f := &fakeRadarr{profile: 1}
	var failed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/downloadclient":
			fmt.Fprint(w, `[{"implementation":"QBittorrent","enable":true,"fields":[{"name":"movieCategory","value":"movies"}]}]`)
		case "/api/v2/torrents/add":
			w.WriteHeader(409)
		case "/api/v2/torrents/info":
			fmt.Fprintf(w, `[{"hash":"%s","state":"stoppedDL","category":"unrelated"}]`, goodHash)
		case "/api/v2/torrents/setCategory", "/api/v2/torrents/start", "/api/v2/torrents/resume":
			failed.Add(1)
			http.Error(w, "refused", 500)
		default:
			f.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k"), QBit: qbit.New(srv.URL, "", "")})
	a.Library = newLibrary(a)
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.Movie, MovieID: 5, Force: true, Release: Release{Title: "Movie.2024.1080p.WEB-DL-GRP", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}})
	if failed.Load() != 1 || err == nil || res.OK || res.Retryable {
		t.Fatalf("category recovery failures=%d result=%+v err=%v", failed.Load(), res, err)
	}
}

func TestGrabKeepsMonitoringWarningsAfterAcceptance(t *testing.T) {
	for _, method := range []string{"sonarr", "direct"} {
		t.Run(method, func(t *testing.T) {
			f := &fakeRadarr{profile: 99}
			var submissions, restores atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v3/series/7":
					w.Write([]byte(`{"id":7,"title":"Show","seasons":[{"seasonNumber":1,"monitored":false}]}`))
				case "GET /api/v3/episode":
					w.Write([]byte(`[{"id":70,"seasonNumber":1,"episodeNumber":1},
						{"id":71,"seasonNumber":1,"episodeNumber":2,"hasFile":true},
						{"id":72,"seasonNumber":1,"episodeNumber":3,"monitored":true}]`))
				case "PUT /api/v3/series/7":
					w.WriteHeader(http.StatusNoContent)
				case "PUT /api/v3/episode/monitor":
					var body struct {
						EpisodeIDs []int
						Monitored  bool
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if body.Monitored {
						if !reflect.DeepEqual(body.EpisodeIDs, []int{70}) {
							t.Errorf("monitoring %v", body.EpisodeIDs)
						}
						return
					}
					if !reflect.DeepEqual(body.EpisodeIDs, []int{71}) {
						t.Errorf("restoring %v", body.EpisodeIDs)
					}
					restores.Add(1)
					http.Error(w, "cannot restore", 503)
				case "GET /api/v3/downloadclient":
					w.Write([]byte("[]"))
				case "POST /api/v2/torrents/add":
					submissions.Add(1)
					w.Write([]byte("Ok."))
				case "GET /api/v2/torrents/info":
					json.NewEncoder(w).Encode([]qbit.Torrent{{Hash: goodHash, State: "downloading"}})
				case "POST /api/v3/release/push":
					submissions.Add(1)
					fallthrough
				default:
					f.ServeHTTP(w, r)
				}
			}))
			defer srv.Close()
			a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), QBit: qbit.New(srv.URL, "", "")})
			a.Library = newLibrary(a)
			g := GrabRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{70}, Force: method == "direct",
				Release: Release{Title: "Show.S01E01.1080p", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}}
			res, err := a.Grab(t.Context(), g)
			if err != nil || !res.OK || res.Retryable || submissions.Load() != 1 || restores.Load() != 1 {
				t.Fatalf("result %+v, err %v, submissions %d, restores %d", res, err, submissions.Load(), restores.Load())
			}
			for _, msg := range []string{res.Message, summarize(AutoResult{Grabs: []AutoGrab{{Result: res}}})} {
				if !strings.Contains(msg, "cannot restore") || (g.Force && !strings.Contains(msg, "manual import")) {
					t.Errorf("lost warning in %q", msg)
				}
			}
		})
	}
}
