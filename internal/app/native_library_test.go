package app

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/extract"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/seerr"
)

// deleteQBit records torrent deletions.
type deleteQBit struct {
	mu      sync.Mutex
	deleted []string
	// onDelete, when set, runs while a torrent delete is in flight.
	onDelete func()
}

func (f *deleteQBit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	switch r.URL.Path {
	case "/api/v2/auth/login":
		_, _ = w.Write([]byte("Ok."))
	case "/api/v2/torrents/delete":
		f.mu.Lock()
		f.deleted = append(f.deleted, r.Form.Get("hashes")+":"+r.Form.Get("deleteFiles"))
		hook := f.onDelete
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
}

func (f *deleteQBit) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

func nativeLibraryApp(t testing.TB) (*App, *deleteQBit, string) {
	t.Helper()
	dir := t.TempDir()
	fq := &deleteQBit{}
	return nativeTestApp(t, dir, fq), fq, dir
}

func nativeTestApp(t testing.TB, dir string, fq http.Handler) *App {
	t.Helper()
	srv := httptest.NewServer(fq)
	t.Cleanup(srv.Close)
	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Import = config.Import{
			Mode: "native", TVRoot: filepath.Join(dir, "tv"), MovieRoot: filepath.Join(dir, "movies"),
			PathMap: "/downloads=" + filepath.Join(dir, "downloads"),
		}
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{Settings: store, DataDir: filepath.Join(dir, "config"), details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}}
	a.clients = &Clients{QBit: qbit.New(srv.URL, "admin", "x")}
	a.Native = newNative(a, a.DataDir)
	a.Library = newLibrary(a)
	return a
}

func writeLib(t testing.TB, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func episode(d *SeriesDetail, season, number int) EpisodeDetail {
	for _, s := range d.Seasons {
		for _, e := range s.Episodes {
			if e.Season == season && e.Number == number {
				return e
			}
		}
	}
	return EpisodeDetail{}
}

func TestNativeLibraryShowCounts(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Added: "2019-01-01",
		Ignore: []int{10002, 10003}, Monitor: []int{10007},
		Episodes: []importer.Episode{
			{Season: 1, Number: 1, AirDate: "2020-01-01"},
			{Season: 1, Number: 2, AirDate: "2020-01-08"}, // ignored, on disk
			{Season: 1, Number: 3, AirDate: "2020-01-15"}, // ignored, missing
			{Season: 1, Number: 4, AirDate: "2020-01-22"}, // queued, missing
			{Season: 1, Number: 6, AirDate: "2999-01-01"},
			{Season: 1, Number: 7}, // monitored, no air date
		}}
	if err := n.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(n.Importer().TitleFolder(show), "Season 01")
	pack := filepath.Join(dir, "Show - S01E01-E02.mkv")
	writeLib(t, pack)
	if err := n.Store().Put(
		importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1, 2}, Path: pack, Hash: goodHash},
		importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{4}, Path: filepath.Join(dir, "gone.mkv"), Size: 100},
	); err != nil {
		t.Fatal(err)
	}
	n.Track(NativeJob{Hash: "active", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 4}}})

	a.Library.Load(t.Context())
	it, ok := a.Library.Find("tv:7")
	if !ok || it.Have != 2 || it.Total != 3 || it.SizeOnDisk != 5 {
		t.Fatalf("library item %+v (found %v)", it, ok)
	}

	writeLib(t, filepath.Join(dir, "Show - S01E01.mkv")) // another copy
	writeLib(t, filepath.Join(dir, "Show - S01E05.mkv")) // no record or metadata
	a.Library.Load(t.Context())
	it, ok = a.Library.Find("tv:7")
	if !ok || it.Have != 3 || it.Total != 4 || it.SizeOnDisk != 15 {
		t.Fatalf("library item %+v (found %v)", it, ok)
	}
	d, err := a.Series(t.Context(), 7, false)
	if err != nil {
		t.Fatal(err)
	}
	if d.Have != it.Have || d.Total != it.Total || d.SizeOnDisk != it.SizeOnDisk {
		t.Fatalf("show detail %+v, library item %+v", d.LibraryItem, it)
	}
	imported, manual := episode(d, 1, 2).File, episode(d, 1, 5).File
	if imported == nil || imported.DownloadID != goodHash || manual == nil || manual.DownloadID != "" {
		t.Fatalf("verification link on the wrong video: %+v, %+v", imported, manual)
	}
	if e := episode(d, 1, 5); !e.HasFile || e.Title != "Episode 5" || !episode(d, 1, 4).Queued {
		t.Fatalf("show episodes %+v", d.Seasons)
	}
}

func TestNativeSeriesTargetUsesStoredEpisodes(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	var calls atomic.Int32
	a.clients.Seerr = seerr.New("http://seerr", "k")
	a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/api/v1/tv/7/season/1" {
			fmt.Fprint(w, `{"episodes":[{"episodeNumber":1,"name":"Updated pilot"}]}`)
			return
		}
		fmt.Fprint(w, `{"overview":"Show overview","seasons":[{"seasonNumber":1}]}`)
	})
	show := importer.Title{Kind: media.TV, Title: "Show", Aliases: []string{"Alias"}, Anime: true, Year: 2020,
		TmdbID: 7, TvdbID: 70, MetaAt: time.Now().Format(time.RFC3339), Added: "2019-01-01", Ignore: []int{10001},
		Episodes: []importer.Episode{
			{Season: 1, Number: 1, Title: "Pilot", Absolute: 11, AirDate: "2020-01-01"},
			{Season: 1, Number: 2, Title: "Next", Absolute: 12, AirDate: "2020-01-08"},
		}}
	file := importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Release: "Show.S01E01.1080p.WEB-DL-GRP",
		Path: filepath.Join(a.Native.Importer().TitleFolder(show), "Season 01", "Show - S01E01.mkv")}
	writeLib(t, file.Path)
	if err := a.Native.Store().Adopt([]importer.Title{show}, []importer.FileRecord{file}); err != nil {
		t.Fatal(err)
	}
	a.Native.Track(NativeJob{Hash: "active", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 2}}})

	ctx := t.Context()
	target, err := a.SeriesTarget(ctx, 0, 70, 7)
	if err != nil {
		t.Fatal(err)
	}
	match := showForMatching(target)
	if calls.Load() != 0 || !target.InLibrary || target.ID != 7 || target.Have != 1 || target.Total != 2 ||
		!slices.Equal(match.Titles, []string{"Show", "Alias"}) || !match.Anime || match.Year != 2020 || match.Partial {
		t.Fatalf("search target %+v, Seerr calls %d", target, calls.Load())
	}
	if e := episode(target, 1, 1); e.ID != 10001 || e.Title != "Pilot" || e.Absolute != 11 || !e.HasFile || e.File != nil || e.Monitored {
		t.Fatalf("on disk %+v", e)
	}
	if e := episode(target, 1, 2); e.ID != 10002 || !e.Aired || !e.Monitored || !e.Queued || e.HasFile {
		t.Fatalf("queued %+v", e)
	}
	if d, err := a.SeriesTarget(ctx, 7, 0, 0); err != nil || d != target {
		t.Fatalf("repeat search missed the cache: %v", err)
	}
	grab, err := a.nativeShow(ctx, GrabRequest{SeriesID: 7, EpisodeIDs: []int{10001}, Release: Release{Title: file.Release}})
	if err != nil || len(grab.Title.Episodes) != 2 || grab.Title.Episodes[0].Title != "Pilot" || calls.Load() != 0 {
		t.Fatalf("grab after search %+v, Seerr calls %d, err %v", grab, calls.Load(), err)
	}
	page, err := a.Series(ctx, 7, false)
	if err != nil || page.Overview != "Show overview" || calls.Load() != 1 {
		t.Fatalf("page after search %+v, Seerr calls %d, err %v", page, calls.Load(), err)
	}
	if f := episode(page, 1, 1).File; f == nil || f.Resolution != 1080 {
		t.Fatalf("file on page %+v", f)
	}
	if d, err := a.SeriesTarget(ctx, 7, 0, 0); err != nil || d != page {
		t.Fatalf("search missed the cached page: %v", err)
	}
	if d, err := a.Series(ctx, 7, true); err != nil || episode(d, 1, 1).Title != "Updated pilot" || calls.Load() != 3 {
		t.Fatalf("forced refresh %+v, Seerr calls %d, err %v", d, calls.Load(), err)
	}
}

func TestNativeSearchRecoversDuringPageFallback(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Partial: true,
		Episodes: []importer.Episode{{Season: 1, Number: 1}}}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	started, resume := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	a.clients.Seerr = seerr.New("http://seerr", "k")
	a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(started)
			<-resume
			fmt.Fprint(w, `{"seasons":[{"seasonNumber":1}]}`)
		case 2:
			http.Error(w, "offline", http.StatusServiceUnavailable)
		case 3:
			fmt.Fprint(w, `{"episodes":[{"episodeNumber":1},{"episodeNumber":2}]}`)
		default:
			t.Errorf("unexpected repeat request %s", r.URL.Path)
		}
	})
	result := make(chan *SeriesDetail, 1)
	go func() {
		d, _ := a.SeriesTarget(t.Context(), 7, 0, 0)
		result <- d
	}()
	<-started
	page, err := a.Series(t.Context(), 7, false)
	close(resume)
	recovered := <-result
	if err != nil || !page.incompleteSeasons || recovered == nil || recovered.incompleteSeasons || len(recovered.Seasons[0].Episodes) != 2 {
		t.Fatalf("page %+v, err %v, search %+v", page, err, recovered)
	}
	if next, err := a.SeriesTarget(t.Context(), 7, 0, 0); err != nil || next != recovered {
		t.Fatalf("fallback hid refreshed episodes: %+v, %v", next, err)
	}
}

