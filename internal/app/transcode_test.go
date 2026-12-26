package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/transcode"
	"github.com/noxaur/roarr/internal/verify"
)

func TestTranscodePathMap(t *testing.T) {
	// "/gone=" has no local side: the rule is left out, not read as "strip".
	pm := pathMap("TRANSCODE_PATH_MAP", `/tv=/media/tv, /movies/=/media/films,/tv/anime=/media/anime,D:\TV=/media/win,/gone=`)
	for in, want := range map[string]string{
		"/tv/Show/S01E01.mkv":    "/media/tv/Show/S01E01.mkv",
		"/movies/A (2020)/a.mkv": "/media/films/A (2020)/a.mkv",
		"/tv/anime/x.mkv":        "/media/anime/x.mkv", // longest prefix wins, whatever the order
		`D:\TV\Show\x.mkv`:       "/media/win/Show/x.mkv",
		"/tvshows/x.mkv":         "/tvshows/x.mkv",
		"/other/x.mkv":           "/other/x.mkv",
		"/gone/x.mkv":            "/gone/x.mkv",
	} {
		if got := pm.Map(in); got != want {
			t.Errorf("Map(%q) = %q, want %q", in, got, want)
		}
	}
	if pathMap("TRANSCODE_PATH_MAP", "").Map("/a/b") != "/a/b" {
		t.Error("empty map must not change paths")
	}
}

// historyOf serves ids (newest first) in pages like the *arr history.
func historyOf(ids ...int) func(int) ([]arr.Import, error) {
	return func(page int) ([]arr.Import, error) {
		lo, hi := (page-1)*importPageSize, page*importPageSize
		if lo > len(ids) {
			return nil, nil
		}
		var out []arr.Import
		for _, id := range ids[lo:min(hi, len(ids))] {
			out = append(out, arr.Import{ID: id, Path: "/m/" + strconv.Itoa(id) + ".mkv"})
		}
		return out, nil
	}
}

func TestNewImportsEmptyHistoryInitializesCursor(t *testing.T) {
	fresh, next, err := newImports(historyOf(), 0, false)
	if err != nil || len(fresh) != 0 || next != 0 {
		t.Fatalf("first poll: %v %d %v", fresh, next, err)
	}
	// Cursor 0 is now "seen": the first download after it is queued.
	fresh, next, _ = newImports(historyOf(1), 0, true)
	if len(fresh) != 1 || fresh[0].ID != 1 || next != 1 {
		t.Errorf("first download not queued: %v %d", fresh, next)
	}
}

func TestNewImportsFirstRunDoesNotBackfill(t *testing.T) {
	fresh, next, _ := newImports(historyOf(9, 8, 7), 0, false)
	if len(fresh) != 0 || next != 9 {
		t.Errorf("got %v, %d", fresh, next)
	}
}

func TestNewImportsPagesThroughBacklog(t *testing.T) {
	var ids []int
	for id := 650; id > 0; id-- {
		ids = append(ids, id)
	}
	fresh, next, err := newImports(historyOf(ids...), 100, true)
	if err != nil || len(fresh) != 550 || next != 650 {
		t.Fatalf("got %d fresh, next %d, err %v", len(fresh), next, err)
	}
	if fresh[0].ID != 101 || fresh[len(fresh)-1].ID != 650 {
		t.Errorf("not oldest first: %d..%d", fresh[0].ID, fresh[len(fresh)-1].ID)
	}
}

func TestNewImportsErrorKeepsCursor(t *testing.T) {
	calls := 0
	fetch := func(page int) ([]arr.Import, error) {
		if calls++; calls == 2 {
			return nil, errors.New("down")
		}
		return historyOf(func() []int {
			var ids []int
			for id := 500; id > 0; id-- {
				ids = append(ids, id)
			}
			return ids
		}()...)(page)
	}
	fresh, next, err := newImports(fetch, 10, true)
	if err == nil || len(fresh) != 0 || next != 10 {
		t.Errorf("got %v %d %v", fresh, next, err)
	}
}

func TestTranscodeImportsCommitsBeforeNextSource(t *testing.T) {
	t.Setenv("TRANSCODE_PATH_MAP", "/tv=/media")
	sonarr := fakeArr(t, map[string]string{"/api/v3/history": `{"records":[
		{"id":5,"seriesId":8,"data":{"importedPath":"/media/a.mkv"}},
		{"id":4,"seriesId":8,"data":{"importedPath":"/tv/b.mkv"}},
		{"id":3,"seriesId":7,"data":{"importedPath":"/tv/a.mkv"}}
	]}`})
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(sonarr, "k")})
	a.DataDir = t.TempDir()
	a.Library = newLibrary(a)
	a.Library.apply([]LibraryItem{{Key: "tv:7", Title: "Show"}}, nil)
	a.Transcode = transcode.New(nil, verify.Tools{}, a.DataDir)
	a.Transcode.SetOptions(transcode.Options{Enabled: true})
	cursor := filepath.Join(a.DataDir, "transcode-cursor.json")
	if err := os.WriteFile(cursor, []byte(`{"sonarr":2,"radarr":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	poll := func(wantCursor, wantJobs int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		// Radarr never answers. Sonarr's queue and cursor must already be safe
		// if roarr shuts down while waiting for the second source.
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			defer cancel()
			var cur map[string]int
			if !loadState(cursor, &cur) || cur["sonarr"] != wantCursor || cur["radarr"] != 1 {
				t.Errorf("cursor while waiting for Radarr: %v, want Sonarr %d", cur, wantCursor)
			}
			if n := a.Transcode.Status().Counts.Queued; n != wantJobs {
				t.Errorf("%d jobs visible to workers, want %d", n, wantJobs)
			}
			if n := transcode.New(nil, verify.Tools{}, a.DataDir).Status().Counts.Queued; n != wantJobs {
				t.Errorf("%d jobs on disk, want %d", n, wantJobs)
			}
		}))
		defer srv.Close()
		a.clients.Radarr = arr.NewRadarr(srv.URL, "k")
		a.transcodeImports(ctx)
		if ctx.Err() != context.Canceled {
			t.Fatal("Radarr never polled")
		}
	}
	tmp := filepath.Join(a.DataDir, "transcode.json.tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	poll(2, 0)
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	poll(5, 2)
	a.Transcode = transcode.New(nil, verify.Tools{}, a.DataDir)
	a.Transcode.SetOptions(transcode.Options{Enabled: true})
	poll(5, 2)
	jobs := a.Transcode.Status().Jobs
	if len(jobs) != 2 || jobs[0].Path != "/media/a.mkv" || jobs[0].Title != "Show" || jobs[0].Kind != media.TV || jobs[0].TitleID != 7 ||
		jobs[1].Path != "/media/b.mkv" || jobs[1].Title != "b.mkv" {
		t.Errorf("reloaded jobs: %+v", jobs)
	}
}
