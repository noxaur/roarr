package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
)

func TestActivityWatchSnapshot(t *testing.T) {
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/queue": `{"totalRecords":1,"records":[{"id":1,"downloadId":"ABC","status":"completed"}]}`,
	}), "k")})
	a.Library, a.Native = newLibrary(a), &Native{}
	a.Watch = &WatchFirst{jobs: map[string]*WatchJob{
		"old":        {Hash: "old", Created: time.Unix(1, 0), State: "downloading"},
		"abc":        {Hash: "abc", Created: time.Unix(2, 0), State: "done", Files: []WatchFile{{Imported: true, Size: 100, Progress: 1}}},
		"title:Show": {Title: "Show", Created: time.Unix(3, 0), State: "waiting"},
		"failed":     {Hash: "failed", Created: time.Unix(4, 0), State: "failed"},
		"hidden":     {Hash: "hidden", Created: time.Unix(5, 0), State: "done"},
	}}
	rows, errs := a.Activity(t.Context())
	if len(errs) != 0 || len(rows) != 4 || rows[0].ID != "watch:title:Show" || rows[1].ID != "watch:old" ||
		rows[2].ID != "sonarr:abc" || rows[2].Status != "importing" || rows[3].ID != "watch:failed" || rows[3].Status != "failed" {
		t.Fatalf("activity order: %+v, errors: %v", rows, errs)
	}
	done := rows[2].Watch
	if done == nil || done.State != "done" || len(done.Files) != 1 || !done.Files[0].Imported || rows[2].Size != 100 {
		t.Fatalf("finished job in Sonarr: %+v, watch: %+v", rows[2], done)
	}
	done.Files[0].Imported = false
	if jobs := a.Watch.Jobs(); len(jobs) != 5 || jobs[0].Hash != "hidden" || jobs[3].Hash != "abc" || !jobs[3].Files[0].Imported {
		t.Fatalf("watch history: %+v", jobs)
	}
}

func watchHistory(n int) *WatchFirst {
	w := &WatchFirst{jobs: map[string]*WatchJob{}}
	for i := range n {
		hash := fmt.Sprintf("%040x", i)
		w.jobs[hash] = &WatchJob{Hash: hash, State: "done", Created: time.Unix(int64(i), 0), Files: make([]WatchFile, 24)}
	}
	return w
}

func TestActivitySkipsFinishedWatchAllocations(t *testing.T) {
	a := &App{clients: &Clients{}, Native: &Native{}, Watch: watchHistory(0)}
	poll := func() { a.Activity(t.Context()) }
	empty := testing.AllocsPerRun(10, poll)
	a.Watch = watchHistory(100)
	if got := testing.AllocsPerRun(10, poll); got > empty {
		t.Fatalf("activity allocated %.0f times with finished jobs, %.0f without", got, empty)
	}
}

func BenchmarkActivityWatchHistory(b *testing.B) {
	queue := fmt.Sprintf(`{"totalRecords":1,"records":[{"id":1,"downloadId":%q,"series":{"id":11,"title":"Show"},"title":"Show.S01","status":"downloading"}]}`, goodHash)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, queue)
	}))
	defer srv.Close()
	for _, n := range []int{0, 100, 500} {
		b.Run(fmt.Sprintf("done=%d", n), func(b *testing.B) {
			a := &App{clients: &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")}, Native: &Native{}, Watch: watchHistory(n)}
			a.Watch.jobs[goodHash] = &WatchJob{Hash: goodHash, State: "downloading", Files: make([]WatchFile, 24)}
			feed := newActivityFeed(a)
			feed.poll(b.Context())
			var msg activityMessage
			if err := json.Unmarshal(feed.value, &msg); err != nil || len(msg.Items) != 1 || msg.Items[0].Watch == nil || len(msg.Errors) != 0 {
				b.Fatal(string(feed.value))
			}
			b.ReportAllocs()
			for b.Loop() {
				feed.poll(b.Context())
			}
		})
	}
}

