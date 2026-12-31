package app

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/search"
)

// Each indexer returns unique 720p releases, acceptable for a missing
// movie but below the upgrade cutoff. Warm both search and title caches.
func BenchmarkAutoMovies(b *testing.B) {
	old := slog.SetLogLoggerLevel(slog.LevelWarn)
	defer slog.SetLogLoggerLevel(old)
	const indexers, rows = 7, 20
	var ix []arr.Indexer
	for i := 1; i <= indexers; i++ {
		idx := arr.Indexer{ID: i, Name: strconv.Itoa(i), Enable: true}
		idx.Capabilities.MovieSearchParams = []string{"q", "tmdbId"}
		ix = append(ix, idx)
	}
	radarr := &fakeRadarr{profile: 99}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/indexer":
			json.NewEncoder(w).Encode(ix)
		case "/api/v1/indexerstatus":
			fmt.Fprint(w, "[]")
		case "/api/v1/search":
			id, _ := strconv.Atoi(r.URL.Query().Get("indexerIds"))
			var tmdb int
			if _, err := fmt.Sscanf(r.URL.Query().Get("query"), "{TmdbId:%d}", &tmdb); err != nil {
				b.Error(err)
				return
			}
			results := make([]arr.SearchResult, rows)
			for j := range results {
				results[j] = arr.SearchResult{
					Title:  fmt.Sprintf("Film.%d.2024.720p.WEB-DL.H264-GRP%d", tmdb, id*rows+j),
					TmdbID: tmdb, IndexerID: id, Indexer: strconv.Itoa(id),
					Size: 1 << 30, Seeders: ptr(10 + j), Protocol: "torrent", DownloadURL: "http://indexer/download",
				}
			}
			json.NewEncoder(w).Encode(results)
		default:
			radarr.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	engine := search.NewEngine(arr.NewProwlarr(srv.URL, "k"))
	defer engine.Close()
	store, err := config.Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	a := &App{
		Settings: store,
		clients:  &Clients{Search: engine, Radarr: arr.NewRadarr(srv.URL, "k")},
		Native:   &Native{blocklist: openBlocklist("")},
	}
	a.Library = newLibrary(a)
	for _, n := range []int{1, 12, 24} {
		movies := make([]*MovieDetail, n)
		for i := range movies {
			movies[i] = &MovieDetail{LibraryItem: LibraryItem{ID: i + 1, TmdbID: i + 1, Title: fmt.Sprintf("Film %d", i+1), Year: 2024}}
		}
		for _, mode := range []string{"normal", "upgrade"} {
			b.Run(fmt.Sprintf("%s/%d", mode, n), func(b *testing.B) {
				req := AutoRequest{Kind: media.Movie, Upgrade: mode == "upgrade"}
				grabs, missing, rejected := n, 0, 0
				if req.Upgrade {
					grabs, missing, rejected = 0, n, indexers*rows*n
				}
				run := func() {
					radarr.mu.Lock()
					radarr.history = nil
					radarr.mu.Unlock()
					res, err := a.autoMovies(b.Context(), req, movies)
					if err != nil {
						b.Fatal(err)
					}
					if len(res.Grabs) != grabs || len(res.Missing) != missing || res.Rejected != rejected {
						b.Fatal(res.Message)
					}
				}
				run()
				b.ReportAllocs()
				for b.Loop() {
					run()
				}
			})
		}
	}
}