func TestNativeSeriesTargetKeepsPartialListOnFailure(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Partial: true,
		Episodes: []importer.Episode{{Season: 2, Number: 3, Title: "Stored"}}}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	a.clients.Seerr = seerr.New("http://seerr", "k")
	a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "offline", http.StatusServiceUnavailable)
	})
	d, err := a.SeriesTarget(t.Context(), 7, 0, 0)
	if err != nil || !showForMatching(d).Partial || episode(d, 2, 3).ID != 20003 {
		t.Fatalf("search without Seerr: %+v, %v", d, err)
	}
}

func TestNativePackQuality(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Monitor: []int{10001, 10002, 10003, 10004, 10005, 10006, 10007, 10009}}
	dir := filepath.Join(a.Native.Importer().TitleFolder(show), "Season 01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const pack = "Show.S01.720p.HDTV.x264-GRP"
	files := []struct {
		name, release, source, quality string
	}{
		{"S01E01.mkv", pack, "S01E01.1080p.WEB-DL.mkv", "HDTV-720p"},
		{"S01E02.mkv", pack, "", "HDTV-720p"}, // queued
		{"S01E03.mkv", "Show.S01", "folder/S01E03.720p.HDTV.mkv", "HDTV-720p"},
		{"S01E04.mkv", "Show.S01", "folder/S01E04.1080p.WEB-DL.mkv", "WEB-DL-1080p"},
		{"S01E05.mkv", "Show.S01", "", ""},
		{"S01E06.720p.mkv", "Show.S01E06.1080p.WEB-DL", "", "WEB-DL-1080p"},
		{"S01E07.720p.WEB-DL.mkv", "", "", "WEB-DL-720p"},
		{"S01E08.mkv", pack, "", "HDTV-720p"}, // unmonitored
	}
	var records []importer.FileRecord
	for i, f := range files {
		path := filepath.Join(dir, f.name)
		if err := os.WriteFile(path, make([]byte, i+1), 0o644); err != nil {
			t.Fatal(err)
		}
		records = append(records, importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{i + 1}, Path: path,
			Release: f.release, Source: f.source, Hash: fmt.Sprintf("hash%d", i), ImportedAt: time.Unix(int64(i), 0).UTC()})
	}
	if err := a.Native.Store().Adopt([]importer.Title{show}, records); err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(dir, "Show.S01E09.720p.HDTV.mkv"))
	if err := a.Native.Track(NativeJob{Hash: "active", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 2}}}); err != nil {
		t.Fatal(err)
	}

	d, err := a.Series(t.Context(), 7, false)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		got := episode(d, 1, i+1).File
		if got == nil || got.Quality != files[i].quality || got.Path != r.Path || got.Size != int64(i+1) ||
			got.DownloadID != r.Hash || got.Added != r.ImportedAt.Format(time.RFC3339) {
			t.Errorf("episode %d: got %+v, want %q for %+v", i+1, got, files[i].quality, r)
		}
	}
	if got := episode(d, 1, 9).File; got == nil || got.Quality != "HDTV-720p" || got.DownloadID != "" {
		t.Errorf("manual file: %+v", got)
	}
	// The source filename can fill in the display, but never triggers an upgrade.
	if req, count := a.upgradeRequest(show); count != 3 || !slices.Equal(req.EpisodeIDs, []int{10001, 10007, 10009}) {
		t.Fatalf("upgrade selected %v (%d)", req.EpisodeIDs, count)
	}
}

func BenchmarkNativePackQuality(b *testing.B) {
	a, _, _ := nativeLibraryApp(b)
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	dir := a.Native.Importer().TitleFolder(show)
	var records []importer.FileRecord
	for season := 1; season <= 20; season++ {
		pack := fmt.Sprintf("Show.S%02d.1080p.WEB-DL.DDP5.1.x264-GRP", season)
		for ep := 1; ep <= 20; ep++ {
			show.Monitor = append(show.Monitor, importer.EpisodeID(season, ep))
			path := filepath.Join(dir, fmt.Sprintf("Season %02d", season), fmt.Sprintf("Show.S%02dE%02d.mkv", season, ep))
			writeLib(b, path)
			records = append(records, importer.FileRecord{TitleKey: show.Key(), Season: season, Episodes: []int{ep}, Path: path, Release: pack})
		}
	}
	if err := a.Native.Store().Adopt([]importer.Title{show}, records); err != nil {
		b.Fatal(err)
	}
	b.Run("Series", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			a.Native.forgetShows()
			d, err := a.Series(b.Context(), 7, false)
			if err != nil {
				b.Fatal(err)
			}
			if f := episode(d, 1, 1).File; d.Have != len(records) || f == nil || f.Resolution != 1080 {
				b.Fatalf("have %d episodes, first file %+v", d.Have, f)
			}
		}
	})
	b.Run("upgradeRequest", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, count := a.upgradeRequest(show); count != 0 {
				b.Fatalf("unexpected upgrade count %d", count)
			}
		}
	})
}

func TestNativeTitleByID(t *testing.T) {
	dir := t.TempDir()
	const library = `{"titles":{
		"movie:tmdb:7":{"kind":"movie","title":"Movie","tmdbId":7},
		"tv:tmdb:7":{"kind":"tv","title":"Show","tmdbId":7,"tvdbId":70},
		"tv:tvdb:8":{"kind":"tv","title":"TVDB only","tvdbId":8},
		"tv:tvdb:9":{"kind":"tv","title":"Overlapping TVDB","tvdbId":9},
		"tv:tmdb:10":{"kind":"movie","tmdbId":10},
		"tv:tmdb:11":{"kind":"tv","tmdbId":12}
	}}`
	if err := os.WriteFile(filepath.Join(dir, "library.json"), []byte(library), 0600); err != nil {
		t.Fatal(err)
	}
	n := newNative(&App{}, dir)
	// A TMDB id takes precedence even when it overlaps an offset TVDB id.
	if err := n.store.PutTitle(importer.Title{Kind: media.TV, Title: "High TMDB", TmdbID: tvdbIDBase + 9}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind media.Kind
		id   int
		want string
	}{
		{media.Movie, 7, "Movie"},
		{media.TV, 7, "Show"},
		{media.TV, tvdbIDBase + 8, "TVDB only"},
		{media.TV, tvdbIDBase + 9, "High TMDB"},
	} {
		if got, err := n.titleByID(tc.kind, tc.id); err != nil || got.Title != tc.want {
			t.Errorf("%s %d: got %q, %v, want %q", tc.kind, tc.id, got.Title, err, tc.want)
		}
	}
	for _, id := range []int{-1, 0, 8, 10, 11, tvdbIDBase, tvdbIDBase + 70} {
		if got, err := n.titleByID(media.TV, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("tv %d: got %+v, %v, want ErrNotFound", id, got, err)
		}
	}
}

