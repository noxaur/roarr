package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/verify"
)

// swarmQBit keeps torrents by hash: adds create them in state, deletes
// remove them.
type swarmQBit struct {
	mu           sync.Mutex
	torrents     map[string]qbit.Torrent
	files        map[string][]qbit.File
	state        string // state of added torrents
	deleted      []string
	refuseDelete bool
}

func (f *swarmQBit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		_ = r.ParseMultipartForm(1 << 20)
	} else {
		_ = r.ParseForm()
	}
	switch r.URL.Path {
	case "/api/v2/auth/login":
		_, _ = w.Write([]byte("Ok."))
	case "/api/v2/torrents/info":
		out := []qbit.Torrent{}
		for _, h := range strings.Split(r.Form.Get("hashes"), "|") {
			if t, ok := f.torrents[h]; ok {
				out = append(out, t)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case "/api/v2/torrents/files":
		_ = json.NewEncoder(w).Encode(f.files[r.Form.Get("hash")])
	case "/api/v2/torrents/add":
		h := magnetHash(r.FormValue("urls"))
		f.torrents[h] = qbit.Torrent{Hash: h, Name: h, State: f.state, SavePath: "/downloads/"}
		_, _ = w.Write([]byte("Ok."))
	case "/api/v2/torrents/delete":
		if f.refuseDelete {
			http.Error(w, "busy", http.StatusInternalServerError)
			return
		}
		for _, h := range strings.Split(r.Form.Get("hashes"), "|") {
			delete(f.torrents, h)
			f.deleted = append(f.deleted, h+":"+r.Form.Get("deleteFiles"))
		}
	}
}

func (f *swarmQBit) has(hash string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.torrents[hash]
	return ok
}

// releasesProwlarr answers every search with the same releases.
type releasesProwlarr struct{ results []arr.SearchResult }

func (p releasesProwlarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/indexer":
		caps := `{"tvSearchParams":["q","season","ep","tvdbId"],"movieSearchParams":["q","imdbId"],"categories":[{"id":5000},{"id":2000}]}`
		_, _ = w.Write([]byte(`[{"id":1,"name":"one","enable":true,"capabilities":` + caps + `}]`))
	case "/api/v1/indexerstatus":
		_, _ = w.Write([]byte(`[]`))
	case "/api/v1/search":
		_ = json.NewEncoder(w).Encode(p.results)
	default:
		http.NotFound(w, r)
	}
}

func ptr[T any](v T) *T { return &v }

const (
	deadHash = "1111111111111111111111111111111111111111"
	goodHash = "2222222222222222222222222222222222222222"
)

// replaceApp is a native-library app whose show has one missing episode,
// a qBittorrent and a Prowlarr that offers a dead and a good release.
func replaceApp(t *testing.T) (*App, *swarmQBit, importer.Title) {
	t.Helper()
	dir := t.TempDir()
	fq := &swarmQBit{torrents: map[string]qbit.Torrent{}, files: map[string][]qbit.File{}, state: "downloading"}
	a := nativeTestApp(t, dir, fq)
	pr := httptest.NewServer(releasesProwlarr{results: []arr.SearchResult{
		{Title: "Show.S01E01.1080p.WEB-DL-DEAD", IndexerID: 1, Indexer: "one", Protocol: "torrent", Seeders: ptr(50), Size: 2 << 30, MagnetURL: "magnet:?xt=urn:btih:" + deadHash},
		{Title: "Show.S01E01.720p.WEB-DL-GOOD", IndexerID: 1, Indexer: "one", Protocol: "torrent", Seeders: ptr(10), Size: 1 << 30, MagnetURL: "magnet:?xt=urn:btih:" + goodHash},
	}})
	t.Cleanup(pr.Close)
	prowlarr := arr.NewProwlarr(pr.URL, "k")
	a.clients.Prowlarr, a.clients.Search = prowlarr, search.NewEngine(prowlarr)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func(n *Native) { n.replaceLoop(ctx); close(done) }(a.Native)
	// A replacement may still be saving into the config folder when a test
	// ends: wait for it, before the folder is removed.
	t.Cleanup(func() { cancel(); <-done })
	show := importer.Title{Kind: media.TV, Title: "Show", Year: 2020, TmdbID: 5, MetaAt: time.Now().UTC().Format(time.RFC3339),
		Episodes: []importer.Episode{{Season: 1, Number: 1, AirDate: "2020-01-01"}}}
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	return a, fq, show
}

