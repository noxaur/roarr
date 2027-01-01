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
//	roarr-pack       the same pair for a whole season
//
// For every run it records time-to-first-result, time until 90% of the final
// result count was known, time-to-complete, and how many upstream indexer
// requests the strategy cost (from mockindexer /stats).
//
// Each run searches a different season or its first episode. roarr caches
// the episode query and its season query, so a second episode of one season
// would not be a cold run.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/search"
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
	Episode   int // zero searches a whole season
	EpisodeID int
	SeasonIDs []int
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
	Stream   *streamTiming `json:",omitempty"`
}

type planBatch struct {
	At      time.Duration
	Options []release.Option
}

type streamTiming struct {
	Wanted          []int
	Updates         []planBatch
	Schedule        time.Duration
	FirstPick       time.Duration
	FirstFull       time.Duration
	FirstIndexer    string
	FirstUpstreamMS int
	Cached          int
	Batches         int
	done            time.Duration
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
	mu     sync.Mutex
	start  time.Time
	marks  []mark
	wanted []int
	stream *streamTiming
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
	if a.stream != nil {
		r.Stream, r.All = a.stream, a.stream.done
		if r.All == 0 {
			r.P90 = 0 // An interrupted stream has no final count.
		}
		if t.Episode == 0 {
			r.Target = fmt.Sprintf("%s S%02d", t.Title, t.Season)
		}
	}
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

type timedBatch struct {
	at       time.Duration
	upstream search.Batch
	raw      json.RawMessage
}

// Timestamp each data line before decoding. Leave the release lists for
// replay so planning cannot delay the next arrival or the completion time.
func (tr *streamTiming) capture(u string, start time.Time) ([]timedBatch, error) {
	res, err := client.Get(u)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		return nil, fmt.Errorf("%s: %d %s", u, res.StatusCode, b[:min(len(b), 200)])
	}
	var batches []timedBatch
	br := bufio.NewReader(res.Body)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return batches, fmt.Errorf("%s: stream ended before done: %w", u, err)
		}
		data, ok := bytes.CutPrefix(line, []byte("data: "))
		if !ok {
			continue // blank separator or ": ping"
		}
		at := time.Since(start)
		var ev struct {
			Type     string
			Batch    search.Batch
			Releases json.RawMessage
			Error    string
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return batches, fmt.Errorf("%s: %w", u, err)
		}
		switch ev.Type {
		case "plan":
			tr.Schedule = at
		case "batch":
			batches = append(batches, timedBatch{at, ev.Batch, ev.Releases})
		case "error":
			return batches, fmt.Errorf("%s: %s", u, ev.Error)
		case "done":
			tr.done = at
			return batches, nil
		}
	}
}

func streamSearch(u string, a *arrival) (cached, failed int, err error) {
	timing := &streamTiming{Wanted: a.wanted}
	a.stream = timing
	batches, err := timing.capture(u, a.start)
	timing.Batches = len(batches)

	for _, b := range batches {
		if b.upstream.Cached {
			timing.Cached++
		}
		if b.upstream.Error != "" {
			failed++
		}
		if len(b.raw) == 0 {
			continue
		}
		var updates []release.Option
		if decodeErr := json.Unmarshal(b.raw, &updates); decodeErr != nil {
			timing.done = 0
			err = fmt.Errorf("%s: %w", u, decodeErr)
			break
		}
		if len(updates) == 0 {
			continue
		}
		if len(timing.Updates) == 0 {
			timing.FirstIndexer, timing.FirstUpstreamMS = b.upstream.Indexer, b.upstream.MS
		}
		timing.Updates = append(timing.Updates, planBatch{b.at, updates})
	}
	timing.FirstPick, timing.FirstFull, a.marks = timing.plan()
	return timing.Cached, failed, err
}

