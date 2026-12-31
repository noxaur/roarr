package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
)

// The UI saves by sending back what GET returned, with its edits: PUT
// replaces the whole object. Every field must survive that round trip, or a
// save from one Admin tab resets settings on another.
func TestSettingsRoundTrip(t *testing.T) {
	// Environment values override the file; keep them out of the comparison.
	for _, k := range []string{"SONARR_URL", "SONARR_API_KEY", "QBIT_URL", "QBIT_USERNAME", "QBIT_PASSWORD", "AUTH_MODE", "AUTH_PASSWORD",
		"SEERR_AUTO_FETCH", "TRANSCODE", "TRANSCODE_MODE", "TRANSCODE_CONCURRENCY", "TRANSCODE_NICE", "TRANSCODE_CRF", "TRANSCODE_PRESET", "TRANSCODE_FILM_GRAIN",
		"TRANSCODE_MIN_SAVINGS", "TRANSCODE_PATH_MAP", "VERIFY_MEDIA", "VERIFY_PATH_MAP", "IMPORT_MODE", "TV_ROOT",
		"MOVIES_ROOT", "IMPORT_TRANSFER", "QBIT_PATH_MAP", "QBIT_CATEGORY", "QBIT_SAVE_PATH"} {
		t.Setenv(k, "")
	}
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	off := false
	want, err := store.Update(func(s *config.Settings) {
		s.Sonarr = config.Service{URL: "http://sonarr:8989", APIKey: "sonarr-key"}
		s.QBit = config.Service{URL: "http://qbit:8080", Username: "admin", Password: "qbit-pass"}
		s.AuthMode, s.AuthPassword = "password", "secret"
		s.Behaviour.SeerrAutoFetch = true
		s.Prefs.Languages = []string{"English", "Japanese"}
		s.Transcode = config.Transcode{Enabled: true, Mode: "hevc", Concurrency: 3, Nice: 5, CRF: 28, Preset: 8, FilmGrain: 12, MinSavings: 20, PathMap: "/tv=/media/tv",
			Schedule: []config.Window{{Days: []int{1, 2, 3, 4, 5}, From: "22:00", To: "07:00"}, {From: "00:00", To: "24:00"}}}
		s.Verify = config.Verify{Enabled: &off, PathMap: "/downloads=/data/downloads"}
		s.Import = config.Import{Mode: "native", TVRoot: "/media/tv", MovieRoot: "/media/movies", Transfer: "copy", PathMap: "/dl=/data/dl", Category: "films", SavePath: "/dl/roarr"}
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{app: &app.App{Settings: store}}

	roundTripSettings(t, s)
	if after := store.Get(); !reflect.DeepEqual(after, want) {
		t.Fatalf("settings changed by a round trip:\nwant %+v\ngot  %+v", want, after)
	}

	// Unset verify.enabled ("auto" in the UI) must also survive.
	if _, err := store.Update(func(s *config.Settings) { s.Verify.Enabled = nil }); err != nil {
		t.Fatal(err)
	}
	roundTripSettings(t, s)
	if v := store.Get().Verify; v.Enabled != nil || v.PathMap == "" {
		t.Fatalf("verify after auto round trip: %+v", v)
	}
}

func TestSettingsKeepHardwareMode(t *testing.T) {
	for _, k := range []string{"TRANSCODE_MODE", "TRANSCODE_MIN_SAVINGS", "AUTH_MODE", "AUTH_PASSWORD"} {
		t.Setenv(k, "")
	}
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{app: &app.App{Settings: store}}
	put := func(body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.putSettings(w, httptest.NewRequest("PUT", "/api/settings", bytes.NewBufferString(body)))
		if w.Code != want {
			t.Fatalf("PUT %s: %d %s", body, w.Code, w.Body)
		}
	}
	put(`{"transcode":{"mode":"hevc"}}`, 200)
	put(`{"transcode":{"enabled":true,"minSavings":40}}`, 200)
	put(`{"transcode":{"mode":"typo"}}`, 400)
	if got := store.Get().Transcode; got.Mode != "hevc" || got.MinSavings != 40 {
		t.Fatalf("an old client or invalid mode changed the hardware policy: %+v", got)
	}
}

// A client that does not know an import setting sends the object without
// it. That must not reset the setting: 0 turns the missing search off.
func TestSettingsPartialImportKeepsStoredFields(t *testing.T) {
	for _, k := range []string{"IMPORT_MODE", "TV_ROOT", "MOVIES_ROOT", "IMPORT_TRANSFER", "QBIT_PATH_MAP", "QBIT_CATEGORY", "QBIT_SAVE_PATH", "MISSING_SEARCH_HOURS", "AUTH_MODE", "AUTH_PASSWORD"} {
		t.Setenv(k, "")
	}
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Import = config.Import{Mode: "native", TVRoot: "/media/tv", MissingSearchHours: 6}
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{app: &app.App{Settings: store}}
	put := func(body string) config.Import {
		t.Helper()
		w := httptest.NewRecorder()
		s.putSettings(w, httptest.NewRequest("PUT", "/api/settings", bytes.NewReader([]byte(body))))
		if w.Code != 200 {
			t.Fatalf("PUT %s: %d %s", body, w.Code, w.Body)
		}
		return store.Get().Import
	}
	if got := put(`{"import":{"mode":"native","tvRoot":"/tv"}}`); got.MissingSearchHours != 6 || got.TVRoot != "/tv" {
		t.Fatalf("a PUT without missingSearchHours must keep it and apply the rest: %+v", got)
	}
	if got := put(`{}`); got.Mode != "native" || got.TVRoot != "/tv" || got.MissingSearchHours != 6 {
		t.Fatalf("a PUT without import must keep it all: %+v", got)
	}
	if got := put(`{"import":{"mode":"native","tvRoot":"","missingSearchHours":0}}`); got.MissingSearchHours != 0 || got.TVRoot != "" {
		t.Fatalf("an explicit 0 or empty value must be stored: %+v", got)
	}
}

func TestStatusIgnoresLateProbeAfterSettingsChange(t *testing.T) {
	for _, k := range []string{"SONARR_URL", "RADARR_URL", "PROWLARR_URL", "JELLYFIN_URL", "SEERR_URL", "QBIT_URL", "IMPORT_MODE", "TRANSCODE", "AUTH_MODE", "AUTH_PASSWORD"} {
		t.Setenv(k, "")
	}
	started, release := make(chan struct{}, 1), make(chan struct{}, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			started <- struct{}{}
			<-release
			io.WriteString(w, `{"Version":"old"}`)
		}
	}))
	defer up.Close()
	defer close(release)
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(st *config.Settings) { st.Jellyfin.URL = up.URL }); err != nil {
		t.Fatal(err)
	}
	s := &Server{app: app.New(t.Context(), store, dir)}
	get := func(path string) map[string]serviceStatus {
		w := httptest.NewRecorder()
		s.statusHandler(w, httptest.NewRequest("GET", path, nil))
		var got struct{ Services map[string]serviceStatus }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Error(err)
		}
		return got.Services
	}
	done := make(chan map[string]serviceStatus, 1)
	go func() { done <- get("/api/status") }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("Jellyfin probe did not start")
	}
	put := httptest.NewRecorder()
	s.putSettings(put, httptest.NewRequest("PUT", "/api/settings", bytes.NewBufferString(`{"authMode":"none"}`)))
	if put.Code != 200 {
		t.Fatalf("PUT: %d %s", put.Code, put.Body)
	}
	if fresh := get("/api/status?fresh=1"); fresh["jellyfin"].Configured {
		t.Fatalf("fresh: %+v", fresh)
	}
	release <- struct{}{}
	previous := <-done
	if len(previous) != 6 || previous["jellyfin"].Version != "old" || previous["qbittorrent"].Configured {
		t.Fatalf("original: %+v", previous)
	}
	if cached := get("/api/status"); len(cached) != 6 || cached["jellyfin"].Configured {
		t.Fatalf("cached: %+v", cached)
	}
}