// A torrent that stops receiving data is blocklisted, removed with its
// data, and the next best release is grabbed for the same episode.
func TestStalledDownloadIsReplaced(t *testing.T) {
	a, fq, show := replaceApp(t)
	ctx := context.Background()
	n := a.Native

	res, err := a.Auto(ctx, AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}})
	if err != nil || len(res.Grabs) != 1 || res.Grabs[0].Release != "Show.S01E01.1080p.WEB-DL-DEAD" {
		t.Fatalf("first pick: %+v %v", res, err)
	}
	fq.mu.Lock()
	fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash, State: "stalledDL", Progress: 0.1, SavePath: "/downloads/"}
	fq.files[deadHash] = []qbit.File{{Index: 0, Name: "Show.S01E01.1080p.WEB-DL-DEAD.mkv", Size: 2 << 30, Progress: 0.1}}
	fq.mu.Unlock()
	n.tick(ctx) // plans; data arrived just now
	n.set(n.jobs[deadHash], func() { n.jobs[deadHash].ProgressAt = time.Now().Add(-2 * stallAfter) })
	n.started = time.Now().Add(-2 * stallAfter)
	n.tick(ctx)
	for i := 0; i < 200 && !fq.has(goodHash); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !fq.has(goodHash) || fq.has(deadHash) {
		t.Fatalf("not replaced: qbit has %v, deleted %v", fq.torrents, fq.deleted)
	}
	if fq.deleted[0] != deadHash+":true" {
		t.Fatalf("dead torrent not removed with its data: %v", fq.deleted)
	}
	if _, ok := n.blocklist.Match("Show.S01E01.1080p.WEB-DL-DEAD", ""); !ok {
		t.Fatal("dead release not blocklisted")
	}
	var old NativeJob
	for i := 0; i < 100; i++ {
		n.mu.Lock()
		old = *n.jobs[deadHash]
		n.mu.Unlock()
		if old.State == "replaced" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if old.State != "replaced" || !strings.Contains(old.Replacement, "WEB-DL-GOOD") {
		t.Fatalf("old job %+v", old)
	}
	for _, it := range n.activity() {
		if it.DownloadID == deadHash {
			t.Fatal("a replaced download still shows in the activity feed")
		}
	}
	// The blocklist outlives a restart and keeps the release out of picks.
	n2 := newNative(a, a.DataDir)
	if _, ok := n2.blocklist.Match("show s01e01 1080p web dl dead", deadHash); !ok {
		t.Fatal("blocklist not saved")
	}
}

func TestStalledPackWaitsForLibrarySpace(t *testing.T) {
	t.Run("native", func(t *testing.T) { testStalledPack(t, false, 0) })
	t.Run("before Sonarr rescan", func(t *testing.T) { testStalledPack(t, true, 7) })
	t.Run("Sonarr added since grab", func(t *testing.T) { testStalledPack(t, true, 0) })
}