func BenchmarkNativeTitleByID(b *testing.B) {
	store, err := importer.OpenStore("")
	if err != nil {
		b.Fatal(err)
	}
	n := &Native{store: store}
	for id := 1; id <= 10_000; id++ {
		if err := store.PutTitle(importer.Title{Kind: media.Movie, TmdbID: id}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if got, err := n.titleByID(media.Movie, 10_000); err != nil || got.TmdbID != 10_000 {
			b.Fatalf("got %+v, %v", got, err)
		}
	}
}

func TestNativeLibraryShowFlow(t *testing.T) {
	a, fq, dir := nativeLibraryApp(t)
	ctx := context.Background()
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "The Show", Year: 2021, TmdbID: 7, TvdbID: 70, Poster: "/p.jpg", MetaAt: time.Now().UTC().Format(time.RFC3339),
		Episodes: []importer.Episode{
			{Season: 1, Number: 1, AirDate: "2020-01-01"},
			{Season: 1, Number: 2, AirDate: "2020-01-08"},
			{Season: 1, Number: 3, AirDate: "2999-01-01"}, // not aired yet
			{Season: 2, Number: 1, AirDate: "2020-06-01"}, // aired after roarr started to track the show
		}}
	if err := n.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Added, x.Monitor = "2020-01-05", []int{10001} })
	season := filepath.Join(dir, "tv", "The Show (2021)", "Season 01")
	e1, e1sub, e2 := filepath.Join(season, "The Show - S01E01.mkv"), filepath.Join(season, "The Show - S01E01.en.srt"), filepath.Join(season, "The Show - S01E02.mkv")
	for _, p := range []string{e1, e1sub, e2} {
		writeLib(t, p)
	}
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: e1, Subtitles: []string{e1sub}, Hash: "h1", Release: "The.Show.S01E01.1080p.WEB-DL-GRP"})
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{2}, Path: e2, Hash: "h2"})

	// The library list holds the show under its TMDB id.
	a.Library.Load(ctx)
	it, ok := a.Library.Find("tv:7")
	if !ok || it.ID != 7 || it.Have != 2 || it.Total != 3 || it.SizeOnDisk != 10 || !it.Monitored || it.Poster != "/p.jpg" {
		t.Fatalf("library item %+v (found %v)", it, ok)
	}
	if got, ok := a.Library.FindTvdb(70); !ok || got.ID != 7 {
		t.Fatal("the show is not found by its TVDB id")
	}

	d, err := a.Series(ctx, 7, false)
	if err != nil {
		t.Fatal(err)
	}
	if !d.InLibrary || d.Synthetic || d.Path != filepath.Join(dir, "tv", "The Show (2021)") {
		t.Fatalf("detail %+v", d)
	}
	if d.Have != it.Have || d.Total != it.Total || d.SizeOnDisk != it.SizeOnDisk || d.Poster != show.Poster || !d.Monitored {
		t.Fatalf("show detail %+v, library item %+v", d.LibraryItem, it)
	}
	if e := episode(d, 1, 1); e.ID != 10001 || !e.HasFile || !e.Monitored || e.File == nil || e.File.Quality != "WEB-DL-1080p" {
		t.Fatalf("S01E01 %+v %+v", e, e.File)
	}
	if e := episode(d, 1, 3); e.ID != 10003 || !e.Monitored || e.Aired {
		t.Fatalf("S01E03 %+v", e)
	}
	if e := episode(d, 2, 1); !e.Monitored || !e.Aired || e.HasFile {
		t.Fatalf("S02E01 %+v", e)
	}
	req, count, err := a.missingRequest(ctx, show, false)
	if err != nil || count != 1 || !slices.Equal(req.EpisodeIDs, []int{20001}) || req.SeriesID != 7 {
		t.Fatalf("missing %+v %d %v", req, count, err)
	}

	// Delete S01E01 with its torrent; S01E02 came from another torrent.
	res, err := a.SeriesEpisodes(ctx, 7, EpisodeAction{Action: "delete", EpisodeIDs: []int{10001}, RemoveTorrent: true})
	if err != nil || res.Count != 1 {
		t.Fatalf("delete %+v %v", res, err)
	}
	if fileExists(e1) || fileExists(e1sub) || !fileExists(e2) {
		t.Fatal("wrong files deleted")
	}
	if st, _ := n.Store().Title(show.Key()); !slices.Contains(st.Ignore, 10001) || slices.Contains(st.Monitor, 10001) {
		t.Fatalf("a deleted episode stays monitored: %+v", st)
	}
	if req, _, _ := a.missingRequest(ctx, show, false); !slices.Equal(req.EpisodeIDs, []int{20001}) {
		t.Fatalf("the missing search gets a deleted episode again: %+v", req)
	}
	if got := fq.got(); !slices.Equal(got, []string{"h1:true"}) {
		t.Fatalf("torrents removed %v", got)
	}
	d, _ = a.Series(ctx, 7, false)
	if e := episode(d, 1, 1); e.ID != 10001 || e.HasFile {
		t.Fatalf("S01E01 after deletion: %+v", e)
	}

	// Monitoring: S02E01 off, then the whole show off.
	if _, err := a.SeriesEpisodes(ctx, 7, EpisodeAction{Action: "unmonitor", EpisodeIDs: []int{20001}}); err != nil {
		t.Fatal(err)
	}
	if _, count, _ := a.missingRequest(ctx, show, false); count != 0 {
		t.Fatalf("missing after unmonitor: %d", count)
	}
	off := false
	if err := a.PatchSeries(ctx, 7, TitlePatch{Monitored: &off}); err != nil {
		t.Fatal(err)
	}
	if st, _ := n.Store().Title(show.Key()); !st.Unmonitored {
		t.Fatal("show still monitored")
	}
	if _, count, _ := a.missingRequest(ctx, show, false); count != 0 {
		t.Fatalf("an unmonitored show misses %d episodes", count)
	}

	// A record that points out of the library is never deleted.
	outside := filepath.Join(dir, "downloads", "The.Show.S01E02.mkv")
	writeLib(t, outside)
	_ = n.Store().Forget(e2)
	_ = os.Remove(e2)
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{2}, Path: filepath.Join(dir, "tv", "..", "downloads", "The.Show.S01E02.mkv")})
	if _, err := a.SeriesEpisodes(ctx, 7, EpisodeAction{Action: "delete", EpisodeIDs: []int{10002}}); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("escape not refused: %v", err)
	}
	if !fileExists(outside) {
		t.Fatal("a file outside the library was deleted")
	}

	if err := a.RemoveTitle(ctx, media.TV, 7, DeleteOptions{DeleteFiles: true}); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("title removal hid a refused file: %v", err)
	}
	if _, ok := n.Store().Title(show.Key()); !ok {
		t.Fatal("cannot retry a title whose file was refused")
	}
	if !fileExists(outside) {
		t.Fatal("refused file was deleted")
	}
	if err := os.Remove(outside); err != nil {
		t.Fatal(err)
	}

	// Removing the show stops its unfinished downloads.
	n.Track(NativeJob{Hash: "active", Kind: media.TV, TitleKey: show.Key(), TitleName: show.Title})
	n.Track(NativeJob{Hash: "other", Kind: media.TV, TitleKey: "tv:tmdb:99"})
	if err := a.RemoveTitle(ctx, media.TV, 7, DeleteOptions{DeleteFiles: true}); err != nil {
		t.Fatal(err)
	}
	if got := fq.got(); !slices.Contains(got, "active:true") || slices.Contains(got, "other:true") {
		t.Fatalf("torrents removed %v", got)
	}
	if len(n.Jobs()) != 1 {
		t.Fatalf("jobs %+v", n.Jobs())
	}
	if _, err := a.Series(ctx, 7, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed show: %v", err)
	}
	if _, ok := a.Library.Find("tv:7"); ok {
		t.Fatal("removed show still listed")
	}
	if _, ok := n.Store().Record(outside); ok {
		t.Fatal("retry retained the record of a manually removed file")
	}
}

func TestNativeSeasonMonitoring(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Unmonitored: true,
		Monitor: []int{20001}, Ignore: []int{10003},
		Episodes: []importer.Episode{{Season: 2, Number: 1}, {Season: 1, Number: 3}, {Season: 1, Number: 1}}}
	if err := n.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(n.Importer().TitleFolder(show), "Season 01")
	pack := filepath.Join(dir, "Show - S01E01-E02.mkv")
	writeLib(t, pack)
	if err := n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1, 2}, Path: pack}); err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(dir, "Show - S01E04.mkv"))
	n.Track(NativeJob{Hash: "active", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 3}, {1, 5}}})

	seasons := n.showSeasons(show)
	if len(seasons) != 2 || seasons[0].Number != 1 || len(seasons[0].Episodes) != 4 {
		t.Fatalf("seasons %+v", seasons)
	}
	eps := seasons[0].Episodes
	if !eps[1].HasFile || eps[1].File != nil || !eps[2].Queued || eps[2].HasFile || eps[3].ID != 10004 {
		t.Fatalf("episode state %+v", eps)
	}

	patch := func(on bool, monitor, ignore []int) {
		t.Helper()
		if err := a.PatchSeries(t.Context(), 7, TitlePatch{Season: ptr(1), Monitored: &on}); err != nil {
			t.Fatal(err)
		}
		saved, _ := n.Store().Title(show.Key())
		if saved.Unmonitored || !slices.Equal(saved.Monitor, monitor) || !slices.Equal(saved.Ignore, ignore) {
			t.Fatalf("season monitored=%v: %+v", on, saved)
		}
	}
	patch(true, []int{10001, 10002, 10003, 10004, 20001}, nil)
	writeLib(t, filepath.Join(dir, "Show - S01E06.mkv"))
	patch(false, []int{20001}, []int{10001, 10002, 10003, 10004, 10006})
}

func TestDeleteStopsMonitoringOnlyWhatItDeleted(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	ctx := context.Background()
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "The Show", Year: 2021, TmdbID: 7, MetaAt: time.Now().UTC().Format(time.RFC3339),
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 1, Number: 2, AirDate: "2020-01-08"}}}
	_ = n.Store().PutTitle(show)
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Monitor = []int{10001, 10002} })
	inside := filepath.Join(dir, "tv", "The Show (2021)", "Season 01", "The Show - S01E01.mkv")
	outside := filepath.Join(dir, "downloads", "The.Show.S01E02.mkv")
	writeLib(t, inside)
	writeLib(t, outside)
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: inside})
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{2}, Path: filepath.Join(dir, "tv", "..", "downloads", "The.Show.S01E02.mkv")})

	// The file outside the library is refused; only S01E01 is deleted.
	if res, err := a.SeriesEpisodes(ctx, 7, EpisodeAction{Action: "delete", EpisodeIDs: []int{10001, 10002}}); err != nil || res.Count != 1 {
		t.Fatalf("delete %+v %v", res, err)
	}
	st, _ := n.Store().Title(show.Key())
	if !slices.Equal(st.Monitor, []int{10002}) || !slices.Equal(st.Ignore, []int{10001}) {
		t.Fatalf("monitor %v ignore %v: only the deleted episode stops being monitored", st.Monitor, st.Ignore)
	}

	// Replace deletes with keepMonitored.
	writeLib(t, inside)
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: inside})
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { monitorEpisodes(x, []int{10001}, true) })
	if _, err := a.SeriesEpisodes(ctx, 7, EpisodeAction{Action: "delete", EpisodeIDs: []int{10001}, KeepMonitored: true}); err != nil || fileExists(inside) {
		t.Fatalf("replace delete: %v", err)
	}
	if st, _ := n.Store().Title(show.Key()); !slices.Contains(st.Monitor, 10001) {
		t.Fatalf("an episode deleted by Replace stops being monitored: %+v", st)
	}
}

func TestNativeMovieDetailQueuedUntilOnDisk(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	m := importer.Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9, Poster: "/film.jpg"}
	if err := a.Native.Store().PutTitle(m); err != nil {
		t.Fatal(err)
	}
	a.Native.Track(NativeJob{Hash: "active", Kind: media.Movie, TitleKey: m.Key()})
	d, err := a.Movie(t.Context(), 9)
	if err != nil || !d.Queued || d.HasFile || d.File != nil || d.Have != 0 || d.Total != 1 || d.SizeOnDisk != 0 {
		t.Fatalf("queued movie %+v, %v", d, err)
	}

	dir := a.Native.Importer().TitleFolder(m)
	writeLib(t, filepath.Join(dir, "Film (2001).720p.mkv"))
	larger := filepath.Join(dir, "Film (2001).mkv")
	video := []byte("longer video")
	if err := os.WriteFile(larger, video, 0o644); err != nil {
		t.Fatal(err)
	}
	d, err = a.Movie(t.Context(), 9)
	if err != nil || d.Queued || !d.HasFile || d.File == nil || d.File.Path != larger || d.File.Size != int64(len(video)) {
		t.Fatalf("movie on disk %+v, %v", d, err)
	}
	if d.Have != 1 || d.Total != 1 || d.SizeOnDisk != d.File.Size || d.Poster != m.Poster {
		t.Fatalf("movie detail %+v, file %+v", d.LibraryItem, d.File)
	}
}

