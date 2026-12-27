package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
)

func TestWatchPlanMatchesLikeTheImporter(t *testing.T) {
	episodes := []arr.Episode{
		{ID: 101, SeasonNumber: 1, EpisodeNumber: 1, HasFile: true},
		{ID: 205, SeasonNumber: 2, EpisodeNumber: 5},
		{ID: 206, SeasonNumber: 2, EpisodeNumber: 6},
		{ID: 301, SeasonNumber: 3, EpisodeNumber: 1},
	}
	sonarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/api/v3") {
		case "/series/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "title": "Show"})
		case "/episode":
			_ = json.NewEncoder(w).Encode(episodes)
		case "/episodefile":
			_, _ = w.Write([]byte("[]"))
		case "/queue":
			_ = json.NewEncoder(w).Encode(map[string]any{"totalRecords": 0, "records": []any{}})
		default:
			http.Error(w, "unexpected "+r.URL.Path, 404)
		}
	}))
	defer sonarr.Close()
	var mu sync.Mutex
	prio := map[int]int{} // file index -> priority roarr set
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/app/webapiVersion" {
			fmt.Fprint(w, "2.11.0")
			return
		}
		if r.URL.Path != "/api/v2/torrents/filePrio" {
			http.Error(w, "unexpected "+r.URL.Path, 404)
			return
		}
		p, _ := strconv.Atoi(r.FormValue("priority"))
		mu.Lock()
		defer mu.Unlock()
		for _, id := range strings.Split(r.FormValue("id"), "|") {
			n, _ := strconv.Atoi(id)
			prio[n] = p
		}
	}))
	defer qb.Close()
	a := &App{details: map[string]cachedDetail{}}
	a.clients = &Clients{Sonarr: arr.NewSonarr(sonarr.URL, "k"), QBit: qbit.New(qb.URL, "", "")}
	w := newWatchFirst(a, t.TempDir())

	j := &WatchJob{Hash: "abc", Title: "Show.S01-S03.1080p.BluRay.x264-GRP", SeriesID: 7}
	w.plan(context.Background(), a.clients, j, []qbit.File{
		{Index: 0, Name: "Show.S01-S03/Season 1/Show.S01E01.mkv"}, // already in the library
		{Index: 1, Name: "Show.S01-S03/Season 2/05.mkv"},
		{Index: 2, Name: "Show.S01-S03/Season 2/Episode 06.mkv.!qB"},
		{Index: 3, Name: "Show.S01-S03/Season 3/Show.S03E01.m2ts"},
		{Index: 4, Name: "Show.S01-S03/Sample/Show.S02E05.mkv"},
		{Index: 5, Name: "Show.S01-S03/Extras/Making Of.mkv"},
		{Index: 6, Name: "Show.S01-S03/Show.nfo"},
	})

	type mapped struct {
		Index   int
		Name    string
		IDs     []int
		Skipped bool
	}
	var got []mapped
	for _, f := range j.Files {
		got = append(got, mapped{f.Index, f.Name, f.EpisodeIDs, f.Skipped})
	}
	want := []mapped{
		{0, "Show.S01-S03/Season 1/Show.S01E01.mkv", []int{101}, true},
		{1, "Show.S01-S03/Season 2/05.mkv", []int{205}, false},
		{2, "Show.S01-S03/Season 2/Episode 06.mkv", []int{206}, false},
		{3, "Show.S01-S03/Season 3/Show.S03E01.m2ts", []int{301}, false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("files:\n got %+v\nwant %+v", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	var skipped []int
	for idx, p := range prio {
		if p != qbit.PrioSkip {
			t.Errorf("file %d got priority %d", idx, p)
		}
		skipped = append(skipped, idx)
	}
	sort.Ints(skipped)
	if !reflect.DeepEqual(skipped, []int{0, 4, 5}) {
		t.Errorf("skip priority on %v, want [0 4 5]", skipped)
	}
}

func TestWatchMarkImportedBySonarr(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v3/episode" || r.URL.Query().Get("seriesId") != "7" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		n := gets.Add(1)
		if n == 1 {
			http.Error(rw, "unavailable", 503)
			return
		}
		_ = json.NewEncoder(rw).Encode([]arr.Episode{{ID: 101, HasFile: true}, {ID: 102, HasFile: n >= 3}})
	}))
	defer srv.Close()
	sonarr := arr.NewSonarr(srv.URL, "k")
	a := testApp(t, &Clients{})
	w := newWatchFirst(a, t.TempDir())
	j := &WatchJob{SeriesID: 7, Files: []WatchFile{
		{EpisodeIDs: []int{101, 102}},
		{EpisodeIDs: []int{101}, Skipped: true},
		{EpisodeIDs: []int{101}, Imported: true, ImportedAt: "earlier"},
		{},
	}}
	a.details["tv:7"] = cachedDetail{at: time.Now(), series: &SeriesDetail{}}
	check := func(stage string, want int32) {
		t.Helper()
		before := gets.Load()
		w.markImportedBySonarr(t.Context(), sonarr, j)
		got := gets.Load() - before
		if got != want {
			t.Errorf("%s: %d Sonarr GETs, want %d", stage, got, want)
		}
	}
	for _, stage := range []string{"read failed", "only one episode on disk"} {
		check(stage, 1)
		if _, cached := a.details["tv:7"]; !cached || j.Files[0].Imported || j.Files[0].ImportedAt != "" {
			t.Errorf("%s: file %+v, cached %v", stage, j.Files[0], cached)
		}
	}
	check("both episodes on disk", 1)
	if _, cached := a.details["tv:7"]; cached || !j.Files[0].Imported || j.Files[0].ImportedAt == "" {
		t.Errorf("complete file %+v, cached %v", j.Files[0], cached)
	}
	check("nothing to check", 0)
	if j.Files[1].Imported || j.Files[2].ImportedAt != "earlier" || j.Files[3].Imported {
		t.Errorf("changed skipped, imported or unmapped files: %+v", j.Files[1:])
	}
	j.Files = []WatchFile{{EpisodeIDs: []int{101}, Error: "manual import failed"}}
	check("manual import failed", 1)
	if !j.Files[0].Imported {
		t.Errorf("missed Sonarr import after a manual import error")
	}
}