func testStalledPack(t *testing.T, sonarr bool, arrID int) {
	ctx := t.Context()
	dir := t.TempDir()
	fq := &swarmQBit{
		torrents: map[string]qbit.Torrent{deadHash: {Hash: deadHash, State: "stalledDL", SavePath: "/downloads", Progress: 0.7}},
		files: map[string][]qbit.File{deadHash: {
			{Index: 0, Name: "Show.S01E01.mkv", Size: 5, Progress: 1},
			{Index: 1, Name: "Show.S01E02.mkv", Size: 5, Progress: 1},
			{Index: 2, Name: "Show.S01E03.mkv", Size: 5, Progress: 0.1},
		}},
	}
	a := nativeTestApp(t, dir, fq)
	if sonarr {
		a.clients.Sonarr = arr.NewSonarr(fakeArr(t, map[string]string{
			"/api/v3/series/7": `{"id":7,"tmdbId":7,"title":"Show"}`,
			"/api/v3/episode": `[{"id":10001,"seasonNumber":1,"episodeNumber":1,"hasFile":true},
				{"id":10002,"seasonNumber":1,"episodeNumber":2},{"id":10003,"seasonNumber":1,"episodeNumber":3}]`,
			"/api/v3/episodefile": "[]",
			"/api/v3/queue":       `{"totalRecords":0,"records":[]}`,
			"/api/v3/command":     "{}",
		}), "k")
	}
	pr := httptest.NewServer(releasesProwlarr{results: []arr.SearchResult{}})
	defer pr.Close()
	a.clients.Prowlarr = arr.NewProwlarr(pr.URL, "k")
	a.clients.Search = search.NewEngine(a.clients.Prowlarr)
	defer a.clients.Search.Close()
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Episodes: []importer.Episode{
		{Season: 1, Number: 1, AirDate: "2020-01-01"},
		{Season: 1, Number: 2, AirDate: "2020-01-02"},
		{Season: 1, Number: 3, AirDate: "2020-01-03"},
	}}
	n := a.Native
	if err := n.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	for _, f := range fq.files[deadHash][:2] {
		writeLib(t, filepath.Join(dir, "downloads", f.Name))
	}
	attempts := 0
	a.Hooks.BeforeImport(func(_ context.Context, c importer.Candidate) error {
		if c.Episodes[0] == 2 {
			attempts++
			switch attempts {
			case 1:
				return syscall.ENOSPC
			case 2:
				return syscall.EDQUOT
			}
		}
		return nil
	})
	// The latest file counters can reveal a finished episode on the same
	// poll that would otherwise declare the whole pack stalled.
	n.started = time.Now().Add(-2 * stallAfter)
	if err := n.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: show.Key(), ArrID: arrID,
		Progress: fq.torrents[deadHash].Progress, ProgressAt: n.started,
		Release: "Show.S01.WEB-DL", Wanted: [][2]int{{1, 1}, {1, 2}, {1, 3}}}); err != nil {
		t.Fatal(err)
	}
	n.tick(ctx)
	if j := n.Jobs()[0]; j.final() || len(j.Files) != 3 || !j.Files[0].Imported || len(n.bad) > 0 {
		t.Fatalf("stalled before importing the finished files: %+v", j)
	}
	first := n.Jobs()[0].Files[0].Dest
	info, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 2; want++ {
		retry := n.Jobs()[0].Files[1].SpaceRetry
		n = newNative(a, a.DataDir)
		a.Native = n
		n.started = time.Now().Add(-2 * stallAfter)
		n.jobs[deadHash].ProgressAt = n.started
		n.tick(ctx)
		j := n.Jobs()[0]
		if j.State != "importing" || j.Bad || len(n.bad) != 0 || !strings.Contains(j.Message, "space") {
			t.Fatalf("lost pending import after %d attempts: %+v", attempts, j)
		}
		if !retry.After(time.Now()) || !j.Files[1].SpaceRetry.Equal(retry) || j.Files[1].Attempts != 0 || attempts != want {
			t.Fatalf("retry changed before its deadline: attempts=%d file=%+v", attempts, j.Files[1])
		}
		n.jobs[deadHash].Files[1].SpaceRetry = time.Now().Add(-time.Second)
		n.tick(ctx)
	}
	if len(n.bad) != 1 || attempts != 3 || !n.Store().HasEpisode(show.Key(), 1, 2) {
		t.Fatalf("stall did not wait for import: %+v", n.Jobs())
	}
	if sonarr && arrID == 0 {
		a.Library.apply([]LibraryItem{{Kind: media.TV, Key: "tv:7", ID: 7, TmdbID: 7}}, nil)
	}
	res, err := n.replaceClaimed(ctx, <-n.bad, "", false)
	if err != nil || !slices.Equal(res.Missing, []int{10003}) || !slices.Equal(fq.deleted, []string{deadHash + ":true"}) {
		t.Fatalf("replacement: %+v, %v, deleted %v", res, err, fq.deleted)
	}
	n = newNative(a, a.DataDir)
	j := n.Jobs()[0]
	if !j.Files[1].SpaceRetry.IsZero() || j.Replacement == "" || len(n.blocklist.List()) != 1 {
		t.Fatalf("replacement not saved: %+v", j)
	}
	for _, f := range j.Files[:2] {
		rec, ok := n.Store().Record(f.Dest)
		if !f.Imported || !ok || rec.Hash != deadHash || !fileExists(f.Dest) {
			t.Fatalf("lost imported file: %+v, %+v", f, rec)
		}
	}
	if after, err := os.Stat(first); err != nil || !os.SameFile(info, after) {
		t.Fatal("replaced the first episode")
	}
}

func TestQueuedStallChecksForNewlyFinishedVideo(t *testing.T) {
	dir := t.TempDir()
	fq := &swarmQBit{
		torrents: map[string]qbit.Torrent{deadHash: {Hash: deadHash, State: "stalledDL", SavePath: "/downloads", Progress: 0.9}},
		files: map[string][]qbit.File{deadHash: {
			{Index: 0, Name: "Show.S01E01.mkv", Size: 5, Progress: 0.9},
			{Index: 1, Name: "Show.S01E01.en.srt", Size: 1},
		}},
	}
	a := nativeTestApp(t, dir, fq)
	n := a.Native
	show := importer.Title{Kind: media.TV, Title: "Show", TmdbID: 7, Episodes: []importer.Episode{{Season: 1, Number: 1}}}
	if err := n.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	n.started = time.Now().Add(-2 * stallAfter)
	if err := n.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: show.Key(), Progress: 0.9, ProgressAt: n.started}); err != nil {
		t.Fatal(err)
	}
	n.tick(t.Context())
	if len(n.bad) != 1 {
		t.Fatal("expected stalled video to be queued for replacement")
	}
	// The download continued while roarr was down. Only the subtitle stalls now.
	writeLib(t, filepath.Join(dir, "downloads", "Show.S01E01.mkv"))
	fq.mu.Lock()
	fq.files[deadHash][0].Progress = 1
	fq.mu.Unlock()
	n = newNative(a, a.DataDir)
	a.Native = n
	n.tick(t.Context())
	if len(n.bad) != 1 {
		t.Fatal("expected saved replacement")
	}
	fq.mu.Lock()
	files := fq.files[deadHash]
	fq.files[deadHash] = []qbit.File{}
	fq.mu.Unlock()
	if _, err := n.replaceClaimed(t.Context(), <-n.bad, "", false); err == nil || !fq.has(deadHash) {
		t.Fatal("deleted the pack without current file progress")
	}
	fq.mu.Lock()
	fq.files[deadHash] = files
	fq.mu.Unlock()
	n.tick(t.Context())
	if len(n.bad) != 1 {
		t.Fatal("replacement was not retried")
	}
	if _, err := n.replaceClaimed(t.Context(), <-n.bad, "", false); err != nil || !fq.has(deadHash) || len(n.blocklist.List()) != 0 {
		t.Fatalf("discarded newly finished video: %v, deleted %v", err, fq.deleted)
	}
	n = newNative(a, a.DataDir)
	a.Native = n
	n.tick(t.Context())
	if j := n.Jobs()[0]; j.State != "importing" || !j.Files[0].Imported {
		t.Fatalf("video was not imported before waiting for subtitles: %+v", j)
	}
	n.started = time.Now().Add(-2 * stallAfter)
	n.jobs[deadHash].ProgressAt = n.started
	n.tick(t.Context())
	if j := n.Jobs()[0]; !j.final() || !n.Store().HasEpisode(show.Key(), 1, 1) {
		t.Fatalf("subtitle held the job indefinitely: %+v", j)
	}
}

