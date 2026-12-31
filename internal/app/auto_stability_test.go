package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/search"
)

type timedIndexer struct {
	delay time.Duration
	rows  []arr.SearchResult
}

type autoFixture struct {
	*App
	pushes []arr.PushRelease
}

// Use the real per-indexer queues, push and history confirmation.
func newAutoFixture(t *testing.T, req AutoRequest, indexers ...timedIndexer) *autoFixture {
	t.Helper()
	f := &autoFixture{}
	var history []arr.HistoryRecord
	serve := handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/api/v1/indexer":
			var list []arr.Indexer
			for i := range indexers {
				ix := arr.Indexer{ID: i + 1, Name: strconv.Itoa(i + 1), Enable: true}
				ix.Capabilities.TvSearchParams = []string{"tvdbId"}
				ix.Capabilities.MovieSearchParams = []string{"tmdbId"}
				list = append(list, ix)
			}
			send(list)
		case "/api/v1/search":
			id := r.URL.Query().Get("indexerIds")
			i, _ := strconv.Atoi(id)
			ix := indexers[i-1]
			select {
			case <-r.Context().Done():
				http.Error(w, "timeout", http.StatusGatewayTimeout)
				return
			case <-time.After(ix.delay):
			}
			var rows []arr.SearchResult
			for _, row := range ix.rows {
				if row.TmdbID != 0 && r.URL.Query().Get("query") != fmt.Sprintf("{TmdbId:%d}", row.TmdbID) {
					continue
				}
				row.Indexer, row.IndexerID = id, i
				row.DownloadURL = "http://fixture.invalid/" + id
				rows = append(rows, row)
			}
			send(rows)
		case "/api/v1/indexerstatus", "/api/v1/applications", "/api/v3/indexer", "/api/v3/episodefile":
			send([]int{})
		case "/api/v3/series/7":
			fmt.Fprint(w, `{"id":7,"title":"Show","tvdbId":42,"monitored":true,"seasons":[{"seasonNumber":1,"monitored":true}]}`)
		case "/api/v3/episode":
			var eps []arr.Episode
			for i := 1; i <= 3; i++ {
				eps = append(eps, arr.Episode{ID: 100 + i, SeriesID: 7, SeasonNumber: 1, EpisodeNumber: i, Monitored: true})
			}
			send(eps)
		case "/api/v3/queue":
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
		case "/api/v3/movie/editor", "/api/v3/episode/monitor":
			fmt.Fprint(w, "{}")
		case "/api/v3/release/push":
			var p arr.PushRelease
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Error(err)
			}
			f.pushes = append(f.pushes, p)
			history = []arr.HistoryRecord{{ID: len(f.pushes), SourceTitle: p.Title, EventType: "grabbed", Date: time.Now()}}
			send([]arr.PushDecision{{Approved: true}})
		case "/api/v3/history":
			if r.URL.Query().Get("pageSize") == "25" {
				time.Sleep(7 * time.Second)
			}
			send(map[string]any{"records": history})
		default:
			if id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")); err == nil {
				send(arr.Movie{ID: id, TmdbID: id, Title: "Film", Year: 2021, Monitored: true})
				return
			}
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	p := arr.NewProwlarr("http://fixture.invalid", "k")
	son := arr.NewSonarr(p.Base, "k")
	rad := arr.NewRadarr(p.Base, "k")
	p.HTTP.Transport, son.HTTP.Transport, rad.HTTP.Transport = serve, serve, serve
	engine := search.NewEngine(p)
	t.Cleanup(engine.Close)
	f.App = testApp(t, &Clients{Prowlarr: p, Search: engine, Sonarr: son, Radarr: rad})
	f.Library = newLibrary(f.App)
	var items []LibraryItem
	for _, id := range req.MovieTmdb {
		items = append(items, LibraryItem{Key: fmt.Sprintf("movie:%d", id), Kind: media.Movie, ID: id, TmdbID: id})
	}
	f.Library.apply(items, nil)
	return f
}