func TestNativeLibraryMovieFlow(t *testing.T) {
	a, fq, dir := nativeLibraryApp(t)
	ctx := context.Background()
	n := a.Native
	m := importer.Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9}
	_ = n.Store().PutTitle(m)
	p := filepath.Join(dir, "movies", "Film (2001)", "Film (2001).mkv")
	writeLib(t, p)
	_ = n.Store().Put(importer.FileRecord{TitleKey: m.Key(), Path: p, Hash: "m1", Size: 5})

	a.Library.Load(ctx)
	if it, ok := a.Library.Find("movie:9"); !ok || it.Have != 1 || it.Total != 1 {
		t.Fatalf("library item %+v", it)
	}
	d, err := a.Movie(ctx, 9)
	if err != nil || !d.HasFile || !d.InLibrary || d.File == nil || d.File.Path != p {
		t.Fatalf("movie %+v %v", d, err)
	}
	if _, count, _ := a.missingRequest(ctx, m, false); count != 0 {
		t.Fatal("a movie on disk counts as missing")
	}
	missingDuringTorrentDelete := -1
	fq.onDelete = func() { _, missingDuringTorrentDelete, _ = a.missingRequest(ctx, m, false) }
	res, err := a.DeleteMovieFile(ctx, 9, DeleteOptions{RemoveTorrent: true})
	if err != nil || res.Count != 1 || fileExists(p) {
		t.Fatalf("delete %+v %v", res, err)
	}
	fq.onDelete = nil
	if missingDuringTorrentDelete != 0 {
		t.Fatal("the periodic search sees the deleted movie as missing while its torrent is removed")
	}
	if got := fq.got(); !slices.Equal(got, []string{"m1:true"}) {
		t.Fatalf("torrents removed %v", got)
	}
	if _, err := os.Stat(filepath.Dir(p)); err == nil {
		t.Fatal("empty movie folder stays")
	}
	if _, count, _ := a.missingRequest(ctx, m, false); count != 0 {
		t.Fatal("the periodic search gets a deleted movie again")
	}
	if req, count, _ := a.missingRequest(ctx, m, true); count != 1 || !slices.Equal(req.MovieTmdb, []int{9}) {
		t.Fatalf("a search you ask for must include an unmonitored movie: %+v", req)
	}
	on := true
	_ = a.PatchMovie(ctx, 9, TitlePatch{Monitored: &on})
	if _, count, _ := a.missingRequest(ctx, m, false); count != 1 {
		t.Fatal("a monitored movie that is not on disk is not missing")
	}

	// Replace deletes with keepMonitored: if its search finds nothing, the
	// missing search still gets the movie.
	writeLib(t, p)
	_ = n.Store().Put(importer.FileRecord{TitleKey: m.Key(), Path: p, Hash: "m2", Size: 5})
	if _, err := a.DeleteMovieFile(ctx, 9, DeleteOptions{KeepMonitored: true}); err != nil || fileExists(p) {
		t.Fatalf("replace delete: %v", err)
	}
	if _, count, _ := a.missingRequest(ctx, m, false); count != 1 {
		t.Fatal("a movie deleted by Replace stops being monitored")
	}
}

func TestNativeTitleID(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	for _, title := range []importer.Title{
		{Kind: media.Movie, TmdbID: 7},
		{Kind: media.Movie, TmdbID: 9},
		{Kind: media.TV, TmdbID: 7, TvdbID: 70},
		{Kind: media.TV, TmdbID: 8, TvdbID: 80},
		{Kind: media.TV, TvdbID: 90},
	} {
		if err := a.Native.Store().PutTitle(title); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		kind             media.Kind
		tvdb, tmdb, want int
	}{
		{media.Movie, 0, 7, 7},
		{media.TV, 0, 7, 7},
		{media.Movie, 0, 8, 0},
		{media.TV, 0, 9, 0},
		{media.TV, 0, 90, 0},
		{media.TV, 70, 8, 7}, // Both match different shows. The first key wins.
		{media.TV, 80, 7, 7},
		{media.TV, 80, 0, 8},
		{media.TV, 90, 9, tvdbIDBase + 90},
		{media.TV, 90, 0, tvdbIDBase + 90},
	} {
		if got := a.nativeTitleID(c.kind, c.tvdb, c.tmdb); got != c.want {
			t.Errorf("nativeTitleID(%s, %d, %d) = %d, want %d", c.kind, c.tvdb, c.tmdb, got, c.want)
		}
	}

	if _, err := a.Settings.Update(func(s *config.Settings) { s.Import.Mode = "arr" }); err != nil {
		t.Fatal(err)
	}
	if got := a.nativeTitleID(media.Movie, 0, 7); got != 0 {
		t.Errorf("arr mode returned native movie %d", got)
	}
}

func TestNativeLibraryRefresh(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	ctx := t.Context()
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Added: "2020-01-01",
		Ignore: []int{10005}, Monitor: []int{1},
		Episodes: []importer.Episode{
			{Season: 1, Number: 1},
			{Season: 1, Number: 3, AirDate: "2021-01-01"},
			{Season: 1, Number: 4, AirDate: "2021-01-02"},
			{Season: 1, Number: 4, AirDate: "2999-01-01"},
			{Season: 1, Number: 5, AirDate: "2021-01-03"},
			{Season: 0, Number: 1, AirDate: "2019-01-01"},
		}}
	movie := importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 7}
	for _, title := range []importer.Title{show, movie} {
		if err := a.Native.Store().PutTitle(title); err != nil {
			t.Fatal(err)
		}
	}
	season := filepath.Join(dir, "tv", "Show", "Season 1")
	pack := filepath.Join(season, "Show.S01E99.mkv") // the record owns the numbering
	film := filepath.Join(dir, "movies", "Film", "Film.mkv")
	for _, p := range []string{pack, filepath.Join(season, "Show.S01E02-E03.mkv"), film} {
		writeLib(t, p)
	}
	if err := a.Native.Store().Put(
		importer.FileRecord{TitleKey: show.Key(), Path: pack, Season: 1, Episodes: []int{1, 2}, Release: "Show.S01.1080p.WEB-DL-GRP"},
		importer.FileRecord{TitleKey: movie.Key(), Path: film, Release: "Film.1080p.WEB-DL-GRP"},
	); err != nil {
		t.Fatal(err)
	}
	check := func(key string, have, total int, size int64) {
		t.Helper()
		it, ok := a.Library.Find(key)
		if !ok || it.Have != have || it.Total != total || it.SizeOnDisk != size {
			t.Fatalf("%s = %+v, want %d/%d and %d bytes", key, it, have, total, size)
		}
	}
	a.Library.Load(ctx)
	check("tv:7", 3, 4, 10)
	check("movie:7", 1, 1, 5)
	d, err := a.Series(ctx, 7, true)
	if err != nil {
		t.Fatal(err)
	}
	if e := episode(d, 1, 1); d.Have != 3 || d.Total != 4 || d.SizeOnDisk != 10 || e.File == nil || e.File.Resolution != 1080 || e.File.Path != pack {
		t.Fatalf("show detail %+v, file %+v", d.LibraryItem, e.File)
	}

	if err := os.Remove(pack); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(film, 8); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(film), "Film.2160p.mkv")
	for _, p := range []string{other, filepath.Join(filepath.Dir(film), "Film-trailer.mkv")} {
		writeLib(t, p)
		if err := os.Truncate(p, 12); err != nil {
			t.Fatal(err)
		}
	}
	a.Library.Load(ctx)
	check("tv:7", 2, 3, 5)
	check("movie:7", 1, 1, 12)
	m, err := a.Movie(ctx, 7)
	if err != nil || m.File == nil || m.File.Path != other || m.File.Resolution != 2160 || m.SizeOnDisk != 12 {
		t.Fatalf("movie detail %+v, err %v", m, err)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	a.Library.Load(ctx)
	check("movie:7", 1, 1, 8)
}

func TestNativeLibraryOnlyWithoutArr(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	if !a.nativeLib(media.TV) || !a.nativeLib(media.Movie) {
		t.Fatal("native mode without Sonarr/Radarr must use the native library")
	}
	_, _ = a.Settings.Update(func(s *config.Settings) { s.Import.Mode = "arr" })
	if a.nativeLib(media.TV) || a.nativeLib(media.Movie) {
		t.Fatal("arr mode must not use the native library")
	}
}

func TestEpisodeMonitored(t *testing.T) {
	tl := importer.Title{Added: "2024-05-01", Monitor: []int{10001}, Ignore: []int{10010}}
	cases := []struct {
		s, e int
		air  string
		want bool
	}{
		{1, 1, "2020-01-01", true},  // grabbed
		{1, 2, "2020-01-08", false}, // aired before roarr tracked the show
		{1, 9, "2024-06-01", true},  // new episode
		{1, 10, "2024-06-08", false},
		{0, 1, "2024-06-08", false}, // specials only on purpose
		{1, 11, "", false},
	}
	for _, c := range cases {
		if got := episodeMonitored(tl, c.s, c.e, c.air); got != c.want {
			t.Errorf("S%02dE%02d (%s): %v, want %v", c.s, c.e, c.air, got, c.want)
		}
	}
	tl.Unmonitored = true
	if episodeMonitored(tl, 1, 1, "2020-01-01") {
		t.Error("an unmonitored title monitors nothing")
	}
}

