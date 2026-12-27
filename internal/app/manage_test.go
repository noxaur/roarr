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
	var calls int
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
			calls++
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
	if calls != 1 || !reflect.DeepEqual(deleted, []int{7}) || res.Count != 1 {
		t.Fatalf("%d calls, deleted %v (count %d), want [7]", calls, deleted, res.Count)
	}

	deleted = nil
	res, _ = a.SeriesEpisodes(context.Background(), 3, EpisodeAction{Action: "delete", EpisodeIDs: []int{13}})
	if calls != 1 || deleted != nil || !res.OK {
		t.Fatalf("nothing on disk: %d calls, deleted %v, res %+v", calls, deleted, res)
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
		name    string
		ids     []int
		fail    string
		wantErr bool
		want    []string
	}{
		{"specials and season two", []int{11, 13}, "", false, []string{episodes, series, monitor, update}},
		{"already monitored", []int{14}, "", false, []string{episodes, series, monitor}},
		{"one missing episode", []int{11, 99}, "", true, []string{episodes}},
		{"missing season", []int{15}, "", true, []string{episodes, series}},
		{"episode update fails", []int{11}, monitor, true, []string{episodes, series, monitor}},
		{"episode lookup fails", []int{11}, episodes, true, []string{episodes}},
		{"series lookup fails", []int{11}, series, true, []string{episodes, series}},
		{"season update fails", []int{11, 13}, update, true, []string{episodes, series, monitor, update}},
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
						{"id":13,"seasonNumber":2},{"id":14,"seasonNumber":3},{"id":15,"seasonNumber":4}]`))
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
					w.Write([]byte(`{"totalRecords":0,"records":[]}`))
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
			if tc.wantErr {
				if err == nil || res.OK {
					t.Errorf("expected monitoring failure, got %+v, err = %v", res, err)
				}
			} else if err != nil || !res.OK || res.Count != len(tc.ids) {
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

func TestSonarrPreservesUnselectedEpisodes(t *testing.T) {
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	var mu sync.Mutex
	monitored := map[int]bool{11: false, 12: false, 13: true, 14: false}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/episode":
			w.Write([]byte(`[{"id":11,"seasonNumber":1},{"id":12,"seasonNumber":1},{"id":13,"seasonNumber":1,"monitored":true},{"id":14,"seasonNumber":2}]`))
		case "GET /api/v3/series/3":
			w.Write([]byte(`{"id":3,"seasons":[{"seasonNumber":1,"monitored":false},{"seasonNumber":2}]}`))
		case "PUT /api/v3/episode/monitor":
			var body struct {
				EpisodeIDs []int
				Monitored  bool
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			for _, id := range body.EpisodeIDs {
				monitored[id] = body.Monitored
			}
		case "PUT /api/v3/series/3":
			var series arr.Series
			if err := json.NewDecoder(r.Body).Decode(&series); err != nil || !series.Monitored || len(series.Seasons) != 2 || !series.Seasons[0].Monitored || series.Seasons[1].Monitored {
				t.Errorf("series: %+v, error %v", series, err)
			}
			monitored[11], monitored[12], monitored[13] = true, true, true
			disconnect()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Sonarr: arr.NewSonarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	if _, err := a.SeriesEpisodes(ctx, 3, EpisodeAction{Action: "monitor", EpisodeIDs: []int{11}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(monitored, map[int]bool{11: true, 12: false, 13: true, 14: false}) {
		t.Fatalf("episode flags after season enable: %v", monitored)
	}
}

func TestSonarrMissingSeason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		w.Write([]byte(`{"id":3,"seasons":[{"seasonNumber":1,"monitored":true}]}`))
	}))
	defer srv.Close()
	son := arr.NewSonarr(srv.URL, "k")
	if err := son.SetSeasonMonitored(t.Context(), 3, 99, true); err == nil {
		t.Error("monitoring missing season succeeded")
	}
	if err := son.SetSeasonMonitored(t.Context(), 3, 1, true); err != nil {
		t.Fatal(err)
	}
}