func TestActivityReusesTitlesWithCurrentQueueDetails(t *testing.T) {
	var records atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, records.Load())
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")})
	a.Watch = newWatchFirst(a, t.TempDir())
	a.Native = newNative(a, t.TempDir())
	poll := func(total int, rows string) []ActivityItem {
		t.Helper()
		records.Store(fmt.Sprintf(`{"totalRecords":%d,"records":[%s]}`, total, rows))
		items, errs := a.Activity(t.Context())
		if len(errs) != 0 {
			t.Fatal(errs)
		}
		return items
	}

	first := poll(2, `
		{"id":1,"downloadId":"a","title":"Show.S02.1080p","series":{},"episode":{"seasonNumber":2,"episodeNumber":3}},
		{"id":2,"downloadId":"b","title":"Show.S02.1080p","series":{}}`)
	if len(first) != 2 || first[0].Subtitle != "S02E03" || first[1].Subtitle != "Season 2" {
		t.Fatalf("same title with different mappings: %+v", first)
	}
	if len(a.activityTitles.byTitle) != 1 || len(a.parsed.byTitle) != 0 {
		t.Fatal("expected one activity title and an untouched search cache")
	}

	next := poll(4, `
		{"id":3,"downloadId":"a","title":"Show.S02.1080p","series":{},"episode":{"id":24,"seasonNumber":2,"episodeNumber":4},"status":"downloading","size":100,"sizeleft":25},
		{"id":4,"downloadId":"a","title":"Show.S02.1080p","series":{},"episode":{"id":25,"seasonNumber":2,"episodeNumber":5}},
		{"id":5,"downloadId":"b","title":"Show.S01-S04.1080p","series":{},"episode":{"seasonNumber":1,"episodeNumber":1}},
		{"id":6,"downloadId":"c","title":"Show.Complete.Series.1080p","series":{},"episode":{"seasonNumber":1,"episodeNumber":1}}`)
	if len(next) != 3 || next[0].Subtitle != "Season 2 · 2 episodes" || next[0].Progress != 0.75 || !slices.Equal(next[0].EpisodeIDs, []int{24, 25}) || !slices.Equal(next[0].QueueIDs, []int{3, 4}) {
		t.Fatalf("updated download: %+v", next)
	}
	if next[1].Subtitle != "Seasons 1–4" || next[2].Subtitle != "Complete series" {
		t.Fatalf("partially mapped packs: %+v", next[1:])
	}

	warning := poll(1, `{"id":7,"downloadId":"d","title":"Show.S02","series":{},"trackedDownloadStatus":"warning","statusMessages":[{"title":"Import blocked"}]}`)
	if len(warning) != 1 || warning[0].Status != "warning" || !slices.Equal(warning[0].Messages, []string{"Import blocked"}) {
		t.Fatalf("warning without details: %+v", warning)
	}
}

func TestRemoveActivityPack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		deletes int32
	}{
		{"removed", http.StatusOK, 1},
		{"refused", http.StatusInternalServerError, 1},
		{"dropped reply", 0, 1},
		{"still queued after two 404s", http.StatusNotFound, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v3/queue":
					fmt.Fprintf(w, `{"totalRecords":4,"records":[
						{"id":7,"downloadId":"%s","seriesId":5},
						{"id":8,"downloadId":"another","seriesId":5},
						{"id":9,"downloadId":"%s","seriesId":5},
						{"id":10,"seriesId":5}]}`, badHash, strings.ToUpper(badHash))
				case "DELETE /api/v3/queue/7":
					deletes.Add(1)
					if r.URL.Query().Get("removeFromClient") != "true" || r.URL.Query().Get("blocklist") != "false" {
						t.Errorf("pack removal %s", r.URL)
					}
					if tc.status == 0 {
						panic(http.ErrAbortHandler)
					}
					w.WriteHeader(tc.status)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			a, q, _ := nativeLibraryApp(t)
			a.clients.Sonarr = arr.NewSonarr(srv.URL, "k")
			a.Watch = newWatchFirst(a, a.DataDir)
			a.Watch.Track(WatchJob{Hash: badHash, SeriesID: 5})
			err := a.RemoveActivity(t.Context(), "sonarr:"+badHash, false)
			if deletes.Load() != tc.deletes || (err == nil) != (tc.status == http.StatusOK) {
				t.Fatalf("pack requests %d, err %v, torrents deleted %v, jobs left %d", deletes.Load(), err, q.got(), len(a.Watch.Jobs()))
			}
			if err != nil {
				if len(q.got()) != 0 || len(a.Watch.Jobs()) != 1 {
					t.Fatalf("failed removal deleted %v, jobs %+v", q.got(), a.Watch.Jobs())
				}
			} else if !slices.Equal(q.got(), []string{badHash + ":true"}) || len(a.Watch.Jobs()) != 0 {
				t.Fatalf("deleted %v, jobs %+v", q.got(), a.Watch.Jobs())
			}
		})
	}
}

