package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/jellyfin"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/transcode"
	"github.com/noxaur/roarr/internal/verify"
)

func TestTranscodeSettingsRefresh(t *testing.T) {
	t.Setenv("TRANSCODE", "false")
	t.Setenv("TRANSCODE_MODE", "")
	t.Setenv("JELLYFIN_API_KEY", "")
	var checks atomic.Int32
	jf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Sessions" {
			t.Errorf("unexpected Jellyfin path %q", r.URL.Path)
		}
		checks.Add(1)
		fmt.Fprint(w, `[{"NowPlayingItem":{}}]`)
	}))
	defer jf.Close()
	a := testApp(t, &Clients{Jellyfin: jellyfin.New(jf.URL, "key")})
	a.DataDir, a.Verify = t.TempDir(), &Verification{tools: verify.Tools{FFprobe: "unused"}}
	ctx, cancel := context.WithCancel(t.Context())
	a.startTranscode(ctx)
	defer a.Transcode.Wait()
	defer cancel()
	if playing, err := a.Transcode.Playback(ctx); playing || err != nil || checks.Load() != 0 {
		t.Fatal("a login-only Jellyfin connection should skip playback checks")
	}
	if _, err := a.Settings.UpdateAdmin(func(s *config.Settings) {
		s.Transcode.Mode, s.Transcode.Concurrency = "hevc", 4
		s.Jellyfin = config.Service{URL: jf.URL, APIKey: "key"}
	}); err != nil {
		t.Fatal(err)
	}
	if st := a.Transcode.Status(); st.Enabled || st.Mode != "hevc" || st.Concurrency != 1 {
		t.Fatalf("unexpected conversion settings after Admin save: %+v", st)
	}
	if playing, err := a.Transcode.Playback(ctx); !playing || err != nil || checks.Load() != 1 {
		t.Fatalf("playback after Admin save: %v, %v", playing, err)
	}
}

func TestTitleTranscodesWithNativeImportsAndSonarr(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	a.clients.Sonarr = arr.NewSonarr("http://sonarr.invalid", "k")
	a.Library.apply([]LibraryItem{
		{Key: "tv:7", Kind: media.TV, ID: 7, TvdbID: 42},
		{Key: "tv:8", Kind: media.TV, ID: 8, TvdbID: 43},
	}, nil)
	show := importer.Title{Kind: media.TV, TvdbID: 42, TmdbID: 8}
	if err := a.Native.store.PutTitle(show); err != nil {
		t.Fatal(err)
	}
	if err := a.Native.store.Put(importer.FileRecord{TitleKey: show.Key(), Path: "/tv/Show/one.mkv"}); err != nil {
		t.Fatal(err)
	}
	a.Transcode = transcode.New(nil, verify.Tools{}, a.DataDir)
	a.Transcode.SetOptions(transcode.Options{Enabled: true})
	a.Transcode.Submit(transcode.Item{Kind: media.TV, Path: "/tv/Show/one.mkv"})
	a.Transcode.Submit(transcode.Item{Kind: media.TV, Path: "/tv/Other/one.mkv", TitleID: 8})
	a.Transcode.Submit(transcode.Item{Kind: media.TV, Path: "/tv/Show/two.mkv", TitleID: 7})
	st := a.TitleTranscodes(media.TV, 7)
	if st.Counts.Queued != 3 || len(st.Jobs) != 2 || st.Jobs[0].TitleID != 7 || st.Jobs[0].Path != "/tv/Show/one.mkv" || st.Jobs[1].Path != "/tv/Show/two.mkv" {
		t.Errorf("expected the native and Sonarr jobs for show 7: %+v", st)
	}
	if got := a.TitleTranscodes(media.TV, 8).Jobs; len(got) != 1 || got[0].Path != "/tv/Other/one.mkv" {
		t.Errorf("unrelated Sonarr show with the same number as the native ID: %+v", got)
	}
}

