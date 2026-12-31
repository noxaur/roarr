package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/seerr"
	"github.com/noxaur/roarr/internal/transcode"
	"github.com/noxaur/roarr/internal/verify"
)

// fakeQBit serves one torrent whose file progress the test controls.
type fakeQBit struct {
	mu       sync.Mutex
	torrent  qbit.Torrent
	files    []qbit.File
	prio     map[string]string // file ids -> priority
	sequenal bool
}

func (f *fakeQBit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = r.ParseForm()
	switch r.URL.Path {
	case "/api/v2/app/webapiVersion":
		w.Write([]byte("2.11.0"))
	case "/api/v2/auth/login":
		_, _ = w.Write([]byte("Ok."))
	case "/api/v2/torrents/info":
		_ = json.NewEncoder(w).Encode([]qbit.Torrent{f.torrent})
	case "/api/v2/torrents/files":
		_ = json.NewEncoder(w).Encode(f.files)
	case "/api/v2/torrents/filePrio":
		f.prio[r.Form.Get("id")] = r.Form.Get("priority")
	case "/api/v2/torrents/toggleSequentialDownload":
		f.sequenal = !f.sequenal
	}
}

func TestNativeGrabPersistsMonitoring(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	qb := httptest.NewServer(&swarmQBit{torrents: map[string]qbit.Torrent{}})
	defer qb.Close()
	a.clients.QBit = qbit.New(qb.URL, "", "")

	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Folder: "Show (UK)", Added: "2020-01-05",
		Poster: "/show.jpg", MetaAt: "2025-02-01T00:00:00Z", UpgradeAt: "2025-02-02T00:00:00Z",
		Unmonitored: true, Monitor: []int{10001}, Ignore: []int{10002, 10003},
		Episodes: []importer.Episode{
			{Season: 1, Number: 1, Title: "One"},
			{Season: 1, Number: 2, Title: "Two"},
			{Season: 1, Number: 3, Title: "Three"},
		}}
	movie := importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 9, Folder: "Film.2001", Added: "2021-01-01", Unmonitored: true}
	for _, title := range []importer.Title{show, movie} {
		if err := a.Native.Store().PutTitle(title); err != nil {
			t.Fatal(err)
		}
	}
	file := importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1},
		Path: filepath.Join(a.Native.Importer().TitleFolder(show), "Season 01", "Show - S01E01.mkv")}
	writeLib(t, file.Path)
	if err := a.Native.Store().Put(file); err != nil {
		t.Fatal(err)
	}
	for _, g := range []GrabRequest{
		{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{10002}, Release: Release{Title: "Show.S01E02.1080p", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}},
		{Kind: media.Movie, MovieID: 9, Release: Release{Title: "Film.2001.1080p", MagnetURL: "magnet:?xt=urn:btih:" + deadHash}},
	} {
		if res, err := a.Grab(t.Context(), g); err != nil || !res.OK {
			t.Fatalf("grab %s: %+v, %v", g.Kind, res, err)
		}
		if g.Kind == media.TV {
			show.Unmonitored, show.Monitor, show.Ignore = false, []int{10001, 10002}, []int{10003}
		} else {
			movie.Unmonitored = false
		}
		store, err := importer.OpenStore(filepath.Join(a.DataDir, "library.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := store.Titles(), []importer.Title{movie, show}; !reflect.DeepEqual(got, want) {
			t.Fatalf("after %s grab: got %+v, want %+v", g.Kind, got, want)
		}
		if got := store.Files(""); !reflect.DeepEqual(got, []importer.FileRecord{file}) {
			t.Fatalf("after %s grab: changed file records %+v", g.Kind, got)
		}
	}
}