func TestRemoveActivityBlocklistsDirectWatchPack(t *testing.T) {
	a, q, _ := nativeLibraryApp(t)
	a.Watch = newWatchFirst(a, a.DataDir)
	const release = "Show.S01-S02.1080p"
	a.Watch.Track(WatchJob{Hash: badHash, Title: release, SeriesID: 7, SeriesTitle: "Show"})
	if err := a.RemoveActivity(t.Context(), "watch:"+badHash, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(q.got(), []string{badHash + ":true"}) || len(a.Watch.Jobs()) != 0 {
		t.Fatalf("deleted %v, jobs %+v", q.got(), a.Watch.Jobs())
	}
	if _, blocked := openBlocklist(a.DataDir).Match(release, badHash); !blocked {
		t.Fatal("direct watch pack eligible again after restart")
	}
}

func TestRemoveActivityEvictsMovieQueueState(t *testing.T) {
	var removed atomic.Bool
	a, _, dir := nativeLibraryApp(t)
	a.Watch = newWatchFirst(a, dir)
	r := arr.NewRadarr("http://radarr", "k")
	a.clients.Radarr = r
	r.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		const movie = `{"id":5,"title":"Film","tmdbId":101}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/movie/5":
			fmt.Fprint(w, movie)
		case "GET /api/v3/queue":
			if removed.Load() {
				fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
				return
			}
			fmt.Fprintf(w, `{"totalRecords":1,"records":[{"id":7,"downloadId":"ABC","movieId":5,"movie":%s}]}`, movie)
		case "DELETE /api/v3/queue/7":
			if r.URL.Query().Get("removeFromClient") != "true" || r.URL.Query().Get("blocklist") != "true" || r.Body != nil {
				t.Errorf("unexpected single removal %s, body %v", r.URL, r.Body)
			}
			removed.Store(true)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	if d, err := a.Movie(t.Context(), 5); err != nil || !d.Queued {
		t.Fatalf("before: %+v, %v", d, err)
	}
	if err := a.RemoveActivity(t.Context(), "radarr:abc", true); err != nil {
		t.Fatal(err)
	}
	if d, err := a.Movie(t.Context(), 5); err != nil || d.Queued || !removed.Load() {
		t.Fatalf("after: %+v, %v", d, err)
	}
}

func TestRemoveCachedNativeEpisode(t *testing.T) {
	a, q, show := replaceApp(t)
	a.Watch = newWatchFirst(a, a.DataDir)
	ctx := t.Context()
	res, err := a.Auto(ctx, AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}})
	if err != nil || len(res.Grabs) != 1 || !q.has(deadHash) {
		t.Fatalf("native grab: %+v %v", res, err)
	}
	read := func(want bool) {
		t.Helper()
		d, err := a.Series(ctx, NativeID(show), false)
		if err != nil || episode(d, 1, 1).ID != 10001 || episode(d, 1, 1).Queued != want {
			t.Fatalf("want queued=%v, got %+v, %v", want, d, err)
		}
	}
	read(true)
	q.mu.Lock()
	q.refuseDelete = true
	q.mu.Unlock()
	if err := a.RemoveActivity(ctx, "roarr:"+deadHash, true); err == nil {
		t.Fatal("delete succeeded while client refused")
	}
	if _, ok := a.Blocklist().Match("", deadHash); ok || !q.has(deadHash) {
		t.Fatal("failed removal lost or blocked the job")
	}
	read(true)
	q.mu.Lock()
	q.refuseDelete = false
	q.mu.Unlock()
	if err := a.RemoveActivity(ctx, "roarr:"+deadHash, true); err != nil {
		t.Fatal(err)
	}
	read(false)
}
