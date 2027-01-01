package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/transcode"
	"github.com/noxaur/roarr/internal/verify"
)

func TestTranscodeSummary(t *testing.T) {
	t.Setenv("AUTH_MODE", "none")
	dir := t.TempDir()
	settings, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := transcode.New(nil, verify.Tools{}, dir)
	s := &Server{app: &app.App{Settings: settings, Transcode: m}}
	h := s.Handler()
	request := func(method, suffix string) transcode.Status {
		t.Helper()
		r := httptest.NewRequest(method, "/api/transcode"+suffix, nil)
		r.Header.Set("X-Roarr", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var st transcode.Status
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &st) != nil {
			t.Fatalf("%s %s: %d %s", method, suffix, w.Code, w.Body)
		}
		return st
	}
	if st := request("GET", "?summary=1"); st.Enabled || st.Jobs == nil || len(st.Jobs) != 0 {
		t.Fatalf("empty queue: %+v", st)
	}
	m.SetOptions(transcode.Options{Enabled: true})
	for i := range 25 {
		m.Submit(transcode.Item{Kind: media.TV, TitleID: 7, Path: fmt.Sprintf("%d.mkv", i)})
	}
	full := request("GET", "")
	if len(full.Jobs) != 25 || full.Counts.Queued != 25 || !reflect.DeepEqual(full, request("GET", "?summary=0")) {
		t.Fatal("expected the full queue by default")
	}
	if !reflect.DeepEqual(request("GET", "?kind=tv&titleId=7&summary=1"), full) {
		t.Fatal("the Admin limit must not hide pending episodes on a title page")
	}
	for query, rows := range map[string]int{"?summary=1": 20, "": 25} {
		want := full
		want.Jobs = full.Jobs[:rows]
		if !reflect.DeepEqual(request("GET", query), want) {
			t.Fatalf("GET %q must keep all counts and the first %d jobs", query, rows)
		}
		for _, action := range []string{"/pause", "/resume"} {
			want.Paused = action == "/pause"
			want.Held = want.Paused
			if !reflect.DeepEqual(request("POST", action+query), want) || !reflect.DeepEqual(request("GET", query), want) {
				t.Fatalf("%s%s must update and return the requested queue view", action, query)
			}
		}
	}
	removed := map[string]bool{}
	for _, j := range full.Jobs {
		removed[j.Path] = true
	}
	m.SourcesRemoved(removed)
	for _, query := range []string{"/pause?summary=1", "/resume?summary=1"} {
		st := request("POST", query)
		if st.Counts.Skipped != 25 || len(st.Jobs) != 0 || st.Counts.Queued != 0 || st.Paused != (query == "/pause?summary=1") {
			t.Fatalf("unexpected action response: %+v", st)
		}
	}
	if len(request("GET", "?kind=tv&titleId=7").Jobs) != 0 || len(request("GET", "").Jobs) != 25 {
		t.Fatal("retired jobs must only appear in history")
	}
}