func TestNativeImportsSeasonPackEpisodeByEpisode(t *testing.T) {
	dir := t.TempDir()
	dl := filepath.Join(dir, "downloads") // what roarr sees; qBittorrent calls it /downloads
	pack := "The.Show.S01.1080p.WEB-DL-GRP"
	for name, body := range map[string]string{
		"The.Show.S01E01.1080p.WEB-DL-GRP.mkv":    "ep1",
		"The.Show.S01E01.1080p.WEB-DL-GRP.en.srt": "sub1",
		"The.Show.S01E02.1080p.WEB-DL-GRP.mkv":    "ep2",
		"The.Show.S01E02.1080p.WEB-DL-GRP.en.srt": "sub2",
		"Sample/sample.mkv":                       "s",
	} {
		p := filepath.Join(dl, pack, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fq := &fakeQBit{prio: map[string]string{},
		torrent: qbit.Torrent{Hash: "abc", Name: pack, Category: "roarr", AddedOn: time.Now().Unix(), State: "downloading", Progress: 0.5, SavePath: "/downloads/"},
		files: []qbit.File{
			{Index: 0, Name: pack + "/The.Show.S01E01.1080p.WEB-DL-GRP.mkv", Size: 3, Progress: 1, Priority: 1},
			{Index: 1, Name: pack + "/The.Show.S01E01.1080p.WEB-DL-GRP.en.srt", Size: 4, Progress: 1, Priority: 1},
			{Index: 2, Name: pack + "/The.Show.S01E02.1080p.WEB-DL-GRP.mkv", Size: 3, Progress: 0.2, Priority: 1},
			{Index: 3, Name: pack + "/Sample/sample.mkv", Size: 1, Progress: 0, Priority: 1},
			{Index: 4, Name: pack + "/The.Show.S01E02.1080p.WEB-DL-GRP.en.srt", Size: 4, Progress: 0, Priority: 1},
		}}
	a := nativeTestApp(t, dir, fq)
	if a.Backend().Name() != "native" {
		t.Fatal("IMPORT_MODE=native did not select the native backend")
	}
	var events []importer.Event
	a.Hooks.AfterImport(func(_ context.Context, e importer.Event) { events = append(events, e) })

	title := importer.Title{Kind: media.TV, Title: "The Show", Year: 2021, TmdbID: 7, Episodes: []importer.Episode{{Season: 1, Number: 1}, {Season: 1, Number: 2}}}
	if err := a.Native.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	a.Native.Track(NativeJob{Hash: "ABC", SeedCategory: "roarr", Release: pack, Kind: media.TV, TitleKey: title.Key(), TitleName: title.Title, Watch: true, Wanted: [][2]int{{1, 1}, {1, 2}}})

	ctx := context.Background()
	a.Native.tick(ctx)
	season := filepath.Join(dir, "tv", "The Show (2021)", "Season 01")
	if b, err := os.ReadFile(filepath.Join(season, "The Show - S01E01.mkv")); err != nil || string(b) != "ep1" {
		t.Fatalf("episode 1 not imported: %v", err)
	}
	if _, err := os.Stat(filepath.Join(season, "The Show - S01E01.en.srt")); err != nil {
		t.Fatalf("subtitle not imported: %v", err)
	}
	if _, err := os.Stat(filepath.Join(season, "The Show - S01E02.mkv")); err == nil {
		t.Fatal("episode 2 imported before it finished")
	}
	fq.mu.Lock()
	if fq.prio["3"] != "0" {
		t.Errorf("sample not skipped: priorities %v", fq.prio)
	}
	if !fq.sequenal {
		t.Error("watch-first pack not set to sequential")
	}
	// Episode 2's video finishes before its subtitle.
	fq.files[2].Progress = 1
	fq.files[4].Progress = 0.5
	fq.mu.Unlock()

	a.Native.tick(ctx)
	if _, err := os.Stat(filepath.Join(season, "The Show - S01E02.mkv")); err != nil {
		t.Fatalf("episode 2 not imported: %v", err)
	}
	if _, err := os.Stat(filepath.Join(season, "The Show - S01E02.en.srt")); err == nil {
		t.Fatal("unfinished subtitle imported")
	}
	a.Native = newNative(a, a.DataDir)
	if j := a.Native.Jobs()[0]; j.State != "importing" || !j.Files[1].Imported || !j.Files[1].waitingForSubs() || j.SeedAddedOn != 0 {
		t.Fatalf("lost the import or its pending subtitle on restart: %+v", j)
	}

	fq.mu.Lock()
	fq.files[4].Progress = 1
	fq.torrent.Progress, fq.torrent.State = 1, "uploading"
	fq.mu.Unlock()
	a.Native.tick(ctx)
	if b, err := os.ReadFile(filepath.Join(season, "The Show - S01E02.en.srt")); err != nil || string(b) != "sub2" {
		t.Fatalf("late subtitle not imported: %v", err)
	}
	jobs := a.Native.Jobs()
	if len(jobs) != 1 || jobs[0].State != "done" {
		t.Fatalf("job %+v", jobs)
	}
	if len(events) != 2 || !strings.HasSuffix(events[1].Path, "S01E02.mkv") || events[1].Hash != "abc" {
		t.Fatalf("hook events %+v", events)
	}
	// Restart: jobs and the library store come back from /config.
	n2 := newNative(a, filepath.Join(dir, "config"))
	if got := n2.Jobs(); len(got) != 1 || got[0].State != "done" || got[0].SeedAddedOn != fq.torrent.AddedOn || len(got[0].Files[1].SubsPlaced) != 1 || !n2.Store().HasEpisode(title.Key(), 1, 2) {
		t.Fatal("state not persisted")
	}
	// Synthetic show pages count natively imported episodes as on disk.
	d := &SeriesDetail{LibraryItem: LibraryItem{TmdbID: 7}, Seasons: []SeasonDetail{{Number: 1, Episodes: []EpisodeDetail{{Season: 1, Number: 1}, {Season: 1, Number: 3}}}}}
	a.Native.markOnDisk(d)
	if !d.Seasons[0].Episodes[0].HasFile || d.Seasons[0].Episodes[1].HasFile {
		t.Fatalf("markOnDisk %+v", d.Seasons[0].Episodes)
	}
}

func TestNativePackWithAndWithoutAssignments(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	n := a.Native
	title := importer.Title{Kind: media.TV, Title: "The Show", TmdbID: 7, Folder: "My Show"}
	show := n.Importer().TitleFolder(title)
	s1 := filepath.Join(show, "Season 1")
	recorded := filepath.Join(s1, "Show.S01E01.mkv")
	writeLib(t, recorded)
	writeLib(t, filepath.Join(s1, "Show.S01E03.mkv"))
	writeLib(t, filepath.Join(s1, "Show.S01E05E06.mkv"))
	writeLib(t, filepath.Join(s1, "Show.S02E01.mkv")) // wrong folder
	writeLib(t, filepath.Join(show, "Specials", "Show.S00E01.mkv"))
	other := filepath.Join(dir, "old", "renamed.mkv")
	writeLib(t, other)
	if err := n.Store().Put(
		importer.FileRecord{Path: recorded, TitleKey: title.Key(), Season: 1, Episodes: []int{2}},
		importer.FileRecord{Path: filepath.Join(s1, "missing.mkv"), TitleKey: title.Key(), Season: 1, Episodes: []int{4}},
		importer.FileRecord{Path: other, TitleKey: title.Key(), Season: 2, Episodes: []int{2, 3}},
	); err != nil {
		t.Fatal(err)
	}
	j := &NativeJob{Kind: media.TV}
	src := []importer.SourceFile{
		{Rel: "Show.S00E01.mkv", Size: 10},
		{Rel: "Show.S01E01E02.mkv", Size: 20}, // E01 is only in the name, the record covers E02
		{Rel: "Show.S01E03E04.mkv", Size: 30}, // only E03 exists
		{Rel: "Show.S01E05E06.mkv", Size: 40}, // both exist
		{Rel: "Show.S02E01.mkv", Size: 50},
		{Rel: "Show.S02E02E03.mkv", Size: 60},
		{Rel: "Show.S02E01.mp4", Size: 1},
		{Rel: "Show.S02E01.en.srt", Size: 2},
	}
	index := map[string]int{}
	for i, f := range src {
		index[f.Rel] = i
	}
	files, skips := n.placements(j, title, src, index)
	want := []bool{true, false, false, true, false, true}
	if len(files) != len(want) || len(skips) != 1 || !strings.HasPrefix(skips[0], "Show.S02E01.mp4: ") {
		t.Fatalf("files %+v, skips %v", files, skips)
	}
	for i, f := range files {
		if f.Index != i || f.Size != src[i].Size || f.Skipped != want[i] || (f.Note == "already in the library") != want[i] {
			t.Errorf("%s: got %+v, want skipped %t", src[i].Rel, f, want[i])
		}
	}
	if subs := files[4].SubIndexes; len(subs) != 1 || subs[0] != 7 {
		t.Errorf("subtitle indexes %v", subs)
	}

	// E06 is an explicit replacement. Its file is indivisible, even
	// though E05 was not selected. Missing files elsewhere stay off.
	j.Wanted = [][2]int{{1, 6}}
	files, _ = n.placements(j, title, src, index)
	for _, f := range files {
		if f.Skipped != (f.Index != 3) {
			t.Errorf("assigned E06, got %+v", f)
		}
	}
}

func TestNativePackChecksAgainAtImport(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	n := a.Native
	title := importer.Title{Kind: media.TV, Title: "The Show", TmdbID: 7}
	j := &NativeJob{Kind: media.TV}
	src := []importer.SourceFile{{Rel: "Show.S01E01.mkv", Path: filepath.Join(dir, "download.mkv")}}
	writeLib(t, src[0].Path)
	files, _ := n.placements(j, title, src, nil)
	if len(files) != 1 || files[0].Skipped || files[0].Index != -1 {
		t.Fatalf("initial plan %+v", files)
	}
	im := n.Importer()
	writeLib(t, filepath.Join(im.TitleFolder(title), "Season 01", "Show.S01E01.mkv"))
	res, err := im.Import(context.Background(), importer.Request{Title: title, Placement: files[0].Placement})
	if err != nil || !res.Skipped {
		t.Fatalf("import after another copy arrived: %+v, %v", res, err)
	}
	if files, _ := n.placements(j, title, src, nil); len(files) != 1 || !files[0].Skipped {
		t.Fatalf("new plan %+v", files)
	}
}

func TestNativePackKeepsStandaloneUpgradeWhenLargerPairOverlaps(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	writeLib(t, filepath.Join(a.Native.Importer().TitleFolder(show), "Season 01", "Show.S01E02.mkv"))
	src := []importer.SourceFile{
		{Rel: "Show.S01E02-E03.mkv", Size: 100},
		{Rel: "Show.S01E03.mkv", Size: 50},
		{Rel: "Show.S01E03.en.srt", Size: 1},
	}
	job := &NativeJob{Kind: media.TV, Wanted: [][2]int{{1, 3}}}
	files, _ := a.Native.placements(job, show, src, nil)
	if len(files) != 2 || files[1].Skipped || files[1].Placement.Video.Rel != src[1].Rel || len(files[1].Placement.Subtitles) != 1 {
		t.Fatalf("lost standalone E03: %+v", files)
	}
	job.Wanted = append(job.Wanted, [2]int{1, 2})
	files, _ = a.Native.placements(job, show, src, nil)
	if len(files) != 1 || files[0].Skipped || files[0].Placement.Video.Rel != src[0].Rel {
		t.Fatalf("both requested, expected the larger pair: %+v", files)
	}
}

func TestNativeReplacementKeepsUnrequestedEpisodeAfterRestart(t *testing.T) {
	dir := t.TempDir()
	fq := &fakeQBit{prio: map[string]string{},
		torrent: qbit.Torrent{Hash: goodHash, State: "downloading", Progress: .6, SavePath: "/downloads"},
		files: []qbit.File{
			{Index: 0, Name: "Show.S01E01.mkv", Size: 5, Progress: 1},
			{Index: 1, Name: "Show.S01E02-E03.mkv", Size: 5, Progress: .2},
		}}
	a := nativeTestApp(t, dir, fq)
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Episodes: []importer.Episode{
		{Season: 1, Number: 1}, {Season: 1, Number: 2}, {Season: 1, Number: 3},
	}}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	a.Verify = newVerification(a, a.DataDir)
	a.Verify.tools, a.Verify.runner = verify.Tools{FFprobe: "test"}, silentVideo
	a.Hooks.BeforeImport(a.Verify.beforeImport)
	src := func(name, body string) importer.SourceFile {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return importer.SourceFile{Rel: name, Path: path}
	}
	old := importer.Placement{Season: 1, Episodes: []int{2}, Video: src("Show.S01E02.mkv", "original"),
		Subtitles: []importer.SubtitleRef{{File: src("Show.S01E02.en.srt", "captions"), Info: importer.SubtitleInfo{Lang: "en"}}}}
	res, err := a.Native.Importer().Import(t.Context(), importer.Request{Title: show, Placement: old, Hash: deadHash, Release: "Show.S01E02.720p.HDTV"})
	if err != nil || len(res.Subtitles) != 1 {
		t.Fatalf("original import: %+v, %v", res, err)
	}
	for _, path := range []string{old.Video.Path, old.Subtitles[0].File.Path} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	original, err := os.Stat(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	record, ok := a.Native.Store().Record(res.Path)
	if !ok || record.Hash != deadHash || !reflect.DeepEqual(record.Subtitles, res.Subtitles) {
		t.Fatalf("original ownership: %+v", record)
	}
	for _, f := range fq.files {
		writeLib(t, filepath.Join(dir, "downloads", f.Name))
	}
	if err := a.Native.Track(NativeJob{Hash: goodHash, Kind: media.TV, TitleKey: show.Key(),
		Release: "Show.S01.1080p.WEB-DL", Wanted: [][2]int{{1, 1}, {1, 3}}}); err != nil {
		t.Fatal(err)
	}
	a.Native.tick(t.Context())
	a = nativeTestApp(t, dir, fq)
	fq.mu.Lock()
	fq.files[1].Progress, fq.torrent.Progress = 1, 1
	fq.mu.Unlock()
	a.Native.tick(t.Context())
	a = nativeTestApp(t, dir, fq)

	if files := a.Native.Jobs()[0].Files; len(files) != 2 || !files[0].Imported || !files[1].Skipped || !strings.Contains(files[1].Note, "S01E02") {
		t.Errorf("expected to skip the file overlapping E02: %+v", files)
	}
	store := a.Native.Store()
	if got, ok := store.Record(res.Path); !ok || !reflect.DeepEqual(got, record) {
		t.Errorf("original ownership changed: %+v", got)
	}
	if now, err := os.Stat(res.Path); err != nil || !os.SameFile(original, now) {
		t.Errorf("original video displaced: %v", err)
	}
	for path, want := range map[string]string{res.Path: "original", res.Subtitles[0]: "captions"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s: got %q, %v", path, got, err)
		}
	}
	d, err := a.Series(t.Context(), NativeID(show), true)
	if err != nil {
		t.Fatal(err)
	}
	if f := episode(d, 1, 2).File; f == nil || f.DownloadID != deadHash {
		t.Fatalf("lost E02's warning association: %+v", f)
	}
	if r, ok := newVerification(a, a.DataDir).Record(deadHash); !ok || r.Verdict == nil || r.Verdict.Level != verify.Warn {
		t.Errorf("lost warning: %+v", r)
	}
	if f := episode(d, 1, 1).File; f == nil || f.DownloadID != goodHash || episode(d, 1, 3).HasFile || store.FileCount() != 2 {
		t.Errorf("expected only the separate E01 and original E02: %+v", store.Files(show.Key()))
	}
}

func TestNativeConcurrentSavesKeepEveryJob(t *testing.T) {
	dir := t.TempDir()
	a := &App{}
	n := newNative(a, dir)
	trackConcurrently(t, func(hash string) { n.Track(NativeJob{Hash: hash, Kind: media.Movie}) })
	if got := len(newNative(a, dir).Jobs()); got != 2 {
		t.Fatalf("native.json holds %d jobs, want 2", got)
	}
}

func TestSeerrEpisodesAllOrNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/season/1") {
			http.Error(w, "nope", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"episodes":[{"episodeNumber":1,"seasonNumber":2},{"episodeNumber":2,"seasonNumber":2}]}`))
	}))
	defer srv.Close()
	eps, err := seerrEpisodes(context.Background(), seerr.New(srv.URL, "k"), 7, []int{1, 2})
	if err == nil || eps != nil {
		t.Fatalf("a failed season must fail the lookup: %v %v", eps, err)
	}
	eps, err = seerrEpisodes(context.Background(), seerr.New(srv.URL, "k"), 7, []int{2})
	if err != nil || len(eps) != 2 {
		t.Fatalf("complete lookup: %v %v", eps, err)
	}
}

// probeRunner stands in for ffprobe: every file probes as this JSON.
type probeRunner string

func (p probeRunner) Output(context.Context, string, ...string) ([]byte, error) {
	return []byte(p), nil
}

// nativeMovieApp is a native app whose one movie torrent has finished, with
// the hooks roarr registers at startup. It returns the movie's library path.
func nativeMovieApp(t *testing.T, probe string) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	dl := filepath.Join(dir, "downloads")
	rel := "The.Movie.2021.1080p.WEB-DL-GRP"
	if err := os.MkdirAll(filepath.Join(dl, rel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dl, rel, rel+".mkv"), []byte("movie"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := nativeTestApp(t, dir, &fakeQBit{prio: map[string]string{},
		torrent: qbit.Torrent{Hash: "abc", Name: rel, State: "uploading", Progress: 1, SavePath: "/downloads"},
		files:   []qbit.File{{Index: 0, Name: rel + "/" + rel + ".mkv", Size: 5, Progress: 1, Priority: 1}}})
	if _, err := a.Settings.Update(func(s *config.Settings) {
		s.Transcode.Enabled = true
	}); err != nil {
		t.Fatal(err)
	}
	a.Verify = newVerification(a, a.DataDir)
	a.Verify.tools, a.Verify.runner = verify.Tools{FFprobe: "ffprobe"}, probeRunner(probe)
	a.Transcode = transcode.New(nil, a.Verify.tools, a.DataDir)
	a.Transcode.SetOptions(transcodeOptions(a.Settings.Get()))
	a.importHooks()

	title := importer.Title{Kind: media.Movie, Title: "The Movie", Year: 2021, TmdbID: 9}
	if err := a.Native.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	a.Native.Track(NativeJob{Hash: "abc", Release: rel, Kind: media.Movie, TitleKey: title.Key(), TitleName: title.Title})
	return a, filepath.Join(dir, "movies", "The Movie (2021)", "The Movie (2021).mkv")
}

func TestNativeImportHoldsBackAFake(t *testing.T) {
	a, dest := nativeMovieApp(t, `{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac"}],"format":{"format_name":"matroska,webm","duration":"6000"}}`)
	a.Native.tick(t.Context())
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a file that failed verification was imported")
	}
	if r, ok := a.Verify.Record("abc"); !ok || !r.Failed() || r.Source != "roarr" {
		t.Fatalf("verify record %+v", r)
	}
	if got := len(a.Transcode.Status().Jobs); got != 0 {
		t.Fatalf("%d file(s) queued for conversion, want none", got)
	}
	act := a.Native.activity()
	if len(act) != 1 || act[0].Status != "replacing" || !strings.Contains(strings.Join(act[0].Messages, "\n"), "failed verification: ") {
		t.Fatalf("activity does not say why: %+v", act)
	}
	// Accepting the download lets the importer through.
	if _, err := a.Verify.Dismiss("abc"); err != nil {
		t.Fatal(err)
	}
	if err := a.Verify.beforeImport(context.Background(), importer.Candidate{Hash: "ABC"}); err != nil {
		t.Fatalf("dismissed verdict still blocks: %v", err)
	}
}

