package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/httpx"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/seerr"
)

func TestAutoMovieCollection(t *testing.T) {
	var queues, collections atomic.Int32
	var queueDown atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/movie/5", "/api/v3/movie/6":
			id := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			fmt.Fprintf(w, `{"id":%s,"tmdbId":60%s,"title":"Film %s","hasFile":%t,"collection":{"tmdbId":7}}`, id, id, id, id == "6")
		case "/api/v3/queue":
			queues.Add(1)
			if queueDown.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"totalRecords":1,"records":[{"movieId":5}]}`)
		case "/api/v3/movie/lookup":
			id := strings.TrimPrefix(r.URL.Query().Get("term"), "tmdb:")
			fmt.Fprintf(w, `[{"tmdbId":%s,"title":"Film %s","collection":{"tmdbId":7}}]`, id, id)
		case "/api/v3/collection":
			collections.Add(1)
			fmt.Fprint(w, "[]")
		case "/api/v1/collection/7":
			collections.Add(1)
			fmt.Fprint(w, `{"parts":[{"id":605},{"id":606}]}`)
		default:
			releasesProwlarr{}.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	p := arr.NewProwlarr(srv.URL, "k")
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k"), Seerr: seerr.New(srv.URL, "k"), Prowlarr: p, Search: search.NewEngine(p)})
	defer a.C().Search.Close()
	a.Library = newLibrary(a)
	a.Library.apply([]LibraryItem{
		{Kind: media.Movie, ID: 5, TmdbID: 605, Key: "movie:5"},
		{Kind: media.Movie, ID: 6, TmdbID: 606, Key: "movie:6"},
	}, nil)
	ctx := t.Context()
	// Search targets omit the queue. Auto must still see that 605 is queued.
	if _, err := a.MovieTarget(ctx, 605); err != nil {
		t.Fatal(err)
	}
	req := AutoRequest{Kind: media.Movie, MovieTmdb: []int{608, 605, 606, 603}}
	for _, want := range [][]int{{608, 603}, {608, 606, 603}} {
		res, err := a.Auto(ctx, req)
		if q := queues.Swap(0); err != nil || !slices.Equal(res.Missing, want) || q != 2 || collections.Load() != 0 {
			t.Fatalf("upgrade=%v: %+v, %v, queues=%d, collections=%d", req.Upgrade, res, err, q, collections.Load())
		}
		req.Upgrade = true
	}
	// An Auto lookup must never leave a movie page without its collection.
	for range 2 {
		d, err := a.MovieByTmdb(ctx, 605)
		if err != nil || !d.Queued || d.Collection == nil || len(d.Collection.Movies) != 2 {
			t.Fatalf("movie page: %+v, %v", d, err)
		}
	}
	if q := queues.Swap(0); q != 1 || collections.Load() != 2 {
		t.Fatalf("two page loads: queues=%d, collections=%d", q, collections.Load())
	}
	// The cached page covers 605. A failed queue check for 606 still vetoes the selection.
	queueDown.Store(true)
	if _, err := a.Auto(ctx, req); !errors.Is(err, errQueueUnknown) || queues.Load() != 1 {
		t.Fatalf("queue unavailable: %v, queues=%d", err, queues.Load())
	}
}

func TestAutoMovieTargetsBoundedAndOrdered(t *testing.T) {
	var active, queues atomic.Int32
	last := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		if n > 4 {
			http.Error(w, "too many concurrent requests", http.StatusTooManyRequests)
			return
		}
		if r.URL.Path == "/api/v3/queue" {
			queues.Add(1)
			time.Sleep(2 * time.Millisecond)
			fmt.Fprint(w, `{"totalRecords":0,"records":[]}`)
			return
		}
		if r.URL.Path != "/api/v3/movie/lookup" {
			id := strings.TrimPrefix(r.URL.Path, "/api/v3/movie/")
			time.Sleep(2 * time.Millisecond)
			fmt.Fprintf(w, `{"id":%s,"tmdbId":%s}`, id, id)
			return
		}
		id := strings.TrimPrefix(r.URL.Query().Get("term"), "tmdb:")
		switch id {
		case "64": // A slow first lookup must not block the rest.
			select {
			case <-last:
			case <-r.Context().Done():
				return
			}
		case "1":
			close(last)
		}
		fmt.Fprintf(w, `[{"tmdbId":%s}]`, id)
	}))
	defer srv.Close()
	a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ids := make([]int, 64)
	var items []LibraryItem
	for i := range ids {
		id := len(ids) - i
		ids[i] = id
		if id > 1 && id < len(ids) {
			items = append(items, LibraryItem{Kind: media.Movie, ID: id, TmdbID: id, Key: fmt.Sprintf("movie:%d", id)})
		}
	}
	a.Library.apply(items, nil)
	movies, err := a.autoMovieTargets(ctx, AutoRequest{Kind: media.Movie, MovieTmdb: ids})
	if err != nil || len(movies) != len(ids) || int(queues.Load()) != len(items) {
		t.Fatalf("got %d movies, %d queues, %v", len(movies), queues.Load(), err)
	}
	for i, m := range movies {
		if m.TmdbID != ids[i] {
			t.Fatalf("movie %d = %d, want %d", i, m.TmdbID, ids[i])
		}
	}
}

func TestAutoMovieCancelsPairedRequest(t *testing.T) {
	for _, failure := range []string{"/api/v3/queue", "/api/v3/movie/5"} {
		t.Run(failure, func(t *testing.T) {
			started := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/movie/lookup":
					fmt.Fprint(w, `[{"tmdbId":604,"title":"Found"}]`)
				case failure:
					select {
					case <-started:
					case <-r.Context().Done():
						return
					}
					if failure == "/api/v3/queue" {
						http.Error(w, "queue limited", http.StatusTooManyRequests)
						return
					}
					panic(http.ErrAbortHandler)
				case "/api/v3/queue", "/api/v3/movie/5":
					close(started)
					<-r.Context().Done()
				default:
					t.Errorf("started search with an incomplete selection: %s", r.URL)
				}
			}))
			defer srv.Close()
			p := arr.NewProwlarr(srv.URL, "k")
			a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k"), Search: search.NewEngine(p)})
			defer a.C().Search.Close()
			a.Library = newLibrary(a)
			a.Library.apply([]LibraryItem{{Kind: media.Movie, ID: 5, TmdbID: 605, Key: "movie:5"}}, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			res, err := a.Auto(ctx, AutoRequest{Kind: media.Movie, MovieTmdb: []int{604, 605}})
			var upstream *httpx.Error
			if ctx.Err() != nil || !errors.As(err, &upstream) || len(res.Grabs) != 0 {
				t.Fatalf("expected original upstream failure, got %+v, %v", res, err)
			}
			if failure == "/api/v3/queue" && (!errors.Is(err, errQueueUnknown) || upstream.Status != http.StatusTooManyRequests) {
				t.Fatalf("lost queue failure: %v", err)
			}
		})
	}
}

func TestAutoMovieLookupInterrupted(t *testing.T) {
	for _, mode := range []string{"connection dropped", "caller canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v3/movie/lookup" {
					t.Errorf("unexpected request with an incomplete selection: %s", r.URL)
					return
				}
				switch calls.Add(1) {
				case 1:
					w.Header().Set("Connection", "close")
					fmt.Fprint(w, `[{"tmdbId":101,"title":"Found"}]`)
				case 2, 3, 4:
					<-r.Context().Done()
				default:
					if mode == "connection dropped" {
						panic(http.ErrAbortHandler)
					}
					cancel()
				}
			}))
			defer srv.Close()
			p := arr.NewProwlarr(srv.URL, "k")
			a := testApp(t, &Clients{Radarr: arr.NewRadarr(srv.URL, "k"), Search: search.NewEngine(p)})
			defer a.C().Search.Close()
			a.Library = newLibrary(a)
			req := AutoRequest{Kind: media.Movie, MovieTmdb: []int{101, 102, 103, 104, 105, 106, 107, 108}}
			res, err := a.Auto(ctx, req)
			if err == nil || errors.Is(err, context.Canceled) != (mode == "caller canceled") || ctx.Err() == context.DeadlineExceeded || len(res.Grabs) != 0 || calls.Load() != 5 {
				t.Fatalf("calls=%d: %+v, %v", calls.Load(), res, err)
			}
		})
	}
}

func TestAutoSeerrCollection(t *testing.T) {
	var collections atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/movie/1", "/api/v1/movie/2":
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/movie/")
			fmt.Fprintf(w, `{"id":%s,"title":"Film %s","collection":{"id":7}}`, id, id)
		case "/api/v1/collection/7":
			collections.Add(1)
			fmt.Fprint(w, `{"parts":[{"id":1},{"id":2}]}`)
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	defer srv.Close()
	a, _, _ := nativeLibraryApp(t)
	a.clients.Seerr = seerr.New(srv.URL, "k")
	if err := a.Native.Store().PutTitle(importer.Title{Kind: media.Movie, TmdbID: 1, Title: "Film 1"}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	req := AutoRequest{Kind: media.Movie, MovieTmdb: []int{1, 2}}
	targets, err := a.autoMovieTargets(ctx, req)
	if err != nil || len(targets) != 2 || !targets[0].InLibrary || targets[1].InLibrary {
		t.Fatalf("expected a tracked movie and a preview: %+v, %v", targets, err)
	}
	for _, m := range targets {
		if _, err := a.MovieTarget(ctx, m.TmdbID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.nativeMovie(ctx, GrabRequest{MovieID: m.ID, TmdbID: m.TmdbID}); err != nil {
			t.Fatal(err)
		}
	}
	if collections.Load() != 0 {
		t.Fatalf("loaded the collection %d times without a movie page", collections.Load())
	}
	for _, id := range req.MovieTmdb {
		d, err := a.MovieByTmdb(ctx, id)
		if err != nil || d.Collection == nil || d.InLibrary != (id == 1) {
			t.Fatalf("movie page: %+v, %v", d, err)
		}
	}
}