func TestAiredSearchInterval(t *testing.T) {
	const date = "2026-03-22"
	midnight := time.Date(2026, time.March, 22, 0, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		date      string
		age, want time.Duration
	}{
		{"", 0, 0},
		{"2026-02-30", 0, 0},
		{date, -time.Second, 0},
		{date, 0, time.Hour},
		{date, 2 * 24 * time.Hour, 4 * time.Hour},
		{date, 7 * 24 * time.Hour, 12 * time.Hour},
		{date, (14*24 + 23) * time.Hour, 12 * time.Hour},
		{date, 15 * 24 * time.Hour, 0},
	} {
		if got := airedSearchInterval(tc.date, midnight.Add(tc.age)); got != tc.want {
			t.Errorf("air date %q, age %v: got %v, want %v", tc.date, tc.age, got, tc.want)
		}
	}
}

func TestSearchAiredChecksMissingEpisodes(t *testing.T) {
	a, fq, show := replaceApp(t)
	n := a.Native
	_, err := n.Store().UpdateTitle(show.Key(), func(x *importer.Title) {
		x.Added, x.Ignore = "2020-01-01", []int{10003}
		x.Episodes = []importer.Episode{
			{Season: 0, Number: 1, AirDate: "2020-01-02"},
			{Season: 1, Number: 1, AirDate: "2026-03-22"},
			{Season: 1, Number: 2, AirDate: "2026-03-22"},
			{Season: 1, Number: 3, AirDate: "2026-03-22"},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(n.Importer().TitleFolder(show), "Season 01", "Show - S01E02.mkv"))
	n.Track(NativeJob{Hash: "q", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 1}}})

	pause := missingPause
	missingPause = 0
	defer func() { missingPause = pause }()
	last := map[string]time.Time{}
	now := time.Date(2026, time.March, 22, 0, 0, 0, 0, time.Local).Add((14*24 + 23) * time.Hour)
	n.searchAired(t.Context(), last, now)
	if len(last) != 0 {
		t.Fatal("searched despite every recent episode being on disk, queued or ignored")
	}
	n.Remove("q")
	n.searchAired(t.Context(), last, now)
	if !fq.has(deadHash) {
		t.Fatal("missed the newly unqueued episode in its last eligible hour")
	}
}