func TestNativeWarningAfterImport(t *testing.T) {
	a, _ := nativeMovieApp(t, string(silentVideo))
	a.Native.tick(t.Context())
	d, err := a.Movie(t.Context(), 9)
	if err != nil || d.File == nil || len(a.Native.activity()) != 0 {
		t.Fatalf("expected a completed import: %+v, %v", d, err)
	}
	r, ok := a.Verify.Record(d.File.DownloadID)
	if !ok || r.Verdict == nil || r.Verdict.Level != verify.Warn || r.TmdbID != d.TmdbID {
		t.Fatalf("movie file %+v lost its warning: %+v", d.File, r)
	}
}

func TestNativeImportIsQueuedForTranscode(t *testing.T) {
	// No ffmpeg: the picture check is skipped, and so is the verdict.
	a, dest := nativeMovieApp(t, `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2}],"format":{"format_name":"matroska,webm","duration":"6000"}}`)
	a.Native.tick(context.Background())
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("not imported: %v (%+v)", err, a.Native.Jobs()[0].Files)
	}
	if r, _ := a.Verify.Record("abc"); r.Verdict == nil || r.Verdict.Level != verify.Skip {
		t.Fatalf("verdict %+v, want a skip", r.Verdict)
	}
	jobs := a.Transcode.Status().Jobs
	if len(jobs) != 1 || jobs[0].Path != dest || jobs[0].Kind != media.Movie || jobs[0].Title != "The Movie" {
		t.Fatalf("transcode queue %+v, want the library file", jobs)
	}
	if got := a.TitleTranscodes(media.Movie, 9).Jobs; len(got) != 1 || got[0].Path != dest || got[0].TitleID != 9 {
		t.Fatalf("native title missing its conversion: %+v", got)
	}
	if got := a.TitleTranscodes(media.Movie, 10).Jobs; len(got) != 0 {
		t.Fatalf("another title received this conversion: %+v", got)
	}
	if id := a.Transcode.Status().Jobs[0].TitleID; id != 0 {
		t.Errorf("native conversion acquired a Radarr rescan ID: %d", id)
	}
	if err := a.Native.store.Forget(dest); err != nil {
		t.Fatal(err)
	}
	if got := a.TitleTranscodes(media.Movie, 9).Jobs; len(got) != 0 {
		t.Fatalf("removed file still converts on title page: %+v", got)
	}
}

