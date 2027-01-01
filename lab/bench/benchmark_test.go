package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeLab(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	for _, addr := range []*string{&mockURL, &prowlarrURL, &sonarrURL, &roarrURL} {
		old := *addr
		*addr = srv.URL
		t.Cleanup(func() { *addr = old })
	}
}

func TestStatsFailureStopsMeasurement(t *testing.T) {
	for _, path := range []string{"/stats/reset", "/stats"} {
		t.Run(path, func(t *testing.T) {
			fakeLab(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == path {
					http.Error(w, "unavailable", 503)
				}
			})
			searched := false
			_, err := run("test", target{}, func(a *arrival) int {
				searched = true
				a.add(100)
				return 0
			})
			if err == nil || !strings.Contains(err.Error(), path) || searched != (path == "/stats") {
				t.Errorf("searched=%v, error=%v", searched, err)
			}
		})
	}
}

func TestBenchmarkUsesSonarrSeriesIDAndExportsInOrder(t *testing.T) {
	fakeLab(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/api/v1/indexer", "/api/v3/release?seriesId=37&seasonNumber=2":
			fmt.Fprint(w, "[]")
		case "/api/v3/series":
			fmt.Fprint(w, `[{"id":2,"tvdbId":81189},{"id":37,"tvdbId":280619}]`)
		case "/api/v3/episode?seriesId=37":
			fmt.Fprint(w, `[{"id":91,"seasonNumber":2,"episodeNumber":1}]`)
		case "/api/search?kind=tv&id=37&episodes=91":
			fmt.Fprintln(w, `data: {"type":"done"}`)
		case "/stats/reset":
			fmt.Fprint(w, "ok")
		case "/stats":
			fmt.Fprint(w, "null")
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.json")
	var out strings.Builder
	if err := benchmark(&out, "roarr,sonarr-season,roarr", 1, time.Second, 0, path); err != nil {
		t.Fatal(err)
	}
	summary := strings.Join(strings.Fields(out.String()), " ")
	if strings.Count(summary, "first= - p90= -") != 5 || strings.Count(summary, "0/2") != 4 || !strings.Contains(summary, "0/1") {
		t.Errorf("empty runs should have no latency sample: %s", out.String())
	}
	rows := readResults(t, path)
	want := []string{"roarr-cold", "roarr-warm", "sonarr-season", "roarr-cold", "roarr-warm"}
	if len(rows) != len(want) {
		t.Fatalf("got %d runs, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		if row.Strategy != want[i] || row.Target != "The Expanse S02E01" || row.Failed != 0 || row.Requests != 0 {
			t.Errorf("run %d: %+v", i, row)
		}
	}
	if err := benchmark(io.Discard, "sonarr-season", 1, time.Second, 0, dir); err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("writing to a directory: %v", err)
	}
}

func readResults(t *testing.T, path string) []result {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []result
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestMediansUseOnlyObservedLatencies(t *testing.T) {
	var out strings.Builder
	printMedians(&out, []string{"mixed", "empty"}, []result{
		{Strategy: "mixed", All: time.Second, Failed: 1},
		{Strategy: "mixed", All: 2 * time.Second, Requests: 1},
		{Strategy: "mixed", First: time.Second, P90: 3 * time.Second, All: 4 * time.Second, Count: 3, Requests: 2, Failed: 1},
		{Strategy: "mixed", First: 3 * time.Second, P90: 5 * time.Second, All: 6 * time.Second, Count: 7, Requests: 4},
		{Strategy: "empty", All: 9 * time.Second, Requests: 1},
	})
	got := strings.Join(strings.Fields(out.String()), " ")
	if !strings.HasSuffix(got, "mixed 2.00s 4.00s 3.00s 1.5 1.5 2/4 empty - - 9.00s 0 1 0/1") {
		t.Error(out.String())
	}
}

func TestBenchmarkRejectsMissingTargets(t *testing.T) {
	for _, series := range []string{`[{"id":2,"tvdbId":81189}]`, `[{"id":1,"tvdbId":280619}]`} {
		t.Run(series, func(t *testing.T) {
			fakeLab(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/api/v1/indexer", "/api/v3/episode?seriesId=1":
					fmt.Fprint(w, "[]")
				case "/api/v3/series":
					fmt.Fprint(w, series)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			})
			var out strings.Builder
			if err := benchmark(&out, "roarr", 1, time.Second, 0, ""); err == nil || out.Len() != 0 {
				t.Errorf("error=%v output=%q", err, out.String())
			}
		})
	}
}

