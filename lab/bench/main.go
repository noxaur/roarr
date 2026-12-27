// Command bench measures how quickly different search strategies return
// release results from the lab stack (see lab/docker-compose.yml).
//
// Strategies:
//
//	sonarr-episode   GET Sonarr /api/v3/release?episodeId=  (what roarr used at first)
//	sonarr-season    GET Sonarr /api/v3/release?seriesId=&seasonNumber=
//	prowlarr-all     one aggregated Prowlarr /api/v1/search across every indexer
//	fanout-json      one Prowlarr /api/v1/search per indexer, in parallel, caps-aware
//	fanout-torznab   one Prowlarr /{id}/api Torznab call per indexer, in parallel
//	roarr            roarr's own /api/search event stream, reported as two rows:
//	                 roarr-cold, then roarr-warm for the same search repeated at once
//
// For every run it records time-to-first-result, time until 90% of the final
// result count was known, time-to-complete, and how many upstream indexer
// requests the strategy cost (from mockindexer /stats).
//
// Each run searches the first episode of a different season. roarr caches
// the episode query and its season query, so a second episode of one season
// would not be a cold run.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	sonarrURL   = "http://localhost:8989"
	sonarrKey   = "0123456789abcdef0123456789abcd01"
	prowlarrURL = "http://localhost:9696"
	prowlarrKey = "0123456789abcdef0123456789abcd03"
	roarrURL    = "http://localhost:3847"
	mockURL     = "http://localhost:9117"
	client      = &http.Client{Timeout: 150 * time.Second}
)

type target struct {
	SeriesID  int
	Title     string
	TVDB      int
	Season    int
	Episode   int
	EpisodeID int
}

type indexer struct {
	ID       int
	IDSearch bool
}

type result struct {
	Strategy string
	Target   string
	First    time.Duration
	P90      time.Duration
	All      time.Duration
	Count    int
	Requests int
	Failed   int
}

