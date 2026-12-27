package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/seerr"
)

// fakeArr answers Sonarr's and Radarr's library calls from fixed JSON.
func fakeArr(t *testing.T, routes map[string]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestTakeoverDownloadDirMappedToRoot(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	if _, err := a.Settings.Update(func(s *config.Settings) {
		s.Import.SavePath, s.Import.PathMap = "/downloads", "/downloads=/"
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.downloadDir(t.Context()); err != nil || got != "/" {
		t.Fatalf("downloadDir = %q, %v, want /", got, err)
	}
}

func TestTakeoverAdoptsSonarrAndRadarr(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	ctx := context.Background()
	tv, movies := filepath.Join(dir, "tv"), filepath.Join(dir, "movies")
	showDir := filepath.Join(tv, "The Show (2019) [tvdbid-11]")
	ep1 := filepath.Join(showDir, "Season 1", "The Show - S01E01 - Pilot WEBDL-1080p.mkv")
	writeLib(t, ep1)
	film := filepath.Join(movies, "Film (2001)", "Film (2001) Bluray-1080p.mkv")
	writeLib(t, film)

	series := []map[string]any{{"id": 3, "title": "The Show", "year": 2019, "tvdbId": 11, "tmdbId": 22, "monitored": true,
		"path": "/tv/The Show (2019) [tvdbid-11]", "seriesType": "standard"}}
	episodes := []map[string]any{
		{"id": 1, "seasonNumber": 1, "episodeNumber": 1, "title": "Pilot", "airDateUtc": "2019-01-01T02:00:00Z", "monitored": true, "hasFile": true, "episodeFileId": 9},
		{"id": 2, "seasonNumber": 1, "episodeNumber": 2, "title": "Two", "airDateUtc": "2019-01-08T02:00:00Z", "monitored": false},
	}
	epFiles := []map[string]any{{"id": 9, "relativePath": "Season 1/The Show - S01E01 - Pilot WEBDL-1080p.mkv",
		"path": "/tv/The Show (2019) [tvdbid-11]/Season 1/The Show - S01E01 - Pilot WEBDL-1080p.mkv", "size": 3,
		"sceneName": "The.Show.S01E01.1080p.WEB-DL.DDP5.1.H.264-GRP", "quality": map[string]any{"quality": map[string]any{"name": "WEBDL-1080p", "resolution": 1080}}}}
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	son := fakeArr(t, map[string]string{
		"/api/v3/series": js(series), "/api/v3/episode": js(episodes), "/api/v3/episodefile": js(epFiles),
		"/api/v3/rootfolder": `[{"id":1,"path":"/tv"}]`,
	})
	rad := fakeArr(t, map[string]string{
		"/api/v3/rootfolder": `[{"id":1,"path":"/movies"}]`,
		"/api/v3/movie": js([]map[string]any{{"id": 5, "title": "Film", "year": 2001, "tmdbId": 77, "monitored": false, "path": "/movies/Film (2001)",
			"movieFile": map[string]any{"id": 1, "relativePath": "Film (2001) Bluray-1080p.mkv", "size": 3,
				"quality": map[string]any{"quality": map[string]any{"name": "Bluray-1080p", "resolution": 1080}}}}}),
	})
	a.clients.Sonarr, a.clients.Radarr = arr.NewSonarr(son, "k"), arr.NewRadarr(rad, "k")
	// An older takeover stopped after storing the show, before its monitoring.
	if err := a.Native.Store().PutTitle(importer.Title{Kind: media.TV, Title: "The Show", Year: 2019, TmdbID: 22, TvdbID: 11}); err != nil {
		t.Fatal(err)
	}

	if err := a.runTakeover(ctx); err != nil {
		t.Fatal(err)
	}
	if st := a.Settings.Get().Import; !st.OwnsLibrary() {
		t.Fatalf("roarr does not run the library after the takeover: %+v", st)
	}
	n := a.Native
	show, ok := n.Store().Title(importer.Title{Kind: media.TV, TmdbID: 22}.Key())
	if !ok || show.Folder != "The Show (2019) [tvdbid-11]" || show.TvdbID != 11 || len(show.Episodes) != 2 || show.Episodes[0].AirDate == "" {
		t.Fatalf("show %+v", show)
	}
	if show.Unmonitored || len(show.Monitor) != 1 || show.Monitor[0] != 10001 || len(show.Ignore) != 1 {
		t.Fatalf("monitoring not taken over: %+v", show)
	}
	rec, ok := n.Store().Record(ep1)
	if !ok || rec.Season != 1 || len(rec.Episodes) != 1 || rec.Rank != importer.QualityRank("The.Show.S01E01.1080p.WEB-DL") {
		t.Fatalf("episode file record %+v %v", rec, ok)
	}
	// New episodes go into the folder and season folder Sonarr made.
	dest, err := n.Importer().Destination(show, importer.Placement{Season: 1, Episodes: []int{2}, Video: importer.SourceFile{Rel: "x.mkv"}})
	if err != nil || dest != filepath.Join(showDir, "Season 1", "The Show - S01E02.mkv") {
		t.Fatalf("destination %s %v", dest, err)
	}
	movie, ok := n.Store().Title(importer.Title{Kind: media.Movie, TmdbID: 77}.Key())
	if !ok || !movie.Unmonitored || movie.Folder != "" {
		t.Fatalf("movie %+v", movie)
	}
	if f, ok := n.movieFile(movie); !ok || f.Path != film || f.Record == nil {
		t.Fatalf("movie file %+v", f)
	}
	if err := a.runTakeover(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(n.Store().Files("")); got != 2 {
		t.Fatalf("%d file records after a second takeover", got)
	}
}

func TestTakeoverSkipsFoldersItCannotSee(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	son := fakeArr(t, map[string]string{
		"/api/v3/series":      `[{"id":3,"title":"Elsewhere","year":2019,"tvdbId":11,"tmdbId":22,"path":"/other/Elsewhere (2019)"}]`,
		"/api/v3/episode":     `[{"id":1,"seasonNumber":1,"episodeNumber":1,"episodeFileId":9}]`,
		"/api/v3/episodefile": `[{"id":9,"relativePath":"Season 1/x.mkv"}]`,
		"/api/v3/rootfolder":  `[{"id":1,"path":"/other"}]`,
	})
	a.clients.Sonarr = arr.NewSonarr(son, "k")
	if err := a.runTakeover(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := a.Native.takeoverState()
	if st.Shows != 0 || len(st.Skipped) != 1 || !strings.Contains(st.Skipped[0], "cannot see") {
		t.Fatalf("%+v", st)
	}
}

func TestTakeoverInterruptedDuringSonarr(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	const pending = takeoverBatchSize + 1
	var shows []arr.Series
	for id := 1; id <= pending+1; id++ {
		name := fmt.Sprintf("Show %d", id)
		shows = append(shows, arr.Series{ID: id, TmdbID: id, Title: name, Path: "/tv/" + name})
		writeLib(t, filepath.Join(dir, "tv", name, "Pilot.mkv"))
	}
	waiting := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/series":
			_ = json.NewEncoder(w).Encode(shows)
		case "/api/v3/rootfolder":
			fmt.Fprint(w, `[{"path":"/tv"}]`)
		case "/api/v3/episode":
			if r.URL.Query().Get("seriesId") == strconv.Itoa(pending+1) {
				close(waiting)
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `[{"seasonNumber":1,"episodeNumber":1,"episodeFileId":1,"monitored":true}]`)
		case "/api/v3/episodefile":
			fmt.Fprint(w, `[{"id":1,"relativePath":"Pilot.mkv"}]`)
		}
	}))
	defer srv.Close()
	a.clients.Sonarr = arr.NewSonarr(srv.URL, "k")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.runTakeover(ctx) }()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("stopped before the last show: %v", err)
	}
	reopen := func() *importer.Store {
		t.Helper()
		s, err := importer.OpenStore(filepath.Join(a.DataDir, "library.json"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := reopen(); len(s.Titles()) != takeoverBatchSize || s.FileCount() != takeoverBatchSize {
		t.Fatalf("checkpoint has %d shows and %d files", len(s.Titles()), s.FileCount())
	}

	// A normal import while Sonarr stalls must persist immediately and win
	// over the monitoring and file still waiting in the takeover batch.
	show := importer.Title{Kind: media.TV, TmdbID: pending, Title: shows[pending-1].Title, Ignore: []int{10001}}
	path := filepath.Join(dir, "tv", show.Title, "Pilot.mkv")
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	if err := a.Native.Store().Put(importer.FileRecord{TitleKey: show.Key(), Path: path, Hash: "keep"}); err != nil {
		t.Fatal(err)
	}
	if f, ok := reopen().Record(path); !ok || f.Hash != "keep" {
		t.Fatalf("missing concurrent import: %+v", f)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || a.Settings.Get().Import.Standalone {
		t.Fatalf("cancellation: %v, standalone=%v", err, a.Settings.Get().Import.Standalone)
	}
	s := reopen()
	got, _ := s.Title(show.Key())
	rec, _ := s.Record(path)
	if len(got.Episodes) != 1 || got.Unmonitored || !slices.Equal(got.Ignore, show.Ignore) || len(got.Monitor) != 0 || rec.Hash != "keep" {
		t.Fatalf("interrupted batch: %+v %+v", got, rec)
	}
	if st := a.TakeoverState(); st.Shows != pending || st.Files != pending || len(s.Titles()) != pending {
		t.Fatalf("progress after cancellation: %+v, %d stored", st, len(s.Titles()))
	}
}

func TestTakeoverFailedSaveCanRetry(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	db := filepath.Join(a.DataDir, "library.json")
	writeLib(t, filepath.Join(dir, "movies", "Film", "film.mkv"))
	a.clients.Radarr = arr.NewRadarr(fakeArr(t, map[string]string{
		"/api/v3/rootfolder": `[{"path":"/movies"}]`,
		"/api/v3/movie":      `[{"tmdbId":7,"title":"Film","path":"/movies/Film","movieFile":{"relativePath":"film.mkv"}}]`,
	}), "k")
	old := importer.Title{Kind: media.Movie, TmdbID: 7, Title: "Original"}
	if err := a.Native.Store().PutTitle(old); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(db+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.runTakeover(t.Context()); err == nil || a.Settings.Get().Import.Standalone {
		t.Fatalf("save failed but takeover continued: %v", err)
	}
	if st := a.TakeoverState(); st.Movies != 0 || st.Files != 0 || len(st.Skipped) != 0 {
		t.Fatalf("reported an unsaved import: %+v", st)
	}
	disk, err := importer.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []*importer.Store{a.Native.Store(), disk} {
		if got, _ := s.Title(old.Key()); got.Title != old.Title || got.Unmonitored || s.FileCount() != 0 {
			t.Fatalf("failed save changed library: %+v, %d files", got, s.FileCount())
		}
	}
	if err := os.Rename(db+".tmp", db+".blocked"); err != nil {
		t.Fatal(err)
	}
	if err := a.runTakeover(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.Native = newNative(a, a.DataDir)
	if got, _ := a.Native.Store().Title(old.Key()); !got.Unmonitored || got.Title != "Film" || a.Native.Store().FileCount() != 1 || !a.Settings.Get().Import.Standalone {
		t.Fatalf("retry did not persist the film: %+v", got)
	}
}

func TestTakeoverSkipsSecondFolderForPendingTitle(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	for _, name := range []string{"First [tmdbid-7]", "Other [tmdbid-7]"} {
		writeLib(t, filepath.Join(dir, "movies", name, "film.mkv"))
	}
	a.clients.Seerr = seerr.New(fakeArr(t, map[string]string{"/api/v1/movie/7": `{"id":7,"title":"Film"}`}), "k")
	if err := a.runTakeover(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := a.TakeoverState()
	if st.Movies != 1 || st.Files != 1 || len(st.Skipped) != 1 || !strings.Contains(st.Skipped[0], "Other [tmdbid-7]: another folder") {
		t.Fatalf("%+v", st)
	}
}

func TestTakeoverRefusesInMemoryFallback(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	if err := os.WriteFile(filepath.Join(a.DataDir, "library.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Native = newNative(a, a.DataDir)
	if err := a.runTakeover(t.Context()); err == nil || a.Settings.Get().Import.Standalone {
		t.Fatalf("switched with an unreadable library: %v", err)
	}
}

func TestStandaloneDropsSonarrAndRadarr(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	s, err := a.Settings.Update(func(s *config.Settings) {
		s.Sonarr = config.Service{URL: "http://sonarr:8989", APIKey: "k"}
		s.Radarr = config.Service{URL: "http://radarr:7878", APIKey: "k"}
	})
	if err != nil {
		t.Fatal(err)
	}
	a.rebuild(s)
	if a.C().Sonarr == nil || a.C().Radarr == nil {
		t.Fatal("native mode without standalone needs both configured clients")
	}
	s, err = a.Settings.Update(func(s *config.Settings) { s.Import.Standalone = true })
	if err != nil {
		t.Fatal(err)
	}
	a.rebuild(s)
	if a.C().Sonarr != nil || a.C().Radarr != nil || !a.nativeLib(media.TV) || !a.nativeLib(media.Movie) {
		t.Fatal("standalone still uses Sonarr or Radarr")
	}
	if son, rad := a.arrSources(); son == nil || rad == nil {
		t.Fatal("takeover needs both configured sources after the switch")
	}
}

func TestTakeoverStopsWhenRootFoldersCannotBeListed(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	son := fakeArr(t, map[string]string{"/api/v3/series": `[{"id":3,"title":"Show","tvdbId":11,"tmdbId":22,"path":"/tv/Show"}]`})
	a.clients.Sonarr = arr.NewSonarr(son, "k")
	if err := a.runTakeover(context.Background()); err == nil {
		t.Fatal("the takeover finished without Sonarr's root folders")
	}
	if a.Settings.Get().Import.Standalone {
		t.Fatal("roarr stopped using Sonarr although it took over none of its shows")
	}
	if allOK(nil) {
		t.Fatal("no root folders counts as every root folder seen")
	}
}

func TestFolderWithoutYearNeedsAnUnambiguousName(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	results := `{"results":[{"id":1,"mediaType":"tv","name":"The Office","firstAirDate":"2001-07-09"},{"id":2,"mediaType":"tv","name":"The Office","firstAirDate":"2005-03-24"}]}`
	srv := fakeArr(t, map[string]string{"/api/v1/search": results, "/api/v1/tv/2": `{"id":2,"name":"The Office","firstAirDate":"2005-03-24"}`})
	sc := seerr.New(srv, "k")
	if _, err := a.identifyFolder(context.Background(), sc, "tv", "The Office"); err == nil || !strings.Contains(err.Error(), "several") {
		t.Fatalf("an ambiguous folder was identified: %v", err)
	}
	got, err := a.identifyFolder(context.Background(), sc, "tv", "The Office (2005)")
	if err != nil || got.TmdbID != 2 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSeerrShowPageMarksOnlyAiredEpisodes(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	var tv seerr.TV
	_ = json.Unmarshal([]byte(`{"id":5,"name":"Show","seasons":[{"seasonNumber":1,"episodeCount":3,"airDate":"2020-01-01"},{"seasonNumber":2,"episodeCount":8,"airDate":"2026-01-01"}],
		"lastEpisodeToAir":{"seasonNumber":2,"episodeNumber":3}}`), &tv)
	d := a.seriesFromSeerr(context.Background(), &tv, 0)
	aired := 0
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			if e.Aired {
				aired++
			}
		}
	}
	if aired != 6 {
		t.Fatalf("%d episodes count as aired, want 6", aired)
	}
	// The newest aired episode is a special: the season premieres decide.
	_ = json.Unmarshal([]byte(`{"lastEpisodeToAir":{"seasonNumber":0,"episodeNumber":2}}`), &tv)
	if d := a.seriesFromSeerr(context.Background(), &tv, 0); !d.Seasons[0].Episodes[0].Aired {
		t.Fatal("a special as the newest episode hides every aired episode")
	}
}

func TestTakeoverFindsTMDBForTVDBOnlyShows(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	srv := fakeArr(t, map[string]string{
		"/api/v1/search": `{"results":[{"id":1,"mediaType":"tv","name":"Show"},{"id":2,"mediaType":"tv","name":"Show"}]}`,
		"/api/v1/tv/1":   `{"id":1,"externalIds":{"tvdbId":99}}`,
		"/api/v1/tv/2":   `{"id":2,"externalIds":{"tvdbId":11}}`,
	})
	a.clients.Seerr = seerr.New(srv, "k")
	if got := a.tmdbForTvdb(context.Background(), "Show", 11); got != 2 {
		t.Fatalf("tmdb %d, want 2", got)
	}
	if got := a.tmdbForTvdb(context.Background(), "Show", 12); got != 0 {
		t.Fatalf("matched a show with another TVDB id: %d", got)
	}
}

func TestTakeoverRefusesWhenTheEnvironmentKeepsSonarr(t *testing.T) {
	t.Setenv("IMPORT_STANDALONE", "false")
	a, _, dir := nativeLibraryApp(t)
	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	a.Settings = store
	if err := a.runTakeover(context.Background()); err == nil || !strings.Contains(err.Error(), "environment") {
		t.Fatalf("reported success although roarr does not run the library: %v", err)
	}
	p := a.TakeoverPlan(context.Background())
	for _, ck := range p.Checks {
		if ck.ID == "mode" && !ck.OK && ck.Need {
			return
		}
	}
	t.Fatalf("no failing check for the locked setting: %+v", p.Checks)
}

func TestTakeoverRootsAreNeverNull(t *testing.T) {
	son := fakeArr(t, map[string]string{})
	b, _ := json.Marshal(rootsView(context.Background(), arr.NewSonarr(son, "k").Client, "/tv", nil, nil))
	if string(b) != "[]" {
		t.Fatalf("roots %s", b)
	}
}

func TestSeerrShowPageUsesAirDatesOfTheAiringSeason(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	future := time.Now().AddDate(0, 0, 7).Format(time.DateOnly)
	srv := fakeArr(t, map[string]string{
		"/api/v1/tv/5/season/2": `{"episodes":[{"episodeNumber":1,"airDate":"2020-01-01"},{"episodeNumber":2,"airDate":"` + future + `"}]}`,
	})
	a.clients.Seerr = seerr.New(srv, "k")
	var tv seerr.TV
	_ = json.Unmarshal([]byte(`{"id":5,"seasons":[{"seasonNumber":1,"episodeCount":2,"airDate":"2019-01-01"},{"seasonNumber":2,"episodeCount":2,"airDate":"2020-01-01"}],
		"lastEpisodeToAir":{"seasonNumber":0,"episodeNumber":4}}`), &tv)
	d := a.seriesFromSeerr(context.Background(), &tv, 0)
	got := map[int]bool{}
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			got[e.Season*10+e.Number] = e.Aired
		}
	}
	if !got[11] || !got[12] || !got[21] || got[22] {
		t.Fatalf("aired %v", got)
	}
}

// TMDB leaves the premiere of some seasons empty, mostly anime (Fool Night,
// Frieren, Solo Leveling): their episodes still air by their own dates.
func TestSeerrShowPageAirsUndatedSeasons(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	future := time.Now().AddDate(0, 0, 7).Format(time.DateOnly)
	srv := fakeArr(t, map[string]string{
		"/api/v1/tv/5/season/0": `{"episodes":[{"episodeNumber":1,"airDate":"` + future + `"}]}`,
		"/api/v1/tv/5/season/1": `{"episodes":[{"episodeNumber":1,"name":"Pilot","airDate":"2024-01-07"},{"episodeNumber":2,"airDate":"2024-01-14"}]}`,
		"/api/v1/tv/5/season/2": `{"episodes":[{"episodeNumber":1,"airDate":"2025-01-11"},{"episodeNumber":2,"airDate":"` + future + `"}]}`,
	})
	a.clients.Seerr = seerr.New(srv, "k")
	var tv seerr.TV
	_ = json.Unmarshal([]byte(`{"id":5,"seasons":[{"seasonNumber":0,"episodeCount":1,"airDate":""},{"seasonNumber":1,"episodeCount":2,"airDate":""},{"seasonNumber":2,"episodeCount":2,"airDate":""}],
		"lastEpisodeToAir":{"seasonNumber":2,"episodeNumber":1}}`), &tv)
	aired := func() map[int]bool {
		m := map[int]bool{}
		for _, s := range a.seriesFromSeerr(context.Background(), &tv, 0).Seasons {
			for _, e := range s.Episodes {
				m[e.Season*10+e.Number] = e.Aired
			}
		}
		return m
	}
	if m := aired(); !m[11] || !m[12] || !m[21] || m[22] || m[1] {
		t.Fatalf("aired %v", m)
	}
	if e := a.seriesFromSeerr(context.Background(), &tv, 0).Seasons[0].Episodes[0]; e.Title != "Pilot" || e.AirDate != "2024-01-07" {
		t.Fatalf("episode %+v, want TMDB's title and air date", e)
	}
	// Without the episode lists, the newest aired episode decides.
	a.clients.Seerr = nil
	if m := aired(); !m[11] || !m[12] || !m[21] || m[22] || m[1] {
		t.Fatalf("aired without episode lists %v", m)
	}
}

func TestOnlyOneTakeoverStarts(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	won := make(chan bool, 8)
	for range 8 {
		go func() { won <- a.Native.claimTakeover() }()
	}
	n := 0
	for range 8 {
		if <-won {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d takeovers started at once, want 1", n)
	}
}

func TestArrFileStaysInsideLibrary(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "movies")
	folder := filepath.Join(root, "Film")
	writeLib(t, filepath.Join(folder, "local.mkv"))
	writeLib(t, filepath.Join(dir, "archive", "Film.mkv"))
	maps := []importer.PathMap{{{Remote: "/other", Local: filepath.Join(dir, "archive")}}}
	if err := os.Symlink(filepath.Join(dir, "archive", "Film.mkv"), filepath.Join(folder, "linked.mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("local.mkv", filepath.Join(folder, "alias.mkv")); err != nil {
		t.Fatal(err)
	}
	maps = append(maps, importer.PathMap{{Remote: "/remote", Local: folder}})
	for _, name := range []string{"local.mkv", "alias.mkv"} {
		if p, ok := arrFile(folder, "/movies/Film", arr.MediaFile{RelativePath: name}, root, maps); !ok || p != filepath.Join(folder, name) {
			t.Fatalf("local movie %s missing: %q", name, p)
		}
	}
	for _, file := range []arr.MediaFile{
		{Path: "/other/Film.mkv"},
		{Path: "/remote/linked.mkv"},
		{RelativePath: "../../archive/Film.mkv"},
	} {
		if p, ok := arrFile(folder, "/movies/Film", file, root, maps); ok {
			t.Errorf("takeover accepted %s", p)
		}
	}
}

func readyTakeover(t *testing.T) *App {
	t.Helper()
	a, _, dir := nativeLibraryApp(t)
	s, err := a.Settings.Update(func(s *config.Settings) {
		s.Import.Mode, s.Import.SavePath = "arr", dir
		s.Seerr = config.Service{URL: fakeArr(t, map[string]string{"/api/v1/request/count": `{"pending":0}`}), APIKey: "key"}
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{s.Import.TVRoot, s.Import.MovieRoot} {
		if err := os.MkdirAll(root, 0755); err != nil {
			t.Fatal(err)
		}
	}
	a.clients.Seerr = seerr.New(s.Seerr.URL, s.Seerr.APIKey)
	a.clients.QBit = qbit.New(fakeArr(t, map[string]string{"/api/v2/app/version": "v5.3.1"}), "", "")
	return a
}

func TestTakeoverKeepsDiscoveredClient(t *testing.T) {
	t.Setenv("QBIT_PASSWORD", "env-only")
	a := readyTakeover(t)
	qb := fakeArr(t, map[string]string{"/api/v2/auth/login": "Ok.", "/api/v2/app/version": "v5.3.1"})
	u, err := url.Parse(qb)
	if err != nil {
		t.Fatal(err)
	}
	son := fakeArr(t, map[string]string{
		"/api/v3/downloadclient": fmt.Sprintf(`[{"implementation":"QBittorrent","enable":true,"fields":[{"name":"host","value":%q},{"name":"port","value":%q},{"name":"username","value":"discovered"}]}]`, u.Hostname(), u.Port()),
		"/api/v3/series":         "[]", "/api/v3/rootfolder": "[]",
	})
	s, err := a.Settings.Update(func(s *config.Settings) { s.Sonarr.URL = son })
	if err != nil {
		t.Fatal(err)
	}
	a.clients, _ = discoverOnce(&Clients{Sonarr: arr.NewSonarr(son, "k"), Seerr: a.clients.Seerr}, s)
	if p := a.TakeoverPlan(t.Context()); !p.Ready {
		t.Fatalf("preflight: %+v", p.Checks)
	}
	a.Settings.Subscribe(a.rebuild)
	if err := a.runTakeover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := a.C(); c.Sonarr != nil || c.QBit == nil || c.QBit.Base != qb || c.QBit.Username != "discovered" || c.QBit.Password != "env-only" {
		t.Fatal("lost the discovered qBittorrent connection in standalone mode")
	}
	if b, err := os.ReadFile(filepath.Join(a.DataDir, "settings.json")); err != nil || strings.Contains(string(b), "env-only") {
		t.Fatalf("expected settings without the environment password, read error %v", err)
	}
	store, err := config.Open(a.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if s := store.Get(); !s.Import.OwnsLibrary() || s.QBit.URL != qb || s.QBit.Username != "discovered" {
		t.Fatal("lost the discovered qBittorrent connection on restart")
	}
}

func TestTakeoverPersistsAfterRemovingEnvironmentOverrides(t *testing.T) {
	a := readyTakeover(t)
	t.Setenv("IMPORT_MODE", "native")
	t.Setenv("IMPORT_STANDALONE", "true")
	store, err := config.Open(a.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	a.Settings = store
	if err := a.runTakeover(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IMPORT_MODE", "")
	t.Setenv("IMPORT_STANDALONE", "")
	reopened, err := config.Open(a.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !reopened.Get().Import.OwnsLibrary() {
		t.Fatal("restart lost the explicit takeover")
	}
}

func TestTakeoverRefusesUnreadySources(t *testing.T) {
	for _, test := range []string{"sonarr", "radarr", "seerr", "library"} {
		t.Run(test, func(t *testing.T) {
			a := readyTakeover(t)
			dead := fakeArr(t, map[string]string{"/api/v3/rootfolder": "[]", "/api/v1/status": `{"version":"3"}`, "/api/v1/request/count": "{}"})
			switch test {
			case "sonarr":
				a.clients.Sonarr = arr.NewSonarr(dead, "k")
			case "radarr":
				a.clients.Radarr = arr.NewRadarr(dead, "k")
			case "seerr":
				a.clients.Seerr = seerr.New(dead, "bad")
			case "library":
				writeLib(t, filepath.Join(a.DataDir, "library.json"))
				a.Native = newNative(a, a.DataDir)
			}
			p, err := a.StartTakeover(t.Context())
			if err == nil || p.Ready || a.TakeoverState().Running || a.Settings.Get().Import.OwnsLibrary() {
				t.Fatalf("started despite unavailable %s: %v", test, err)
			}
			if test == "library" {
				if b, err := os.ReadFile(filepath.Join(a.DataDir, "library.json")); err != nil || string(b) != "video" {
					t.Fatalf("damaged library changed: %q %v", b, err)
				}
			}
			for _, ck := range p.Checks {
				if ck.ID == test && ck.Need && !ck.OK {
					return
				}
			}
			t.Fatalf("missing required %s check: %+v", test, p.Checks)
		})
	}
}

func TestTakeoverRequiresAList(t *testing.T) {
	for _, body := range []string{"", "null", "[]"} {
		a := readyTakeover(t)
		srv := fakeArr(t, map[string]string{"/api/v3/series": body, "/api/v3/movie": body, "/api/v3/rootfolder": "[]"})
		a.clients.Sonarr, a.clients.Radarr = arr.NewSonarr(srv, "k"), arr.NewRadarr(srv, "k")
		p := a.TakeoverPlan(t.Context())
		valid := body == "[]"
		if p.Ready != valid || (p.Sonarr.Error == "") != valid || (p.Radarr.Error == "") != valid {
			t.Errorf("listing %q: %+v", body, p.Checks)
		}
		if err := a.runTakeover(t.Context()); (err == nil) != valid || a.Settings.Get().Import.OwnsLibrary() != valid {
			t.Errorf("worker with %q: err=%v standalone=%v", body, err, a.Settings.Get().Import.OwnsLibrary())
		}
	}
}

func TestTakeoverChecksEachRoot(t *testing.T) {
	a := readyTakeover(t)
	tv := a.Settings.Get().Import.TVRoot
	writeLib(t, filepath.Join(tv, "Show", "pilot.mkv"))
	writeLib(t, filepath.Join(tv, "tv", "Show", "pilot.mkv"))
	if err := os.Symlink(t.TempDir(), filepath.Join(tv, "Link")); err != nil {
		t.Fatal(err)
	}
	a.clients.Sonarr = arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/series":     `[{"path":"/remote/tv/Show"},{"path":"/other/Link"}]`,
		"/api/v3/rootfolder": `[{"path":"/remote/tv"},{"path":"/remote/anime"},{"path":"/other"},{"path":"/remote"}]`,
	}), "k")
	if _, err := a.Settings.Update(func(s *config.Settings) { s.Transcode.PathMap = "/remote/anime=" + filepath.Join(tv, "anime") }); err != nil {
		t.Fatal(err)
	}
	p := a.TakeoverPlan(t.Context())
	rs := p.Sonarr.Roots
	if p.Ready || len(rs) != 4 || !rs[0].OK || rs[1].OK || rs[1].Local != filepath.Join(tv, "anime") || rs[2].OK || rs[3].OK {
		t.Fatalf("ready = %v, roots %+v", p.Ready, rs)
	}
}

func TestTakeoverReportsMissingFiles(t *testing.T) {
	a := readyTakeover(t)
	s := a.Settings.Get().Import
	writeLib(t, filepath.Join(s.TVRoot, "Show", "Pilot.mkv"))
	writeLib(t, filepath.Join(s.MovieRoot, "Film", "Poster.jpg"))
	a.clients.Sonarr = arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/series":      `[{"id":7,"title":"Show","path":"/tv/Show","tmdbId":11}]`,
		"/api/v3/rootfolder":  `[{"path":"/tv"}]`,
		"/api/v3/episode":     `[{"seasonNumber":1,"episodeNumber":1,"episodeFileId":5},{"seasonNumber":1,"episodeNumber":2,"episodeFileId":6},{"seasonNumber":1,"episodeNumber":3,"episodeFileId":7}]`,
		"/api/v3/episodefile": `[{"id":5,"relativePath":"Pilot.mkv"},{"id":6,"relativePath":"Two.mkv"},{"id":8,"relativePath":"Orphan.mkv"}]`,
	}), "k")
	a.clients.Radarr = arr.NewRadarr(fakeArr(t, map[string]string{
		"/api/v3/movie":      `[{"title":"Film","tmdbId":10,"path":"/movies/Film","movieFile":{"path":"/movies/Film/Film.mkv"}},{"title":"Other","tmdbId":20,"path":"/movies/Other","hasFile":true}]`,
		"/api/v3/rootfolder": `[{"path":"/movies"}]`,
	}), "k")
	if err := a.runTakeover(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := a.TakeoverState()
	if st.Shows != 1 || st.Movies != 2 || st.Files != 1 || len(st.Skipped) != 5 {
		t.Fatalf("partial takeover %+v", st)
	}
	for _, want := range []string{"Two.mkv", "Orphan.mkv", "S01E03", "Film.mkv", "Other: Radarr"} {
		if !strings.Contains(strings.Join(st.Skipped, "\n"), want) {
			t.Errorf("missing %q in %v", want, st.Skipped)
		}
	}
}

func TestTakeoverUsesMappedTitleFolder(t *testing.T) {
	a := readyTakeover(t)
	tv := a.Settings.Get().Import.TVRoot
	wrong := filepath.Join(tv, "Show", "Pilot.mkv")
	writeLib(t, wrong)
	if err := os.Mkdir(filepath.Join(tv, "anime"), 0755); err != nil {
		t.Fatal(err)
	}
	son := arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/series":      `[{"id":1,"title":"Show","tmdbId":2,"path":"/remote/anime/Show"}]`,
		"/api/v3/rootfolder":  `[{"path":"/remote/anime"}]`,
		"/api/v3/episode":     `[{"seasonNumber":1,"episodeNumber":1,"episodeFileId":3}]`,
		"/api/v3/episodefile": `[{"id":3,"relativePath":"Pilot.mkv"}]`,
	}), "k")
	maps := []importer.PathMap{{{Remote: "/remote/anime", Local: filepath.Join(tv, "anime")}}}
	if err := a.takeOverSonarr(t.Context(), son, tv, maps); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Native.Store().Record(wrong); ok || len(a.TakeoverState().Skipped) != 1 {
		t.Fatalf("adopted another show's file: %+v", a.TakeoverState())
	}
}

func TestTakeoverWindowsFolders(t *testing.T) {
	a := readyTakeover(t)
	tv := a.Settings.Get().Import.TVRoot
	ep := filepath.Join(tv, "Show", "Season 1", "Pilot.mkv")
	writeLib(t, ep)
	a.clients.Sonarr = arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/series":     `[{"path":"D:\\TV\\Show"}]`,
		"/api/v3/rootfolder": `[{"path":"D:\\TV"}]`,
	}), "k")
	if p := a.TakeoverPlan(t.Context()); !p.Ready {
		t.Errorf("roots %+v", p.Sonarr.Roots)
	}
	folder, ok := mapArrPath(`D:\TV\Show`, []string{`D:\TV`}, tv, nil)
	if !ok || folder != filepath.Join(tv, "Show") {
		t.Errorf("resolved %q, %v", folder, ok)
	}
	for _, f := range []arr.MediaFile{{Path: `D:\TV\Show\Season 1\Pilot.mkv`}, {RelativePath: `Season 1\Pilot.mkv`}} {
		if got, ok := arrFile(filepath.Join(tv, "Show"), `D:\TV\Show`, f, tv, nil); !ok || got != ep {
			t.Errorf("file %q, %v, want %q", got, ok, ep)
		}
	}
}