func TestSearchAiredUsesShortestMissingInterval(t *testing.T) {
	a, fq, show := replaceApp(t)
	n := a.Native
	pause := missingPause
	missingPause = 0
	defer func() { missingPause = pause }()

	now := time.Date(2026, time.March, 22, 12, 0, 0, 0, time.Local)
	previous := now.Add(-time.Hour)
	last := map[string]time.Time{show.Key(): previous}
	setDate := func(date string) {
		t.Helper()
		_, err := n.Store().UpdateTitle(show.Key(), func(x *importer.Title) {
			x.Added = "2020-01-01"
			x.Episodes = []importer.Episode{
				{Season: 1, Number: 1, AirDate: "2026-03-12"},
				{Season: 1, Number: 2, AirDate: date},
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	setDate("2026-03-18")
	n.searchAired(t.Context(), last, now)
	if last[show.Key()] != previous {
		t.Fatal("searched before either missing episode was due")
	}

	setDate("2026-03-22")
	path := filepath.Join(n.Importer().TitleFolder(show), "Season 01", "Show - S01E02.mkv")
	writeLib(t, path)
	n.searchAired(t.Context(), last, now)
	if last[show.Key()] != previous {
		t.Fatal("an episode on disk shortened the retry interval")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	n.searchAired(t.Context(), last, now)
	if !fq.has(deadHash) {
		t.Fatal("the newly due episode should trigger a search that also grabs the older gap")
	}
}

func writeMovieZip(t *testing.T, arc string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(arc), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(arc)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range map[string]string{"Film.2001.1080p.WEB-DL-GRP.mkv": "film", "Film.2001.1080p.WEB-DL-GRP.en.srt": "sub", "../evil.mkv": "x"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNativeUnpackFailure(t *testing.T) {
	for _, failure := range []string{"cancelled", "missing archive", "occupied path", "rename failure", "corrupt archive"} {
		t.Run(failure, func(t *testing.T) {
			a, _, dir := nativeLibraryApp(t)
			n := a.Native
			title := importer.Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9}
			if err := n.Store().PutTitle(title); err != nil {
				t.Fatal(err)
			}
			arc := filepath.Join(dir, "Film.zip")
			writeMovieZip(t, arc)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			scratch := filepath.Join(dir, extract.UnpackDir(goodHash))
			archives := []string{"Film.zip"}
			wantState := "failed"
			switch failure {
			case "cancelled":
				cancel()
				wantState = "waiting"
			case "missing archive":
				archives = append(archives, "Missing.zip")
			case "occupied path":
				writeLib(t, scratch)
			case "rename failure":
				if err := os.MkdirAll(filepath.Join(scratch, "Film.2001.1080p.WEB-DL-GRP.mkv"), 0o755); err != nil {
					t.Fatal(err)
				}
			case "corrupt archive":
				writeLib(t, arc)
			}
			n.Track(NativeJob{Hash: goodHash, TitleKey: title.Key(), Kind: title.Kind, Planned: true, Archives: archives})
			torrent := qbit.Torrent{Hash: goodHash, SavePath: dir, Progress: 1}
			n.unpack(ctx, n.jobs[goodHash], torrent)
			n.save()
			loaded := newNative(a, a.DataDir)
			job := loaded.Jobs()[0]
			if job.Bad != (failure == "corrupt archive") || job.State != wantState {
				t.Fatalf("unexpected verdict on reload: %+v", job)
			}
			if dirExists(scratch) {
				t.Fatal("unpacked files remain after failure")
			}
			if failure == "cancelled" {
				if !loaded.unpack(t.Context(), loaded.jobs[goodHash], torrent) || !loaded.Jobs()[0].Unpacked {
					t.Fatalf("did not recover: %+v", loaded.Jobs())
				}
			}
			if failure == "missing archive" && !strings.Contains(job.Message, "Missing.zip") {
				t.Fatalf("did not reach the second archive: %s", job.Message)
			}
			loaded.Remove(goodHash)
			if dirExists(scratch) || failure == "occupied path" && !fileExists(scratch) {
				t.Fatalf("unexpected scratch contents at %q", scratch)
			}
		})
	}
}

func TestNativeCleanupKeepsFileAtSavedUnpackPath(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	scratch := filepath.Join(dir, "first", extract.UnpackDir(goodHash))
	occupied := filepath.Join(dir, "second", extract.UnpackDir(goodHash))
	writeLib(t, filepath.Join(scratch, "film.mkv"))
	writeLib(t, occupied)
	a.Native.Track(NativeJob{Hash: goodHash, Kind: media.Movie, UnpackDirs: []string{scratch, occupied}})
	newNative(a, a.DataDir).Remove(goodHash)
	if dirExists(scratch) || !fileExists(occupied) {
		t.Fatal("cleanup should remove only the unpack folder")
	}
}

func TestNativeUnpacksZipRelease(t *testing.T) {
	dir := t.TempDir()
	dl := filepath.Join(dir, "downloads")
	rel := "Film.2001.1080p.WEB-DL-GRP/Film.2001.1080p.WEB-DL-GRP.zip"
	arc := filepath.Join(dl, rel)
	writeMovieZip(t, arc)
	fq := &fakeQBit{prio: map[string]string{},
		torrent: qbit.Torrent{Hash: "zzz", Name: "Film", State: "uploading", Progress: 1, SavePath: "/downloads/"},
		files:   []qbit.File{{Index: 0, Name: rel, Size: 100, Progress: 1, Priority: 1}, {Index: 1, Name: "Film.2001.1080p.WEB-DL-GRP/Film.nfo", Size: 1, Progress: 1, Priority: 1}}}
	a := nativeTestApp(t, dir, fq)
	title := importer.Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9}
	_ = a.Native.Store().PutTitle(title)
	a.Native.Track(NativeJob{Hash: "zzz", Release: "Film.2001.1080p.WEB-DL-GRP", Kind: media.Movie, TitleKey: title.Key(), TitleName: "Film"})

	a.Native.tick(context.Background())
	movie := filepath.Join(dir, "movies", "Film (2001)")
	if b, err := os.ReadFile(filepath.Join(movie, "Film (2001).mkv")); err != nil || string(b) != "film" {
		t.Fatalf("movie from the archive not imported: %v (jobs %+v)", err, a.Native.Jobs())
	}
	for _, name := range []string{"Film (2001).mkv", "Film (2001).en.srt"} {
		st, err := os.Stat(filepath.Join(movie, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o444 != 0o444 {
			t.Errorf("%s from the archive has mode %o, want all users to have read access", name, st.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(dl, "Film.2001.1080p.WEB-DL-GRP", "evil.mkv")); err == nil {
		t.Fatal("an archive entry left the unpack folder")
	}
	j := a.Native.Jobs()[0]
	if j.State != "done" || !j.Unpacked {
		t.Fatalf("job %+v", j)
	}
	unpacked := filepath.Join(dl, "Film.2001.1080p.WEB-DL-GRP", extract.UnpackDir("zzz"))
	a.Native.tick(context.Background()) // a finished job lets go of its unpack folder
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(unpacked); err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(unpacked); err == nil {
		t.Fatal("the unpack folder stays after the import")
	}
	fq.mu.Lock()
	defer fq.mu.Unlock()
	if fq.prio["1"] != "0" {
		t.Errorf("the nfo was not skipped: %v", fq.prio)
	}
}

func TestNativeRarReleasePlanned(t *testing.T) {
	dir := t.TempDir()
	fq := &fakeQBit{prio: map[string]string{},
		torrent: qbit.Torrent{Hash: "rrr", Name: "Film", State: "downloading", Progress: 0.1, SavePath: "/downloads/"},
		files:   []qbit.File{{Index: 0, Name: "Film/film.rar", Size: 100}, {Index: 1, Name: "Film/extra.z01", Size: 100}}}
	for i := 0; i <= 100; i++ {
		name := fmt.Sprintf("Film/film.%c%02d.!qB", 'r'+i/100, i%100)
		fq.files = append(fq.files, qbit.File{Index: i + 2, Name: name, Size: 100})
	}
	a := nativeTestApp(t, dir, fq)
	title := importer.Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9}
	_ = a.Native.Store().PutTitle(title)
	a.Native.Track(NativeJob{Hash: "rrr", Release: "Film.2001.1080p", Kind: media.Movie, TitleKey: title.Key()})
	a.Native.tick(context.Background())
	j := a.Native.Jobs()[0]
	if j.State == "failed" || !slices.Equal(j.Archives, []string{"Film/film.rar"}) {
		t.Fatalf("job %+v", j)
	}
	fq.mu.Lock()
	defer fq.mu.Unlock()
	if len(fq.prio) != 1 || fq.prio["1"] != "0" {
		t.Errorf("expected to skip only the unrelated split ZIP part: %v", fq.prio)
	}
}

func TestMissingRequestStoredEpisodes(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	calls := 0
	a.clients.Seerr = seerr.New("http://seerr", "k")
	a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"overview":"Show overview"}`))
	})
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, TvdbID: 70, MetaAt: time.Now().Format(time.RFC3339),
		Added: "2019-01-01", Ignore: []int{10003}, Episodes: []importer.Episode{
			{Season: 1, Number: 1, AirDate: "2020-01-01"},
			{Season: 1, Number: 2, AirDate: "2020-01-08"},
			{Season: 1, Number: 3, AirDate: "2020-01-15"},
			{Season: 1, Number: 4, AirDate: "2020-01-22"},
			{Season: 1, Number: 5, AirDate: "2999-01-01"},
		}}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	writeLib(t, filepath.Join(dir, "tv", "Show", "Season 01", "Show - S01E01.mkv"))
	a.Native.Track(NativeJob{Hash: "q", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 2}}})

	for _, manual := range []bool{false, true} {
		req, count, err := a.missingRequest(t.Context(), importer.Title{Kind: media.TV, TmdbID: 7}, manual)
		if err != nil || count != 1 || !slices.Equal(req.EpisodeIDs, []int{10004}) || req.Monitored != !manual ||
			req.Kind != media.TV || req.SeriesID != 7 || req.TmdbID != 7 || req.TvdbID != 70 {
			t.Fatalf("manual=%v: missing %+v, count %d, err %v", manual, req, count, err)
		}
	}
	if calls != 0 {
		t.Errorf("two missing checks made %d Seerr calls, want 0", calls)
	}
	if d, err := a.Series(t.Context(), 7, false); err != nil || d.Overview != "Show overview" {
		t.Fatalf("show page after missing checks: %+v, %v", d, err)
	}
}

func TestMissingRequestFollowsFileOwnership(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	first := importer.Title{Kind: media.TV, Title: "First", TmdbID: 7, Added: "2019-01-01", MetaAt: time.Now().Format(time.RFC3339),
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 1, Number: 2, AirDate: "2020-01-08"}}}
	second := first
	second.Title, second.TmdbID = "Second", 8
	missing := func(show importer.Title, want ...int) {
		t.Helper()
		req, count, err := a.missingRequest(t.Context(), show, false)
		if err != nil || count != len(want) || !slices.Equal(req.EpisodeIDs, want) {
			t.Fatalf("%s missing %v, count %d, err %v, want %v", show.Title, req.EpisodeIDs, count, err, want)
		}
	}
	// Only the record identifies the episodes in this video.
	file := importer.FileRecord{TitleKey: first.Key(), Path: filepath.Join(dir, "tv", "pack.mkv"), Season: 1, Episodes: []int{1, 2}}
	writeLib(t, file.Path)
	if err := a.Native.Store().Adopt([]importer.Title{first, second}, []importer.FileRecord{file}); err != nil {
		t.Fatal(err)
	}
	missing(first)
	missing(second, 10001, 10002)

	file.Episodes = []int{2}
	if err := a.Native.Store().Put(file); err != nil {
		t.Fatal(err)
	}
	missing(first, 10001)
	file.TitleKey = second.Key()
	if err := a.Native.Store().Put(file); err != nil {
		t.Fatal(err)
	}
	missing(first, 10001, 10002)
	missing(second, 10001)
	a.Native = newNative(a, a.DataDir)
	missing(first, 10001, 10002)
	missing(second, 10001)

	act := EpisodeAction{Action: "delete", EpisodeIDs: []int{10002}, KeepMonitored: true}
	if res, err := a.SeriesEpisodes(t.Context(), second.TmdbID, act); err != nil || res.Count != 1 || fileExists(file.Path) {
		t.Fatalf("delete %+v, %v", res, err)
	}
	// Reusing the path must not resurrect the deleted record.
	writeLib(t, file.Path)
	missing(second, 10001, 10002)
}

func TestNativeSearchRefreshesEpisodes(t *testing.T) {
	now := time.Now()
	eps := []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}
	for _, tc := range []struct {
		name     string
		at       time.Time
		partial  bool
		episodes []importer.Episode
	}{
		{"stale", now.Add(-metaMaxAge - time.Minute), false, eps},
		{"partial", now, true, eps},
		{"empty", now, false, nil},
	} {
		setup := func(t *testing.T) (*App, importer.Title) {
			a, _, _ := nativeLibraryApp(t)
			var calls []string
			t.Cleanup(func() {
				if !slices.Equal(calls, []string{"/api/v1/tv/7", "/api/v1/tv/7/season/1"}) {
					t.Errorf("Seerr calls %v, want one show and one season", calls)
				}
			})
			a.clients.Seerr = seerr.New("http://seerr", "k")
			a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.URL.Path)
				switch r.URL.Path {
				case "/api/v1/tv/7":
					_, _ = w.Write([]byte(`{"externalIds":{"tvdbId":70},"seasons":[{"seasonNumber":1}]}`))
				case "/api/v1/tv/7/season/1":
					_, _ = w.Write([]byte(`{"episodes":[{"episodeNumber":2,"airDate":"2020-01-08"}]}`))
				}
			})
			show := importer.Title{Kind: media.TV, TmdbID: 7, MetaAt: tc.at.Format(time.RFC3339), Partial: tc.partial,
				Episodes: tc.episodes, Monitor: []int{10002}}
			if err := a.Native.Store().PutTitle(show); err != nil {
				t.Fatal(err)
			}
			return a, show
		}
		t.Run(tc.name+"/target", func(t *testing.T) {
			a, show := setup(t)
			d, err := a.SeriesTarget(t.Context(), show.TmdbID, 0, 0)
			if err != nil || d.TvdbID != 70 || d.incompleteSeasons || episode(d, 1, 2).ID != 10002 {
				t.Fatalf("target after refresh: %+v, err %v", d, err)
			}
		})
		t.Run(tc.name+"/missing", func(t *testing.T) {
			a, show := setup(t)
			req, count, err := a.missingRequest(t.Context(), show, false)
			if err != nil || count != 1 || !slices.Equal(req.EpisodeIDs, []int{10002}) || req.TvdbID != 70 || req.TmdbID != 7 {
				t.Fatalf("missing after refresh: %+v, count %d, err %v", req, count, err)
			}
		})
	}
}

func TestMissingRequestRequiresTrackedShowID(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, TmdbID: 7, MetaAt: time.Now().Format(time.RFC3339),
		Monitor: []int{10001}, Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	if _, _, err := a.missingRequest(t.Context(), show, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("untracked show: %v", err)
	}
	show.TmdbID = 0
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.missingRequest(t.Context(), show, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("show without a library ID: %v", err)
	}
}

func TestRefreshNativeMovie(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	movie := importer.Title{Kind: media.Movie, Title: "Film", Year: 2001, TmdbID: 9, Poster: "/old.jpg"}
	if err := a.Native.Store().PutTitle(movie); err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		t.Helper()
		a.details["movie:9"] = cachedDetail{}
		res, err := a.TitleCommand(t.Context(), media.Movie, 9, "refresh", "roarr")
		if err != nil || !res.OK || res.Message != "Refresh started." {
			t.Errorf("refresh without Jellyfin: %+v, %v", res, err)
		}
		if _, ok := a.details["movie:9"]; ok {
			t.Fatal("refresh kept stale details")
		}
		select {
		case <-a.Library.kick:
		default:
			t.Fatal("refresh did not schedule a local reload")
		}
	}
	refresh()
	a.clients.Seerr = seerr.New(fakeArr(t, map[string]string{"/api/v1/movie/9": `{"id":9,"title":"Renamed","releaseDate":"2002-01-01","posterPath":"/poster.jpg"}`}), "k")
	refresh()
	got, ok := newNative(a, a.DataDir).Store().Title(movie.Key())
	if !ok || !strings.HasSuffix(got.Poster, "/poster.jpg") || got.Title != movie.Title || got.Year != movie.Year {
		t.Fatalf("expected a fresh poster in the original movie folder: %+v", got)
	}
}

func TestSearchMissing(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	ctx := context.Background()
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 5, MetaAt: time.Now().UTC().Format(time.RFC3339),
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 1, Number: 2, AirDate: "2020-01-08"}}}
	_ = n.Store().PutTitle(show)
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Monitor = []int{10002} })
	res, err := a.TitleCommand(ctx, media.TV, 5, "search", "roarr")
	if err != nil || res.Count != 1 || !strings.Contains(res.Message, "1 missing episode") {
		t.Fatalf("%+v %v", res, err)
	}
	n.Track(NativeJob{Hash: "q", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 2}}})
	a.detailMu.Lock()
	a.details = map[string]cachedDetail{}
	a.detailMu.Unlock()
	if _, count, err := a.missingRequest(ctx, show, true); err != nil || count != 0 {
		t.Fatalf("queued episode counted as missing: %d, %v", count, err)
	}
}

func TestRefreshShowsUpdatesMetadataWithoutCachingPages(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	pause := missingPause
	missingPause = 0
	defer func() { missingPause = pause }()
	first := importer.Title{Kind: media.TV, TmdbID: 1}
	second := importer.Title{Kind: media.TV, TmdbID: 2, Episodes: []importer.Episode{{Season: 1, Number: 1}}}
	for _, show := range []importer.Title{first, second} {
		if err := n.Store().PutTitle(show); err != nil {
			t.Fatal(err)
		}
	}
	a.details["tv:2"] = cachedDetail{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/tv/1":
			// Another refresh finishes before the second show's turn.
			if _, err := n.Store().UpdateTitle(second.Key(), func(x *importer.Title) {
				x.MetaAt = time.Now().UTC().Format(time.RFC3339)
			}); err != nil {
				t.Error(err)
			}
			w.Write([]byte(`{"seasons":[{"seasonNumber":1}]}`))
		case "/api/v1/tv/1/season/1":
			w.Write([]byte(`{"episodes":[{"episodeNumber":1,"name":"Pilot"}]}`))
		case "/api/v1/tv/2":
			a.detailMu.Lock()
			_, cached := a.details["tv:1"]
			a.detailMu.Unlock()
			if cached {
				t.Error("background refresh cached a show page")
			}
			w.Write([]byte(`{"seasons":[{"seasonNumber":1}]}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a.clients.Seerr = seerr.New(srv.URL, "k")
	n.refreshShows(t.Context())
	got, _ := n.Store().Title(first.Key())
	if metaStale(got.MetaAt) || len(got.Episodes) != 1 || got.Episodes[0].Title != "Pilot" {
		t.Fatalf("show metadata not refreshed: %+v", got)
	}
	if len(a.details) != 0 {
		t.Error("cached show pages survived the sweep")
	}
}

func TestRefreshShowsPacesOnlySeerrLookups(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	first := importer.Title{Kind: media.TV, TmdbID: 1, Episodes: []importer.Episode{{Season: 1, Number: 1, Title: "Stored"}}}
	second := importer.Title{Kind: media.TV, TmdbID: 2}
	tvdbOnly := importer.Title{Kind: media.TV, TvdbID: 10}
	for _, show := range []importer.Title{first, second, tvdbOnly} {
		if err := a.Native.Store().PutTitle(show); err != nil {
			t.Fatal(err)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		a.details["tv:1"] = cachedDetail{}
		start := time.Now()
		a.Native.refreshShows(t.Context())
		if elapsed := time.Since(start); elapsed != 0 || len(a.details) != 0 {
			t.Errorf("without Seerr, refresh took %v and left %d cached shows", elapsed, len(a.details))
		}

		a.clients.Seerr = seerr.New("http://seerr", "k")
		var calls []string
		a.clients.Seerr.HTTP.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.URL.Path)
			switch r.URL.Path {
			case "/api/v1/tv/1":
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			case "/api/v1/tv/2":
				if elapsed := time.Since(start); elapsed != missingPause {
					t.Errorf("second lookup after %v, want %v", elapsed, missingPause)
				}
				w.Write([]byte(`{"seasons":[{"seasonNumber":1}]}`))
			case "/api/v1/tv/2/season/1":
				w.Write([]byte(`{"episodes":[{"episodeNumber":1,"name":"Pilot"}]}`))
			}
		})
		start = time.Now()
		a.Native.refreshShows(t.Context())
		want := []string{"/api/v1/tv/1", "/api/v1/tv/2", "/api/v1/tv/2/season/1"}
		if elapsed := time.Since(start); elapsed != 2*missingPause || !slices.Equal(calls, want) {
			t.Fatalf("refresh took %v for %v, want %v for %v", elapsed, calls, 2*missingPause, want)
		}
		failed, _ := a.Native.Store().Title(first.Key())
		updated, _ := a.Native.Store().Title(second.Key())
		if failed.MetaAt != "" || !slices.Equal(failed.Episodes, first.Episodes) {
			t.Errorf("failed lookup changed the stored episodes: %+v", failed)
		}
		if updated.MetaAt == "" || len(updated.Episodes) != 1 || updated.Episodes[0].Title != "Pilot" {
			t.Errorf("second show not refreshed: %+v", updated)
		}
	})
}

func TestRefreshKeepsNumberingOfFilesTMDBDoesNotList(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	// TVDB: one season of 4. TMDB: two seasons of 2, plus a new episode.
	show := importer.Title{Kind: media.TV, Title: "Split", TmdbID: 9, Episodes: []importer.Episode{
		{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 1, Number: 2, AirDate: "2020-01-08"},
		{Season: 1, Number: 3, AirDate: "2020-01-15"}, {Season: 1, Number: 4, AirDate: "2020-01-22"}}}
	_ = n.Store().PutTitle(show)
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{3}, Path: "/tv/Split/Season 01/Split - S01E03.mkv"})
	tmdb := []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 1, Number: 2, AirDate: "2020-01-08"},
		{Season: 2, Number: 1, AirDate: "2020-01-15"}, {Season: 2, Number: 2, AirDate: "2020-01-22"}, {Season: 2, Number: 3, AirDate: "2021-01-01"}}
	got := n.keepNumbering(show, tmdb)
	if len(got) != 5 || got[2] != show.Episodes[2] || got[4] != tmdb[4] {
		t.Fatalf("numbering not kept: %+v", got)
	}
	// When every file is still listed, the new list is taken as it is.
	_ = n.Store().Forget("/tv/Split/Season 01/Split - S01E03.mkv")
	if got := n.keepNumbering(show, tmdb); len(got) != len(tmdb) || got[2] != tmdb[2] {
		t.Fatalf("fresh list not taken: %+v", got)
	}
}

