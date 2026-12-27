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