func (tr *streamTiming) plan() (pick, full time.Duration, marks []mark) {
	seen := map[string]release.Option{}
	allowed := release.WithinSelection(tr.Wanted)
	for _, b := range tr.Updates {
		before := len(seen)
		for _, r := range b.Options {
			r.Rejected = r.Rejected || !allowed(r.Covers)
			seen[r.Key] = r // A cross-post can improve a previous result.
		}
		marks = append(marks, mark{b.At, len(seen) - before})
		if full != 0 {
			continue
		}
		// Match Session.All's tie order.
		opts := slices.Collect(maps.Values(seen))
		slices.SortFunc(opts, func(x, y release.Option) int {
			return cmp.Or(cmp.Compare(y.Score, x.Score), cmp.Compare(x.Key, y.Key))
		})
		plan := release.PlanEpisodes(tr.Wanted, opts)
		if len(plan.Picks) > 0 {
			if pick == 0 {
				pick = b.At
			}
			if len(plan.Missing) == 0 {
				full = b.At
			}
		}
	}
	return pick, full, marks
}

func replay(out io.Writer, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var rows []result
	if err := json.Unmarshal(data, &rows); err != nil {
		return err
	}
	count := 0
	for _, r := range rows {
		tr := r.Stream
		if tr == nil {
			continue
		}
		if len(tr.Wanted) == 0 || (r.Count > 0 && len(tr.Updates) == 0) {
			return fmt.Errorf("%s: missing planner inputs for %s", path, r.Target)
		}
		pick, full, _ := tr.plan()
		if _, err := fmt.Fprintf(out, "replay %s %s recorded → current: pick %s → %s, full %s → %s\n", r.Strategy, r.Target, latency(tr.FirstPick), latency(pick), latency(tr.FirstFull), latency(full)); err != nil {
			return err
		}
		count++
	}
	if count == 0 {
		return fmt.Errorf("%s: no roarr streams to replay", path)
	}
	return nil
}

func roarrSearch(t target, cold bool) func(*arrival) int {
	return func(a *arrival) int {
		q := fmt.Sprintf("episodes=%d", t.EpisodeID)
		a.wanted = []int{t.EpisodeID}
		if t.Episode == 0 {
			q = fmt.Sprintf("seasons=%d", t.Season)
			a.wanted = t.SeasonIDs
		}
		cached, failed, err := streamSearch(fmt.Sprintf("%s/api/search?kind=tv&id=%d&%s", roarrURL, t.SeriesID, q), a)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return failed + 1
		}
		if cold && cached > 0 {
			fmt.Fprintf(os.Stderr, "cold: %d batches came from roarr's cache; restart the lab roarr for a cold run\n", cached)
		}
		return failed
	}
}