func TestNativeVerifyKnowsTheRuntime(t *testing.T) {
	// A 15 minute short is a fake only if its runtime is unknown.
	a, dest := nativeMovieApp(t, `{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"index":1,"codec_type":"audio","codec_name":"aac","channels":2}],"format":{"format_name":"matroska,webm","duration":"900"}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/movie/9" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"id":9,"title":"The Movie","runtime":15}`))
	}))
	t.Cleanup(srv.Close)
	a.clients.Seerr = seerr.New(srv.URL, "k")
	a.Native.tick(context.Background())
	if _, err := os.Stat(dest); err != nil {
		r, _ := a.Verify.Record("abc")
		t.Fatalf("not imported: %v, verdict %+v", err, r.Verdict)
	}
}

func TestNativeFileListErrorIsNotADeadRelease(t *testing.T) {
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]qbit.Torrent{{Hash: "abc", State: "downloading", Progress: 0.5}})
		default:
			http.Error(w, "busy", 500)
		}
	}))
	defer qb.Close()
	a := &App{details: map[string]cachedDetail{}}
	a.clients = &Clients{QBit: qbit.New(qb.URL, "", "")}
	dir := t.TempDir()
	n := newNative(a, dir)
	n.started = time.Now().Add(-2 * time.Hour)
	n.Track(NativeJob{Hash: "abc", Kind: media.Movie})
	n.jobs["abc"].Created = time.Now().Add(-time.Hour)
	n.tick(t.Context())
	if j := newNative(a, dir).Jobs()[0]; j.State == "failed" || j.Bad || !j.Seen || j.Progress != 0.5 || !strings.Contains(j.Message, "busy") {
		t.Fatalf("unexpected job after file-list error and restart: %+v", j)
	}
}

func TestNativeStepLeavesAReplacedJobAlone(t *testing.T) {
	var n *Native
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Replace finishes while the step waits for qBittorrent, and its
		// torrent is gone.
		n.mu.Lock()
		n.jobs["abc"].State, n.jobs["abc"].Replacement = "replaced", "Blocklisted and replaced by X"
		n.mu.Unlock()
		_, _ = w.Write([]byte("[]"))
	}))
	defer qb.Close()
	a := &App{details: map[string]cachedDetail{}}
	a.clients = &Clients{QBit: qbit.New(qb.URL, "", "")}
	n = newNative(a, t.TempDir())
	n.Track(NativeJob{Hash: "abc", Kind: media.Movie})
	n.jobs["abc"].Seen = true
	if n.step(context.Background(), a.clients, n.jobs["abc"]) {
		t.Fatal("step requested a save for a retired job")
	}
	if j := n.Jobs()[0]; j.State != "replaced" {
		t.Fatalf("the step overwrote a replaced job: state %q, message %q", j.State, j.Message)
	}
}

func TestNativeFailedJobDropsItsUnpackFolder(t *testing.T) {
	dir := t.TempDir()
	scratch := filepath.Join(dir, ".roarr-unpacked-abc")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("[]")) }))
	defer qb.Close()
	a := &App{details: map[string]cachedDetail{}}
	a.clients = &Clients{QBit: qbit.New(qb.URL, "", "")}
	n := newNative(a, filepath.Join(dir, "config"))
	n.Track(NativeJob{Hash: "abc", Kind: media.Movie})
	n.jobs["abc"].State, n.jobs["abc"].UnpackDirs = "failed", []string{scratch}
	n.tick(context.Background())
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(scratch); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("a failed job kept its unpack folder")
}

// pruningRunner probes like probeRunner, but the verification record is
// pruned while the probe runs.
type pruningRunner struct {
	probe probeRunner
	v     *Verification
}

func (p pruningRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	p.v.mu.Lock()
	delete(p.v.recs, "abc")
	p.v.mu.Unlock()
	return p.probe.Output(ctx, name, args...)
}

