package main

import (
	"encoding/json"
	"math/rand"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestCrossPostsHaveIdenticalSizes(t *testing.T) {
	sizes := map[string]int64{}
	for i, p := range defaultProfiles {
		shared := 0
		for _, r := range buildCatalogue(p, nil) {
			if size, ok := sizes[r.Hash]; ok {
				shared++
				if size != r.Size {
					t.Fatalf("%s: %d bytes vs %d for %s", r.Title, size, r.Size, r.Hash)
				}
			}
			sizes[r.Hash] = r.Size
		}
		if i > 0 && shared == 0 {
			t.Fatal("no cross-posted releases to compare")
		}
	}
}

func TestConcurrentSpeedChanges(t *testing.T) {
	s := &server{rng: rand.New(rand.NewSource(1))}
	var wg sync.WaitGroup
	for _, speed := range []string{"0", "1", "invalid"} {
		wg.Go(func() {
			for range 100 {
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest("GET", "/speed/"+speed, nil))
				if got := w.Body.String(); speed != "invalid" && got != speed+"\n" {
					t.Errorf("set speed to %s, got %q", speed, got)
				}
			}
		})
	}
	for _, p := range []profile{{MedianMS: 100}, {HangRate: 1, HangFor: 45}} {
		wg.Go(func() {
			for range 100 {
				s.delay(p)
			}
		})
	}
	wg.Wait()
}

func TestStatsCountSearchesWhenTheyArrive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := profile{Name: "slow", MedianMS: 500, MaxResults: 1}
		s := &server{
			profiles:  map[string]profile{"slow": p},
			catalogue: map[string][]release{"slow": {{Title: "Show"}}},
			rng:       rand.New(rand.NewSource(1)), speed: 1,
		}
		get := func(path string) string {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			return w.Body.String()
		}
		stats := func() []stat {
			var rows []stat
			if err := json.Unmarshal([]byte(get("/stats")), &rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		go get("/slow/api?t=tvsearch")
		time.Sleep(325 * time.Millisecond)
		if rows := stats(); len(rows) != 1 || rows[0].Status != 0 || rows[0].T != "tvsearch" {
			t.Errorf("pending request missing from stats: %+v", rows)
		}
		get("/stats/reset")
		get("/slow/api?t=caps")
		get("/slow/api?t=search")
		if rows := stats(); len(rows) != 1 || rows[0].T != "search" || rows[0].Status != 200 || rows[0].MS != 500 || rows[0].Results != 1 {
			t.Errorf("stats after reset: %+v", rows)
		}
	})
}
