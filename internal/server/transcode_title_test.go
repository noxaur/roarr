package server

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/noxaur/roarr/internal/app"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/transcode"
	"github.com/noxaur/roarr/internal/verify"
)

func TestTranscodeTitle(t *testing.T) {
	m := transcode.New(nil, verify.Tools{}, t.TempDir())
	m.SetOptions(transcode.Options{Enabled: true})
	s := &Server{app: &app.App{Transcode: m}}
	get := func(query string) transcode.Status {
		t.Helper()
		w := httptest.NewRecorder()
		s.transcode(w, httptest.NewRequest("GET", "/api/transcode"+query, nil))
		var st transcode.Status
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || w.Code != 200 || st.Jobs == nil {
			t.Fatalf("GET %q: %d %s", query, w.Code, w.Body)
		}
		return st
	}
	const movie = "?kind=movie&titleId=7"
	if st := get(movie); !st.Enabled || len(st.Jobs) != 0 {
		t.Fatalf("empty queue: %+v", st)
	}
	m.Submit(transcode.Item{Kind: media.TV, TitleID: 7, Path: "episode.mkv"})
	m.Submit(transcode.Item{Kind: media.Movie, TitleID: 7, Path: "movie.mkv"})
	m.Submit(transcode.Item{Kind: media.Movie, Path: "native.mkv"})
	if st := get(movie); len(st.Jobs) != 1 || st.Jobs[0].Path != "movie.mkv" || st.Counts.Queued != 3 {
		t.Errorf("movie: %+v", st)
	}
	if st := get("?kind=tv&titleId=7"); len(st.Jobs) != 1 || st.Jobs[0].Path != "episode.mkv" {
		t.Errorf("show: %+v", st.Jobs)
	}
	if st := get("?kind=tv&titleId=8"); len(st.Jobs) != 0 {
		t.Errorf("unrelated show: %+v", st.Jobs)
	}
	if st := get(""); len(st.Jobs) != 3 {
		t.Errorf("unfiltered queue: %+v", st.Jobs)
	}
	for _, query := range []string{"kind=tv", "titleId=7", "kind=film&titleId=7", "kind=tv&titleId=0", "kind=movie&titleId=oops"} {
		w := httptest.NewRecorder()
		s.transcode(w, httptest.NewRequest("GET", "/api/transcode?"+query, nil))
		if w.Code != 400 {
			t.Errorf("GET %q: got %d, want 400", query, w.Code)
		}
	}
}