func TestImportGateNeedsAVerificationRecord(t *testing.T) {
	fake := `{"streams":[{"index":0,"codec_type":"audio","codec_name":"aac"}],"format":{"format_name":"matroska,webm","duration":"6000"}}`
	a, _ := nativeMovieApp(t, fake)
	a.Verify.runner = pruningRunner{probe: probeRunner(fake), v: a.Verify}
	video := filepath.Join(t.TempDir(), "The.Movie.2021.1080p.WEB-DL-GRP.mkv")
	if err := os.WriteFile(video, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := a.Verify.beforeImport(context.Background(), importer.Candidate{Hash: "abc", Source: video, Release: "The.Movie.2021.1080p.WEB-DL-GRP", Title: importer.Title{Kind: media.Movie}})
	if !errors.Is(err, importer.ErrRetryLater) {
		t.Fatalf("a file with no verification record was let through: %v", err)
	}
}

func TestNativeSkipsRetiredKinds(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"library.json":   `{"titles":{"retired:id:1":{"kind":"retired"},"tv:tvdb:2":{"kind":"tv"}},"files":{"a":{"titleKey":"retired:id:1"},"b":{"titleKey":"tv:tvdb:2"},"c":{"titleKey":"retired:id:3"}}}`,
		"native.json":    `[{"hash":"a","kind":"retired"},{"hash":"b","kind":"tv"}]`,
		"blocklist.json": `[{"id":"a","kind":"retired"},{"id":"b","kind":"tv"}]`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	n := newNative(&App{}, dir)
	if titles := n.store.Titles(); len(titles) != 1 || titles[0].Kind != media.TV {
		t.Fatalf("titles: %+v", titles)
	}
	if files := n.store.Files(""); len(files) != 1 || files[0].TitleKey != "tv:tvdb:2" {
		t.Fatalf("files: %+v", files)
	}
	if jobs := n.Jobs(); len(jobs) != 1 || jobs[0].Hash != "b" {
		t.Fatalf("jobs: %+v", jobs)
	}
	if blocked := n.blocklist.List(); len(blocked) != 1 || blocked[0].ID != "b" {
		t.Fatalf("blocked: %+v", blocked)
	}
}

func TestNativeTickSavesOnlyChanges(t *testing.T) {
	fq := &fakeQBit{
		torrent: qbit.Torrent{Hash: "abc", State: "stalledDL", Progress: 0.2},
		files:   []qbit.File{{Name: "Film.mkv", Index: 0, Progress: 0.2, Priority: qbit.PrioNormal}},
	}
	qb := httptest.NewServer(fq)
	defer qb.Close()
	a := &App{clients: &Clients{QBit: qbit.New(qb.URL, "", "")}}
	dir := t.TempDir()
	n := newNative(a, dir)
	n.Track(NativeJob{Hash: "abc", Kind: media.Movie, AddedPaused: true, Planned: true, Files: []NativeFile{{Index: 0}}})
	orig := writeJobs
	defer func() { writeJobs = orig }()
	writes := 0
	fail := false
	writeJobs = func(name string, b []byte, perm os.FileMode) error {
		writes++
		if fail {
			return os.ErrPermission
		}
		return orig(name, b, perm)
	}
	poll := func(want int) NativeJob {
		t.Helper()
		writes = 0
		n.tick(t.Context())
		if writes != want {
			t.Fatalf("got %d writes, want %d", writes, want)
		}
		return newNative(a, dir).Jobs()[0]
	}
	if j := poll(1); !j.Resumed || j.ProgressAt.IsZero() || j.State != "downloading" {
		t.Fatalf("first poll: %+v", j)
	}
	poll(0)
	fq.mu.Lock()
	fq.files[0].Priority = qbit.PrioMax
	fq.mu.Unlock()
	if j := poll(1); j.Files[0].Priority != qbit.PrioMax {
		t.Fatal("lost a priority change")
	}
	fq.mu.Lock()
	fq.files[0].Progress = 0.3
	fq.mu.Unlock()
	if j := poll(1); j.Files[0].Progress != 0.3 {
		t.Fatal("lost file progress")
	}
	fq.mu.Lock()
	fq.torrent.Progress = 0.3
	fq.mu.Unlock()
	fail = true
	if j := poll(1); j.Progress != 0.2 {
		t.Fatal("failed write lost the last good snapshot")
	}
	fail = false
	if j := poll(1); j.Progress != 0.3 {
		t.Fatal("did not retry saving torrent progress on an unchanged poll")
	}
	poll(0)
	n = newNative(a, dir)
	poll(0)
	qb.Close()
	if j := poll(1); j.Message == "" || j.State != "downloading" {
		t.Fatalf("dropped connection: %+v", j)
	}
	poll(0)
	n = newNative(a, dir)
	recovered := httptest.NewServer(fq)
	defer recovered.Close()
	a.clients = &Clients{QBit: qbit.New(recovered.URL, "", "")}
	if j := poll(1); j.Message != "" || j.Progress != 0.3 {
		t.Fatalf("stale error after recovery: %+v", j)
	}
	poll(0)
}

func TestNativeRetriesPruningAfterFailedSave(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	n := a.Native
	n.Track(NativeJob{Hash: "abc", Kind: media.Movie})
	j := n.jobs["abc"]
	j.Created, j.State = time.Now().Add(-8*24*time.Hour), "done"
	n.save()
	// The atomic write cannot create its temporary file.
	if err := os.Mkdir(n.path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	n.tick(t.Context())
	if len(n.Jobs()) != 0 || len(newNative(a, a.DataDir).Jobs()) != 1 {
		t.Fatal("expected a pruned job in the last good snapshot only")
	}
	if err := os.Remove(n.path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	a.clients = &Clients{}
	n.tick(t.Context())
	if len(newNative(a, a.DataDir).Jobs()) != 0 {
		t.Fatal("pruned job came back after restart")
	}
}

func TestNativeSavesNestedChangeDuringPoll(t *testing.T) {
	dir := t.TempDir()
	a := &App{}
	n := newNative(a, dir)
	n.Track(NativeJob{Hash: "abc", Kind: media.Movie, Files: []NativeFile{{SubIndexes: []int{1}}}})
	j := n.jobs["abc"]
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The only change during the poll is an edit to a slice element.
		n.set(j, func() { j.Files[0].SubIndexes[0] = 2 })
		_, _ = w.Write([]byte("[]"))
	}))
	defer qb.Close()
	a.clients = &Clients{QBit: qbit.New(qb.URL, "", "")}
	n.tick(t.Context())
	if got := newNative(a, dir).Jobs()[0].Files[0].SubIndexes[0]; got != 2 {
		t.Fatalf("subtitle index after restart = %d, want 2", got)
	}
}

func TestNativeRetryKeepsImportPlan(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	title := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 6, Episodes: []importer.Episode{{Season: 1, Number: 1}}}
	if err := a.Native.Store().PutTitle(title); err != nil {
		t.Fatal(err)
	}
	const video = "Show.S01E01.mkv"
	writeLib(t, filepath.Join(dir, video))
	qb := httptest.NewServer(&fakeQBit{
		torrent: qbit.Torrent{Hash: "abc", State: "downloading", SavePath: dir, Progress: 0.9},
		files:   []qbit.File{{Name: video, Progress: 1, Size: 5}, {Index: 1, Name: "Show.S01E01.en.srt", Size: 1}},
		prio:    map[string]string{},
	})
	defer qb.Close()
	a.clients = &Clients{QBit: qbit.New(qb.URL, "", "")}
	a.Native.Track(NativeJob{Hash: "abc", Kind: media.TV, TitleKey: title.Key(), Release: "Show.S01E01"})
	calls := 0
	a.Hooks.BeforeImport(func(_ context.Context, c importer.Candidate) error {
		calls++
		if calls == 2 {
			c.Episodes[0] = 9
			c.Subtitles[0].Info.Lang = "de"
		}
		return importer.ErrRetryLater
	})
	a.Native.tick(t.Context())
	a.Native.tick(t.Context())
	if calls != 2 {
		t.Fatalf("import hook ran %d times, want 2", calls)
	}
	for _, n := range []*Native{a.Native, newNative(a, a.DataDir)} {
		p := n.Jobs()[0].Files[0].Placement
		if p.Episodes[0] != 1 || p.Subtitles[0].Info.Lang != "en" {
			t.Fatalf("retry changed the import plan: %+v", p)
		}
	}
}