func TestSavedStallKeepsPendingImportUntilExplicitRemoval(t *testing.T) {
	a, fq, _ := nativeLibraryApp(t)
	a.Watch = newWatchFirst(a, a.DataDir)
	n := a.Native
	retry := time.Now().Add(time.Minute)
	if err := n.Track(NativeJob{Hash: deadHash, Kind: media.TV, QState: "stalledDL", Planned: true,
		Files: []NativeFile{{Progress: 1, SpaceRetry: retry}, {Index: 1, Progress: 0.1}}}); err != nil {
		t.Fatal(err)
	}
	// A pre-fix snapshot between the stall check and the replacement worker.
	n.failRelease(n.jobs[deadHash], "no data arrived for 1h0m0s: nobody seeds this release")
	if err := n.save(); err != nil {
		t.Fatal(err)
	}
	a.Native = newNative(a, a.DataDir)
	if j := a.Native.Jobs()[0]; j.final() || j.Bad || !j.Files[0].SpaceRetry.Equal(retry) {
		t.Fatalf("pending import still marked for deletion: %+v", j)
	}
	if err := a.RemoveActivity(t.Context(), "roarr:"+deadHash, false); err != nil {
		t.Fatal(err)
	}
	if got := fq.got(); !slices.Equal(got, []string{deadHash + ":true"}) || len(newNative(a, a.DataDir).Jobs()) != 0 {
		t.Fatalf("explicit removal failed: %v", got)
	}
}

// A download whose verification fails stops at once, without waiting for
// the rest of the pack, and is replaced.
func TestBadReleaseFailsTheWholeDownload(t *testing.T) {
	a, fq, show := replaceApp(t)
	ctx := context.Background()
	n := a.Native
	show.Episodes = append(show.Episodes, importer.Episode{Season: 1, Number: 2, AirDate: "2020-01-02"})
	if err := n.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	a.Hooks.BeforeImport(func(context.Context, importer.Candidate) error {
		return importer.BadRelease("failed verification: the video is a slideshow")
	})
	if res, err := a.Grab(ctx, GrabRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001, 10002},
		Release: Release{Title: "Show.S01.1080p.WEB-DL-DEAD", MagnetURL: "magnet:?xt=urn:btih:" + deadHash}}); err != nil || !res.OK {
		t.Fatal(res, err)
	}
	writeLib(t, filepath.Join(filepath.Dir(a.DataDir), "downloads", "Show.S01E01.1080p.WEB-DL-DEAD.mkv"))
	fq.mu.Lock()
	fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash, State: "downloading", Progress: 0.6, SavePath: "/downloads/"}
	fq.files[deadHash] = []qbit.File{
		{Index: 0, Name: "Show.S01E01.1080p.WEB-DL-DEAD.mkv", Size: 5, Progress: 1},
		{Index: 1, Name: "Show.S01E02.1080p.WEB-DL-DEAD.mkv", Size: 5, Progress: 0.2},
	}
	fq.mu.Unlock()
	n.tick(ctx)
	for i := 0; i < 200 && !fq.has(goodHash); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !fq.has(goodHash) || fq.has(deadHash) {
		t.Fatal("not replaced after a failed verification")
	}
	e, ok := n.blocklist.Match("Show.S01.1080p.WEB-DL-DEAD", "")
	if !ok || !strings.Contains(e.Reason, "slideshow") {
		t.Fatalf("blocklist entry %+v", e)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	old := n.jobs[deadHash]
	if old == nil || len(old.Files) != 2 || old.Files[1].Skipped || old.Files[1].Progress != 0.2 {
		t.Fatalf("expected a partially downloaded second episode: %+v", old)
	}
}