func TestKeepNumberingIgnoresSpecialsDatedAhead(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Spec", TmdbID: 8, Episodes: []importer.Episode{
		{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 0, Number: 1, AirDate: "2099-12-25"}}}
	_ = n.Store().PutTitle(show)
	_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: "/tv/Spec/a.mkv"})
	tmdb := []importer.Episode{{Season: 1, Number: 2, AirDate: "2020-01-01"}, {Season: 2, Number: 1, AirDate: "2021-06-01"}}
	got := n.keepNumbering(show, tmdb)
	if len(got) != 3 || got[2].Season != 2 {
		t.Fatalf("a special dated ahead hid a new episode: %+v", got)
	}
}

func TestRemoveTorrentsChecksRemainingReferences(t *testing.T) {
	a, qb, dir := nativeLibraryApp(t)
	n := a.Native
	const retiring, other = "tv:tmdb:1", "tv:tmdb:2"
	pack := filepath.Join(dir, "pack.mkv")
	own := filepath.Join(dir, "own.mkv")
	writeLib(t, pack)
	writeLib(t, own)
	if err := n.Store().Put(
		importer.FileRecord{TitleKey: other, Path: pack, Hash: "PaCk"},
		importer.FileRecord{TitleKey: other, Path: filepath.Join(dir, "missing.mkv"), Hash: "pack"},
		// A regular file in the way makes Stat fail with ENOTDIR.
		importer.FileRecord{TitleKey: other, Path: filepath.Join(pack, "blocked.mkv"), Hash: "blocked"},
		importer.FileRecord{TitleKey: other, Path: filepath.Join(dir, "gone.mkv"), Hash: "own"},
		importer.FileRecord{TitleKey: retiring, Path: own, Hash: "own"},
	); err != nil {
		t.Fatal(err)
	}
	for _, job := range []NativeJob{
		{Kind: media.TV, TitleKey: other, Hash: "Active", AlternateID: "hybrid"},
		{Kind: media.TV, TitleKey: retiring, Hash: "own"},
	} {
		if err := n.Track(job); err != nil {
			t.Fatal(err)
		}
	}
	deleted := []importer.FileRecord{{Hash: "PACK"}, {Hash: "blocked"}, {Hash: "ACTIVE"}, {Hash: "HYBRID"}, {Hash: "Own"}, {Hash: "own"}, {}}
	if removed, kept, err := n.removeTorrents(t.Context(), deleted, ""); err != nil || removed != 0 || kept != 5 {
		t.Fatalf("file cleanup removed %d, kept %d: %v", removed, kept, err)
	}
	if removed, kept, err := n.removeTorrents(t.Context(), deleted, retiring); err != nil || removed != 1 || kept != 4 {
		t.Fatalf("title cleanup removed %d, kept %d: %v", removed, kept, err)
	}
	if got := qb.got(); !slices.Equal(got, []string{"own:true"}) {
		t.Fatalf("torrent deletions %v", got)
	}
}

func TestEpisodeCleanupKeepsPackWithUnfinishedImport(t *testing.T) {
	for _, tc := range []struct {
		name string
		file NativeFile
		bad  bool
	}{
		{"finished video failed to import", NativeFile{Progress: 1, Error: "could not place video"}, false},
		{"stall awaiting progress recheck", NativeFile{Progress: 0.9}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, qb, dir := nativeLibraryApp(t)
			n := a.Native
			show := importer.Title{Kind: media.TV, TmdbID: 7, Title: "Show"}
			path := filepath.Join(dir, "tv", "Show", "Season 01", "Show - S01E01.mkv")
			writeLib(t, path)
			if err := n.Store().Adopt([]importer.Title{show}, []importer.FileRecord{
				{TitleKey: show.Key(), Path: path, Hash: deadHash, Season: 1, Episodes: []int{1}},
			}); err != nil {
				t.Fatal(err)
			}
			if err := n.Track(NativeJob{Kind: media.TV, TitleKey: show.Key(), Hash: deadHash, Planned: true,
				Files: []NativeFile{{Imported: true, Dest: path, Progress: 1}, tc.file}}); err != nil {
				t.Fatal(err)
			}
			if tc.bad {
				n.failRelease(n.jobs[deadHash], stallReason())
			} else {
				n.fail(n.jobs[deadHash], tc.file.Error)
			}
			if err := n.save(); err != nil {
				t.Fatal(err)
			}
			a.Native = newNative(a, a.DataDir)
			res, err := a.SeriesEpisodes(t.Context(), 7, EpisodeAction{Action: "delete", EpisodeIDs: []int{10001}, RemoveTorrent: true})
			if err != nil || res.Count != 1 || fileExists(path) || len(qb.got()) != 0 || len(a.Native.Jobs()) != 1 {
				t.Fatalf("delete %+v, %v, torrent deletions %v, jobs %+v", res, err, qb.got(), a.Native.Jobs())
			}
		})
	}
}

