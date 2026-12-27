package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
)

// A kind roarr does not get is the caller's mistake, not roarr's.
func TestUnknownKindIsABadRequest(t *testing.T) {
	t.Setenv("IMPORT_MODE", "")
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{app: &app.App{Settings: store}}
	for _, h := range []http.HandlerFunc{s.grab, s.auto} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"kind":"opera"}`)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("status %d, want 400: %s", w.Code, w.Body)
		}
	}
}
