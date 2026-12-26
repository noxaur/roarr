package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/verify"
)

func TestVerifySummary(t *testing.T) {
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "SEERR_URL", "JELLYFIN_URL", "QBIT_URL", "TRANSCODE", "TV_ROOT", "MOVIES_ROOT"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	const records = `[
		{"hash":"a","seriesId":7,"state":"done","verdict":{"level":"fail"}},
		{"hash":"b","movieId":8,"state":"pending"}
	]`
	if err := os.WriteFile(filepath.Join(dir, "verify.json"), []byte(records), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{app: app.New(t.Context(), store, dir)}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"a", "b"}},
		{"?summary=0", []string{"a", "b"}},
		{"?seriesId=7", []string{"a"}},
		{"?movieId=8", []string{"b"}},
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
