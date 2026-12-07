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
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/musicbrainz"
	"github.com/noxaur/roarr/internal/release"
	"github.com/noxaur/roarr/internal/search"
	"github.com/noxaur/roarr/internal/slskd"
)

// Peers name their folders every which way; each names its release so
// that the album and its format are found, and a folder that does not
// name the artist fails the artist check.
func TestSoulseekReleaseNames(t *testing.T) {
	d := &ArtistDetail{LibraryItem: LibraryItem{Title: "Radiohead"}, Albums: []AlbumDetail{
		{ID: 1, Title: "OK Computer", Year: 1997, Studio: true}, {ID: 2, Title: "Kid A", Year: 2000, Studio: true}}}
	okc := 1
	an := newAnnotator(Target{Kind: media.Music, Artist: d}, release.DefaultPrefs(), noLanguages)
	flac := func(dir string, names ...string) slskd.Response {
		r := slskd.Response{Username: "peer", HasFreeUploadSlot: true, UploadSpeed: 2 << 20}
		for _, n := range names {
			r.Files = append(r.Files, slskd.File{Filename: dir + `\` + n, Size: 300e6, BitDepth: 16})
		}
		return r
	}
	for _, c := range []struct {
		r       slskd.Response
		title   string
		matches bool
	}{
		{flac(`Choko\J-Rock\Radiohead\Radiohead - OK Computer [NONE] (1997) (V0)`, "01. Airbag.flac"), "Radiohead - OK Computer [FLAC] [NONE] (1997) (V0)", true},
		{flac(`@@jshid\Music\Radiohead\1997 - OK Computer`, "01. Airbag.flac", "cover.jpg"), "Radiohead - OK Computer [FLAC]", true},
		{flac(`ulseek\ttat\[1997.05.21] Radiohead - OK Computer [CD][FLAC+CUE]`, "01.flac"), "Radiohead - OK Computer [FLAC] [CD][FLAC+CUE]", true},
		{flac(`Unorganized Downloads\OK Computer`, "01.flac"), "Unorganized Downloads - OK Computer [FLAC]", false},
	} {
		hits := soulseekReleases([]slskd.Response{c.r}, "Radiohead")
		if len(hits) != 1 || hits[0].result.Title != c.title {
			t.Errorf("%s: %+v", c.r.Files[0].Filename, hits)
			continue
		}
		rel := an.annotate(hits[0].result, nil)
		if got := !rel.Rejected && slices.Equal(rel.Covers, []int{okc}); got != c.matches {
			t.Errorf("%s: matches %v, want %v: %+v", c.title, got, c.matches, rel)
		}
	}
	// Disc folders are one release; a folder of pictures is none; an MP3
	// folder says its bitrate.
	r := flac(`Music\Radiohead\OK Computer`, `CD1\01.flac`, `CD2\01.flac`)
	r.Files = append(r.Files, slskd.File{Filename: `Music\Radiohead\Scans\front.jpg`, Size: 1e6},
		slskd.File{Filename: `Music\Radiohead\Kid A\01.mp3`, Size: 9e6, BitRate: 320})
	hits := soulseekReleases([]slskd.Response{r}, "Radiohead")
	if len(hits) != 2 || len(hits[0].src.Files) != 2 || hits[1].result.Title != "Radiohead - Kid A [MP3 320]" {
		t.Fatalf("grouping: %+v", hits)
	}
}

// fakeSlskd answers one search with a peer's album folder and serves its
// downloads, whose states the test sets.
type fakeSlskd struct {
	mu       sync.Mutex
	dir      string // the download folder, as slskd and roarr see it
	resp     []slskd.Response
	queued   []slskd.Transfer
	failFile string // a file whose transfer fails
}

func (f *fakeSlskd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/api/v0/searches":
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodDelete || r.Method == http.MethodPut:
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(p, "/responses"):
		_ = json.NewEncoder(w).Encode(f.resp)
	case strings.HasPrefix(p, "/api/v0/searches/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"isComplete": true, "responseCount": len(f.resp)})
	case p == "/api/v0/options":
		_ = json.NewEncoder(w).Encode(map[string]any{"directories": map[string]string{"downloads": f.dir}})
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v0/transfers/downloads/"):
		var files []slskd.File
		_ = json.NewDecoder(r.Body).Decode(&files)
		for i, fl := range files {
			f.queued = append(f.queued, slskd.Transfer{ID: string(rune('a' + i)), Filename: fl.Filename, Size: fl.Size, State: "Queued, Remotely"})
		}
		w.WriteHeader(http.StatusCreated)
	case strings.HasPrefix(p, "/api/v0/transfers/downloads/"):
		_ = json.NewEncoder(w).Encode(map[string]any{"directories": []any{map[string]any{"files": f.queued}}})
	default:
		http.NotFound(w, r)
	}
}

// finish completes every transfer: the files land in a folder named after
// the peer's folder, as slskd saves them.
func (f *fakeSlskd) finish(t *testing.T) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, tr := range f.queued {
		if winBase(tr.Filename) == f.failFile {
			f.queued[i].State = "Completed, Rejected"
			continue
		}
		p := filepath.Join(f.dir, winBase(winDir(tr.Filename)), winBase(tr.Filename))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(tr.Filename), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Truncate(p, tr.Size) // sparse: the size slskd reports
		f.queued[i].State, f.queued[i].BytesTransferred = "Completed, Succeeded", tr.Size
	}
}

// An album only a Soulseek peer has goes from the artist page to
// MUSIC_ROOT: the search finds the peer's folder beside Prowlarr, Get
// asks the peer for it, and roarr imports it when it arrives.
func TestSoulseekAlbumFromSearchToLibrary(t *testing.T) {
	dir := t.TempDir()
	// Two discs with tracks of the same name, and a cover the peer refuses.
	peerDir := `@@share\Music\Radiohead\1997 - OK Computer`
	fs := &fakeSlskd{dir: filepath.Join(dir, "slskd"), failFile: "cover.jpg", resp: []slskd.Response{{Username: "peer", HasFreeUploadSlot: true, UploadSpeed: 4 << 20, Files: []slskd.File{
		{Filename: peerDir + `\CD1\01.flac`, Size: 300e6}, {Filename: peerDir + `\CD2\01.flac`, Size: 400e6},
		{Filename: peerDir + `\cover.jpg`, Size: 1e5},
	}}}}
	sl := httptest.NewServer(fs)
	defer sl.Close()
	// Prowlarr without a music indexer: Soulseek alone answers.
	pr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("[]")) }))
	defer pr.Close()

	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Import = config.Import{Mode: "native", MusicRoot: filepath.Join(dir, "music")}
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{Settings: store, DataDir: filepath.Join(dir, "config"), details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}}
	prowlarr := arr.NewProwlarr(pr.URL, "k")
	a.clients = &Clients{Prowlarr: prowlarr, Search: search.NewEngine(prowlarr), Slskd: slskd.New(sl.URL, "k")}
	a.Native = newNative(a, filepath.Join(dir, "config"))
	a.Library = newLibrary(a)
	a.Verify = newVerification(a, filepath.Join(dir, "config"))
	a.MusicBrainz = musicbrainz.New(fakeMusicBrainz(t).URL)
	ctx := context.Background()
	soulseekWait = time.Second

	d, err := a.ArtistByMBID(ctx, media.Music, rhMBID)
	if err != nil {
		t.Fatal(err)
	}
	okc := d.Albums[0].ID
	var plan []string
	sess, err := a.Search(ctx, Target{Kind: media.Music, Artist: d}, Scope{Albums: []int{okc}}, func(ev SearchEvent) {
		for _, p := range ev.Indexers {
			plan = append(plan, p.Name)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	all := sess.All()
	if !slices.Contains(plan, "Soulseek") || len(all) != 1 || all[0].Rejected || !slices.Equal(all[0].Covers, []int{okc}) || all[0].Soulseek == nil {
		t.Fatalf("search: plan %v, releases %+v", plan, all)
	}
	rel := all[0]

	res, err := a.Grab(ctx, GrabRequest{Kind: media.Music, MBID: rhMBID, AlbumIDs: rel.Covers, Release: rel})
	if err != nil || !res.OK {
		t.Fatalf("grab: %+v, %v", res, err)
	}
	if len(fs.queued) != 3 {
		t.Fatalf("asked the peer for %d files", len(fs.queued))
	}
	a.Native.tick(ctx)
	if j := a.Native.Jobs()[0]; j.State == "failed" || j.QState != "queued by peer" {
		t.Fatalf("queued job: %+v", j)
	}
	fs.finish(t)
	a.Native.tick(ctx)
	album := filepath.Join(dir, "music", "Radiohead", "OK Computer (1997)")
	for n, size := range map[string]int64{"CD1/01.flac": 300e6, "CD2/01.flac": 400e6} {
		if st, err := os.Stat(filepath.Join(album, n)); err != nil || st.Size() != size {
			t.Errorf("%s not imported whole: %v", n, err)
		}
	}
	if j := a.Native.Jobs()[0]; j.State != "done" {
		t.Fatalf("job: %+v", j)
	}
	// Once done, the download goes: the next folder of the same name would
	// be renamed by slskd otherwise.
	a.Native.tick(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for fileExists(filepath.Join(fs.dir, "CD1", "01.flac")) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if fileExists(filepath.Join(fs.dir, "CD1", "01.flac")) {
		t.Error("the downloaded files stayed in slskd's folder")
	}
}

// A track the peer refuses fails the release, so roarr gets another.
func TestSoulseekRefusedTrackFailsTheRelease(t *testing.T) {
	dir := t.TempDir()
	fs := &fakeSlskd{dir: filepath.Join(dir, "slskd"), failFile: "02.flac"}
	sl := httptest.NewServer(fs)
	defer sl.Close()
	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	a := &App{Settings: store, DataDir: filepath.Join(dir, "config"), details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}}
	a.clients = &Clients{Slskd: slskd.New(sl.URL, "k")}
	a.Native = newNative(a, filepath.Join(dir, "config"))
	src := &SoulseekSource{User: "peer", Dir: `M\A`, Files: []slskd.File{{Filename: `M\A\01.flac`, Size: 9}, {Filename: `M\A\02.flac`, Size: 9}}}
	if err := a.C().Slskd.Enqueue(context.Background(), src.User, src.Files); err != nil {
		t.Fatal(err)
	}
	fs.finish(t)
	a.Native.Track(NativeJob{Hash: src.key(), Release: "A", Kind: media.Music, Soulseek: src})
	a.Native.tick(context.Background())
	if j := a.Native.Jobs()[0]; j.State != "failed" || !j.Bad || !strings.Contains(j.Message, "Rejected") {
		t.Fatalf("job: %+v", j)
	}
}

// A peer that failed is blocklisted, not every peer whose folder has the
// same name.
func TestSoulseekBlocklistIsPerPeer(t *testing.T) {
	b := openBlocklist(t.TempDir())
	files := []slskd.File{{Filename: `M\A\01.flac`, Size: 9}}
	bad, good := SoulseekSource{User: "a", Dir: `M\A`, Files: files}, SoulseekSource{User: "b", Dir: `M\A`, Files: files}
	b.Add(Blocked{Release: "Radiohead - A [FLAC]", Hash: bad.key(), Reason: "refused"})
	if r := b.annotate(Release{Title: "Radiohead - A [FLAC]", Soulseek: &good}); r.Rejected {
		t.Fatal("another peer's folder blocklisted")
	}
	if r := b.annotate(Release{Title: "Radiohead - A [FLAC]", Soulseek: &bad}); !r.Rejected {
		t.Fatal("the failed peer's folder offered again")
	}
	// The session keeps the copy that is not blocklisted.
	sess := newSession()
	sess.merge(Release{Key: "k", Seeders: 50, Rejected: true})
	if got, _ := sess.merge(Release{Key: "k", Seeders: 3}); got.Rejected {
		t.Fatal("a blocklisted copy kept over a good one")
	}
}

// A file of the same name already in slskd's folder is someone else's:
// slskd renamed this download's, so the job fails and leaves that file be.
func TestSoulseekLeavesAnotherDownloadsFile(t *testing.T) {
	dir := t.TempDir()
	fs := &fakeSlskd{dir: filepath.Join(dir, "slskd")}
	sl := httptest.NewServer(fs)
	defer sl.Close()
	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	a := &App{Settings: store, DataDir: filepath.Join(dir, "config"), details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}}
	a.clients = &Clients{Slskd: slskd.New(sl.URL, "k")}
	a.Native = newNative(a, filepath.Join(dir, "config"))
	other := filepath.Join(fs.dir, "A", "01.flac")
	_ = os.MkdirAll(filepath.Dir(other), 0o755)
	if err := os.WriteFile(other, []byte("another album's track"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := &SoulseekSource{User: "peer", Dir: `M\A`, Files: []slskd.File{{Filename: `M\A\01.flac`, Size: 9}}}
	fs.queued = []slskd.Transfer{{ID: "a", Filename: src.Files[0].Filename, Size: 9, State: "Completed, Succeeded", BytesTransferred: 9}}
	a.Native.Track(NativeJob{Hash: src.key(), Release: "A", Kind: media.Music, Soulseek: src})
	ctx := context.Background()
	a.Native.tick(ctx)
	if j := a.Native.Jobs()[0]; j.State != "failed" || len(j.Owned) != 0 {
		t.Fatalf("job: %+v", j)
	}
	a.Native.tick(ctx) // cleans up the failed job
	time.Sleep(100 * time.Millisecond)
	if !fileExists(other) {
		t.Fatal("cleanup deleted another download's file")
	}
	// A torrent that happens to have the Soulseek release's name is not
	// blocked by it.
	a.Native.blocklist.Add(Blocked{Release: "Radiohead - A [FLAC]", Hash: src.key(), Reason: "refused"})
	if r := a.Native.blocklist.annotate(Release{Title: "Radiohead - A [FLAC]"}); r.Rejected {
		t.Fatal("a torrent blocked by a Soulseek peer's entry")
	}
	if hits := soulseekReleases([]slskd.Response{{Username: "x", Files: []slskd.File{{Filename: `M\..\01.flac`, Size: 9}}}}, "M"); len(hits) != 0 {
		t.Fatalf("a path out of slskd's folder offered: %+v", hits)
	}
}
