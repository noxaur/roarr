package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/musicbrainz"
)

// fakeLidarr keeps Radiohead (id 7) once it is added. A new artist's
// albums appear on the second listing, as Lidarr fills them in after the add.
type fakeLidarr struct {
	mu        sync.Mutex
	added     map[string]any
	listings  int
	monitored []int
	pushed    map[string]any
	history   []map[string]any
}

var lidarrAlbums = []map[string]any{
	{"id": 70, "artistId": 7, "title": "OK Computer", "foreignAlbumId": "rg-okc", "albumType": "Album", "secondaryTypes": []any{}, "releaseDate": "1997-05-21T00:00:00Z", "monitored": true,
		"statistics": map[string]any{"trackFileCount": 12, "trackCount": 12, "sizeOnDisk": 400e6}},
	{"id": 71, "artistId": 7, "title": "Kid A", "foreignAlbumId": "rg-kida", "albumType": "Album", "secondaryTypes": []any{}, "releaseDate": "2000-10-02T00:00:00Z", "monitored": false},
	{"id": 72, "artistId": 7, "title": "I Might Be Wrong", "foreignAlbumId": "rg-live", "albumType": "Album", "secondaryTypes": []any{map[string]any{"id": 6, "name": "Live"}}, "releaseDate": "2001-11-12T00:00:00Z", "monitored": true},
	{"id": 73, "artistId": 7, "title": "Creep", "foreignAlbumId": "rg-creep", "albumType": "Single", "secondaryTypes": []any{}, "releaseDate": "1992-09-21T00:00:00Z", "monitored": false},
}

func (f *fakeLidarr) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	artist := map[string]any{"id": 7, "artistName": "Radiohead", "sortName": "radiohead", "foreignArtistId": rhMBID, "monitored": true, "qualityProfileId": 1,
		"statistics": map[string]any{"sizeOnDisk": 400e6}}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/artist":
		if f.added == nil {
			send([]any{})
		} else {
			send([]any{artist})
		}
	case "GET /api/v1/artist/7":
		send(artist)
	case "GET /api/v1/artist/lookup":
		if r.URL.Query().Get("term") != "lidarr:"+rhMBID {
			http.Error(w, "bad term", 400)
			return
		}
		send([]any{map[string]any{"artistName": "Radiohead", "foreignArtistId": rhMBID}})
	case "POST /api/v1/artist":
		_ = json.NewDecoder(r.Body).Decode(&f.added)
		send(artist)
	case "GET /api/v1/qualityprofile":
		send([]any{map[string]any{"id": 1, "name": "Any"}, map[string]any{"id": 2, "name": "Lossless"}})
	case "GET /api/v1/metadataprofile":
		send([]any{map[string]any{"id": 4, "name": "Standard"}})
	case "GET /api/v1/rootfolder":
		send([]any{map[string]any{"id": 1, "path": "/music"}})
	case "GET /api/v1/album":
		f.listings++
		if f.added == nil || f.listings < 2 {
			send([]any{})
			return
		}
		send(lidarrAlbums)
	case "PUT /api/v1/album/monitor":
		var body struct {
			AlbumIDs []int `json:"albumIds"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.monitored = append(f.monitored, body.AlbumIDs...)
		send(map[string]any{})
	case "GET /api/v1/indexer":
		send([]any{})
	case "POST /api/v1/release/push":
		_ = json.NewDecoder(r.Body).Decode(&f.pushed)
		f.history = append(f.history, map[string]any{"id": 1, "sourceTitle": f.pushed["title"], "eventType": "grabbed", "date": time.Now().UTC()})
		send([]any{map[string]any{"approved": true}})
	case "GET /api/v1/history":
		send(map[string]any{"records": f.history})
	case "GET /api/v1/queue":
		send(map[string]any{"records": []any{map[string]any{"id": 1, "artistId": 7, "albumId": 71, "title": "Radiohead - Kid A"}}})
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 404)
	}
}

func lidarrApp(t *testing.T) (*App, *fakeLidarr) {
	f := &fakeLidarr{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	a := testApp(t, &Clients{Lidarr: arr.NewLidarr(srv.URL, "k")})
	a.Library = newLibrary(a)
	return a, f
}

// Getting an album of an artist Lidarr does not have adds the artist,
// waits for Lidarr to list its albums, monitors the one asked for and
// pushes the release to Lidarr.
func TestGrabAlbumAddsTheArtistToLidarr(t *testing.T) {
	defer func(w, p time.Duration) { refreshWait, refreshPoll = w, p }(refreshWait, refreshPoll)
	refreshWait, refreshPoll = time.Second, time.Millisecond
	a, f := lidarrApp(t)

	res, err := a.Grab(context.Background(), GrabRequest{Kind: media.Music, MBID: rhMBID, AlbumIDs: []int{musicbrainz.AlbumID("rg-kida")},
		Release: Release{Title: "Radiohead - Kid A (2000) [FLAC]", DownloadURL: "http://prowlarr/1/download"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Via != "lidarr" || res.ArtistID != 7 {
		t.Fatalf("grab = %+v", res)
	}
	if f.added["qualityProfileId"] != float64(2) || f.added["metadataProfileId"] != float64(4) || f.added["rootFolderPath"] != "/music" {
		t.Fatalf("added = %v", f.added)
	}
	if opts := f.added["addOptions"].(map[string]any); opts["monitor"] != "none" || opts["searchForMissingAlbums"] != false {
		t.Fatalf("add options = %v: Lidarr would search on its own", opts)
	}
	if !reflect.DeepEqual(f.monitored, []int{71}) {
		t.Fatalf("monitored %v, want Lidarr's Kid A (71)", f.monitored)
	}
	if f.pushed["artistId"] != float64(7) {
		t.Fatalf("pushed = %v", f.pushed)
	}
}

// The library lists a Lidarr artist with its albums on disk out of those
// on disk or monitored, and its page keeps roarr's album ids.
func TestLidarrArtistInLibraryAndPage(t *testing.T) {
	a, f := lidarrApp(t)
	f.added = map[string]any{}
	f.listings = 1
	ctx := context.Background()

	a.Library.Load(ctx)
	it, ok := a.Library.FindArtist(rhMBID)
	if !ok || it.Key != "music:7" || it.Have != 1 || it.Total != 2 {
		t.Fatalf("library item = %+v, %v", it, ok)
	}

	d, err := a.Artist(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id                    int
		title, typ            string
		studio, has, want, dl bool
	}
	var got []row
	for _, al := range d.Albums {
		got = append(got, row{al.ID, al.Title, al.Type, al.Studio, al.HasFile, al.Wanted, al.Queued})
	}
	want := []row{
		{musicbrainz.AlbumID("rg-okc"), "OK Computer", "Album", true, true, true, false},
		{musicbrainz.AlbumID("rg-kida"), "Kid A", "Album", true, false, false, true},
		{musicbrainz.AlbumID("rg-live"), "I Might Be Wrong", "Live", false, false, true, false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("albums\n got %v\nwant %v", got, want)
	}
	if d.Poster != musicbrainz.Cover("rg-okc") || !d.InLibrary {
		t.Fatalf("page = %+v", d.LibraryItem)
	}
}
