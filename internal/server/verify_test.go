package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/verify"
)

func verificationServer(t *testing.T, pending, qbURL string) *Server {
	t.Helper()
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "SEERR_URL", "JELLYFIN_URL", "TRANSCODE", "TV_ROOT", "MOVIES_ROOT"} {
		t.Setenv(k, "")
	}
	t.Setenv("QBIT_URL", qbURL)
	dir := t.TempDir()
	records := `[
		{"hash":"a","seriesId":7,"state":"done","rejected":true,"verdict":{"level":"fail"}},
		{"hash":"` + pending + `","movieId":8,"state":"pending"}
	]`
	if err := os.WriteFile(filepath.Join(dir, "verify.json"), []byte(records), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{app: app.New(t.Context(), store, dir)}
}

func TestVerifyDismissReportsFailedWrite(t *testing.T) {
	s := verificationServer(t, "b", "")
	dismiss := func(hash string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/verify/"+hash+"/dismiss", nil)
		req.SetPathValue("hash", hash)
		w := httptest.NewRecorder()
		s.verifyDismiss(w, req)
		if w.Code != want {
			t.Errorf("dismiss %q: got %d want %d: %s", hash, w.Code, want, w.Body)
		}
	}
	tmp := filepath.Join(s.app.DataDir, "verify.json.tmp")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	dismiss("unknown", 404)
	dismiss("A", 500)
	if r, ok := s.app.Verify.Record("a"); !ok || r.Dismissed || !r.Rejected {
		t.Errorf("failed save changed verdict: %+v", r)
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	dismiss("A", 200)
	b, err := os.ReadFile(filepath.Join(s.app.DataDir, "verify.json"))
	if err != nil {
		t.Fatal(err)
	}
	var records []app.VerifyRecord
	if err := json.Unmarshal(b, &records); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Hash == "a" && r.Dismissed && !r.Rejected {
			return
		}
	}
	t.Fatalf("dismissal missing from %s", b)
}

func TestVerifyRecheckIncompleteTorrent(t *testing.T) {
	probe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFPROBE_PATH", probe)
	hash := strings.Repeat("a", 40)
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			w.Write([]byte(`[{"hash":"` + hash + `","progress":0.25}]`))
		case "/api/v2/torrents/files":
			w.Write([]byte(`[{"index":0,"name":"Show.S01E01.mkv","priority":1,"progress":0.25}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qb.Close()
	s := verificationServer(t, hash, qb.URL)
	req := httptest.NewRequest("POST", "/api/verify/"+hash+"/recheck", nil)
	req.SetPathValue("hash", hash)
	w := httptest.NewRecorder()
	s.verifyRecheck(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("recheck: %d %s", w.Code, w.Body)
	}
}

func TestVerifySummary(t *testing.T) {
	s := verificationServer(t, "b", "")
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"a", "b"}},
		{"?summary=0", []string{"a", "b"}},
		{"?seriesId=7", []string{"a"}},
		{"?movieId=8", []string{"b"}},
		{"?level=warn", []string{}},
		{"?level=fail", []string{"a"}},
		{"?summary=1", []string{}},
	} {
		w := httptest.NewRecorder()
		s.verifyList(w, httptest.NewRequest("GET", "/api/verify"+tc.query, nil))
		var got struct {
			Enabled *bool
			Tools   *verify.Tools
			Items   []app.VerifyRecord
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
			t.Fatalf("GET %q: %d %s", tc.query, w.Code, w.Body)
		}
		if got.Enabled == nil || *got.Enabled != s.app.Verify.Enabled() || got.Tools == nil || *got.Tools != s.app.Verify.Tools() {
			t.Errorf("GET %q lost verifier status: %s", tc.query, w.Body)
		}
		var hashes []string
		for _, rec := range got.Items {
			hashes = append(hashes, rec.Hash)
		}
		if got.Items == nil || !slices.Equal(hashes, tc.want) {
			t.Errorf("GET %q: want items %v, got %s", tc.query, tc.want, w.Body)
		}
	}
}