func TestFanoutCountsBatchesAndFailures(t *testing.T) {
	fakeLab(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/indexer":
			fmt.Fprint(w, `[{"id":1,"enable":true,"capabilities":{"tvSearchParams":["tvdbId"]}},{"id":2,"enable":true},{"id":3,"enable":true}]`)
		case "/api/v3/series":
			fmt.Fprint(w, `[{"id":7,"tvdbId":280619}]`)
		case "/api/v3/episode":
			fmt.Fprint(w, `[{"id":9,"seasonNumber":1,"episodeNumber":1}]`)
		case "/stats/reset":
		case "/stats":
			fmt.Fprint(w, "[{}, {}, {}]")
		case "/api/v1/search":
			if r.Header.Get("X-Api-Key") != prowlarrKey {
				t.Error("missing Prowlarr key")
			}
			switch q.Get("indexerIds") {
			case "1":
				if !strings.Contains(q.Get("query"), "TvdbId:280619") {
					t.Errorf("bad query %v", q)
				}
				fmt.Fprint(w, "[{},{}]")
			case "2":
				if !strings.Contains(q.Get("query"), "The Expanse") {
					t.Errorf("bad query %v", q)
				}
				fmt.Fprint(w, "[{}]")
			default:
				http.Error(w, "down", 503)
			}
		case "/1/api":
			if q.Get("tvdbid") != "280619" || q.Get("apikey") != prowlarrKey {
				t.Errorf("bad query %v", q)
			}
			fmt.Fprint(w, "<rss><channel><item/><item><title>A</title></item></channel></rss>")
		case "/2/api":
			if q.Get("q") != "The Expanse" {
				t.Errorf("bad query %v", q)
			}
			fmt.Fprint(w, "<rss><channel><item/></channel></rss>")
		case "/3/api":
			fmt.Fprint(w, "<rss>")
		default:
			t.Errorf("unexpected request %v", r.URL)
		}
	})
	path := filepath.Join(t.TempDir(), "runs.json")
	if err := benchmark(io.Discard, "fanout-json,fanout-torznab", 1, time.Second, 0, path); err != nil {
		t.Fatal(err)
	}
	rows := readResults(t, path)
	if len(rows) != 2 || rows[0].Strategy != "fanout-json" || rows[1].Strategy != "fanout-torznab" {
		t.Fatalf("unexpected strategies: %+v", rows)
	}
	for _, r := range rows {
		if r.Count != 3 || r.Requests != 3 || r.Failed != 1 || r.First <= 0 || r.First > r.P90 || r.P90 > r.All {
			t.Errorf("unexpected measurement: %+v", r)
		}
	}
}

func TestSeasonSearchAndInterruptedRepeat(t *testing.T) {
	calls := 0
	fakeLab(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/stats/reset", "/stats":
			fmt.Fprint(w, "[]")
		case "/api/v3/series":
			fmt.Fprint(w, `[{"id":37,"tvdbId":280619}]`)
		case "/api/v3/episode?seriesId=37":
			fmt.Fprint(w, `[{"id":8,"seasonNumber":2,"episodeNumber":2},{"id":7,"seasonNumber":2,"episodeNumber":1},{"id":9,"seasonNumber":3,"episodeNumber":1}]`)
		case "/api/search?kind=tv&id=37&seasons=2":
			calls++
			fmt.Fprintln(w, `data: {"type":"batch","batch":{},"releases":[{"key":"a","score":60,"covers":[7]}]}`)
			if calls == 1 {
				fmt.Fprintln(w, `data: {"type":"batch","batch":{},"releases":[{"key":"b","score":70,"covers":[8]}]}`)
				fmt.Fprintln(w, `data: {"type":"done"}`)
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	path := filepath.Join(t.TempDir(), "runs.json")
	if err := benchmark(io.Discard, "roarr-pack", 1, time.Second, 0, path); err != nil {
		t.Fatal(err)
	}
	rows := readResults(t, path)
	if len(rows) != 2 || rows[0].Strategy != "roarr-pack-cold" || rows[1].Strategy != "roarr-pack-warm" {
		t.Fatal(rows)
	}
	var out strings.Builder
	if err := replay(&out, path); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "replay roarr-pack-") != 2 {
		t.Fatal(out.String())
	}
	cold, warm := rows[0], rows[1]
	if cold.Target != "The Expanse S02" || cold.Stream.FirstFull == 0 || cold.All == 0 || cold.Failed != 0 {
		t.Fatalf("season: %+v %+v", cold, cold.Stream)
	}
	if warm.Stream.FirstPick == 0 || warm.Stream.FirstFull != 0 || warm.P90 != 0 || warm.All != 0 || warm.Failed != 1 {
		t.Fatalf("interrupted repeat: %+v %+v", warm, warm.Stream)
	}
}

func TestReplayUsesRecordedArrivalsAndReplansCrossPosts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.json")
	for _, bad := range []string{`[]`, `[{"Stream":{"FirstPick":1}}]`, `[{"Stream":{"Wanted":[7]},"Count":1}]`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if err := replay(io.Discard, path); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	data := `[{"Strategy":"roarr-cold","Target":"S01","Count":1,"Stream":{
 "Wanted":[7],"FirstPick":1000000,"FirstFull":1000000,
 "Updates":[{"At":1000000,"Options":[{"Key":"a","Rejected":true,"Score":80,"Covers":[7]}]},
 {"At":3000000,"Options":[{"Key":"a","Score":80,"Covers":[7]}]}]}}]`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := replay(&out, path); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "pick 1.00ms → 3.00ms, full 1.00ms → 3.00ms") {
		t.Fatal(out.String())
	}
}
