package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/seerr"
)

type handlerTransport http.HandlerFunc

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h(w, r)
	return w.Result(), nil
}

func testInbox(t *testing.T, handler handlerTransport) *App {
	old := metaCache
	metaCache = map[titleKey]titleMeta{}
	t.Cleanup(func() { metaCache = old })

	s := seerr.New("http://seerr", "k")
	s.HTTP.Transport = handler
	a := testApp(t, &Clients{Seerr: s})
	a.Library = newLibrary(a)
	return a
}

func TestRequestsLooksUpDistinctTitlesInParallel(t *testing.T) {
	var calls atomic.Int32
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/request" {
			rows := make([]seerr.Request, 60)
			for i := range rows {
				rows[i].ID, rows[i].Type, rows[i].Media.TmdbID = i+1, "tv", i%8+1
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": rows})
			return
		}
		calls.Add(1)
		time.Sleep(time.Second)
		http.Error(w, "unavailable", 503)
	})

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if _, err := a.Requests(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if n, elapsed := calls.Load(), time.Since(start); n != 8 || elapsed != time.Second {
			t.Fatalf("60 requests for 8 titles took %d lookups in %v, want 8 in one virtual second", n, elapsed)
		}
	})
}

func TestRequestsSharesMetadataPerTitle(t *testing.T) {
	var tv, movie atomic.Int32
	failTV := true
	a := testInbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/request" {
			fmt.Fprint(w, `{"results":[
				{"id":3,"type":"tv","status":1,"media":{"tmdbId":42,"tvdbId":101,"status":4},"requestedBy":{"displayName":"Ana"},"seasons":[{"seasonNumber":2}]},
				{"id":2,"type":"movie","status":2,"media":{"tmdbId":42}},
				{"id":1,"type":"tv","status":2,"media":{"tmdbId":42,"tvdbId":102,"status":2},"requestedBy":{"displayName":"Ben"},"seasons":[{"seasonNumber":1}]}
			]}`)
			return
		}
		// Let every cold lookup start before any can populate the cache.
		time.Sleep(time.Second)
		switch r.URL.Path {
		case "/api/v1/tv/42":
			tv.Add(1)
			if failTV {
				http.Error(w, "unavailable", 503)
				return
			}
			fmt.Fprint(w, `{"name":"Show","firstAirDate":"2020-01-01","posterPath":"/show.jpg"}`)
		case "/api/v1/movie/42":
			movie.Add(1)
			fmt.Fprint(w, `{"title":"Film","releaseDate":"2010-01-01"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	a.Library.apply([]LibraryItem{{Key: "tv:5", Kind: media.TV, ID: 5, TvdbID: 101}}, nil)

	synctest.Test(t, func(t *testing.T) {
		want := []RequestItem{
			{ID: 3, Kind: media.TV, Status: "pending", TmdbID: 42, TvdbID: 101, Available: "partial", RequestedBy: "Ana", Seasons: []int{2}, InLibrary: true, LibraryID: 5, Title: "TMDB 42"},
			{ID: 2, Kind: media.Movie, Status: "approved", TmdbID: 42, Title: "Film", Year: 2010},
			{ID: 1, Kind: media.TV, Status: "approved", TmdbID: 42, TvdbID: 102, Available: "pending", RequestedBy: "Ben", Seasons: []int{1}, Title: "TMDB 42"},
		}
		check := func(load string, wantTV, wantMovie int32) {
			t.Helper()
			got, err := a.Requests(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			if n, m := tv.Swap(0), movie.Swap(0); n != wantTV || m != wantMovie {
				t.Errorf("%s: %d TV and %d movie lookups, want %d and %d", load, n, m, wantTV, wantMovie)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: got %+v, want %+v", load, got, want)
			}
		}

		check("cold", 1, 1)
		failTV = false
		for _, i := range []int{0, 2} {
			want[i].Title, want[i].Year, want[i].Poster = "Show", 2020, seerr.Poster("/show.jpg", "w342")
		}
		check("retry", 1, 0)
		check("warm", 0, 0)
	})
}

func TestSeerrPassRetriesFailedAutoFetch(t *testing.T) {
	var lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/request":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{
				map[string]any{"id": 11, "status": 2, "type": "movie", "createdAt": time.Now(), "media": map[string]any{"tmdbId": 603, "status": 3}},
			}})
		case "/api/v3/movie/lookup":
			// Radarr is down for the first pass, then knows the movie is on disk.
			if lookups.Add(1) == 1 {
				http.Error(w, "starting up", 503)
				return
			}
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"tmdbId": 603, "title": "The Matrix", "hasFile": true}})
		default:
			http.Error(w, "unexpected "+r.URL.Path, 404)
		}
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	s := seerr.New(srv.URL, "k")
	handled := map[int]time.Time{}

	if a.seerrPass(context.Background(), s, handled) || len(handled) != 0 {
		t.Fatalf("a failed auto-fetch must stay unhandled: %v", handled)
	}
	if !a.seerrPass(context.Background(), s, handled) || handled[11].IsZero() {
		t.Fatalf("the second pass must fetch the request again and mark it handled: %v", handled)
	}
	if a.seerrPass(context.Background(), s, handled) || lookups.Load() != 2 {
		t.Fatalf("a handled request must not be fetched a third time: %d lookups", lookups.Load())
	}
}