// An episode that aired yesterday is grabbed without anyone asking, and
// not searched again before it is due.
func TestNewEpisodeIsGrabbedAfterItAirs(t *testing.T) {
	a, fq, show := replaceApp(t)
	ctx := context.Background()
	n := a.Native
	missingPause = 0
	defer func() { missingPause = 5 * time.Second }()
	now := time.Date(2025, time.January, 15, 12, 0, 0, 0, time.Local)
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) {
		x.Added = now.AddDate(0, 0, -30).Format(time.DateOnly) // tracked before it aired: monitored
		x.Episodes[0].AirDate = now.AddDate(0, 0, -1).Format(time.DateOnly)
	})
	last := map[string]time.Time{}
	n.searchAired(ctx, last, now)
	if !fq.has(deadHash) {
		t.Fatal("the new episode was not grabbed")
	}
	// The download goes away; within the hour roarr does not search again.
	fq.mu.Lock()
	delete(fq.torrents, deadHash)
	fq.mu.Unlock()
	n.Remove(deadHash)
	n.searchAired(ctx, last, now.Add(30*time.Minute))
	if fq.has(deadHash) {
		t.Fatal("searched again before it was due")
	}
	n.searchAired(ctx, last, now.Add(61*time.Minute))
	if !fq.has(deadHash) {
		t.Fatal("not searched again once due")
	}
	// Two weeks after it aired, the periodic missing search takes over.
	if airedSearchEvery(15) != 0 || airedSearchEvery(0) != time.Hour {
		t.Fatal("schedule")
	}
}

func TestBlocklistMatchesByHashOrName(t *testing.T) {
	b := openBlocklist(t.TempDir())
	b.Add(Blocked{Release: "Show.S01E01.1080p.WEB-DL-GRP", Hash: "ABC", Reason: "dead"})
	if _, ok := b.Match("show s01e01 1080p web dl grp", ""); !ok {
		t.Fatal("same release by name not matched")
	}
	if _, ok := b.Match("Other.Name", "abc"); !ok {
		t.Fatal("same hash not matched")
	}
	if rel := b.annotate(Release{Title: "Show.S01E01.720p.WEB-DL-GRP"}); rel.Rejected {
		t.Fatal("another release rejected")
	}
	if err := b.Remove("abc"); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Match("Show.S01E01.1080p.WEB-DL-GRP", ""); ok {
		t.Fatal("still blocked after removal")
	}
}

// A file below the quality cutoff is upgraded, and only to a release at
// the cutoff; files at the cutoff or of unknown quality are left alone.
func TestUpgradeSearchGrabsOnlyCutoffReleases(t *testing.T) {
	a, fq, show := replaceApp(t)
	ctx := context.Background()
	n := a.Native
	_, _ = n.Store().UpdateTitle(show.Key(), func(x *importer.Title) { x.Monitor = []int{10001} })
	show, _ = n.Store().Title(show.Key())
	path := filepath.Join(n.Importer().TitleFolder(show), "Season 01", "Show - S01E01.mkv")
	writeLib(t, path)
	record := func(rel string) {
		_ = n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: path, Release: rel})
	}

	for _, rel := range []string{"Show.S01E01.1080p.WEB-DL-GRP", ""} {
		record(rel)
		if _, count := a.upgradeRequest(show); count != 0 {
			t.Fatalf("%q: a file at the cutoff, or of unknown quality, is searched for upgrades", rel)
		}
	}
	record("Show.S01E01.720p.HDTV-OLD")
	req, count := a.upgradeRequest(show)
	if count != 1 || !req.Upgrade || req.EpisodeIDs[0] != 10001 {
		t.Fatalf("%+v %d", req, count)
	}
	res, err := a.Auto(ctx, req)
	if err != nil || len(res.Grabs) != 1 || res.Grabs[0].Release != "Show.S01E01.1080p.WEB-DL-DEAD" || !fq.has(deadHash) {
		t.Fatalf("upgrade grab: %+v %v", res, err)
	}
	// The 720p WEB-DL is a better file than the HDTV one, but not an upgrade
	// to the cutoff.
	rels := a.cutoff(req, []Release{{Title: "x", Info: release.Parse("Show.S01E01.720p.WEB-DL-GOOD")}})
	if !rels[0].Rejected {
		t.Fatal("a release below the cutoff was not rejected")
	}
}