func main() {
	strategies := flag.String("s", "sonarr-episode,sonarr-season,prowlarr-all,fanout-json,fanout-torznab,roarr", "strategies to run (also roarr-pack for whole seasons)")
	runs := flag.Int("n", 6, "seasons per strategy")
	perIndexer := flag.Duration("timeout", 12*time.Second, "per-indexer budget for fan-out strategies")
	jsonOut := flag.String("json", "", "write raw results here")
	var replayPath string
	flag.Func("replay", "compare planner milestones offline using a previous -json file", func(path string) error {
		if path == "" {
			return fmt.Errorf("missing replay path")
		}
		replayPath = path
		return nil
	})
	flag.Parse()
	if replayPath != "" {
		if flag.NFlag() != 1 {
			fmt.Fprintln(os.Stderr, "-replay cannot be combined with live benchmark flags")
			os.Exit(1)
		}
		if err := replay(os.Stdout, replayPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	const indexerCooldown = 2 * time.Second
	if err := benchmark(os.Stdout, *strategies, *runs, *perIndexer, indexerCooldown, *jsonOut); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func loadIndexers() ([]indexer, error) {
	var ixRaw []struct {
		ID           int  `json:"id"`
		Enable       bool `json:"enable"`
		Capabilities struct {
			TVSearchParams []string `json:"tvSearchParams"`
		} `json:"capabilities"`
	}
	if err := get(prowlarrURL+"/api/v1/indexer", prowlarrKey, &ixRaw); err != nil {
		return nil, err
	}
	var ixs []indexer
	for _, i := range ixRaw {
		if !i.Enable {
			continue
		}
		ixs = append(ixs, indexer{ID: i.ID, IDSearch: slices.Contains(i.Capabilities.TVSearchParams, "tvdbId")})
	}
	return ixs, nil
}

func benchmark(out io.Writer, strategies string, runs int, perIndexer, cooldown time.Duration, jsonOut string) error {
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
	seasons := make(map[int][]int)
	for _, e := range eps {
		if e.EpisodeNumber > 0 {
			seasons[e.SeasonNumber] = append(seasons[e.SeasonNumber], e.ID)
		}
	}
	var targets []target
	for _, e := range eps {
		if e.SeasonNumber > 0 && e.EpisodeNumber == 1 && len(targets) < runs {
			targets = append(targets, target{SeriesID: seriesID, Title: "The Expanse", TVDB: tvdb, Season: e.SeasonNumber, Episode: e.EpisodeNumber, EpisodeID: e.ID, SeasonIDs: seasons[e.SeasonNumber]})
		}
	}

	if len(targets) == 0 {
		return fmt.Errorf("no first episodes of The Expanse to benchmark (n=%d)", runs)
	}

	var all []result
	var labels []string
	// Only direct Prowlarr strategies need the catalogue. A lookup here
	// before a roarr trial would warm the very endpoint we are timing.
	indexers := sync.OnceValues(loadIndexers)
	for _, strategy := range strings.Split(strategies, ",") {
		var ixs []indexer
		switch strategy {
		case "prowlarr-all", "fanout-json", "fanout-torznab":
			var err error
			ixs, err = indexers()
			if err != nil {
				return err
			}
		}
		names := []string{strategy}
		if strategy == "roarr" || strategy == "roarr-pack" {
			names = []string{strategy + "-cold", strategy + "-warm"}
		}
		labels = append(labels, names...)
		for _, t := range targets {
			if strategy == "roarr-pack" {
				t.Episode = 0
			}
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
				case "roarr", "roarr-pack":
					search = roarrSearch(t, name == strategy+"-cold")
				default:
					return fmt.Errorf("unknown strategy %q", name)
				}
				r, err := run(name, t, search)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "%-15s %-22s first=%8s p90=%8s all=%8s results=%4d reqs=%3d failed=%d", r.Strategy, r.Target, latency(r.First), latency(r.P90), latency(r.All), r.Count, r.Requests, r.Failed)
				if tr := r.Stream; tr != nil {
					fmt.Fprintf(out, " schedule=%s pick=%s full=%s cached=%d/%d", latency(tr.Schedule), latency(tr.FirstPick), latency(tr.FirstFull), tr.Cached, tr.Batches)
				}
				fmt.Fprintln(out)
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
	duration := func(xs []float64) string { return latency(time.Duration(median(xs))) }
	for _, name := range labels {
		var f, p, a, c, q []float64
		for _, r := range all {
			if r.Strategy != name {
				continue
			}
			if r.First > 0 {
				f = append(f, float64(r.First))
			}
			if r.P90 > 0 {
				p = append(p, float64(r.P90))
			}
			if r.All > 0 {
				a = append(a, float64(r.All))
			}
			c = append(c, float64(r.Count))
			q = append(q, float64(r.Requests))
		}
		fmt.Fprintf(out, "%-15s %8s %8s %8s %8g %6g %5d/%d\n", name, duration(f), duration(p), duration(a), median(c), median(q), len(f), len(c))
	}
}

func latency(d time.Duration) string {
	if d == 0 {
		return "-"
	}
	if d < time.Second {
		return fmt.Sprintf("%.2fms", d.Seconds()*1000)
	}
	return fmt.Sprintf("%.2fs", d.Seconds())
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	slices.Sort(xs)
	return (xs[(len(xs)-1)/2] + xs[len(xs)/2]) / 2
}