func TestNativeRetriesPriorityBeforeStart(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	var calls []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v2/torrents/info":
			w.Write([]byte(`[{"hash":"abc","state":"pausedDL"}]`))
		case "/api/v2/torrents/files":
			w.Write([]byte(`[{"name":"Show.S01E01.mkv","index":0,"priority":1}]`))
		case "/api/v2/torrents/filePrio":
			calls = append(calls, "priority="+r.FormValue("priority"))
			if len(calls) == 1 {
				http.Error(w, "busy", 503)
			}
		case "/api/v2/torrents/start":
			calls = append(calls, "start")
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	defer srv.Close()
	a.clients.QBit = qbit.New(srv.URL, "", "")
	n := a.Native
	n.Track(NativeJob{Hash: "abc", Watch: true, Planned: true, AddedPaused: true, Files: []NativeFile{{Index: 0}}})
	n.tick(t.Context())
	if j := n.Jobs()[0]; j.Bad || j.Resumed || !strings.Contains(j.Message, "busy") {
		t.Fatalf("priority failure %+v", j)
	}
	n.tick(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(calls, []string{"priority=7", "priority=7", "start"}) || n.Jobs()[0].Message != "" {
		t.Fatalf("calls=%v job=%+v", calls, n.Jobs()[0])
	}
}

func TestNativeDeleteFailureKeepsDownload(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	a.Watch = newWatchFirst(a, t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/torrents/delete" {
			t.Errorf("unexpected %s", r.URL)
		}
		http.Error(w, "delete refused", 500)
	}))
	defer srv.Close()
	a.clients.QBit = qbit.New(srv.URL, "", "")
	a.Native.Track(NativeJob{Hash: deadHash, Kind: media.Movie, TitleKey: "movie:1"})
	if err := a.RemoveActivity(t.Context(), "roarr:"+deadHash, true); err == nil || !strings.Contains(err.Error(), "delete refused") {
		t.Fatalf("remove err=%v", err)
	}
	if _, err := a.Native.Replace(t.Context(), deadHash, "bad", true); err == nil || !strings.Contains(err.Error(), "delete refused") {
		t.Fatalf("replace err=%v", err)
	}
	if len(a.Native.Jobs()) != 1 {
		t.Fatal("lost tracked download")
	}
}

func TestNativeKeepsTVDBOnlyShowAcrossTakeoverAndGrab(t *testing.T) {
	a, _, dir := nativeLibraryApp(t)
	qb := httptest.NewServer(&swarmQBit{torrents: map[string]qbit.Torrent{}})
	defer qb.Close()
	a.clients.QBit = qbit.New(qb.URL, "", "")
	n := a.Native
	root := filepath.Join(dir, "tv")
	p := filepath.Join(root, "Show.UK", "Season 1", "Show.S01E01.mkv")
	writeLib(t, p)
	son := arr.NewSonarr(fakeArr(t, map[string]string{
		"/api/v3/episode":     `[{"seasonNumber":1,"episodeNumber":1,"episodeFileId":9},{"seasonNumber":1,"episodeNumber":2}]`,
		"/api/v3/episodefile": `[{"id":9,"relativePath":"Season 1/Show.S01E01.mkv"}]`,
	}), "k")
	sr := arr.Series{ID: 1, Title: "Show", TvdbID: 44, Path: "/tv/Show.UK", Monitored: true}
	adopt := func() {
		t.Helper()
		title, files, err := a.takeOverShow(t.Context(), son, sr, []string{"/tv"}, root, nil)
		if err != nil || len(files) != 1 {
			t.Fatalf("takeover: %+v, %v", files, err)
		}
		if err := n.Store().Adopt([]importer.Title{title}, files); err != nil {
			t.Fatal(err)
		}
	}
	adopt()
	show := importer.Title{Kind: media.TV, TvdbID: 44}
	if err := a.PatchSeries(t.Context(), NativeID(show), TitlePatch{Monitored: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	n.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 1}}})
	sr.TmdbID = 999
	adopt()
	if titles := n.Store().Titles(); len(titles) != 1 || !titles[0].Unmonitored {
		t.Fatalf("second takeover changed identity or monitoring: %+v", titles)
	}
	sr.TmdbID = 0 // Sonarr loses the mapping on the next pass.
	adopt()
	if id := a.nativeTitleID(media.TV, 0, 999); id != NativeID(show) {
		t.Errorf("forgot the TMDB id between takeovers: %d", id)
	}
	res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, TvdbID: sr.TvdbID, TmdbID: 999, EpisodeIDs: []int{10002},
		Release: Release{Title: "Show.S01E02.1080p", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}})
	if err != nil || !res.OK || res.SeriesID != NativeID(show) {
		t.Fatalf("grab: %+v, %v", res, err)
	}
	loaded := newNative(a, a.DataDir)
	titles := loaded.Store().Titles()
	if len(titles) != 1 || titles[0].Folder != "Show.UK" || !episodeMonitored(titles[0], 1, 2, "") || !loaded.Store().HasEpisode(show.Key(), 1, 1) {
		t.Fatalf("titles %+v, files %+v", titles, loaded.Store().Files(""))
	}
	if jobs := loaded.Jobs(); len(jobs) != 2 || jobs[0].TitleKey != show.Key() || jobs[1].TitleKey != show.Key() {
		t.Fatalf("jobs %+v", jobs)
	}
	detail := SeriesDetail{LibraryItem: LibraryItem{TvdbID: 44, TmdbID: 999}, Seasons: []SeasonDetail{{Number: 1, Episodes: []EpisodeDetail{{Season: 1, Number: 1}, {Season: 1, Number: 2}}}}}
	loaded.markOnDisk(&detail)
	if !episode(&detail, 1, 1).HasFile || !episode(&detail, 1, 2).Queued {
		t.Fatalf("lost the imported or queued episode: %+v", detail.Seasons)
	}
	a.Native = loaded
	if id := a.nativeTitleID(media.TV, 0, 999); id != NativeID(show) {
		t.Errorf("TMDB lookup after reload found show %d", id)
	}
	a.clients.Seerr = seerr.New(fakeArr(t, map[string]string{
		"/api/v1/tv/999":          `{"episodeRunTime":[1],"seasons":[{"seasonNumber":1}]}`,
		"/api/v1/tv/999/season/1": `{"episodes":[{"episodeNumber":1},{"episodeNumber":2},{"episodeNumber":3,"name":"New episode"}]}`,
	}), "k")
	fresh, err := a.Series(t.Context(), NativeID(show), true)
	if err != nil || fresh.TmdbID != 999 || episode(fresh, 1, 3).Title != "New episode" || !episode(fresh, 1, 1).HasFile || !episode(fresh, 1, 2).Queued {
		t.Fatalf("refresh after reload: %+v, %v", fresh, err)
	}
	v := newVerification(a, a.DataDir)
	v.tools, v.runner = verify.Tools{FFprobe: "ffprobe"}, probeRunner(`{"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080},{"codec_type":"audio","codec_name":"aac"}],"format":{"duration":"60"}}`)
	if err := v.beforeImport(t.Context(), importer.Candidate{Title: titles[0], Hash: deadHash, Source: p}); err != nil {
		t.Fatalf("one-minute episode rejected despite its known runtime: %v", err)
	}
}

