package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
)

func TestImportsSummary(t *testing.T) {
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "SEERR_URL", "JELLYFIN_URL", "QBIT_URL", "TRANSCODE", "TV_ROOT", "MOVIES_ROOT"} {
		t.Setenv(k, "")
	}
	t.Setenv("IMPORT_MODE", "native")
	t.Setenv("IMPORT_STANDALONE", "1")
	dir := t.TempDir()
	settings, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := app.New(t.Context(), settings, dir)
	s := &Server{app: a}
	get := func(query string) map[string]json.RawMessage {
		t.Helper()
		w := httptest.NewRecorder()
		s.imports(w, httptest.NewRequest("GET", "/api/imports"+query, nil))
		var out map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
			t.Fatalf("GET %q: %d %s", query, w.Code, w.Body)
		}
		return out
	}
	if empty := get("?summary=1"); string(empty["jobs"]) != "[]" || string(empty["fileCount"]) != "0" {
		t.Fatalf("empty summary: %s", empty)
	}

	show := importer.Title{Kind: media.TV, TmdbID: 7, Title: "Show"}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	if err := a.Native.Store().Put(importer.FileRecord{TitleKey: show.Key(), Path: "episode.mkv"},
		importer.FileRecord{TitleKey: "movie:tmdb:1", Path: "movie.mkv"}); err != nil {
		t.Fatal(err)
	}
	a.Blocklist().Add(app.Blocked{Hash: "abc", Release: "Blocked"})
	for i := range 15 {
		a.Native.Track(app.NativeJob{Hash: fmt.Sprint(i), Kind: media.TV, TitleName: show.Title, Release: "Pack",
			Message: "Waiting", Progress: 0.5, Files: []app.NativeFile{{Dest: "episode.mkv"}}})
	}

	full, summary := get(""), get("?summary=1")
	if len(summary) != 6 || string(summary["fileCount"]) != "2" || string(summary["mode"]) != `"native"` || string(summary["standalone"]) != "true" {
		t.Fatalf("summary: %s", summary)
	}
	for _, key := range []string{"takeover", "blocklist"} {
		if summary[key] == nil || string(summary[key]) != string(full[key]) {
			t.Errorf("%s: got %s, want %s", key, summary[key], full[key])
		}
	}
	var jobs []map[string]any
	if err := json.Unmarshal(summary["jobs"], &jobs); err != nil || len(jobs) != 12 {
		t.Fatalf("recent jobs: %s", summary["jobs"])
	}
	for i, job := range jobs {
		want := map[string]any{"hash": fmt.Sprint(14 - i), "titleName": "Show", "release": "Pack", "state": "waiting", "message": "Waiting", "progress": 0.5}
		if !reflect.DeepEqual(job, want) {
			t.Errorf("job %d: got %v, want %v", i, job, want)
		}
	}

	if full["fileCount"] != nil || !reflect.DeepEqual(full, get("?summary=0")) {
		t.Fatal("only summary=1 should select the summary")
	}
	for _, key := range []string{"mode", "standalone", "tvRoot", "movieRoot", "transfer", "pathMap", "category", "missingSearchHours", "titles"} {
		if full[key] == nil {
			t.Errorf("full imports missing %s", key)
		}
	}
	var all []app.NativeJob
	if err := json.Unmarshal(full["jobs"], &all); err != nil || len(all) != 15 || len(all[0].Files) != 1 {
		t.Fatalf("full jobs lost details: %s", full["jobs"])
	}
	var files []importer.FileRecord
	if err := json.Unmarshal(full["files"], &files); err != nil || len(files) != 2 {
		t.Fatalf("full files: %+v, %v", files, err)
	}
	if err := json.Unmarshal(get("?title=" + show.Key())["files"], &files); err != nil || len(files) != 1 || files[0].Path != "episode.mkv" {
		t.Fatalf("filtered files: %+v, %v", files, err)
	}
}

func TestUnblockReportsSaveFailure(t *testing.T) {
	a, srv := newLiveTestServer(t)
	a.Blocklist().Add(app.Blocked{Hash: "abc", Release: "Show.S01"})
	tmp := filepath.Join(a.DataDir, "blocklist.json.tmp")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	remove := func(want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "DELETE", srv.URL+"/api/blocklist/abc", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Roarr", "1")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("unblock: got %d, want %d", res.StatusCode, want)
		}
	}
	remove(http.StatusInternalServerError)
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	remove(http.StatusOK)
	remove(http.StatusNotFound)
}
