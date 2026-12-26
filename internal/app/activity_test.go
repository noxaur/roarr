package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
)

func TestActivityReusesTitlesWithCurrentQueueDetails(t *testing.T) {
	var records atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"records":[%s]}`, records.Load())
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")})
	a.Watch = newWatchFirst(a, t.TempDir())
	a.Native = newNative(a, t.TempDir())
	poll := func(rows string) []ActivityItem {
		t.Helper()
		records.Store(rows)
		items, errs := a.Activity(t.Context())
		if len(errs) != 0 {
			t.Fatal(errs)
		}
		return items
	}

	first := poll(`
		{"id":1,"downloadId":"a","title":"Show.S02.1080p","series":{},"episode":{"seasonNumber":2,"episodeNumber":3}},
		{"id":2,"downloadId":"b","title":"Show.S02.1080p","series":{}}`)
	if len(first) != 2 || first[0].Subtitle != "S02E03" || first[1].Subtitle != "Season 2" {
		t.Fatalf("same title with different mappings: %+v", first)
	}
	if len(a.activityTitles.byTitle) != 1 || len(a.parsed.byTitle) != 0 {
		t.Fatal("expected one activity title and an untouched search cache")
	}

	next := poll(`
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

	warning := poll(`{"id":7,"downloadId":"d","title":"Show.S02","series":{},"trackedDownloadStatus":"warning","statusMessages":[{"title":"Import blocked"}]}`)
	if len(warning) != 1 || warning[0].Status != "warning" || !slices.Equal(warning[0].Messages, []string{"Import blocked"}) {
		t.Fatalf("warning without details: %+v", warning)
	}
}