func roundTripSettings(t *testing.T, s *Server) {
	t.Helper()
	get := httptest.NewRecorder()
	s.getSettings(get, httptest.NewRequest("GET", "/api/settings", nil))
	if get.Code != 200 {
		t.Fatalf("GET: %d %s", get.Code, get.Body)
	}
	var got struct {
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	put := httptest.NewRecorder()
	s.putSettings(put, httptest.NewRequest("PUT", "/api/settings", bytes.NewReader(got.Settings)))
	if put.Code != 200 {
		t.Fatalf("PUT: %d %s", put.Code, put.Body)
	}
}

func TestSettingsRejectUnusableSignIn(t *testing.T) {
	for _, key := range []string{"AUTH_MODE", "AUTH_PASSWORD", "JELLYFIN_URL"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{app: &app.App{Settings: store}}
	put := func(body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.putSettings(w, httptest.NewRequest("PUT", "/api/settings", bytes.NewBufferString(body)))
		if w.Code != want {
			t.Fatalf("got %d for %s, want %d", w.Code, body, want)
		}
	}
	put(`{"authMode":"password","authPassword":"••••••••"}`, 400)
	put(`{"authMode":"password","authPassword":"saved"}`, 200)
	put(`{"authMode":"password","authPassword":""}`, 400)
	put(`{"authMode":"jellyfin","jellyfin":{"url":"  / "}}`, 400)
	put(`{"authMode":"unknown"}`, 400)
	reopened, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []config.Settings{store.Get(), reopened.Get()} {
		if cfg.AuthMode != "password" || cfg.AuthPassword != "saved" {
			t.Fatal("failed save changed sign-in")
		}
	}
	t.Setenv("JELLYFIN_URL", "jellyfin:8096")
	store, err = config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.app.Settings = store
	put(`{"authMode":"jellyfin"}`, 200)
	if got := store.Get(); got.Jellyfin.URL != "http://jellyfin:8096" || got.AuthMode != "jellyfin" {
		t.Fatal("environment URL missing")
	}
	put(`{"authMode":"jellyfin","authPassword":"typed-before-switching-back"}`, 200)
	if store.Get().AuthMode != "jellyfin" {
		t.Fatal("an unused password changed the selected sign-in method")
	}
}

func TestSettingsPreserveValuesUnderEnvironment(t *testing.T) {
	keys := []string{"SONARR_URL", "SONARR_API_KEY", "AUTH_MODE", "AUTH_PASSWORD", "JELLYFIN_URL", "VERIFY_MEDIA", "TRANSCODE_NICE", "WATCH_FIRST", "TV_ROOT"}
	for _, key := range keys {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	open := func() *config.Store {
		t.Helper()
		st, err := config.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	before, err := open().Update(func(st *config.Settings) {
		st.Sonarr = config.Service{URL: "http://old", APIKey: "old-key"}
		off := false
		st.Verify.Enabled = &off
		st.Import.TVRoot = "/tv"
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SONARR_URL", "new")
	t.Setenv("SONARR_API_KEY", "new-key")
	t.Setenv("AUTH_PASSWORD", "env-password")
	t.Setenv("VERIFY_MEDIA", "auto")
	t.Setenv("TRANSCODE_NICE", "0")
	t.Setenv("WATCH_FIRST", "off")
	t.Setenv("TV_ROOT", "/new")
	store := open()
	roundTripSettings(t, &Server{app: &app.App{Settings: store}})
	if got := store.Get(); got.Sonarr.URL != "http://new" || got.AuthMode != "password" || got.AuthPassword != "env-password" || got.Verify.Enabled != nil || got.Behaviour.WatchFirst || got.Transcode.Nice != 0 || got.Import.TVRoot != "/new" {
		t.Fatal("locked settings did not take precedence")
	}
	for _, key := range keys {
		t.Setenv(key, "")
	}
	got := open().Get()
	if got.Sonarr != before.Sonarr || got.AuthPassword != "" || got.AuthMode != before.AuthMode || got.Verify.Enabled == nil || *got.Verify.Enabled || !got.Behaviour.WatchFirst || got.Transcode.Nice != before.Transcode.Nice || got.Import.TVRoot != "/tv" {
		t.Fatal("saving Admin overwrote the values beneath environment settings")
	}
}
