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
		p, err := strconv.Atoi(r.FormValue("priority"))
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, id := range strings.Split(r.FormValue("id"), "|") {
			n, err := strconv.Atoi(id)
			if err != nil {
				t.Error(err)
				return
			}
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
	j := &WatchJob{SeriesID: 7, Progress: 1, Files: []WatchFile{
		{EpisodeIDs: []int{101, 102}},
		{EpisodeIDs: []int{101}, Skipped: true},
		{EpisodeIDs: []int{101}, Imported: true, ImportedAt: "earlier"},
		{},
	}}
	a.details["tv:7"] = cachedDetail{at: time.Now(), series: &SeriesDetail{}}
	check := func(stage string, want int32) {
		t.Helper()
		before := gets.Load()
		w.markImportedBySonarr(t.Context(), sonarr, j, nil)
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

func TestWatchTickSavesOnlyChanges(t *testing.T) {
	fq := &fakeQBit{
		torrent: qbit.Torrent{Hash: "abc", State: "stalledDL", Progress: 0.2},
		files:   []qbit.File{{Index: 0, Name: "Show.S01E01.mkv", Progress: 0.2, Priority: qbit.PrioMax}},
		prio:    map[string]string{},
	}
	qb := httptest.NewServer(fq)
	defer qb.Close()
	sonarr := fakeArr(t, map[string]string{
		"/api/v3/series/7": `{"id":7,"title":"Show"}`,
		"/api/v3/episode":  `[{"id":101,"seasonNumber":1,"episodeNumber":1,"hasFile":true,"episodeFileId":23}]`,
	})
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(sonarr, "k"), QBit: qbit.New(qb.URL, "", "")})
	dir := t.TempDir()
	w := newWatchFirst(a, dir)
	w.jobs["abc"] = &WatchJob{
		Hash: "abc", SeriesID: 7, Wanted: []int{101}, Started: true, State: "downloading", Progress: 0.2,
		Files: []WatchFile{{Index: 0, Name: "Show.S01E01.mkv", EpisodeIDs: []int{101}, Progress: 0.2, Priority: qbit.PrioMax}},
	}
	w.save()

	orig := writeJobs
	defer func() { writeJobs = orig }()
	writes, fail := 0, false
	writeJobs = func(name string, b []byte, perm os.FileMode) error {
		writes++
		if fail {
			return os.ErrPermission
		}
		return orig(name, b, perm)
	}
	poll := func(want int) WatchJob {
		t.Helper()
		writes = 0
		w.tick(t.Context())
		if writes != want {
			t.Fatalf("got %d writes, want %d", writes, want)
		}
		return newWatchFirst(a, dir).Jobs()[0]
	}

	if j := poll(1); j.PreviousFiles[101] != 23 {
		t.Fatalf("did not save the original file ID for an older plan: %+v", j)
	}
	w = newWatchFirst(a, dir)
	poll(0)
	fq.mu.Lock()
	fq.files[0].Priority = qbit.PrioNormal
	fq.mu.Unlock()
	if j := poll(1); j.Files[0].Priority != qbit.PrioNormal {
		t.Fatal("lost priority change")
	}
	poll(0)
	fq.mu.Lock()
	fq.files[0].Progress = 0.3
	fq.mu.Unlock()
	fail = true
	if j := poll(1); j.Files[0].Progress != 0.2 {
		t.Fatal("failed save replaced the last good snapshot")
	}
	fail = false
	if j := poll(1); j.Files[0].Progress != 0.3 {
		t.Fatal("unchanged poll did not retry saving file progress")
	}
	poll(0)
	fq.mu.Lock()
	fq.torrent.DLSpeed = 1024
	fq.mu.Unlock()
	if j := poll(1); j.Speed != 1024 {
		t.Fatal("lost speed change")
	}
	poll(0)

	qb.Close()
	if j := poll(1); j.Message == "" || j.State != "downloading" {
		t.Fatalf("dropped connection: %+v", j)
	}
	poll(0)
	recovered := httptest.NewServer(fq)
	defer recovered.Close()
	a.clients.QBit = qbit.New(recovered.URL, "", "")
	if j := poll(1); j.Message != "" {
		t.Fatalf("stale error after recovery: %+v", j)
	}
	poll(0)
}

