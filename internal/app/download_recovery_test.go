package app

import (
	"context"
	"encoding/json"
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
				{Hash: "retired", State: "error"},
			})
		case "/api/v3/queue":
			w.Write([]byte(`{"totalRecords":1,"records":[{"downloadId":"ARR"}]}`))
		case "/api/v2/torrents/start":
			mu.Lock()
			defer mu.Unlock()
			starts = append(starts, r.FormValue("hashes"))
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer server.Close()
	a := testApp(t, &Clients{QBit: qbit.New(server.URL, "", ""), Sonarr: arr.NewSonarr(server.URL, "k")})
	a.Native = newNative(a, t.TempDir())
	a.Watch = newWatchFirst(a, t.TempDir())
	for _, h := range []string{"native", "stopped", "paused", "finished", "missing", "retired"} {
		a.Native.Track(NativeJob{Hash: h, Kind: media.Movie})
	}
	a.Native.jobs["retired"].State = "failed"
	a.Watch.Track(WatchJob{Hash: "watch"})
	a.recoverDownloads(t.Context())
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(starts)
	if !slices.Equal(starts, []string{"arr", "native", "watch"}) {
		t.Fatalf("restarted %v", starts)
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
	var deletes []string
	var mu sync.Mutex
	a := nativeTestApp(t, t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			var ts []qbit.Torrent
			for _, h := range strings.Split(r.FormValue("hashes"), "|") {
				row := qbit.Torrent{Hash: h, State: "stoppedUP", AddedOn: 123, Category: "roarr", Progress: 1}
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
		n.jobs[h] = &NativeJob{Hash: h, Kind: media.Movie, State: "done", SeedAddedOn: 123, Created: time.Now().Add(-8 * 24 * time.Hour)}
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

func TestNativeCleanupKeepsPreexistingTorrent(t *testing.T) {
	dir := t.TempDir()
	fq := &swarmQBit{
		torrents: map[string]qbit.Torrent{"old": {Hash: "old", AddedOn: 123, Category: "roarr", SavePath: "/downloads", State: "stoppedUP", Progress: 1}},
		files:    map[string][]qbit.File{"old": {{Name: "Film.2026.mkv", Size: 3, Progress: 1, Priority: 1}}},
	}
	a := nativeTestApp(t, dir, fq)
	title := importer.Title{Kind: media.Movie, Title: "Film", Year: 2026, TmdbID: 1}
	if err := a.Native.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(dir, "downloads", "Film.2026.mkv"))
	a.Native.Track(NativeJob{Hash: "old", Kind: media.Movie, TitleKey: title.Key(), Release: "Film.2026"})
	a.Native.tick(t.Context())
	if j := a.Native.Jobs()[0]; j.State != "done" || !j.Files[0].Imported {
		t.Fatalf("job %+v", j)
	}
	a.Native.cleanFinished(t.Context())
	if !fq.has("old") {
		t.Fatal("deleted a torrent that predates the grab")
	}
}