// A failed download whose title is being searched stays replaceable: it is
// neither blocklisted nor removed until its own search can run.
func TestReplaceWaitsForARunningSearch(t *testing.T) {
	a, fq, show := replaceApp(t)
	n := a.Native
	fq.mu.Lock()
	fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash}
	fq.mu.Unlock()
	n.Track(NativeJob{Hash: deadHash, Release: "Show.S01E01.1080p.WEB-DL-DEAD", Kind: media.TV, TitleKey: show.Key(), TitleName: show.Title, Wanted: [][2]int{{1, 1}}})
	n.failRelease(n.jobs[deadHash], "stalled")
	n.claimSearch(show.Key())
	if _, err := n.Replace(context.Background(), deadHash, "", false); err == nil {
		t.Fatal("replaced while another search held the title")
	}
	n.mu.Lock()
	j := *n.jobs[deadHash]
	n.mu.Unlock()
	if j.Replacement != "" || !fq.has(deadHash) {
		t.Fatalf("the job is no longer replaceable: %+v", j)
	}
	if _, ok := n.blocklist.Match(j.Release, ""); ok {
		t.Fatal("blocklisted before it could be replaced")
	}
	// Once the search is done, a later tick replaces it.
	n.releaseSearch(show.Key())
	n.tick(context.Background())
	for i := 0; i < 200 && fq.has(deadHash); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if fq.has(deadHash) {
		t.Fatal("a job that already failed was never offered again")
	}
}

// Removing a title with its torrents also removes torrents of jobs that
// were forgotten after they finished.
func TestRemoveTitleRemovesForgottenTorrents(t *testing.T) {
	a, fq, show := replaceApp(t)
	fq.mu.Lock()
	fq.torrents[goodHash] = qbit.Torrent{Hash: goodHash}
	fq.mu.Unlock()
	_ = a.Native.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: "/nowhere/Show - S01E01.mkv", Hash: goodHash})
	if err := a.nativeRemoveTitle(context.Background(), "tv", NativeID(show), false, true); err != nil {
		t.Fatal(err)
	}
	if fq.has(goodHash) {
		t.Fatal("the finished torrent still seeds")
	}
}

// A failed release whose replacement never ran is kept past the week that
// ends other jobs, so a restart still replaces it.
func TestUnresolvedFailedJobOutlivesTheWeek(t *testing.T) {
	a, _, _ := nativeLibraryApp(t) // no replaceLoop: the job stays queued
	n := a.Native
	n.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: "tv:tmdb:5"})
	n.set(n.jobs[deadHash], func() {
		j := n.jobs[deadHash]
		j.State, j.Bad, j.Created = "failed", true, time.Now().AddDate(0, 0, -8)
	})
	n.tick(context.Background())
	n.mu.Lock()
	_, kept := n.jobs[deadHash]
	n.mu.Unlock()
	if !kept {
		t.Fatal("pruned before it was replaced")
	}
}

// A search roarr started on its own grabs only what is still monitored
// when it grabs: a delete can land while it searches.
func TestAutomaticSearchGrabsOnlyWhatIsStillMonitored(t *testing.T) {
	a, fq, show := replaceApp(t)
	ctx := context.Background()
	req := AutoRequest{Kind: media.TV, SeriesID: NativeID(show), EpisodeIDs: []int{10001}, Monitored: true}
	_, _ = a.Native.Store().UpdateTitle(show.Key(), func(x *importer.Title) { monitorEpisodes(x, []int{10001}, false) })
	if res, err := a.Auto(ctx, req); err != nil || len(res.Grabs) != 0 || fq.has(deadHash) {
		t.Fatalf("grabbed an episode that is no longer monitored: %+v %v", res, err)
	}
	_, _ = a.Native.Store().UpdateTitle(show.Key(), func(x *importer.Title) { monitorEpisodes(x, []int{10001}, true) })
	if res, err := a.Auto(ctx, req); err != nil || len(res.Grabs) != 1 || !fq.has(deadHash) {
		t.Fatalf("a monitored episode is not grabbed: %+v %v", res, err)
	}
}

func TestNativeReplacementUpdatesFailedVerdict(t *testing.T) {
	for _, success := range []bool{true, false} {
		a, _, show := replaceApp(t)
		a.Verify = newVerification(a, a.DataDir)
		a.Verify.recs[deadHash] = &VerifyRecord{Hash: deadHash, Added: time.Now(), Source: "roarr", State: "done", Verdict: &verify.Verdict{Level: verify.Fail}}
		job := NativeJob{Hash: deadHash, Release: "Show.S01E01.1080p.WEB-DL-DEAD", TitleKey: show.Key(), Kind: media.TV, Wanted: [][2]int{{1, 1}}}
		if !success {
			job.Wanted = nil
		}
		a.Native.Track(job)
		a.Native.failRelease(a.Native.jobs[deadHash], "failed verification")
		_, err := a.Native.Replace(t.Context(), deadHash, "", false)
		r, _ := a.Verify.Record(deadHash)
		if (err == nil) != success || !r.Rejected || r.Regrab == nil || !r.Regrab.Auto || (r.Regrab.Error == "") != success {
			t.Fatalf("success=%v: err=%v, verdict=%+v, replacement=%+v", success, err, r, r.Regrab)
		}
	}
}

