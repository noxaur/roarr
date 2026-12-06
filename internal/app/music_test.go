package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/config"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/musicbrainz"
	"github.com/noxaur/roarr/internal/qbit"
	"github.com/noxaur/roarr/internal/release"
)

const rhMBID = "a74b1b7f-71a5-4011-9441-d0b5e4122711"

// fakeMusicBrainz answers the release-group browse for Radiohead.
func fakeMusicBrainz(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/release-group" || r.URL.Query().Get("artist") != rhMBID {
			http.NotFound(w, r)
			return
		}
		credit := `"artist-credit":[{"artist":{"id":"` + rhMBID + `","name":"Radiohead","life-span":{"begin":"1985"}}}]`
		_, _ = w.Write([]byte(`{"release-group-count":3,"release-groups":[
			{"id":"rg-kida","title":"Kid A","primary-type":"Album","first-release-date":"2000-10-02",` + credit + `},
			{"id":"rg-okc","title":"OK Computer","primary-type":"Album","first-release-date":"1997-05-21",` + credit + `},
			{"id":"rg-live","title":"I Might Be Wrong","primary-type":"Album","secondary-types":["Live"],"first-release-date":"2001-11-12",` + credit + `}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// An album goes from the artist page to MUSIC_ROOT through roarr itself,
// with IMPORT_MODE=arr: without Lidarr, roarr keeps the music.
func TestMusicAlbumFromSearchToLibrary(t *testing.T) {
	dir := t.TempDir()
	dl := filepath.Join(dir, "downloads")
	pack := "Radiohead - OK Computer (1997) [FLAC]"
	for name, body := range map[string]string{"01 - Airbag.flac": "t1", "02 - Paranoid Android.flac": "t2", "cover.jpg": "img", "rip.log": "log"} {
		p := filepath.Join(dl, pack, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const hash = "0123456789abcdef0123456789abcdef01234567"
	fq := &fakeQBit{prio: map[string]string{}, torrent: qbit.Torrent{Hash: hash, Name: pack, State: "uploading", Progress: 1, SavePath: "/downloads/"}}
	for i, n := range []string{"01 - Airbag.flac", "02 - Paranoid Android.flac", "cover.jpg", "rip.log"} {
		fq.files = append(fq.files, qbit.File{Index: i, Name: pack + "/" + n, Size: 2, Progress: 1, Priority: 1})
	}
	qb := httptest.NewServer(fq)
	defer qb.Close()

	store, err := config.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(func(s *config.Settings) {
		s.Import = config.Import{Mode: "arr", MusicRoot: filepath.Join(dir, "music"), PathMap: "/downloads=" + dl}
	}); err != nil {
		t.Fatal(err)
	}
	a := &App{Settings: store, DataDir: filepath.Join(dir, "config"), details: map[string]cachedDetail{}, Hooks: &importer.Hooks{}}
	a.clients = &Clients{QBit: qbit.New(qb.URL, "admin", "x")}
	a.Native = newNative(a, filepath.Join(dir, "config"))
	a.Library = newLibrary(a)
	a.MusicBrainz = musicbrainz.New(fakeMusicBrainz(t).URL)
	ctx := context.Background()

	d, err := a.ArtistByMBID(ctx, media.Music, rhMBID)
	if err != nil {
		t.Fatal(err)
	}
	if d.InLibrary || d.Title != "Radiohead" || len(d.Albums) != 3 || d.Albums[0].Title != "OK Computer" {
		t.Fatalf("artist page: %+v", d)
	}
	okc := d.Albums[0].ID

	an := newAnnotator(Target{Kind: media.Music, Artist: d}, release.DefaultPrefs(), noLanguages)
	seeders := 12
	rel := an.annotate(arr.SearchResult{Title: pack, Size: 400e6, Seeders: &seeders, Protocol: "torrent", MagnetURL: "magnet:?xt=urn:btih:" + hash}, nil)
	if rel.Rejected || !slices.Equal(rel.Covers, []int{okc}) || rel.Music == nil || rel.Music.Format != "FLAC" {
		t.Fatalf("album release: %+v", rel)
	}
	disc := an.annotate(arr.SearchResult{Title: "Radiohead - Discography [MP3 320]", Size: 500e6, Seeders: &seeders, Protocol: "torrent"}, nil)
	if want := []int{d.Albums[1].ID, okc}; disc.Rejected || len(disc.Covers) != 2 || !slices.Contains(disc.Covers, want[0]) || !slices.Contains(disc.Covers, want[1]) {
		t.Fatalf("discography covers studio albums only: %+v", disc)
	}
	if other := an.annotate(arr.SearchResult{Title: "Muse - OK Computer (1997) [FLAC]", Size: 400e6, Seeders: &seeders}, nil); !other.Rejected {
		t.Fatalf("another artist accepted: %+v", other)
	}
	an.torrentsOnly = true
	if nzb := an.annotate(arr.SearchResult{Title: pack, Size: 400e6, Protocol: "usenet"}, nil); !nzb.Rejected {
		t.Fatalf("usenet release accepted for music roarr downloads: %+v", nzb)
	}

	res, err := a.Grab(ctx, GrabRequest{Kind: media.Music, MBID: rhMBID, AlbumIDs: rel.Covers, Release: rel})
	if err != nil || !res.OK || res.Via != "roarr" || res.ArtistID == 0 {
		t.Fatalf("grab: %+v, %v", res, err)
	}
	album := filepath.Join(dir, "music", "Radiohead", "OK Computer (1997)")
	// One track still downloading holds the whole album back.
	fq.mu.Lock()
	fq.files[1].Progress = 0.5
	fq.mu.Unlock()
	a.Native.tick(ctx)
	if _, err := os.Stat(album); err == nil {
		t.Fatal("album imported before all of it finished")
	}
	fq.mu.Lock()
	fq.files[1].Progress = 1
	fq.mu.Unlock()
	a.Native.tick(ctx)

	for _, n := range []string{"01 - Airbag.flac", "02 - Paranoid Android.flac", "cover.jpg"} {
		if _, err := os.Stat(filepath.Join(album, n)); err != nil {
			t.Errorf("%s not imported: %v", n, err)
		}
	}
	if _, err := os.Stat(filepath.Join(album, "rip.log")); err == nil {
		t.Error("rip log imported")
	}
	if jobs := a.Native.Jobs(); len(jobs) != 1 || jobs[0].State != "done" {
		t.Fatalf("job: %+v", jobs)
	}

	d, err = a.Artist(ctx, media.Music, res.ArtistID)
	if err != nil {
		t.Fatal(err)
	}
	if !d.InLibrary || !d.Albums[0].HasFile || d.Albums[0].Tracks != 2 || d.Albums[1].HasFile {
		t.Fatalf("artist page after import: %+v", d.Albums)
	}
	items := a.Native.libraryItems(media.Music)
	if len(items) != 1 || items[0].Have != 1 || items[0].Total != 1 || !items[0].Monitored {
		t.Fatalf("library: %+v", items)
	}
	if a.LibraryApp(media.Music) != "roarr" {
		t.Fatalf("music is kept by %s", a.LibraryApp(media.Music))
	}
}