func get(u, key string, out any) error {
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("X-Api-Key", key)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		b, _ := io.ReadAll(res.Body)
		return fmt.Errorf("%s: %d %s", u, res.StatusCode, b[:min(len(b), 200)])
	}
	if out == nil {
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// arrival tracks when each batch of results showed up.
type arrival struct {
	mu    sync.Mutex
	start time.Time
	marks []mark
}

type mark struct {
	at time.Duration
	n  int
}

func (a *arrival) add(n int) {
	a.mu.Lock()
	a.marks = append(a.marks, mark{time.Since(a.start), n})
	a.mu.Unlock()
}

func (a *arrival) summarize(r *result) {
	total := 0
	for _, m := range a.marks {
		total += m.n
	}
	r.Count = total
	seen := 0
	for _, m := range a.marks {
		if m.n > 0 && r.First == 0 {
			r.First = m.at
		}
		seen += m.n
		if r.P90 == 0 && float64(seen) >= 0.9*float64(total) && total > 0 {
			r.P90 = m.at
		}
	}
}

func run(name string, t target, fn func(*arrival) int) (result, error) {
	if err := get(mockURL+"/stats/reset", "", nil); err != nil {
		return result{}, fmt.Errorf("reset mock stats: %w", err)
	}
	a := &arrival{start: time.Now()}
	failed := fn(a)
	r := result{Strategy: name, Target: fmt.Sprintf("%s S%02dE%02d", t.Title, t.Season, t.Episode), All: time.Since(a.start), Failed: failed}
	a.summarize(&r)
	var stats []json.RawMessage
	if err := get(mockURL+"/stats", "", &stats); err != nil {
		return result{}, fmt.Errorf("read mock stats: %w", err)
	}
	r.Requests = len(stats)
	return r, nil
}

func jsonSearch(u, key string) func(*arrival) int {
	return func(a *arrival) int {
		var rel []json.RawMessage
		if err := get(u, key, &rel); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		a.add(len(rel))
		return 0
	}
}

func prowlarrQuery(t target, byID bool, ixs ...indexer) string {
	v := url.Values{}
	v.Set("type", "tvsearch")
	v.Set("limit", "100")
	v.Add("categories", "5000")
	if byID {
		v.Set("query", fmt.Sprintf("{TvdbId:%d}{Season:%02d}{Episode:%02d}", t.TVDB, t.Season, t.Episode))
	} else {
		v.Set("query", fmt.Sprintf("%s {Season:%02d}{Episode:%02d}", t.Title, t.Season, t.Episode))
	}
	for _, ix := range ixs {
		v.Add("indexerIds", fmt.Sprint(ix.ID))
	}
	return prowlarrURL + "/api/v1/search?" + v.Encode()
}

func fanout(ixs []indexer, timeout time.Duration, fetch func(*http.Client, indexer, *arrival) bool) func(*arrival) int {
	return func(a *arrival) int {
		var wg sync.WaitGroup
		var failed atomic.Int32
		c := &http.Client{Timeout: timeout}
		for _, ix := range ixs {
			wg.Go(func() {
				if !fetch(c, ix, a) {
					failed.Add(1)
				}
			})
		}
		wg.Wait()
		return int(failed.Load())
	}
}

func (t target) fanoutJSON(c *http.Client, ix indexer, a *arrival) bool {
	req, _ := http.NewRequest("GET", prowlarrQuery(t, ix.IDSearch, ix), nil)
	req.Header.Set("X-Api-Key", prowlarrKey)
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var rel []json.RawMessage
	if res.StatusCode >= 300 || json.NewDecoder(res.Body).Decode(&rel) != nil {
		return false
	}
	a.add(len(rel))
	return true
}

func (t target) fanoutTorznab(c *http.Client, ix indexer, a *arrival) bool {
	v := url.Values{}
	v.Set("t", "tvsearch")
	v.Set("cat", "5000")
	v.Set("limit", "100")
	v.Set("apikey", prowlarrKey)
	v.Set("season", fmt.Sprint(t.Season))
	v.Set("ep", fmt.Sprint(t.Episode))
	if ix.IDSearch {
		v.Set("tvdbid", fmt.Sprint(t.TVDB))
	} else {
		v.Set("q", t.Title)
	}
	res, err := c.Get(fmt.Sprintf("%s/%d/api?%s", prowlarrURL, ix.ID, v.Encode()))
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var feed struct {
		Items []struct{} `xml:"channel>item"`
	}
	if res.StatusCode >= 300 || xml.NewDecoder(res.Body).Decode(&feed) != nil {
		return false
	}
	a.add(len(feed.Items))
	return true
}

// streamSearch reads a roarr /api/search event stream until its done event
// and marks each batch with the number of releases not seen before (a batch
// repeats a release when another indexer has it too). It returns how many
// batches came from roarr's cache and how many indexer queries failed.
func streamSearch(u string, a *arrival) (cached, failed int, err error) {
	res, err := client.Get(u)
	if err != nil {
		return 0, 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		return 0, 0, fmt.Errorf("%s: %d %s", u, res.StatusCode, b[:min(len(b), 200)])
	}
	seen := map[string]bool{}
	br := bufio.NewReader(res.Body)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return cached, failed, fmt.Errorf("%s: stream ended before done: %w", u, err)
		}
		data, ok := bytes.CutPrefix(line, []byte("data: "))
		if !ok {
			continue // blank separator or ": ping"
		}
		var ev struct {
			Type  string `json:"type"`
			Batch *struct {
				Cached bool   `json:"cached"`
				Error  string `json:"error"`
			} `json:"batch"`
			Releases []struct {
				Key string `json:"key"`
			} `json:"releases"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return cached, failed, fmt.Errorf("%s: %w", u, err)
		}
		switch ev.Type {
		case "batch":
			if ev.Batch != nil && ev.Batch.Cached {
				cached++
			}
			if ev.Batch != nil && ev.Batch.Error != "" {
				failed++
			}
			n := 0
			for _, r := range ev.Releases {
				if !seen[r.Key] {
					seen[r.Key] = true
					n++
				}
			}
			a.add(n)
		case "error":
			return cached, failed, fmt.Errorf("%s: %s", u, ev.Error)
		case "done":
			return cached, failed, nil
		}
	}
}

func roarrSearch(t target, cold bool) func(*arrival) int {
	return func(a *arrival) int {
		cached, failed, err := streamSearch(fmt.Sprintf("%s/api/search?kind=tv&id=%d&episodes=%d", roarrURL, t.SeriesID, t.EpisodeID), a)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return failed + 1
		}
		if cold && cached > 0 {
			fmt.Fprintf(os.Stderr, "roarr-cold: %d batches came from roarr's cache; restart the lab roarr for a cold run\n", cached)
		}
		return failed
	}
}

func main() {
	strategies := flag.String("s", "sonarr-episode,sonarr-season,prowlarr-all,fanout-json,fanout-torznab,roarr", "strategies to run")
	runs := flag.Int("n", 6, "episodes per strategy, at most one per season")
	perIndexer := flag.Duration("timeout", 12*time.Second, "per-indexer budget for fan-out strategies")
	jsonOut := flag.String("json", "", "write raw results here")
	flag.Parse()
	const indexerCooldown = 2 * time.Second
	if err := benchmark(os.Stdout, *strategies, *runs, *perIndexer, indexerCooldown, *jsonOut); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func benchmark(out io.Writer, strategies string, runs int, perIndexer, cooldown time.Duration, jsonOut string) error {
	var ixRaw []struct {
		ID           int  `json:"id"`
		Enable       bool `json:"enable"`
		Capabilities struct {
			TVSearchParams []string `json:"tvSearchParams"`
		} `json:"capabilities"`
	}
	if err := get(prowlarrURL+"/api/v1/indexer", prowlarrKey, &ixRaw); err != nil {
		return err
	}
	var ixs []indexer
	for _, i := range ixRaw {
		if !i.Enable {
			continue
		}
		ixs = append(ixs, indexer{ID: i.ID, IDSearch: slices.Contains(i.Capabilities.TVSearchParams, "tvdbId")})
	}

	const tvdb = 280619
	var series []struct {
		ID   int `json:"id"`
		TVDB int `json:"tvdbId"`
	}
	if err := get(sonarrURL+"/api/v3/series", sonarrKey, &series); err != nil {
		return err
	}
	var seriesID int
	for _, show := range series {
		if show.TVDB == tvdb {
			seriesID = show.ID
			break
		}
	}
	if seriesID == 0 {
		return fmt.Errorf("The Expanse (TVDB %d) is missing from Sonarr", tvdb)
	}
	var eps []struct {
		ID            int `json:"id"`
		SeasonNumber  int `json:"seasonNumber"`
		EpisodeNumber int `json:"episodeNumber"`
	}
	if err := get(fmt.Sprintf("%s/api/v3/episode?seriesId=%d", sonarrURL, seriesID), sonarrKey, &eps); err != nil {
		return err
	}
	var targets []target
	for _, e := range eps {
		if e.SeasonNumber > 0 && e.EpisodeNumber == 1 && len(targets) < runs {
			targets = append(targets, target{SeriesID: seriesID, Title: "The Expanse", TVDB: tvdb, Season: e.SeasonNumber, Episode: e.EpisodeNumber, EpisodeID: e.ID})
		}
	}

	if len(targets) == 0 {
		return fmt.Errorf("no first episodes of The Expanse to benchmark (n=%d)", runs)
	}

	var all []result
	var labels []string
	for _, strategy := range strings.Split(strategies, ",") {
		names := []string{strategy}
		if strategy == "roarr" {
			names = []string{"roarr-cold", "roarr-warm"}
		}
		labels = append(labels, names...)
		for _, t := range targets {
			// Prowlarr rate-limits each host. Keep the previous trial's wait
			// outside the timer and the warm repeat immediately after cold.
			if len(all) > 0 {
				time.Sleep(cooldown)
			}
			for _, name := range names {
				var search func(*arrival) int
				switch strategy {
				case "sonarr-episode":
					search = jsonSearch(fmt.Sprintf("%s/api/v3/release?episodeId=%d", sonarrURL, t.EpisodeID), sonarrKey)
				case "sonarr-season":
					search = jsonSearch(fmt.Sprintf("%s/api/v3/release?seriesId=%d&seasonNumber=%d", sonarrURL, t.SeriesID, t.Season), sonarrKey)
				case "prowlarr-all":
					search = jsonSearch(prowlarrQuery(t, false, ixs...), prowlarrKey)
				case "fanout-json":
					search = fanout(ixs, perIndexer, t.fanoutJSON)
				case "fanout-torznab":
					search = fanout(ixs, perIndexer, t.fanoutTorznab)
				case "roarr":
					search = roarrSearch(t, name == "roarr-cold")
				default:
					return fmt.Errorf("unknown strategy %q", name)
				}
				r, err := run(name, t, search)
				if err != nil {
					return err
				}
				first, p90 := latencies(r.Count, r.First.Seconds(), r.P90.Seconds())
				fmt.Fprintf(out, "%-15s %-22s first=%7s p90=%7s all=%6.2fs results=%4d reqs=%3d failed=%d\n", r.Strategy, r.Target, first, p90, r.All.Seconds(), r.Count, r.Requests, r.Failed)
				all = append(all, r)
			}
		}
	}

	printMedians(out, labels, all)
	if jsonOut != "" {
		b, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			return fmt.Errorf("encode %s: %w", jsonOut, err)
		}
		return os.WriteFile(jsonOut, b, 0o644)
	}
	return nil
}

func printMedians(out io.Writer, labels []string, all []result) {
	fmt.Fprintln(out, "\nmedians")
	fmt.Fprintf(out, "%-15s %8s %8s %8s %8s %6s %8s\n", "strategy", "first", "p90", "all", "results", "reqs", "nonempty")
	for _, name := range labels {
		var f, p, a, c, q []float64
		for _, r := range all {
			if r.Strategy != name {
				continue
			}
			if r.Count > 0 {
				f = append(f, r.First.Seconds())
				p = append(p, r.P90.Seconds())
			}
			a = append(a, r.All.Seconds())
			c = append(c, float64(r.Count))
			q = append(q, float64(r.Requests))
		}
		first, p90 := latencies(len(f), median(f), median(p))
		fmt.Fprintf(out, "%-15s %8s %8s %7.2fs %8g %6g %5d/%d\n", name, first, p90, median(a), median(c), median(q), len(f), len(a))
	}
}

func latencies(count int, first, p90 float64) (string, string) {
	if count == 0 {
		return "-", "-"
	}
	return fmt.Sprintf("%.2fs", first), fmt.Sprintf("%.2fs", p90)
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	slices.Sort(xs)
	return (xs[(len(xs)-1)/2] + xs[len(xs)/2]) / 2
}