func TestWatchConcurrentSavesKeepEveryJob(t *testing.T) {
	dir := t.TempDir()
	a := &App{details: map[string]cachedDetail{}}
	w := newWatchFirst(a, dir)
	trackConcurrently(t, func(hash string) { w.Track(WatchJob{Hash: hash, Kind: media.TV}) })
	if got := len(newWatchFirst(a, dir).Jobs()); got != 2 {
		t.Fatalf("watch.json holds %d jobs, want 2", got)
	}
}

// Delay just the older snapshot so a concurrent write can overtake it
// if saves stop being serialized.
func trackConcurrently(t *testing.T, track func(string)) {
	t.Helper()
	writing := make(chan struct{})
	orig := writeJobs
	defer func() { writeJobs = orig }()
	writeJobs = func(name string, b []byte, perm os.FileMode) error {
		if strings.Count(string(b), `"hash"`) == 1 {
			close(writing)
			time.Sleep(10 * time.Millisecond)
		}
		return orig(name, b, perm)
	}
	var wg sync.WaitGroup
	wg.Go(func() { track("a") })
	select {
	case <-writing:
		track("b")
	case <-time.After(2 * time.Second):
		t.Error("first snapshot was never written")
	}
	wg.Wait()
}

func testWatch(t *testing.T, handler http.HandlerFunc) *WatchFirst {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k"), QBit: qbit.New(srv.URL, "", "")})
	return newWatchFirst(a, t.TempDir())
}