func TestReplaceActiveNativeDownload(t *testing.T) {
	a, fq, show := replaceApp(t)
	a.Native.Track(NativeJob{Hash: deadHash, Release: "Show.S01E01.1080p.WEB-DL-DEAD", TitleKey: show.Key(), Kind: media.TV, Wanted: [][2]int{{1, 1}}})
	res, err := a.Native.Replace(t.Context(), deadHash, "replaced from Downloads", false)
	if err != nil || !fq.has(goodHash) {
		t.Fatalf("replacement skipped its own queued episode: %+v, %v", res, err)
	}
}

func TestReplaceActivePackKeepsOtherDownloadsQueued(t *testing.T) {
	for _, other := range []bool{false, true} {
		name := "missing"
		if other {
			name = "already queued elsewhere"
		}
		t.Run(name, func(t *testing.T) {
			a, fq, show := replaceApp(t)
			n := a.Native
			fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash, State: "downloading"}
			j := NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: show.Key(), Release: "Show.S01E01.1080p.WEB-DL-DEAD", Wanted: [][2]int{{1, 1}, {1, 2}}}
			n.Track(j)
			if other {
				n.Track(NativeJob{Hash: "other", Kind: media.TV, TitleKey: show.Key(), Wanted: [][2]int{{1, 1}}})
			}
			p := filepath.Join(n.Importer().TitleFolder(show), "Season 01", "Show - S01E01.mkv")
			writeLib(t, p)
			if err := n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{1}, Path: p, Hash: deadHash}); err != nil {
				t.Fatal(err)
			}
			res, err := n.Replace(t.Context(), deadHash, "verification warning", true)
			if err != nil || fileExists(p) || fq.has(deadHash) || fq.has(goodHash) == other {
				t.Fatalf("re-grab: %+v, %v, jobs %+v", res, err, n.Jobs())
			}
			// Only E01 is in the metadata. Neither another job nor a
			// successful replacement for it accounts for E02.
			if len(res.Missing) != 1 || res.Missing[0] != 10002 || n.jobs[deadHash].State != "failed" {
				t.Fatalf("unknown E02 lost: %+v, jobs %+v", res, n.Jobs())
			}
		})
	}
}

func TestReplaceStopsBeforeDiscardWhenClientRefuses(t *testing.T) {
	a, fq, show := replaceApp(t)
	n := a.Native
	fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash}
	fq.refuseDelete = true
	n.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: show.Key(), Release: "Show.S01E01.1080p.WEB-DL-DEAD", Wanted: [][2]int{{1, 1}}})
	p := filepath.Join(n.Importer().TitleFolder(show), "Season 01", "Show - S01E01.mkv")
	writeLib(t, p)
	if err := n.Store().Put(importer.FileRecord{TitleKey: show.Key(), Path: p, Hash: deadHash}); err != nil {
		t.Fatal(err)
	}
	if res, err := n.Replace(t.Context(), deadHash, "warning", true); err == nil || len(res.Grabs) != 0 || !fq.has(deadHash) || !fileExists(p) {
		t.Fatalf("failed removal discarded the file or started a replacement: %+v, %v", res, err)
	}
	n.failRelease(n.jobs[deadHash], "bad release")
	if _, err := n.Replace(t.Context(), deadHash, "", false); err == nil || n.Jobs()[0].Replacement != "" {
		t.Fatalf("could not retry failed job after refusal: %+v, %v", n.Jobs(), err)
	}
	fq.mu.Lock()
	fq.refuseDelete = false
	fq.mu.Unlock()
	if _, err := n.Replace(t.Context(), deadHash, "warning", true); err != nil || fileExists(p) || !fq.has(goodHash) {
		t.Fatalf("retry: %+v, %v", n.Jobs(), err)
	}
}

func TestRemovedFailureDoesNotRetireAnotherJobWithSameHash(t *testing.T) {
	for name, readded := range map[string]bool{"removed": false, "already readded": true} {
		t.Run(name, func(t *testing.T) {
			a, _, dir := nativeLibraryApp(t)
			n := a.Native
			title := importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 7}
			if err := n.Store().PutTitle(title); err != nil {
				t.Fatal(err)
			}
			j := NativeJob{Hash: deadHash, Kind: media.Movie, TitleKey: title.Key(), Release: "Film.1080p"}
			n.Track(j)
			n.failRelease(n.jobs[deadHash], "stalled")
			n.tick(t.Context())
			if len(n.bad) != 1 {
				t.Fatal("failure was not queued")
			}
			queued := <-n.bad

			n.Remove(deadHash)
			writeLib(t, filepath.Join(dir, "Film.mkv"))
			fq := &swarmQBit{
				torrents: map[string]qbit.Torrent{deadHash: {Hash: deadHash, State: "uploading", SavePath: dir, Progress: 1}},
				files:    map[string][]qbit.File{deadHash: {{Name: "Film.mkv", Progress: 1, Priority: 1}}},
			}
			srv := httptest.NewServer(fq)
			defer srv.Close()
			a.clients.QBit = qbit.New(srv.URL, "", "")
			if readded {
				n.Track(j)
			}
			if _, err := n.replaceClaimed(t.Context(), queued, "", false); err == nil || !fq.has(deadHash) {
				t.Fatalf("stale replacement deleted a new download: %v, %v", fq.deleted, err)
			}
			if !readded {
				n.Track(j)
			}
			n.tick(t.Context())
			if job := n.Jobs()[0]; job.State != "done" || len(n.Store().Files(title.Key())) != 1 {
				t.Fatalf("replacement kept a stale claim on the hash: %+v", job)
			}
		})
	}
}