func TestNativeMonitorsOnlyAcceptedWatchGrabs(t *testing.T) {
	a, _, _ := nativeLibraryApp(t)
	show := importer.Title{Kind: media.TV, TmdbID: 7, Title: "Show", Unmonitored: true, Ignore: []int{10001},
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	a.clients.QBit = qbit.New(fakeArr(t, map[string]string{
		"/api/v2/torrents/add":  "Fails.",
		"/api/v2/torrents/info": "[]",
	}), "", "")
	wait := qbitListWait
	qbitListWait = 0
	defer func() { qbitListWait = wait }()
	g := GrabRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{10001}, WatchFirst: ptr(true),
		Release: Release{Title: "Show.S01.1080p", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}}
	if res, err := a.Grab(t.Context(), g); err != nil || res.OK || !res.Retryable || len(a.Native.Jobs()) != 0 {
		t.Fatalf("refused add: %+v, %v", res, err)
	}
	if got, _ := newNative(a, a.DataDir).Store().Title(show.Key()); !got.Unmonitored || !reflect.DeepEqual(got.Ignore, show.Ignore) {
		t.Errorf("declined grab reset monitoring: %+v", got)
	}
	qb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/add" {
			_, _ = w.Write([]byte("Ok."))
			return
		}
		http.Error(w, "busy", http.StatusInternalServerError)
	}))
	defer qb.Close()
	a.clients.QBit = qbit.New(qb.URL, "", "")
	res, err := a.Grab(t.Context(), g)
	if err != nil || !res.OK || !res.WatchFirst || res.Hash != goodHash || !strings.Contains(res.Message, "500") {
		t.Fatalf("accepted but unlisted: %+v, %v", res, err)
	}
	reloaded := newNative(a, a.DataDir)
	got, _ := reloaded.Store().Title(show.Key())
	if jobs := reloaded.Jobs(); len(jobs) != 1 || jobs[0].Hash != goodHash || !episodeMonitored(got, 1, 1, "") {
		t.Fatalf("accepted grab: %+v, jobs %+v", got, jobs)
	}
}

func TestNativeReportsFailedLibrarySave(t *testing.T) {
	for _, mode := range []string{"write error", "memory only"} {
		t.Run(mode, func(t *testing.T) {
			a, q, show := replaceApp(t)
			path := filepath.Join(a.DataDir, "library.json")
			if mode == "memory only" {
				if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
				a = nativeTestApp(t, filepath.Dir(a.DataDir), q)
				if err := a.Native.Store().PutTitle(show); err != nil {
					t.Fatal(err)
				}
				setSearchResults(t, a, arr.SearchResult{Title: "Show.S01E01.1080p.WEB-DL-A", IndexerID: 1, Protocol: "torrent", Seeders: ptr(50), Size: 2 << 30, MagnetURL: "magnet:?xt=urn:btih:" + deadHash})
			} else if err := os.Mkdir(path+".tmp", 0700); err != nil {
				t.Fatal(err)
			}
			res, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}})
			if err != nil || !q.has(deadHash) || len(res.Grabs) != 1 || !res.Grabs[0].Result.Unconfirmed || !strings.Contains(res.Message, "library.json") || strings.Contains(res.Message, "Grabbed") {
				t.Fatalf("library save failure: %+v %v", res, err)
			}
		})
	}
}

func TestNativeReplacementRetainsUnconfirmedGrabWarning(t *testing.T) {
	a, q, show := replaceApp(t)
	if _, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}}); err != nil {
		t.Fatal(err)
	}
	a.Verify = newVerification(a, a.DataDir)
	a.Verify.recs[deadHash] = &VerifyRecord{Hash: deadHash, Added: time.Now(), Source: "roarr", State: "done", Verdict: &verify.Verdict{Level: verify.Fail}}
	if err := os.Mkdir(filepath.Join(a.DataDir, "library.json.tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	res, err := a.Native.Replace(t.Context(), deadHash, "retry", false)
	if err != nil || !q.has(goodHash) || len(res.Grabs) != 1 || !res.Grabs[0].Result.Unconfirmed {
		t.Fatalf("replacement: %+v %v", res, err)
	}
	old := newNative(a, a.DataDir).jobs[deadHash]
	if old.State == "replaced" || !strings.Contains(old.Replacement, "library.json") {
		t.Fatalf("unconfirmed replacement reported as complete: %+v", old)
	}
	r, _ := a.Verify.Record(deadHash)
	if r.Regrab == nil || r.Regrab.Error != "" || !strings.Contains(r.Regrab.Message, "library.json") {
		t.Fatalf("lost unconfirmed verdict: %+v", r.Regrab)
	}
}

func TestNativeRetriesSavingAcceptedDownloadOnQuietTick(t *testing.T) {
	a, fq, show := replaceApp(t)
	n := a.Native
	tmp := n.path + ".tmp"
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	fq.files[deadHash] = []qbit.File{}
	result, err := a.Auto(t.Context(), AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}})
	if err != nil || len(result.Grabs) != 1 || !fq.has(deadHash) || fq.has(goodHash) {
		t.Fatalf("expected only the first pick: %+v, %v", result, err)
	}
	res := result.Grabs[0].Result
	if !res.OK || !res.Unconfirmed || res.Retryable || res.Hash != deadHash || !strings.Contains(res.Warning, "native.json") ||
		!strings.Contains(result.Message, "native.json") || strings.Contains(result.Message, "Grabbed") {
		t.Errorf("accepted grab must indicate a save failure: %+v", result)
	}
	n.tick(t.Context()) // still cannot save the first sighting
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	n.tick(t.Context()) // no new state change, still awaiting metadata
	reload := newNative(a, a.DataDir)
	if jobs := reload.Jobs(); len(jobs) != 1 || jobs[0].Hash != deadHash || !jobs[0].Seen {
		t.Fatalf("jobs after recovery: %+v", jobs)
	}
	fq.mu.Lock()
	delete(fq.torrents, deadHash)
	fq.mu.Unlock()
	reload.tick(t.Context())
	if j := reload.Jobs()[0]; j.State != "failed" || j.Bad {
		t.Fatalf("manual removal blamed on release: %+v", j)
	}
}

func TestNativeImportRetryAfterRestart(t *testing.T) {
	for _, subtitle := range []bool{false, true} {
		name := "video"
		if subtitle {
			name = "subtitle"
		}
		t.Run(name, func(t *testing.T) {
			a, _, dir := nativeLibraryApp(t)
			n := a.Native
			title := importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 9}
			if err := n.store.PutTitle(title); err != nil {
				t.Fatal(err)
			}
			fq := &fakeQBit{prio: map[string]string{}, torrent: qbit.Torrent{Hash: deadHash, State: "uploading", Progress: 1, SavePath: dir}, files: []qbit.File{{Name: "Film.mkv", Progress: 1, Priority: 1}}}
			missing := "Film.mkv"
			if subtitle {
				writeLib(t, filepath.Join(dir, "Film.mkv"))
				missing = "Film.en.srt"
				fq.files = append(fq.files, qbit.File{Index: 1, Name: missing, Progress: 1, Priority: 1})
			}
			qb := httptest.NewServer(fq)
			defer qb.Close()
			a.clients.QBit = qbit.New(qb.URL, "", "")
			n.Track(NativeJob{Hash: deadHash, Kind: media.Movie, Release: "Film.1080p", TitleKey: title.Key()})
			n.tick(t.Context())
			j := n.jobs[deadHash]
			if j.State != "importing" || len(j.Files) != 1 || j.CompletedAt.IsZero() {
				t.Fatalf("no pending import: %+v", j)
			}
			j.CompletedAt = time.Now().Add(-time.Hour)
			if err := n.save(); err != nil {
				t.Fatal(err)
			}
			a.Native = newNative(a, a.DataDir)
			n = a.Native
			n.tick(t.Context())
			if job := n.Jobs()[0]; job.State != "importing" {
				t.Fatalf("downtime exhausted the retry window: %+v", job)
			}
			writeLib(t, filepath.Join(dir, missing))
			n.tick(t.Context())
			files := n.store.Files(title.Key())
			if n.Jobs()[0].State != "done" || len(files) != 1 || !fileExists(files[0].Path) || subtitle && (len(files[0].Subtitles) != 1 || !fileExists(files[0].Subtitles[0])) {
				t.Fatalf("failed to recover: %+v, files %+v", n.Jobs(), files)
			}
		})
	}
}