func TestWatchTickSharesQueueForMissingHashes(t *testing.T) {
	var pages, polls atomic.Int32
	w := testWatch(t, func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/queue":
			pages.Add(1)
			switch r.URL.Query().Get("page") {
			case "1":
				fmt.Fprint(rw, `{"totalRecords":5,"records":[
					{"seriesId":8,"title":"Show.S01","downloadId":"WRONG"},
					{"seriesId":7,"title":"Show.S01","downloadId":""},
					{"seriesId":7,"title":"SHOW.S01","downloadId":"ABC"}]}`)
			case "2":
				fmt.Fprint(rw, `{"totalRecords":5,"records":[
					{"seriesId":7,"title":"Show.S01","downloadId":"LATER"},
					{"seriesId":7,"title":"Show.S02","downloadId":"DEF"}]}`)
			default:
				t.Errorf("unexpected page: %s", r.URL)
			}
		case "/api/v2/torrents/info":
			polls.Add(1)
			fmt.Fprint(rw, "[]")
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	})
	w.Track(WatchJob{Title: "Show.S01", SeriesID: 7})
	w.Track(WatchJob{Title: "Show.S02", SeriesID: 7})
	w.tick(t.Context())
	if pages.Load() != 2 || polls.Load() != 2 {
		t.Fatalf("got %d queue pages and %d torrent polls, want 2 each", pages.Load(), polls.Load())
	}
	for hash, title := range map[string]string{"abc": "Show.S01", "def": "Show.S02"} {
		if j := w.jobs[hash]; j == nil || j.Hash != hash || j.Title != title {
			t.Fatalf("job for %s = %+v, want %s", hash, j, title)
		}
	}
	w.tick(t.Context())
	if pages.Load() != 2 || polls.Load() != 4 {
		t.Fatalf("known hashes brought totals to %d queue pages and %d torrent polls, want 2 and 4", pages.Load(), polls.Load())
	}
}

func TestWatchTickRetriesFailedQueueBeforeTimingOut(t *testing.T) {
	var reads atomic.Int32
	w := testWatch(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/queue" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		if reads.Add(1) == 1 {
			http.Error(rw, "down", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(rw, `{"totalRecords":0,"records":[]}`)
	})
	for _, title := range []string{"Show.S01", "Show.S02"} {
		w.Track(WatchJob{Title: title, SeriesID: 7})
		w.jobs["title:"+title].Created = time.Now().Add(-11 * time.Minute)
	}
	for tick, state := range []string{"waiting", "failed"} {
		w.tick(t.Context())
		if got, want := int(reads.Load()), tick+1; got != want {
			t.Fatalf("after tick %d, got %d queue reads, want %d", tick+1, got, want)
		}
		jobs := w.Jobs()
		if len(jobs) != 2 {
			t.Fatalf("after tick %d, got %d jobs, want 2", tick+1, len(jobs))
		}
		for _, j := range jobs {
			if j.State != state {
				t.Fatalf("after tick %d, %s is %s, want %s", tick+1, j.Title, j.State, state)
			}
		}
	}
}

func TestWatchQueueMissBeforeDeadlineCannotTimeOutJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		sonarr := arr.NewSonarr("http://sonarr", "k")
		sonarr.HTTP.Transport = handlerTransport(func(rw http.ResponseWriter, r *http.Request) {
			reads++
			fmt.Fprint(rw, `{"records":[]}`)
		})
		c := &Clients{Sonarr: sonarr}
		w := newWatchFirst(testApp(t, c), t.TempDir())
		first := &WatchJob{Title: "Show.S01", Created: time.Now(), State: "waiting"}
		second := &WatchJob{Title: "Show.S02", Created: time.Now(), State: "waiting"}
		var queue watchQueue
		time.Sleep(9*time.Minute + 55*time.Second)
		w.step(t.Context(), c, first, &queue)
		time.Sleep(10 * time.Second) // Another job held up the tick.
		w.step(t.Context(), c, second, &queue)
		if second.State != "waiting" || reads != 1 {
			t.Fatalf("pre-deadline snapshot: state %s, reads %d, want waiting and 1", second.State, reads)
		}
		w.step(t.Context(), c, second, &watchQueue{})
		if second.State != "failed" || reads != 2 {
			t.Fatalf("fresh miss: state %s, reads %d, want failed and 2", second.State, reads)
		}
	})
}

func TestWatchTickStopsUsingQueueOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := testWatch(t, func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/queue":
			fmt.Fprint(rw, `{"totalRecords":2,"records":[
				{"seriesId":7,"title":"Show.S01","downloadId":"ABC"},
				{"seriesId":7,"title":"Show.S02","downloadId":"DEF"}]}`)
		case "/api/v2/torrents/info":
			cancel()
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	})
	w.Track(WatchJob{Title: "Show.S01", SeriesID: 7})
	w.Track(WatchJob{Title: "Show.S02", SeriesID: 7})
	w.tick(ctx)
	resolved := 0
	for _, j := range w.Jobs() {
		if j.Hash != "" {
			resolved++
		}
	}
	if resolved != 1 {
		t.Fatalf("canceled at the first torrent poll, resolved %d hashes, want 1", resolved)
	}
}