func TestManualRetryKeepsUnresolvedDownload(t *testing.T) {
	for name, wanted := range map[string][][2]int{
		"no target": nil, "unknown episode": {{9, 1}}, "partial pack": {{1, 1}, {9, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			a, fq, show := replaceApp(t)
			fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash}
			if err := a.Native.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: show.Key(), Release: "Show", Wanted: wanted}); err != nil {
				t.Fatal(err)
			}
			_, err := a.Native.Replace(t.Context(), deadHash, "retry", false)
			if _, blocked := a.Native.blocklist.Match("Show", deadHash); err == nil || !fq.has(deadHash) || blocked || a.Native.Jobs()[0].Replacement != "" {
				t.Fatalf("unresolved retry: err=%v, deleted=%v, blocked=%v", err, fq.deleted, blocked)
			}
		})
	}
}

func TestManualRetryKeepsMovieWhenLookupFails(t *testing.T) {
	for name, response := range map[string]string{
		"no match": `[]`, "different movie": `[{"tmdbId":43,"title":"Other"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			a, fq, _ := replaceApp(t)
			a.clients.Radarr = arr.NewRadarr(fakeArr(t, map[string]string{"/api/v3/movie/lookup": response}), "k")
			movie := importer.Title{Kind: media.Movie, Title: "Film", TmdbID: 42}
			if err := a.Native.Store().PutTitle(movie); err != nil {
				t.Fatal(err)
			}
			fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash}
			if err := a.Native.Track(NativeJob{Hash: deadHash, Kind: media.Movie, TitleKey: movie.Key(), Release: "Film"}); err != nil {
				t.Fatal(err)
			}
			_, err := a.Native.Replace(t.Context(), deadHash, "retry", false)
			if _, blocked := a.Native.blocklist.Match("Film", deadHash); err == nil || !fq.has(deadHash) || blocked {
				t.Fatalf("movie retry: err=%v, deleted=%v, blocked=%v", err, fq.deleted, blocked)
			}
		})
	}
}

func TestRetryPreviewUsesOnlyOriginalEpisodes(t *testing.T) {
	a, fq, show := replaceApp(t)
	sonarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/series/lookup" {
			t.Errorf("unexpected request %s", r.URL)
		}
		_, _ = w.Write([]byte(`[{"title":"Show","year":2020,"tvdbId":55,"seasons":[{"seasonNumber":1,"statistics":{"totalEpisodeCount":3}}]}]`))
	}))
	defer sonarr.Close()
	a.clients.Sonarr = arr.NewSonarr(sonarr.URL, "k")
	show.TvdbID, show.TmdbID = 55, 0
	if err := a.Native.Store().PutTitle(show); err != nil {
		t.Fatal(err)
	}
	fq.torrents[deadHash] = qbit.Torrent{Hash: deadHash}
	if err := a.Native.Track(NativeJob{Hash: deadHash, Kind: media.TV, TitleKey: show.Key(), Release: "Show.S01E01.1080p.WEB-DL-DEAD", Wanted: [][2]int{{1, 1}}}); err != nil {
		t.Fatal(err)
	}
	checkQueued := func() {
		t.Helper()
		d, err := a.SeriesByTvdb(t.Context(), show.TvdbID, 0)
		if err != nil || !episode(d, 1, 1).Queued {
			t.Fatalf("original download missing from preview: %+v %v", d, err)
		}
	}
	checkQueued()
	fq.refuseDelete = true
	if _, err := a.Native.Replace(t.Context(), deadHash, "retry", false); err == nil || !fq.has(deadHash) {
		t.Fatalf("expected the client to refuse removal: %v", err)
	}
	checkQueued()
	fq.refuseDelete = false
	res, err := a.Native.Replace(t.Context(), deadHash, "retry", false)
	if err != nil || !fq.has(goodHash) || fq.has(deadHash) || len(res.Missing) != 0 || len(res.Grabs) != 1 || res.Grabs[0].Fills != 1 {
		t.Fatalf("preview retry: %+v, %v", res, err)
	}
}
