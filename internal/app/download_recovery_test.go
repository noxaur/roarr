package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
)

func TestRecoveryOnlyStartsInterruptedManagedDownloads(t *testing.T) {
	var mu sync.Mutex
	var starts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			if r.FormValue("filter") != "errored" {
				t.Error("expected filtered poll")
			}
			json.NewEncoder(w).Encode([]qbit.Torrent{
				{Hash: "native", State: "error"}, {Hash: "watch", State: "error"}, {Hash: "arr", State: "error"},
				{Hash: "other", State: "error"}, {Hash: "finished", State: "error", Progress: 1},
				{Hash: "stopped", State: "stoppedDL"}, {Hash: "paused", State: "pausedDL"}, {Hash: "missing", State: "missingFiles"},
				{Hash: "retired", State: "error"}, {Hash: "claimed", State: "error"}, {Hash: "done", State: "error"},
				{Hash: "NATIVE", State: "error"}, {Hash: "ALL", State: "error"}, {Hash: "watch|other", State: "error"},
			})
		case "/api/v3/queue":
			w.Write([]byte(`{"totalRecords":3,"records":[{"downloadId":"ARR"},{"downloadId":"native"},{"downloadId":"absent"}]}`))
		case "/api/v2/torrents/start":
			mu.Lock()
			defer mu.Unlock()
			starts = append(starts, r.PostFormValue("hashes"))
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer server.Close()
	a := testApp(t, &Clients{QBit: qbit.New(server.URL, "", ""), Sonarr: arr.NewSonarr(server.URL, "k")})
	a.Native = newNative(a, t.TempDir())
	a.Watch = newWatchFirst(a, t.TempDir())
	for _, h := range []string{"native", "stopped", "paused", "finished", "missing", "retired", "claimed", "all", "watch|other"} {
		a.Native.Track(NativeJob{Hash: h, Kind: media.Movie})
	}
	a.Native.jobs["retired"].State = "failed"
	a.Native.jobs["claimed"].replacing = true
	a.Watch.Track(WatchJob{Hash: "watch"})
	a.Watch.jobs["done"] = &WatchJob{Hash: "done", State: "done"}
	a.recoverDownloads(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 1 {
		t.Fatalf("expected one start, got %v", starts)
	}
	got := strings.Split(starts[0], "|")
	slices.Sort(got)
	if !slices.Equal(got, []string{"arr", "native", "watch"}) {
		t.Fatalf("restarted %v", starts)
	}
}

func TestRecoveryRepollsAfterDroppedBatch(t *testing.T) {
	var rows []qbit.Torrent
	var want []string
	for i := range 1001 {
		h := fmt.Sprintf("%040x", i+1)
		rows = append(rows, qbit.Torrent{Hash: h, State: "error", Progress: 0.5})
		want = append(want, h)
	}
	var mu sync.Mutex
	var batches [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			json.NewEncoder(w).Encode(rows)
		case "/api/v2/torrents/start":
			batches = append(batches, strings.Split(r.PostFormValue("hashes"), "|"))
			if len(batches) == 1 {
				panic(http.ErrAbortHandler)
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer server.Close()
	a := testApp(t, &Clients{QBit: qbit.New(server.URL, "", "")})
	a.Native = newNative(a, t.TempDir())
	a.Watch = newWatchFirst(a, t.TempDir())
	for _, h := range want {
		a.Native.jobs[h] = &NativeJob{Hash: h, State: "downloading"}
	}
	a.recoverDownloads(t.Context())
	mu.Lock()
	got := slices.Concat(batches...)
	slices.Sort(got)
	if len(batches) != 2 || !slices.Equal(got, want) {
		mu.Unlock()
		t.Fatalf("first poll sent %d hashes in %d batches", len(got), len(batches))
	}
	retry := batches[0][0]
	rows = []qbit.Torrent{{Hash: retry, State: "error"}}
	mu.Unlock()
	a.recoverDownloads(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 3 || !slices.Equal(batches[2], []string{retry}) {
		t.Fatalf("expected only %s on the next poll, got %v", retry, batches[2:])
	}
}

func TestImportWaitsForLibrarySpace(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	n := a.Native
	title := importer.Title{Kind: media.Movie, Title: "Fixture", TmdbID: 7}
	if err := n.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(dir, "Fixture.mkv"))
	fq := &fakeQBit{torrent: qbit.Torrent{Hash: "abc", State: "stalledUP", SavePath: dir, Progress: 1}, files: []qbit.File{{Name: "Fixture.mkv", Progress: 1, Size: 5}}}
	server := httptest.NewServer(fq)
	defer server.Close()
	a.clients.QBit = qbit.New(server.URL, "", "")
	attempts := 0
	a.Hooks.BeforeImport(func(context.Context, importer.Candidate) error {
		attempts++
		if attempts == 1 {
			return &os.PathError{Op: "write", Path: "library", Err: syscall.ENOSPC}
		}
		return nil
	})
	n.Track(NativeJob{Hash: "abc", Kind: media.Movie, TitleKey: title.Key(), CompletedAt: time.Now().Add(-time.Hour)})
	n.tick(t.Context())
	n.tick(t.Context())
	j := n.Jobs()[0]
	if attempts != 1 || j.final() || !strings.Contains(j.Message, "space") || j.Files[0].Attempts != 0 {
		t.Fatalf("attempts=%d job=%+v", attempts, j)
	}
	n.jobs["abc"].Files[0].SpaceRetry = time.Now().Add(-time.Second)
	n.tick(t.Context())
	if j := n.Jobs()[0]; j.State != "done" || j.Message != "" || !j.Files[0].Imported {
		t.Fatalf("recovered job %+v", j)
	}
}

func TestNativeFinishedCleanup(t *testing.T) {
	save := t.TempDir()
	var deletes []string
	var mu sync.Mutex
	a := nativeTestApp(t, t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			var ts []qbit.Torrent
			for _, h := range strings.Split(r.FormValue("hashes"), "|") {
				row := qbit.Torrent{Hash: h, SavePath: save, State: "stoppedUP", AddedOn: 123, Category: "original", Progress: 1}
				switch h {
				case "missing":
					continue
				case "new":
					row.AddedOn++
				case "other":
					row.Category = "personal"
				case "seeding":
					row.State = "uploading"
				case "partial":
					row.Progress = 0.9
				case "retry":
					mu.Lock()
					gone := len(deletes) == 2
					mu.Unlock()
					if gone {
						continue
					}
					row.State = "pausedUP"
				default:
					t.Errorf("unexpected cleanup candidate %q", h)
				}
				ts = append(ts, row)
			}
			json.NewEncoder(w).Encode(ts)
		case "/api/v2/torrents/delete":
			mu.Lock()
			defer mu.Unlock()
			deletes = append(deletes, r.FormValue("hashes"))
			if r.FormValue("deleteFiles") != "true" {
				t.Error("download data would remain")
			}
			if len(deletes) == 1 {
				http.Error(w, "busy", 500)
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	n := a.Native
	for _, h := range []string{"missing", "new", "other", "seeding", "partial", "retry"} {
		n.jobs[h] = &NativeJob{Hash: h, Kind: media.Movie, State: "done", SeedAddedOn: 123, SeedCategory: "original", Created: time.Now().Add(-8 * 24 * time.Hour)}
	}
	n.tick(t.Context())
	n.cleanFinished(t.Context())
	n = newNative(a, a.DataDir)
	n.tick(t.Context())
	if len(n.Jobs()) != 3 {
		t.Fatalf("expected only retry, partial and seeding to survive: %+v", n.Jobs())
	}
	n.cleanFinished(t.Context())
	n.cleanFinished(t.Context())
	n.tick(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(deletes, []string{"retry", "retry"}) || len(n.Jobs()) != 2 {
		t.Fatalf("deletes %v, jobs %+v", deletes, n.Jobs())
	}
}

func TestNativeCleanupOwnership(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			dir := t.TempDir()
			row := qbit.Torrent{Hash: goodHash, AddedOn: time.Now().Unix(), Category: "roarr", SavePath: "/downloads", State: "stoppedUP", Progress: 1}
			fq := &swarmQBit{torrents: map[string]qbit.Torrent{}, files: map[string][]qbit.File{goodHash: {{Name: "Film.2026.mkv", Size: 5, Progress: 1, Priority: 1}}}}
			if existing {
				fq.torrents[goodHash] = row
			}
			a := nativeTestApp(t, dir, fq)
			title := importer.Title{Kind: media.Movie, Title: "Film", Year: 2026, TmdbID: 1}
			if err := a.Native.Store().PutTitle(title); err != nil {
				t.Fatal(err)
			}
			writeLib(t, filepath.Join(dir, "downloads", "Film.2026.mkv"))
			rel := Release{Title: "Film.2026", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}
			if res, err := a.Grab(t.Context(), GrabRequest{Kind: media.Movie, MovieID: 1, Release: rel}); err != nil || !res.OK {
				t.Fatalf("grab: %+v %v", res, err)
			}
			fq.mu.Lock()
			fq.torrents[goodHash] = row
			fq.mu.Unlock()
			n := a.Native
			before, err := os.ReadFile(n.path)
			if err != nil {
				t.Fatal(err)
			}
			n.tick(t.Context())
			// Simulate a crash between the library commit and saving the job.
			if err := os.WriteFile(n.path, before, 0600); err != nil {
				t.Fatal(err)
			}
			n = newNative(a, a.DataDir)
			n.tick(t.Context())
			j := n.Jobs()[0]
			if j.State != "done" || !j.Files[0].Imported {
				t.Fatalf("job %+v", j)
			}
			n.cleanFinished(t.Context())
			if fq.has(goodHash) != existing {
				t.Fatalf("existing=%v, deleted=%v", existing, fq.deleted)
			}
		})
	}
}

func TestNativeCleanupSeparateDirectories(t *testing.T) {
	root := t.TempDir()
	tv := filepath.Join(root, "tv")
	season := filepath.Join(tv, "Show", "Season 1")
	writeLib(t, filepath.Join(season, "Episode.mkv"))
	alias := filepath.Join(root, "downloads")
	if err := os.Symlink(season, alias); err != nil {
		t.Fatal(err)
	}
	for _, save := range []string{root, tv, season, alias, ""} {
		if separateDownloads(save, tv) {
			t.Errorf("allowed deletion in %q", save)
		}
	}
}

func TestNativeCleanupBatchesAndKeepsClaimedJobs(t *testing.T) {
	var n *Native
	claimed := strings.Repeat("a", 40)
	a := nativeTestApp(t, t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			if len(r.RequestURI) > 8192 {
				http.Error(w, "too long", 414)
				return
			}
			rows := []qbit.Torrent{}
			if strings.Contains(r.FormValue("hashes"), claimed) {
				n.mu.Lock()
				n.jobs[claimed].replacing = true
				n.mu.Unlock()
				rows = append(rows, qbit.Torrent{Hash: claimed, AddedOn: 123, Category: "roarr", Progress: 1, State: "stoppedUP"})
			}
			json.NewEncoder(w).Encode(rows)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	n = a.Native
	for i := 0; i < 200; i++ {
		h := fmt.Sprintf("%040x", i)
		n.jobs[h] = &NativeJob{Hash: h, State: "done", SeedCategory: "roarr", SeedAddedOn: 123}
	}
	n.jobs[claimed] = &NativeJob{Hash: claimed, State: "done", SeedCategory: "roarr", SeedAddedOn: 123}
	n.cleanFinished(t.Context())
	for h, j := range n.jobs {
		if (j.SeedAddedOn != 0) != (h == claimed) {
			t.Errorf("unexpected cleanup for %s", h)
			break
		}
	}
}