func TestWatchRemoveDuringHashLookupStaysRemoved(t *testing.T) {
	var w *WatchFirst
	w = testWatch(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/queue" {
			t.Errorf("unexpected request: %s", r.URL)
			return
		}
		w.Remove("title:Show.S01.1080p-GRP") // the person removes it while Sonarr answers
		_ = json.NewEncoder(rw).Encode(map[string]any{"totalRecords": 1, "records": []any{
			map[string]any{"seriesId": 7, "title": "Show.S01.1080p-GRP", "downloadId": "ABC"},
		}})
	})
	w.Track(WatchJob{Title: "Show.S01.1080p-GRP", Kind: media.TV, SeriesID: 7})
	w.tick(t.Context())
	if got := w.Jobs(); len(got) != 0 {
		t.Fatalf("removed job came back: %+v", got)
	}
}

func TestWatchUnreadableSeriesIsNotDone(t *testing.T) {
	sonarr := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		http.Error(rw, "down", 500)
	}))
	defer sonarr.Close()
	qb := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(rw).Encode([]qbit.Torrent{{Hash: "abc", State: "downloading", Progress: 0.1}})
		case "/api/v2/torrents/files":
			_ = json.NewEncoder(rw).Encode([]qbit.File{{Index: 0, Name: "Show.S01/Show.S01E01.mkv", Size: 1}})
		}
	}))
	defer qb.Close()
	a := &App{details: map[string]cachedDetail{}}
	a.clients = &Clients{Sonarr: arr.NewSonarr(sonarr.URL, "k"), QBit: qbit.New(qb.URL, "", "")}
	w := newWatchFirst(a, t.TempDir())
	w.Track(WatchJob{Hash: "abc", Title: "Show.S01.1080p-GRP", Kind: media.TV, SeriesID: 7})
	w.tick(t.Context())
	got := w.Jobs()[0]
	if got.State == "done" || got.Started {
		t.Fatalf("job with no readable series: state %q started %v, want it waiting to plan again", got.State, got.Started)
	}
}

func TestCorruptStateFileIsKeptAside(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/watch.json"
	if err := os.WriteFile(p, []byte(`[{"hash":`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := newWatchFirst(&App{details: map[string]cachedDetail{}}, dir)
	w.Track(WatchJob{Hash: "h1", Kind: media.TV})
	ents, _ := os.ReadDir(dir)
	var aside string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "watch.json.corrupt-") {
			aside = e.Name()
		}
	}
	if aside == "" {
		t.Fatalf("corrupt watch.json was not kept: %v", ents)
	}
	if b, _ := os.ReadFile(dir + "/" + aside); string(b) != `[{"hash":` {
		t.Fatalf("aside copy = %q", b)
	}
}

func TestWatchClientFailureIsNotMissingMetadata(t *testing.T) {
	var stage atomic.Int32
	w := testWatch(t, func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			fmt.Fprint(rw, `[{"hash":"abc","state":"stoppedDL"}]`)
		case "/api/v2/torrents/files":
			if stage.Load() == 0 {
				http.Error(rw, "file list unavailable", 503)
				return
			}
			fmt.Fprint(rw, `[]`)
		case "/api/v2/torrents/start":
			if stage.Load() != 1 {
				t.Error("tried to start after a failed file list")
			}
			http.Error(rw, "cannot start", 500)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	w.Track(WatchJob{Hash: "abc", AddedPaused: true})
	w.jobs["abc"].Created = time.Now().Add(-time.Hour)
	for i, want := range []string{"file list unavailable", "cannot start"} {
		stage.Store(int32(i))
		w.tick(t.Context())
		got := newWatchFirst(w.app, filepath.Dir(w.path)).Jobs()[0]
		if got.State == "failed" || got.Resumed || !strings.Contains(got.Message, want) {
			t.Fatalf("want %q after restart, got %+v", want, got)
		}
	}
}