func TestNativeWaitsForFinalNameInActiveFolder(t *testing.T) {
	dir := t.TempDir()
	const video = "Show.S01E01.mkv"
	const sub = "Show.S01E01.en.srt"
	fq := &fakeQBit{prio: map[string]string{},
		torrent: qbit.Torrent{Hash: goodHash, State: "downloading", Progress: 0.5, SavePath: "/downloads", DownloadPath: "/downloads/temp"},
		files: []qbit.File{{Name: video, Progress: 1, Size: 5}, {Name: sub, Index: 1, Progress: 1, Size: 5},
			{Name: "Show.S01E02.mkv", Index: 2, Size: 5}}}
	a := nativeTestApp(t, dir, fq)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	title := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7}
	check(a.Native.store.PutTitle(title))
	check(a.Native.Track(NativeJob{Hash: goodHash, Kind: media.TV, TitleKey: title.Key(), Release: "Show.S01"}))
	dl := filepath.Join(dir, "downloads")
	src := filepath.Join(dl, "temp", video)
	writeLib(t, src+".!qB")
	check(os.WriteFile(src, []byte("stale"), 0o644))
	writeLib(t, filepath.Join(dl, "temp", sub))
	for _, name := range []string{video, sub} {
		check(os.WriteFile(filepath.Join(dl, name), []byte("stale"), 0o644))
	}
	var checked []string
	a.Hooks.BeforeImport(func(_ context.Context, c importer.Candidate) error {
		checked = append(checked, c.Source)
		return nil
	})
	for range 32 {
		a.Native.tick(t.Context())
	}
	if f := a.Native.Jobs()[0].Files[0]; f.Error != "" || f.Attempts != 0 || len(checked) != 0 {
		t.Fatalf("premature import: %+v, checked %q", f, checked)
	}
	check(os.Rename(src+".!qB", src))
	n := newNative(a, a.DataDir)
	n.tick(t.Context())
	r := n.store.Files(title.Key())
	if len(r) != 1 || r[0].Source != src || len(r[0].Subtitles) != 1 || !reflect.DeepEqual(checked, []string{src}) {
		t.Fatalf("wrong source: %+v, checked %q", r, checked)
	}
	for _, path := range []string{r[0].Path, r[0].Subtitles[0]} {
		if b, err := os.ReadFile(path); err != nil || string(b) != "video" {
			t.Fatalf("%s = %q, %v", path, b, err)
		}
	}
	// Once the pack finishes, the final folder takes precedence.
	next := fq.files[2].Name
	writeLib(t, filepath.Join(dl, next))
	check(os.WriteFile(filepath.Join(dl, "temp", next), []byte("stale"), 0o644))
	fq.mu.Lock()
	fq.files[2].Progress, fq.torrent.Progress, fq.torrent.State = 1, 1, "uploading"
	fq.mu.Unlock()
	n.tick(t.Context())
	if j := n.Jobs()[0]; j.State != "done" || !reflect.DeepEqual(checked, []string{src, filepath.Join(dl, next)}) {
		t.Fatalf("finished pack: %+v, checked %q", j, checked)
	}
}

func TestNativeExtendsActivePackAssignments(t *testing.T) {
	for _, watch := range []bool{true, false} {
		t.Run(map[bool]string{true: "watch-first", false: "normal"}[watch], func(t *testing.T) {
			fq := &swarmQBit{state: "downloading", torrents: map[string]qbit.Torrent{}, files: map[string][]qbit.File{goodHash: {
				{Index: 0, Name: "Show.S01E01.mkv", Priority: 1},
				{Index: 1, Name: "Show.S01E02.mkv", Priority: 1},
				{Index: 2, Name: "Show.S01E03.mkv", Priority: 1},
			}}}
			var calls []string
			a := nativeTestApp(t, t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/app/webapiVersion":
					w.Write([]byte("2.11.0"))
					return
				case "/api/v2/torrents/add":
					if r.FormValue("stopped") != "true" || magnetHash(r.FormValue("urls")) != goodHash {
						t.Error("pack should start stopped with the expected hash")
					}
					if fq.has(goodHash) {
						http.Error(w, "already added", http.StatusConflict)
						return
					}
				case "/api/v2/torrents/filePrio":
					if r.FormValue("hash") != goodHash {
						t.Error("wrong torrent")
					}
					fq.mu.Lock()
					calls = append(calls, r.FormValue("id")+"="+r.FormValue("priority"))
					fq.mu.Unlock()
					return
				}
				fq.ServeHTTP(w, r)
			}))
			show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Episodes: []importer.Episode{
				{Season: 1, Number: 1}, {Season: 1, Number: 2}, {Season: 1, Number: 3},
			}}
			if err := a.Native.Store().PutTitle(show); err != nil {
				t.Fatal(err)
			}
			grab := func(id int) {
				t.Helper()
				res, err := a.Grab(t.Context(), GrabRequest{Kind: media.TV, SeriesID: 7, EpisodeIDs: []int{id}, WatchFirst: &watch,
					Release: Release{Title: "Show.S01.1080p.WEB-DL", MagnetURL: "magnet:?xt=urn:btih:" + goodHash}})
				if err != nil || !res.OK || res.Hash != goodHash {
					t.Fatal(res, err)
				}
				a.Native.tick(t.Context())
			}
			grab(10001)
			fq.mu.Lock()
			want := []string{"1|2=0"}
			if watch {
				want = append(want, "0=7")
				fq.files[goodHash][0].Priority = qbit.PrioMax
			}
			fq.files[goodHash][1].Priority, fq.files[goodHash][2].Priority = 0, 0
			if !reflect.DeepEqual(calls, want) {
				t.Errorf("initial priorities %v, want %v", calls, want)
			}
			calls = nil
			fq.mu.Unlock()

			grab(10002)
			fq.mu.Lock()
			defer fq.mu.Unlock()
			want = []string{"2=0", "1=1"}
			if watch {
				want[1] = "1=6"
			}
			if !reflect.DeepEqual(calls, want) {
				t.Errorf("expanded priorities %v, want %v", calls, want)
			}
			jobs := newNative(a, a.DataDir).Jobs()
			if len(jobs) != 1 || !reflect.DeepEqual(jobs[0].Wanted, [][2]int{{1, 1}, {1, 2}}) ||
				len(jobs[0].Files) != 3 || jobs[0].Files[0].Skipped || jobs[0].Files[1].Skipped || !jobs[0].Files[2].Skipped {
				t.Fatalf("after restart: %+v", jobs)
			}
		})
	}
}