func TestAutoSearchBudget(t *testing.T) {
	tv := AutoRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{101, 102, 103}}
	movies := AutoRequest{Kind: media.Movie, MovieTmdb: []int{601, 602, 603, 604, 605}}
	hit := func(episode string, seeds int) arr.SearchResult {
		return arr.SearchResult{Title: "Show.S01" + episode + ".1080p.WEB-DL.x265", TvdbID: 42, Protocol: "torrent", Size: 1e9, Seeders: ptr(seeds)}
	}
	one, two, three := hit("E01", 40), hit("E02", 5), hit("E03", 5)
	film := arr.SearchResult{Title: "Film.2021.1080p.WEB-DL.x265", TmdbID: 601, Protocol: "torrent", Size: 2e9, Seeders: ptr(20)}
	var films []arr.SearchResult
	for _, id := range movies.MovieTmdb[:4] {
		m := film
		m.TmdbID = id
		m.Title = fmt.Sprintf("Film.%d.2021.1080p.WEB-DL.x265", id)
		films = append(films, m)
	}
	reply := func(ms int, rows ...arr.SearchResult) timedIndexer {
		return timedIndexer{time.Duration(ms) * time.Millisecond, rows}
	}
	hang := timedIndexer{delay: time.Minute}
	left, right := hit("E01-E02", 40), hit("E02-E03", 5)
	boost := hit("E02", 160)
	low := one
	low.Title = "Show.S01.720p.HDTV.x264"
	upgrade := tv
	upgrade.Upgrade = true

	for _, tc := range []struct {
		name          string
		req           AutoRequest
		indexers      []timedIndexer
		wait          int
		want          []arr.SearchResult
		missing       []int
		indexerErrors int
	}{
		{"serial TV timeouts", tv, []timedIndexer{reply(150, one, two), hang},
			100000, []arr.SearchResult{one, two}, []int{103}, 1},
		{"serial movie timeouts", movies, []timedIndexer{reply(150, film), hang},
			110000, []arr.SearchResult{film}, []int{602, 603, 604, 605}, 1},
		{"four slow confirmations", movies, []timedIndexer{reply(150, films...), hang},
			80000, films, []int{605}, 1},
		{"exhausted", tv, []timedIndexer{reply(150, one, two)},
			750, []arr.SearchResult{one, two}, []int{103}, 0},
		{"below cutoff", upgrade, []timedIndexer{reply(150, low)},
			750, nil, tv.EpisodeIDs, 0},
		{"late coverage", tv, []timedIndexer{reply(150, one, two), reply(3150, three), hang},
			5200, []arr.SearchResult{one, two, three}, nil, 0},
		{"reordered", tv, []timedIndexer{reply(150, one, two, three), reply(2250, boost), hang},
			2600, []arr.SearchResult{boost, one, three}, nil, 0},
		// E02 moves between the same two keys, so this must restart quiet.
		{"reassigned", tv, []timedIndexer{reply(150, left, right), reply(2250, hit("E02-E03", 160)), hang},
			4400, []arr.SearchResult{hit("E02-E03", 160), left}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
				defer cancel()
				f := newAutoFixture(t, tc.req, tc.indexers...)
				res, err := f.Auto(ctx, tc.req)
				if err != nil || ctx.Err() != nil || res.Waited != tc.wait || res.IndexerErrors != tc.indexerErrors || !slices.Equal(res.Missing, tc.missing) {
					t.Fatalf("Auto = %+v, %v, context %v", res, err, ctx.Err())
				}
				if len(f.pushes) != len(tc.want) || len(res.Grabs) != len(tc.want) {
					t.Fatalf("pushes %v, grabs %v", f.pushes, res.Grabs)
				}
				for i, want := range tc.want {
					p, g := f.pushes[i], res.Grabs[i]
					if p.Title != want.Title || p.TmdbID != want.TmdbID || *p.Seeders != *want.Seeders || !g.Result.OK || g.Result.Unconfirmed {
						t.Fatalf("push %d = %+v, grab %+v", i, p, g)
					}
				}
			})
		})
	}

	t.Run("engine replaced", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newAutoFixture(t, tv, reply(150, one), hang)
			time.AfterFunc(time.Second, f.C().Search.Close)
			res, err := f.Auto(t.Context(), tv)
			if err != nil || len(f.pushes) != 1 || f.pushes[0].Title != one.Title || !slices.Equal(res.Missing, []int{102, 103}) {
				t.Fatalf("Auto = %+v, %v, pushes %v", res, err, f.pushes)
			}
		})
	})

	t.Run("first eligible pick during reserve", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 36*time.Second)
			defer cancel()
			f := newAutoFixture(t, upgrade, reply(150, low), reply(28500, one))
			res, err := f.Auto(ctx, upgrade)
			if err != nil || ctx.Err() != nil || res.Waited != 28600 || len(f.pushes) != 1 || f.pushes[0].Title != one.Title || !slices.Equal(res.Missing, []int{102, 103}) {
				t.Fatalf("Auto = %+v, %v, pushes %v", res, err, f.pushes)
			}
		})
	})

	for _, tc := range []struct {
		name       string
		req        AutoRequest
		first      timedIndexer
		background bool
		wantErr    error
	}{
		{"cancelled", tv, reply(150, one, two), false, context.Canceled},
		{"no eligible picks", upgrade, reply(150, low), false, context.DeadlineExceeded},
		{"background", tv, reply(150, one, two), true, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
				defer cancel()
				if tc.wantErr == context.Canceled {
					time.AfterFunc(5*time.Second, cancel)
				}
				f := newAutoFixture(t, tc.req, tc.first, hang)
				run := f.Auto
				if tc.background {
					run = f.runAuto
				}
				_, err := run(ctx, tc.req)
				if !errors.Is(err, tc.wantErr) || len(f.pushes) != 0 {
					t.Fatalf("Auto = %v, pushes %v", err, f.pushes)
				}
			})
		})
	}
}
