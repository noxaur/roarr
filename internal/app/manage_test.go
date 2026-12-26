package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
)

func TestDeleteEpisodesDeletesEachFileOnce(t *testing.T) {
	var deleted []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/episode":
			// 11 and 12 share a double-episode file; 13 has nothing on disk.
			w.Write([]byte(`[{"id":11,"hasFile":true,"episodeFileId":7},{"id":12,"hasFile":true,"episodeFileId":7},
				{"id":13,"hasFile":false},{"id":14,"hasFile":true,"episodeFileId":9}]`))
		case "DELETE /api/v3/episodefile/bulk":
			var body struct {
				IDs []int `json:"episodeFileIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			deleted = body.IDs
			w.Write([]byte(`{}`))
		default:
			http.Error(w, r.URL.Path, 404)
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")})
	a.Library = newLibrary(a)

	res, err := a.SeriesEpisodes(context.Background(), 3, EpisodeAction{Action: "delete", EpisodeIDs: []int{11, 12, 13}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(deleted, []int{7}) || res.Count != 1 {
		t.Fatalf("deleted %v (count %d), want [7]", deleted, res.Count)
	}

	deleted = nil
	res, _ = a.SeriesEpisodes(context.Background(), 3, EpisodeAction{Action: "delete", EpisodeIDs: []int{13}})
	if deleted != nil || !res.OK {
		t.Fatalf("nothing on disk: deleted %v, res %+v", deleted, res)
	}
}

func TestMonitorEpisodesReadsOnlyEpisodesAndSeries(t *testing.T) {
	const (
		monitor  = "PUT /api/v3/episode/monitor"
		episodes = "GET /api/v3/episode"
		series   = "GET /api/v3/series/3"
		update   = "PUT /api/v3/series/3"
	)
	for _, tc := range []struct {
		name string
		ids  []int
		fail string
		want []string
	}{
		{"specials and season two", []int{11, 13}, "", []string{monitor, episodes, series, update}},
		{"already monitored", []int{14}, "", []string{monitor, episodes, series}},
		{"no matching episodes", []int{99}, "", []string{monitor, episodes, series}},
		{"episode lookup fails", []int{11}, episodes, []string{monitor, episodes}},
		{"series lookup fails", []int{11}, series, []string{monitor, episodes, series}},
		{"season update fails", []int{11, 13}, update, []string{monitor, episodes, series, update}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := r.Method + " " + r.URL.Path
				mu.Lock()
				calls = append(calls, call)
				mu.Unlock()
				if call == tc.fail {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				switch call {
				case monitor:
					var body struct {
						EpisodeIDs []int
						Monitored  bool
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.Monitored || !reflect.DeepEqual(body.EpisodeIDs, tc.ids) {
						t.Errorf("monitor body = %+v, err = %v", body, err)
					}
				case episodes:
					if r.URL.Query().Get("seriesId") != "3" {
						t.Errorf("episode query = %s", r.URL.RawQuery)
					}
					w.Write([]byte(`[{"id":11,"seasonNumber":0},{"id":12,"seasonNumber":1},
						{"id":13,"seasonNumber":2},{"id":14,"seasonNumber":3}]`))
				case series:
					w.Write([]byte(`{"id":3,"monitored":true,"seasons":[{"seasonNumber":0},{"seasonNumber":1},
						{"seasonNumber":2},{"seasonNumber":3,"monitored":true}]}`))
				case update:
					var body arr.Series
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					var monitored []int
					for _, s := range body.Seasons {
						if s.Monitored {
							monitored = append(monitored, s.SeasonNumber)
						}
					}
					if !reflect.DeepEqual(monitored, []int{0, 2, 3}) {
						t.Errorf("monitored seasons = %v, want [0 2 3]", monitored)
					}
				case "GET /api/v3/queue":
					w.Write([]byte(`{"records":[]}`))
				case "GET /api/v3/episodefile":
					w.Write([]byte(`[]`))
				default:
					http.NotFound(w, r)
				}
			}))
			a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")})
			a.Library = newLibrary(a)
			res, err := a.SeriesEpisodes(t.Context(), 3, EpisodeAction{Action: "monitor", EpisodeIDs: tc.ids})
			srv.Close()
			t.Logf("%d Sonarr calls: %q", len(calls), calls)
			if err != nil || !res.OK || res.Count != len(tc.ids) {
				t.Fatalf("monitor = %+v, err = %v", res, err)
			}
			if !reflect.DeepEqual(calls, tc.want) {
				t.Errorf("calls = %q, want %q", calls, tc.want)
			}
		})
	}
}

func TestProfilesHideBypassProfile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 2, "name": "Ultra-HD"}, {"id": 99, "name": arr.BypassProfileName}, {"id": 1, "name": "any"}})
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	ps, err := a.Profiles(context.Background(), "movie")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Profile{{1, "any"}, {2, "Ultra-HD"}}; !reflect.DeepEqual(ps, want) {
		t.Fatalf("profiles = %v, want %v", ps, want)
	}
}