func TestWatchImportRetrySurvivesConcurrentTrack(t *testing.T) {
	for _, during := range []string{"manualimport", "episode"} {
		t.Run(during, func(t *testing.T) {
			var w *WatchFirst
			var attempts atomic.Int32
			w = testWatch(t, func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v3/"+during && attempts.Add(1) == 2 {
					w.Track(WatchJob{Hash: "def"})
				}
				switch r.URL.Path {
				case "/api/v2/torrents/info":
					fmt.Fprint(rw, `[{"hash":"abc","state":"downloading","progress":0.5}]`)
				case "/api/v2/torrents/files":
					fmt.Fprint(rw, `[{"index":0,"name":"01.mkv","progress":1}]`)
				case "/api/v3/manualimport", "/api/v3/command":
					if during == "episode" && r.URL.Path == "/api/v3/manualimport" {
						fmt.Fprint(rw, `[{"path":"/dl/01.mkv"}]`)
						return
					}
					http.Error(rw, "unavailable", http.StatusServiceUnavailable)
				case "/api/v3/episode":
					fmt.Fprint(rw, `[{"id":101,"hasFile":false}]`)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			})
			w.Track(WatchJob{Hash: "abc", SeriesID: 7, Started: true, Files: []WatchFile{
				{Name: "01.mkv", EpisodeIDs: []int{101}},
			}})
			w.tick(t.Context())
			want := w.jobs["abc"].Message
			if !strings.Contains(want, "unavailable") {
				t.Fatalf("expected an import error, got %q", want)
			}
			w.tick(t.Context())
			restarted := newWatchFirst(w.app, filepath.Dir(w.path))
			if restarted.jobs["def"] == nil {
				t.Fatal("missing concurrent grab")
			}
			if j := restarted.jobs["abc"]; j == nil || j.Message != want || len(j.PendingImports) != 0 {
				t.Fatalf("restored a transient import state: %+v", j)
			}
		})
	}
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
	w = newWatchFirst(w.app, filepath.Dir(w.path))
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
	w.app.Watch, w.app.Library, w.app.Native = w, newLibrary(w.app), newNative(w.app, t.TempDir())
	items, _ := w.app.Activity(t.Context())
	if len(items) != 2 || items[0].ID == items[1].ID || items[0].Status != "failed" || items[1].Status != "failed" {
		t.Fatalf("watch jobs without a torrent hash: %+v", items)
	}
	if err := w.app.RemoveActivity(t.Context(), items[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if jobs := newWatchFirst(w.app, filepath.Dir(w.path)).Jobs(); len(jobs) != 1 || jobs[0].Title != items[1].Release {
		t.Fatalf("remaining jobs: %+v", jobs)
	}
}

func TestWatchQueueMissBeforeDeadlineCannotTimeOutJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reads := 0
		sonarr := arr.NewSonarr("http://sonarr", "k")
		sonarr.HTTP.Transport = handlerTransport(func(rw http.ResponseWriter, r *http.Request) {
			reads++
			fmt.Fprint(rw, `{"totalRecords":0,"records":[]}`)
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
	if got.State != "waiting" || got.Started {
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

func TestWatchImportMatchesSeasonBeforeBasename(t *testing.T) {
	for _, tc := range []struct {
		name     string
		items    string
		wantPath string
	}{
		{"full path", `[{"path":"/dl/Pack/Season 1/05.mkv","episodes":[{"id":105}]},{"path":"/dl/Pack/Season 2/05.mkv","episodes":[{"id":205}]}]`, "/dl/Pack/Season 2/05.mkv"},
		{"relative path", `[{"name":"05","path":"a/05.mkv"},{"relativePath":"Season 2/05.mkv","path":"b/05.mkv"}]`, "b/05.mkv"},
		{"ambiguous", `[{"path":"a/05.mkv"},{"path":"b/05.mkv"}]`, ""},
		{"conflicting episode on exact path", `[{"path":"/dl/Pack/Season 2/05.mkv","episodes":[{"id":105}]}]`, ""},
		{"conflicting series", `[{"path":"/dl/Pack/Season 2/05.mkv","series":{"id":8}}]`, ""},
		{"unseen duplicate", `[{"path":"/dl/Pack/Season 1/05.mkv"}]`, ""},
		{"ambiguous relative path", `[{"relativePath":"Season 2/05.mkv","path":"b/05.mkv"}]`, ""},
		{"wrong episode", `[{"path":"/dl/Pack/Season 1/05.mkv","episodes":[{"id":105}]}]`, ""},
		{"unique basename", `[{"path":"b/05.mkv"}]`, "b/05.mkv"},
		{"other season only", `[{"path":"/dl/Pack/Season 1/05.mkv","relativePath":"Season 1/05.mkv","name":"05"}]`, ""},
		{"other season in release folder", `[{"path":"/dl/Show.S01.1080p/05.mkv"}]`, ""},
		{"only sample visible", `[{"path":"/dl/Pack/Sample/05.mkv","relativePath":"Sample/05.mkv"}]`, ""},
		{"conflicting season", `[{"path":"b/05.mkv","seasonNumber":1}]`, ""},
		{"conflicting episode series", `[{"path":"b/05.mkv","episodes":[{"id":205,"seriesId":8}]}]`, ""},
		{"missing path", `[{"relativePath":"Season 2/05.mkv","name":"05"}]`, ""},
		{"other extension", `[{"path":"b/05.avi","name":"05"}]`, ""},
		{"unfinished", `[{"path":"b/05.mkv.!qB","relativePath":"Season 2/05.mkv"}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submitted atomic.Bool
			watch := testWatch(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/manualimport":
					fmt.Fprint(w, tc.items)
				case "/api/v3/command":
					submitted.Store(true)
					var cmd struct {
						Files []struct {
							Path       string
							EpisodeIDs []int
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
						t.Error(err)
					}
					if len(cmd.Files) != 1 || cmd.Files[0].Path != tc.wantPath || !reflect.DeepEqual(cmd.Files[0].EpisodeIDs, []int{205}) {
						t.Errorf("unexpected import %+v", cmd.Files)
					}
					fmt.Fprint(w, `{"id":1}`)
				case "/api/v3/command/1":
					fmt.Fprint(w, `{"status":"completed"}`)
				default:
					http.NotFound(w, r)
				}
			})
			j := &WatchJob{Hash: "abc", SeriesID: 7, Files: []WatchFile{{Name: "Pack/Season 2/05.mkv", Season: 2, Progress: 1, EpisodeIDs: []int{205}}}}
			switch tc.name {
			case "unseen duplicate", "full path", "relative path":
				j.Files = append(j.Files, WatchFile{Index: 1, Name: "Pack/Season 1/05.mkv", Skipped: true, EpisodeIDs: []int{105}})
			case "ambiguous relative path":
				j.Files = append(j.Files, WatchFile{Index: 1, Name: "Other/Season 2/05.mkv", EpisodeIDs: []int{205}})
			}
			watch.importReady(t.Context(), watch.app.C(), j, qbit.Torrent{})
			if submitted.Load() != (tc.wantPath != "") {
				t.Fatalf("submitted=%v, wanted path %q", submitted.Load(), tc.wantPath)
			}
		})
	}
}

func TestWatchExpirySurvivesRestart(t *testing.T) {
	w := testWatch(t, func(rw http.ResponseWriter, r *http.Request) { t.Errorf("polled an expired job: %s", r.URL) })
	w.Track(WatchJob{Hash: badHash})
	j := w.jobs[badHash]
	j.Created, j.State = time.Now().Add(-8*24*time.Hour), "done"
	w.save()
	if err := os.Mkdir(w.path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	w.tick(t.Context())
	if len(w.Jobs()) != 0 || len(newWatchFirst(w.app, filepath.Dir(w.path)).Jobs()) != 1 {
		t.Fatal("failed save should leave the expired job only on disk")
	}
	if err := os.Remove(w.path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	w.app.clients = &Clients{}
	w.tick(t.Context())
	if got := newWatchFirst(w.app, filepath.Dir(w.path)).Jobs(); len(got) != 0 {
		t.Fatalf("expired job restored: %+v", got)
	}
}

func TestWatchCompletionRequiresAnImport(t *testing.T) {
	for _, tc := range []struct {
		name, video, command, state string
		owned, imported             bool
	}{
		{"unmatched", "Show.S03E01.mkv", "", "failed", false, false},
		{"already owned", "Show.S01E01.mkv", "", "done", true, false},
		{"rejected", "Show.S01E01.mkv", "", "failed", false, false},
		{"failed command", "Show.S01E01.mkv", "failed", "failed", false, false},
		{"upgrade imported despite error", "Show.S01E01.mkv", "failed", "done", true, true},
		{"failed upgrade", "Show.S01E01.mkv", "failed", "failed", true, false},
		{"imported despite error", "Show.S01E01.mkv", "failed", "done", false, true},
		{"completed", "Show.S01E01.mkv", "completed", "done", false, true},
		{"completed without import", "Show.S01E01.mkv", "completed", "failed", false, false},
		{"completed without upgrade", "Show.S01E01.mkv", "completed", "failed", true, false},
		{"previously planned upgrade", "Show.S01E01.mkv", "completed", "done", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, dir := nativeLibraryApp(t)
			var submitted atomic.Bool
			son := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/series/7":
					fmt.Fprint(w, `{"id":7,"title":"Show"}`)
				case "/api/v3/episode":
					fileID := 23
					if submitted.Load() && tc.imported {
						fileID++
					}
					fmt.Fprintf(w, `[{"id":101,"seasonNumber":1,"episodeNumber":1,"hasFile":%t,"episodeFileId":%d}]`, tc.owned || (submitted.Load() && tc.imported), fileID)
				case "/api/v3/queue":
					fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
				case "/api/v3/manualimport":
					if tc.name == "rejected" {
						fmt.Fprint(w, `[{"path":"/dl/Show.S01E01.mkv","rejections":[{"type":"permanent","reason":"rejected"}]}]`)
					} else {
						fmt.Fprint(w, `[{"path":"/dl/Show.S01E01.mkv"}]`)
					}
				case "/api/v3/command":
					submitted.Store(true)
					fmt.Fprint(w, `{"id":1}`)
				case "/api/v3/command/1":
					fmt.Fprintf(w, `{"status":%q,"message":"import failed"}`, tc.command)
				default:
					http.NotFound(w, r)
				}
			}))
			defer son.Close()
			a.clients.Sonarr = arr.NewSonarr(son.URL, "k")
			a.clients.QBit = qbit.New(fakeArr(t, map[string]string{
				"/api/v2/torrents/info":     fmt.Sprintf(`[{"hash":%q,"progress":0.6,"state":"downloading","seq_dl":true}]`, badHash),
				"/api/v2/torrents/files":    fmt.Sprintf(`[{"index":0,"name":%q,"progress":1,"priority":1}]`, tc.video),
				"/api/v2/torrents/filePrio": "Ok.", "/api/v2/app/webapiVersion": "2.11.0",
			}), "", "")
			a.Watch = newWatchFirst(a, dir)
			var wanted []int
			if tc.owned && tc.name != "already owned" {
				wanted = []int{101}
			}
			a.Watch.Track(WatchJob{Hash: badHash, Title: "Show.S01-S03", SeriesID: 7, Kind: media.TV, AddedPaused: true, Wanted: wanted})
			if tc.name == "previously planned upgrade" {
				job := a.Watch.jobs[badHash]
				job.Started, job.State = true, "downloading"
				job.Files = []WatchFile{{Name: tc.video, Season: 1, Episode: 1, EpisodeIDs: []int{101}}}
				a.Watch.save()
				a.Watch = newWatchFirst(a, dir)
			}
			a.Watch.tick(t.Context())
			j := a.Watch.Jobs()[0]
			if j.State != tc.state || submitted.Load() != (tc.command != "") || !j.FirstReady.IsZero() != tc.imported {
				t.Fatalf("job %+v, submitted=%v", j, submitted.Load())
			}
			if (len(j.Files) == 0) != (tc.name == "unmatched") {
				t.Fatalf("unexpected plan: %+v", j.Files)
			}
			if len(j.Files) > 0 {
				f := j.Files[0]
				if f.Skipped != (tc.name == "already owned") || f.Imported != tc.imported || (f.Error != "") != (tc.state == "failed") {
					t.Fatalf("file %+v", f)
				}
			}
			items, _ := a.Activity(t.Context())
			if tc.state == "failed" && (j.Message == "" || len(items) != 1 || items[0].Status != "failed") {
				t.Fatalf("hidden failure: %+v in %+v", j, items)
			}
			if tc.state == "done" && len(items) > 0 {
				t.Fatalf("completed jobs in activity: %+v", items)
			}
		})
	}
}

func TestWatchPartialImportAfterRestart(t *testing.T) {
	var commands, reads atomic.Int32
	w := testWatch(t, func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			fmt.Fprint(rw, `[{"hash":"abc","state":"downloading","progress":0.7}]`)
		case "/api/v2/torrents/files":
			fmt.Fprint(rw, `[{"index":0,"name":"01.mkv","progress":1},{"index":1,"name":"02.mkv","progress":1},{"index":2,"name":"03.mkv","progress":1}]`)
		case "/api/v3/manualimport":
			fmt.Fprint(rw, `[{"path":"/dl/01.mkv"},{"path":"/dl/02.mkv"},{"path":"/dl/03.mkv","rejections":[{"type":"permanent","reason":"sample"}]}]`)
		case "/api/v3/command":
			commands.Add(1)
			fmt.Fprint(rw, `{"id":9}`)
		case "/api/v3/command/9":
			fmt.Fprint(rw, `{"status":"completed"}`)
		case "/api/v3/episode":
			if reads.Add(1) == 1 {
				http.Error(rw, "unavailable", 503)
				return
			}
			fmt.Fprint(rw, `[{"id":101,"hasFile":true,"episodeFileId":12},{"id":102,"hasFile":false}]`)
		case "/api/v3/queue":
			fmt.Fprint(rw, `{"totalRecords":1,"records":[{"id":5,"seriesId":7,"downloadId":"ABC","status":"downloading"}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	w.Track(WatchJob{Hash: "abc", SeriesID: 7, Started: true, Files: []WatchFile{
		{Index: 0, Name: "01.mkv", EpisodeIDs: []int{101}},
		{Index: 1, Name: "02.mkv", EpisodeIDs: []int{102}},
		{Index: 2, Name: "03.mkv", EpisodeIDs: []int{103}},
	}})
	w.tick(t.Context())
	w = newWatchFirst(w.app, filepath.Dir(w.path))
	if j := w.Jobs()[0]; j.Files[0].Imported || j.Files[1].Imported || j.Files[2].Error != "sample" || j.State == "failed" {
		t.Fatalf("unconfirmed imports on restart: %+v", j)
	}
	w.tick(t.Context())
	j := w.Jobs()[0]
	if commands.Load() != 1 || reads.Load() != 2 || j.State != "failed" || !j.Files[0].Imported || j.Files[1].Imported || j.Files[1].Error == "" || j.Files[2].Error != "sample" {
		t.Fatalf("commands=%d reads=%d job=%+v", commands.Load(), reads.Load(), j)
	}
	w.app.Watch = w
	w.app.Native = newNative(w.app, t.TempDir())
	items, _ := w.app.Activity(t.Context())
	if len(items) != 1 || items[0].ID != "sonarr:abc" || items[0].Status != "failed" || items[0].Watch == nil {
		t.Fatalf("failed watch job still in Sonarr's queue: %+v", items)
	}
}

func TestWatchFailureDoesNotAttachToMovieQueue(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	a.Watch = newWatchFirst(a, dir)
	a.Watch.Track(WatchJob{Hash: "abc", Title: "Show.S02", SeriesID: 7})
	a.Watch.jobs["abc"].State = "failed"
	a.clients.Radarr = arr.NewRadarr(fakeArr(t, map[string]string{
		"/api/v3/queue": `{"totalRecords":1,"records":[{"id":1,"movie":{"id":42},"downloadId":"ABC","status":"downloading"}]}`,
	}), "k")
	rows, _ := a.Activity(t.Context())
	if len(rows) != 2 || rows[0].Status != "downloading" || rows[0].Watch != nil || rows[1].ID != "watch:abc" || rows[1].Status != "failed" {
		t.Fatalf("activity rows: %+v", rows)
	}
}

func TestWatchFirstSelectsAssignedFilesOnly(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	a := sonarrPackApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			fmt.Fprintf(w, `[{"hash":%q,"state":"downloading","seq_dl":true}]`, goodHash)
		case "/api/v2/torrents/files":
			fmt.Fprint(w, `[{"index":0,"name":"Show.S01E01.mkv","priority":1},{"index":1,"name":"Show.S01E02.mkv","priority":1}]`)
		case "/api/v2/torrents/filePrio":
			mu.Lock()
			calls = append(calls, r.FormValue("hash")+":"+r.FormValue("id")+"="+r.FormValue("priority"))
			mu.Unlock()
		default:
			http.NotFound(w, r)
		}
	})
	a.Watch.Track(WatchJob{Hash: goodHash, Title: "Show.S01", SeriesID: 7, Wanted: []int{71}, Covers: []int{70, 71}})
	a.Watch.tick(t.Context())
	mu.Lock()
	if !reflect.DeepEqual(calls, []string{goodHash + ":0=0", goodHash + ":1=7"}) {
		t.Errorf("priorities %v, jobs %+v", calls, a.Watch.Jobs())
	}
	calls = nil
	mu.Unlock()
	a.Watch.Track(WatchJob{Hash: goodHash, Title: "Show.S01", SeriesID: 7, Wanted: []int{70}, Covers: []int{70, 71}})
	a.Watch.tick(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(calls, []string{goodHash + ":0=7", goodHash + ":1=6"}) {
		t.Fatalf("expanded priorities %v, jobs %+v", calls, a.Watch.Jobs())
	}
}

func BenchmarkWatchTick(b *testing.B) {
	for _, mode := range []string{"idle", "stalledDL", "downloading"} {
		b.Run(mode, func(b *testing.B) {
			fq := &fakeQBit{torrent: qbit.Torrent{Hash: "abc", State: mode}}
			qb := httptest.NewServer(fq)
			defer qb.Close()
			a := &App{clients: &Clients{QBit: qbit.New(qb.URL, "", ""), Sonarr: arr.NewSonarr(qb.URL, "k")}}
			w := newWatchFirst(a, b.TempDir())
			now := time.Now()
			active := &WatchJob{Hash: "abc", Created: now, Started: true, State: "downloading"}
			for i := range 24 {
				priority := qbit.PrioNormal
				switch i {
				case 0:
					priority = qbit.PrioMax
				case 1:
					priority = qbit.PrioHigh
				}
				name := fmt.Sprintf("Show.S01/Show.S01E%02d.1080p.mkv", i+1)
				fq.files = append(fq.files, qbit.File{Index: i, Name: name, Priority: priority})
				active.Files = append(active.Files, WatchFile{Index: i, Name: name, Priority: priority, EpisodeIDs: []int{i + 1}})
			}
			for i := range 100 {
				hash := fmt.Sprintf("%040x", i+1)
				job := &WatchJob{Hash: hash, Created: now, Started: true, State: "done", Progress: 1}
				for _, f := range active.Files {
					f.Imported, f.Progress, f.ImportedAt = true, 1, now.Format(time.RFC3339)
					job.Files = append(job.Files, f)
				}
				w.jobs[hash] = job
			}
			if mode != "idle" {
				w.jobs[active.Hash] = active
			}
			w.save()
			orig := writeJobs
			defer func() { writeJobs = orig }()
			var written int64
			writeJobs = func(name string, buf []byte, perm os.FileMode) error {
				written += int64(len(buf))
				return orig(name, buf, perm)
			}
			b.ReportAllocs()
			for b.Loop() {
				if mode == "downloading" {
					fq.mu.Lock()
					fq.files[0].Progress += 0.000001
					fq.torrent.Progress = fq.files[0].Progress / 24
					fq.mu.Unlock()
				}
				w.tick(b.Context())
			}
			b.ReportMetric(float64(written)/float64(b.N), "written-B/tick")
		})
	}
}