// historyOf serves ids (newest first) in pages like the *arr history.
func historyOf(ids ...int) func(int) ([]arr.Import, error) {
	return func(page int) ([]arr.Import, error) {
		lo, hi := (page-1)*importPageSize, page*importPageSize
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

func descendingHistory(n int) func(int) ([]arr.Import, error) {
	ids := make([]int, n)
	for i := range ids {
		ids[i] = n - i
	}
	return historyOf(ids...)
}

func TestNewImportsPagesThroughBacklog(t *testing.T) {
	fresh, next, err := newImports(descendingHistory(650), 100, true)
	if err != nil || len(fresh) != 550 || next != 650 {
		t.Fatalf("got %d fresh, next %d, err %v", len(fresh), next, err)
	}
	if fresh[0].ID != 101 || fresh[len(fresh)-1].ID != 650 {
		t.Errorf("not oldest first: %d..%d", fresh[0].ID, fresh[len(fresh)-1].ID)
	}
}

func TestNewImportsErrorKeepsCursor(t *testing.T) {
	history := descendingHistory(500)
	fetch := func(page int) ([]arr.Import, error) {
		if page == 2 {
			return nil, errors.New("down")
		}
		return history(page)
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
			if !loadState(cursor, &cur) {
				t.Error("missing cursor")
			}
			got := cur["sonarr"]
			for k, id := range cur {
				if strings.HasPrefix(k, "sonarr@") {
					got = id
				}
			}
			if len(cur) != 2 || got != wantCursor || cur["radarr"] != 1 {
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

	var latest atomic.Int32
	latest.Store(1)
	replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/history" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"records":[{"id":%d,"seriesId":9,"data":{"importedPath":"/tv/new.mkv"}}]}`, latest.Load())
	}))
	defer replacement.Close()
	a.clients.Sonarr = arr.NewSonarr(replacement.URL, "k")
	poll(1, 2)
	latest.Store(2)
	a.clients.Sonarr = arr.NewSonarr(replacement.URL+"/", "rotated key")
	poll(2, 3)
	poll(2, 3)
	jobs = a.Transcode.Status().Jobs
	if len(jobs) != 3 || jobs[2].Path != "/media/new.mkv" || jobs[2].TitleID != 9 {
		t.Errorf("replacement server jobs: %+v", jobs)
	}
}

func TestTranscodeImportsWaitsForValidHistory(t *testing.T) {
	a := testApp(t, &Clients{})
	a.DataDir = t.TempDir()
	a.Library = newLibrary(a)
	a.Transcode = transcode.New(nil, verify.Tools{}, a.DataDir)
	a.Transcode.SetOptions(transcode.Options{Enabled: true})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		setHistory := func(base, body string) {
			rad := arr.NewRadarr(base, "k")
			rad.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, body)
			})
			a.mu.Lock()
			a.clients = &Clients{Radarr: rad}
			a.mu.Unlock()
		}
		setHistory("http://radarr/old", `{"records":[]}`)
		go a.transcodeImports(ctx)
		synctest.Wait()
		poll := func(body string) {
			setHistory("http://radarr/new", body)
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		cursor := filepath.Join(a.DataDir, "transcode-cursor.json")
		initial, err := os.ReadFile(cursor)
		if err != nil {
			t.Fatal(err)
		}
		for _, body := range []string{"", "null", "{}", `{"records":null}`, `{"records":[null]}`} {
			poll(body)
			if got, err := os.ReadFile(cursor); err != nil || string(got) != string(initial) {
				t.Errorf("history %q changed cursor from %s to %s: %v", body, initial, got, err)
			}
		}
		poll(`{"records":[{"id":20,"movieId":3,"data":{"importedPath":"/old.mkv"}}]}`)
		poll(`{"records":[{"id":21,"movieId":4,"data":{"importedPath":"/new.mkv"}}]}`)
		jobs := a.Transcode.Status().Jobs
		if len(jobs) != 1 || jobs[0].Path != "/new.mkv" || jobs[0].Kind != media.Movie || jobs[0].TitleID != 4 {
			t.Errorf("only the new import should convert: %+v", jobs)
		}
	})
}

func TestNativeDeletionRetiresOnlyRemovedSources(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	movie := importer.Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9}
	if err := a.Native.store.PutTitle(movie); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "movies", "Film (2001)", "Film (2001).mkv")
	writeLib(t, path)
	if err := a.Native.store.Put(importer.FileRecord{TitleKey: movie.Key(), Path: path}); err != nil {
		t.Fatal(err)
	}
	m := transcode.New(nil, verify.Tools{}, a.DataDir)
	a.Transcode = m
	m.SetOptions(transcode.Options{Enabled: true})
	m.SetPaused(true)
	m.Submit(transcode.Item{Kind: media.Movie, Path: path})
	m.Submit(transcode.Item{Kind: media.Movie, Path: path + ".other"})
	if len(a.TitleTranscodes(media.Movie, 9).Jobs) != 1 {
		t.Fatal("missing native job")
	}
	if _, err := a.DeleteMovieFile(t.Context(), 9, DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected the empty movie folder to be pruned")
	}
	st := transcode.New(nil, verify.Tools{}, a.DataDir).Status()
	if !st.Paused || st.Counts.Queued != 1 || st.Counts.Skipped != 1 || st.Jobs[1].Path != path || len(a.TitleTranscodes(media.Movie, 9).Jobs) != 0 {
		t.Fatalf("wrong jobs after deletion: %+v", st)
	}
}
