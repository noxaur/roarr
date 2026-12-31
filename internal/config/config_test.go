package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		" http://sonarr:8989/ ": "http://sonarr:8989",
		"sonarr:8989":           "http://sonarr:8989",
		"192.168.1.5:7878/":     "http://192.168.1.5:7878",
		"https://x.example/r":   "https://x.example/r",
		"":                      "",
	} {
		if got := NormalizeURL(in); got != want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func clearEnv(t *testing.T) {
	t.Helper()
	for _, e := range envSpec {
		t.Setenv(e.key, "")
	}
}

func TestTranscodeDefaultsAndEnv(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tc := st.Get().Transcode
	if tc.Enabled || tc.Mode != "software" || tc.Concurrency != 1 || tc.Preset != 8 || tc.MinSavings != 15 {
		t.Errorf("defaults wrong: %+v", tc)
	}
	t.Setenv("TRANSCODE", "true")
	t.Setenv("TRANSCODE_CONCURRENCY", "99")
	t.Setenv("TRANSCODE_NICE", "0")
	t.Setenv("TRANSCODE_PRESET", "0")
	t.Setenv("TRANSCODE_FILM_GRAIN", "8")
	st, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tc = st.Get().Transcode
	if !tc.Enabled || tc.Concurrency != 8 || tc.Preset != 8 || tc.Nice != 0 || tc.FilmGrain != 8 {
		t.Errorf("env not applied or not clamped: %+v", tc)
	}
}

func TestTranscodeModeCompatibility(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"transcode":{"enabled":true,"preset":6,"minSavings":43}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	open := func() *Store {
		t.Helper()
		st, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	legacy := st.Get().Transcode
	if !legacy.Enabled || legacy.Mode != "software" || legacy.Preset != 6 || legacy.MinSavings != 43 {
		t.Fatalf("existing software conversion changed: %+v", legacy)
	}
	for _, mode := range []string{"auto", "hevc", "h264", "software"} {
		if _, err := st.UpdateAdmin(func(s *Settings) { s.Transcode.Mode = mode }); err != nil {
			t.Fatal(err)
		}
		if got := open().Get().Transcode; got.Mode != mode || got.Preset != 6 || got.MinSavings != 43 {
			t.Fatalf("saved %s: %+v", mode, got)
		}
	}
	t.Setenv("TRANSCODE_MODE", "HEVC")
	st = open()
	if !st.Locked()["TRANSCODE_MODE"] || st.Get().Transcode.Mode != "hevc" {
		t.Fatalf("missing environment override: %+v", st.Get().Transcode)
	}
	if _, err := st.UpdateAdmin(func(s *Settings) { s.Transcode.Mode = "auto" }); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRANSCODE_MODE", "typo")
	if got := open().Get().Transcode.Mode; got != "typo" {
		t.Fatalf("invalid hardware mode silently became %q", got)
	}
	t.Setenv("TRANSCODE_MODE", "")
	if got := open().Get().Transcode.Mode; got != "software" {
		t.Fatalf("Admin changed a locked mode to %q", got)
	}
}

func TestTranscodeScheduleCleaned(t *testing.T) {
	clearEnv(t)
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.Update(func(s *Settings) {
		s.Transcode.Schedule = []Window{
			{Days: []int{5, 1, 1, 9}, From: " 22:00", To: "07:00"},
			{From: "00:00", To: "24:00"},
			{From: "24:00", To: "06:00"},
			{From: "7:5", To: "08:00"},
			{From: "12:-0", To: "13:00"},
			{From: "12:00", To: "12:+1"},
			{From: "+1:00", To: "02:00"},
			{From: "25:00", To: "08:00"},
			{Days: []int{7, -1}, From: "01:00", To: "02:00"},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Window{{Days: []int{1, 5}, From: "22:00", To: "07:00"}, {From: "00:00", To: "24:00"}}
	if !reflect.DeepEqual(got.Transcode.Schedule, want) {
		t.Errorf("schedule = %+v, want %+v", got.Transcode.Schedule, want)
	}
}

func TestVerifyEnv(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"verify":{"enabled":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERIFY_MEDIA", "auto")
	t.Setenv("VERIFY_PATH_MAP", "/downloads=/data")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	v := s.Get().Verify
	if !s.Locked()["VERIFY_MEDIA"] || v.Enabled != nil || v.PathMap != "/downloads=/data" {
		t.Fatalf("auto: %+v", v)
	}
	t.Setenv("VERIFY_MEDIA", "false")
	s, _ = Open(t.TempDir())
	if v := s.Get().Verify; v.Enabled == nil || *v.Enabled {
		t.Fatalf("off: %+v", v)
	}
}

func TestLegacyLanguage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"prefs":{"language":"German"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := s.Get().Prefs; !reflect.DeepEqual(p.Languages, []string{"German"}) || p.Language != nil {
		t.Fatalf("languages = %q, language = %v", p.Languages, p.Language)
	}
	// An empty legacy language allowed any.
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"prefs":{"language":""}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, _ = Open(dir); s == nil || s.Get().Prefs.Languages == nil || len(s.Get().Prefs.Languages) != 0 {
		t.Fatalf("empty legacy language: %+v", s.Get().Prefs.Languages)
	}
	s, _ = Open(t.TempDir())
	if p := s.Get().Prefs; !reflect.DeepEqual(p.Languages, []string{"English"}) {
		t.Fatalf("default languages = %q", p.Languages)
	}
}

func TestImportSettings(t *testing.T) {
	clearEnv(t)
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if im := s.Get().Import; im.Mode != "arr" || im.Transfer != "hardlink" || im.Category != "roarr" || im.Native() {
		t.Fatalf("defaults: %+v", im)
	}
	t.Setenv("IMPORT_MODE", "Native")
	t.Setenv("TV_ROOT", "/data/tv")
	t.Setenv("MOVIES_ROOT", "/data/movies")
	t.Setenv("IMPORT_TRANSFER", "teleport")
	t.Setenv("QBIT_PATH_MAP", "/downloads=/data/downloads")
	s, err = Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	im := s.Get().Import
	if !im.Native() || im.TVRoot != "/data/tv" || im.MovieRoot != "/data/movies" || im.Transfer != "hardlink" || im.PathMap != "/downloads=/data/downloads" {
		t.Fatalf("from env: %+v", im)
	}
	if !s.Locked()["IMPORT_MODE"] {
		t.Fatal("IMPORT_MODE should be locked")
	}
}

func TestUpdateDeliversSettingsInSaveOrder(t *testing.T) {
	clearEnv(t)
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	seen := make(chan int, 2)
	store.Subscribe(func(s Settings) {
		if store.Get().Transcode.Concurrency != s.Transcode.Concurrency {
			t.Error("published settings differ from the delivered snapshot")
		}
		if s.Transcode.Concurrency == 2 {
			close(started)
			<-release
		}
		seen <- s.Transcode.Concurrency
	})
	update := func(n int) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := store.Update(func(s *Settings) { s.Transcode.Concurrency = n })
			done <- err
		}()
		return done
	}
	first := update(2)
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("first update missed the subscriber: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("subscriber never started")
	}
	second := update(3)
	select {
	case err := <-second:
		close(release)
		<-first
		t.Fatalf("second update overtook the first: %v", err)
	case <-time.After(25 * time.Millisecond):
		close(release)
	}
	for _, done := range []chan error{first, second} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	close(seen)
	if a, b := <-seen, <-seen; a != 2 || b != 3 || store.Get().Transcode.Concurrency != b {
		t.Fatalf("subscriber got %d then %d", a, b)
	}
}
