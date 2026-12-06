package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
)

// A kind roarr does not get is the caller's mistake, not roarr's.
func TestUnknownKindIsABadRequest(t *testing.T) {
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "SEERR_URL", "JELLYFIN_URL", "QBIT_URL", "AUTH_MODE", "IMPORT_MODE", "TRANSCODE"} {
		t.Setenv(k, "")
	}
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &Server{app: app.New(ctx, store, t.TempDir())}
	for _, h := range []http.HandlerFunc{s.grab, s.auto} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"opera"}`)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("status %d, want 400: %s", w.Code, w.Body)
		}
	}
}