func TestRemoveTorrentsSkipsUnrelatedFileAllocations(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	shared := importer.FileRecord{Path: filepath.Join(dir, "shared.mkv"), Hash: "shared"}
	writeLib(t, shared.Path)
	if err := a.Native.Store().Put(shared); err != nil {
		t.Fatal(err)
	}
	cleanup := func() {
		removed, kept, err := a.Native.removeTorrents(t.Context(), []importer.FileRecord{{Hash: shared.Hash}}, "")
		if err != nil || removed != 0 || kept != 1 {
			t.Fatalf("removed %d, kept %d: %v", removed, kept, err)
		}
	}
	before := testing.AllocsPerRun(10, cleanup)
	files := make([]importer.FileRecord, 100)
	for i := range files {
		files[i] = importer.FileRecord{Path: filepath.Join(dir, fmt.Sprintf("%d.mkv", i)), Hash: fmt.Sprint(i)}
	}
	if err := a.Native.Store().Put(files...); err != nil {
		t.Fatal(err)
	}
	if err := a.Native.Track(NativeJob{Hash: "unrelated", Kind: media.TV, Files: make([]NativeFile, 100)}); err != nil {
		t.Fatal(err)
	}
	if got := testing.AllocsPerRun(10, cleanup); got > before {
		t.Fatalf("cleanup allocated %.0f times with unrelated files, %.0f without", got, before)
	}
}

func BenchmarkRemoveTorrents(b *testing.B) {
	a, _, dir := nativeLibraryApp(b)
	title := importer.Title{Kind: media.TV, TmdbID: 1, Title: "Show"}
	files := make([]importer.FileRecord, 50_000)
	for i := range files {
		files[i] = importer.FileRecord{
			TitleKey: title.Key(), Path: filepath.Join(dir, fmt.Sprintf("%05d.mkv", i)), Hash: fmt.Sprintf("%040x", i+1),
		}
	}
	writeLib(b, files[0].Path)
	if err := a.Native.Store().Adopt([]importer.Title{title}, files); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name, hash    string
		removed, kept int
	}{
		{"no_hash", "", 0, 0},
		{"shared", files[0].Hash, 0, 1},
		{"removed", fmt.Sprintf("%040x", 50_001), 1, 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			deleted := []importer.FileRecord{{Hash: tc.hash}}
			b.ReportAllocs()
			for b.Loop() {
				removed, kept, err := a.Native.removeTorrents(b.Context(), deleted, "")
				if err != nil || removed != tc.removed || kept != tc.kept {
					b.Fatalf("removed %d, kept %d: %v", removed, kept, err)
				}
			}
		})
	}
}

func TestTitleDeletionKeepsSharedTorrentAndDeletesLastReferenceOnce(t *testing.T) {
	a, qb, dir := nativeLibraryApp(t)
	for id := 1; id <= 2; id++ {
		title := importer.Title{Kind: media.Movie, TmdbID: id, Title: fmt.Sprintf("Film %d", id)}
		if err := a.Native.Store().PutTitle(title); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "movies", title.Title, "Film.mkv")
		writeLib(t, p)
		if err := a.Native.Store().Put(importer.FileRecord{TitleKey: title.Key(), Path: p, Hash: "shared"}); err != nil {
			t.Fatal(err)
		}
	}
	for id := 1; id <= 2; id++ {
		title := importer.Title{Kind: media.Movie, TmdbID: id}
		a.Native.Track(NativeJob{Kind: media.Movie, TitleKey: title.Key(), Hash: "shared"})
		a.Native.jobs["shared"].State = "done"
		if err := a.RemoveTitle(t.Context(), media.Movie, id, DeleteOptions{DeleteFiles: true, RemoveTorrent: true}); err != nil {
			t.Fatal(err)
		}
		if got := qb.got(); len(got) != id-1 {
			t.Fatalf("after title %d deleted torrents %v", id, got)
		}
	}
}

func TestRetryTorrentRemovalAfterLibraryDeletion(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	title := importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 7}
	if err := a.Native.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "movies", "Film", "Film.mkv")
	writeLib(t, path)
	if err := a.Native.Store().Put(importer.FileRecord{TitleKey: title.Key(), Path: path, Hash: deadHash}, importer.FileRecord{TitleKey: "movie:tmdb:9", Path: filepath.Join(dir, "missing.mkv"), Hash: deadHash}); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/torrents/delete" || r.FormValue("hashes") != deadHash || r.FormValue("deleteFiles") != "true" {
			t.Errorf("unexpected request %s %v", r.URL, r.Form)
		}
		if requests.Add(1) == 1 {
			http.Error(w, "offline", 503)
		}
	}))
	defer srv.Close()
	a.clients.QBit = qbit.New(srv.URL, "", "")
	result, err := a.DeleteMovieFile(t.Context(), 7, DeleteOptions{RemoveTorrent: true})
	if err != nil || !strings.Contains(result.Message, "offline") || fileExists(path) {
		t.Fatalf("%+v %v", result, err)
	}
	a.Native = newNative(a, a.DataDir)
	if jobs := a.Native.Jobs(); len(jobs) != 1 || !jobs[0].Cleanup {
		t.Fatalf("lost cleanup %+v", jobs)
	}
	if _, err := a.DeleteMovieFile(t.Context(), 7, DeleteOptions{RemoveTorrent: true}); err != nil || requests.Load() != 2 || len(a.Native.Jobs()) != 0 {
		t.Fatalf("retry %v requests %d", err, requests.Load())
	}
}

func TestNativeDeleteNeedsDurableRecordRemoval(t *testing.T) {
	a, fq, dir := nativeLibraryApp(t)
	st := a.Native.Store()
	show := importer.Title{Kind: media.TV, Title: "The Show", TmdbID: 7}
	if err := st.PutTitle(show); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "tv", "The Show", "Season 01", "The Show - S01E01.mkv")
	sub := video + ".srt"
	writeLib(t, video)
	writeLib(t, sub)
	if err := st.Put(importer.FileRecord{TitleKey: show.Key(), Path: video, Season: 1, Episodes: []int{1}, Subtitles: []string{sub}, Hash: "episode"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.DataDir, "library.json")
	if err := os.Mkdir(path+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	act := EpisodeAction{Action: "delete", EpisodeIDs: []int{10001}, KeepMonitored: true, RemoveTorrent: true}
	res, err := a.SeriesEpisodes(t.Context(), 7, act)
	if err == nil || !strings.Contains(err.Error(), "library.json") || res.OK || res.Count != 0 {
		t.Errorf("failed save: %+v, %v", res, err)
	}
	if _, ok := st.Record(video); !ok || !fileExists(video) || !fileExists(sub) || len(fq.got()) != 0 {
		t.Fatalf("record=%v, video=%v, subtitle=%v, torrent removals=%v", ok, fileExists(video), fileExists(sub), fq.got())
	}
	if err := a.RemoveTitle(t.Context(), media.TV, 7, DeleteOptions{DeleteFiles: true}); err == nil {
		t.Fatal("removing the title succeeded with an unwritable library")
	}
	if _, ok := st.Title(show.Key()); !ok || !fileExists(video) {
		t.Fatal("failed title removal lost the title or its video")
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if res, err := a.SeriesEpisodes(t.Context(), 7, act); err != nil || res.Count != 1 || fileExists(video) || fileExists(sub) {
		t.Fatalf("retry: %+v, %v", res, err)
	}
	writeLib(t, video)
	a.Native = newNative(a, a.DataDir)
	if _, err := a.SeriesEpisodes(t.Context(), 7, act); err == nil || !fileExists(video) {
		t.Fatalf("hand-placed file after restart: %v", err)
	}
}

func TestNativeInvalidFileRecordPreservesLibrary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "library.json")
	const invalid = `{"files":{"/tv/show.mkv":null}}`
	if err := os.WriteFile(path, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}
	n := newNative(&App{}, dir)
	if err := n.Store().PutTitle(importer.Title{Kind: media.Movie, TmdbID: 1}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != invalid {
		t.Fatalf("invalid library overwritten: %q, %v", b, err)
	}
}

func TestPartialTitleRemovalStopsMissingSearch(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	st := a.Native.Store()
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Monitor: []int{10001, 10002},
		MetaAt:   time.Now().UTC().Format(time.RFC3339),
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}, {Season: 1, Number: 2, AirDate: "2020-01-02"}}}
	if err := st.PutTitle(show); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, "tv", "Show", "S01E01.mkv")
	writeLib(t, video)
	writeLib(t, filepath.Join(filepath.Dir(video), "keep.txt"))
	if err := st.Put(importer.FileRecord{TitleKey: show.Key(), Path: video, Season: 1, Episodes: []int{1}},
		importer.FileRecord{TitleKey: show.Key(), Path: filepath.Dir(video), Season: 1, Episodes: []int{2}}); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveTitle(t.Context(), media.TV, 7, DeleteOptions{DeleteFiles: true}); err == nil || fileExists(video) {
		t.Fatalf("expected partial removal, got %v", err)
	}
	if _, count, err := a.missingRequest(t.Context(), show, false); err != nil || count != 0 {
		t.Fatalf("missing search after partial removal: count=%d err=%v", count, err)
	}
}
