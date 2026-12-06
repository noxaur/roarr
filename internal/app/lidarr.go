package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"sync"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/musicbrainz"
)

// With Lidarr, music is Lidarr's as shows are Sonarr's: an artist's id is
// Lidarr's, and its albums keep roarr's ids (the hash of their MusicBrainz
// release group), so search, matching and the page work as for roarr's own
// library. A grab maps them to Lidarr's album ids.

// lidarrArtist is the page of an artist in Lidarr.
func (a *App) lidarrArtist(ctx context.Context, id int) (*ArtistDetail, error) {
	c := a.C()
	if c.Lidarr == nil {
		return nil, fmt.Errorf("lidarr %w", ErrNotConfigured)
	}
	var (
		wg           sync.WaitGroup
		ar           arr.Artist
		albums       []arr.Album
		queue        []arr.QueueRecord
		errAr, errAl error
	)
	wg.Add(3)
	go func() { defer wg.Done(); ar, errAr = c.Lidarr.Artist(ctx, id) }()
	go func() { defer wg.Done(); albums, errAl = c.Lidarr.Albums(ctx, id) }()
	go func() { defer wg.Done(); queue, _ = c.Lidarr.Queue(ctx, "") }() // without it nothing shows as downloading
	wg.Wait()
	if err := errors.Join(errAr, errAl); err != nil {
		return nil, err
	}
	queued := map[int]bool{}
	for _, r := range queue {
		if r.ArtistID == id {
			queued[r.AlbumID] = true
		}
	}
	slices.SortStableFunc(albums, func(x, y arr.Album) int { return x.ReleaseDate.Compare(y.ReleaseDate) })
	d := &ArtistDetail{LibraryItem: artistItem(ar, albums), InLibrary: true, Overview: ar.Disambiguation, QualityProfileID: ar.QualityProfileID, Albums: []AlbumDetail{}}
	for _, al := range albums {
		on := albumComplete(al)
		// Albums and EPs, as roarr's own library lists; Lidarr's metadata
		// profile may add singles and broadcasts.
		if al.Statistics.TrackFileCount == 0 && al.AlbumType != "Album" && al.AlbumType != "EP" {
			continue
		}
		ad := AlbumDetail{ID: musicbrainz.AlbumID(al.ForeignAlbumID), MBID: al.ForeignAlbumID, Title: al.Title, Type: al.AlbumType, Studio: len(al.SecondaryTypes) == 0,
			Wanted: al.Monitored, Cover: musicbrainz.Cover(al.ForeignAlbumID), HasFile: on, Tracks: al.Statistics.TrackFileCount, Size: al.Statistics.SizeOnDisk, Queued: !on && queued[al.ID]}
		if !ad.Studio {
			ad.Type = al.SecondaryTypes[0]
		}
		if !al.ReleaseDate.IsZero() {
			ad.Year = al.ReleaseDate.Year()
		}
		if d.Poster == "" && ad.Studio {
			d.Poster = ad.Cover
		}
		d.Albums = append(d.Albums, ad)
	}
	return d, nil
}

// albumComplete reports whether every track of an album is on disk. Lidarr counts
// an album with some tracks missing as missing, and so does roarr.
func albumComplete(al arr.Album) bool {
	st := al.Statistics
	total := max(st.TotalTrackCount, st.TrackCount)
	if total == 0 {
		return st.TrackFileCount > 0
	}
	return st.TrackFileCount >= total
}

// grabAlbums sends a release to Lidarr, adding the artist first when it is
// not there. The albums it is for are monitored, so Lidarr takes it.
func (a *App) grabAlbums(ctx context.Context, g GrabRequest) (GrabResult, error) {
	c := a.C()
	if c.Lidarr == nil {
		return GrabResult{}, fmt.Errorf("lidarr %w", ErrNotConfigured)
	}
	if g.ArtistID == 0 && g.MBID != "" {
		if it, ok := a.Library.FindArtist(g.MBID); ok {
			g.ArtistID = it.ID
		}
	}
	albums := func(ctx context.Context) ([]arr.Album, error) { return c.Lidarr.Albums(ctx, g.ArtistID) }
	var have []arr.Album
	var err error
	if g.ArtistID == 0 {
		if g.MBID == "" {
			return GrabResult{}, errors.New("need the artist's MusicBrainz id to add it to Lidarr")
		}
		profile, root, err := defaults(ctx, c.Lidarr.Client, "Lossless")
		if err != nil {
			return GrabResult{}, err
		}
		metas, err := c.Lidarr.MetadataProfiles(ctx)
		if err != nil {
			return GrabResult{}, err
		}
		if len(metas) == 0 {
			return GrabResult{}, errors.New("lidarr needs at least one metadata profile")
		}
		ar, err := c.Lidarr.AddArtist(ctx, g.MBID, profile, metas[0].ID, root)
		if err != nil {
			return GrabResult{}, fmt.Errorf("adding artist to Lidarr: %w", err)
		}
		g.ArtistID = ar.ID
		slog.Info("added artist to lidarr", "artist", ar.ArtistName, "id", ar.ID)
		a.Library.Refresh(ctx)
		// Lidarr fills in a new artist's albums in a background refresh.
		have, err = await(ctx, albums, func(al []arr.Album) bool { return len(al) > 0 })
	} else {
		have, err = albums(ctx)
	}
	if err != nil {
		return GrabResult{}, err
	}
	byID := map[int]int{}
	for _, al := range have {
		byID[musicbrainz.AlbumID(al.ForeignAlbumID)] = al.ID
	}
	var want []int
	left := 0
	for _, id := range g.AlbumIDs {
		if l, ok := byID[id]; ok {
			want = append(want, l)
		} else {
			left++
		}
	}
	if len(want) == 0 {
		return GrabResult{}, errors.New("lidarr does not list these albums for the artist; its metadata profile may leave them out")
	}
	// Lidarr takes a release only for a monitored artist and album. An
	// artist added with monitor "none" is stored unmonitored; its new
	// albums stay unmonitored (monitorNewItems "none").
	if err := c.Lidarr.MonitorAlbums(ctx, want, true); err != nil {
		return GrabResult{}, fmt.Errorf("monitoring the albums in Lidarr: %w", err)
	}
	if err := c.Lidarr.SetMonitored(ctx, g.ArtistID, true); err != nil {
		return GrabResult{}, fmt.Errorf("monitoring the artist in Lidarr: %w", err)
	}
	res := GrabResult{ArtistID: g.ArtistID}
	if g.Force {
		hash, err := a.directAdd(ctx, c.Lidarr.Client, "musicCategory", g.Release, false)
		if err != nil {
			return GrabResult{}, err
		}
		res.OK, res.Via, res.Hash, res.Message = true, "qbittorrent", hash, "Sent straight to qBittorrent; Lidarr will import it."
	} else {
		push := pushFor(g.Release)
		push.ArtistID = g.ArtistID
		res, err = a.pushGrab(ctx, arrPush{
			cl: c.Lidarr.Client, app: "Lidarr", push: push,
			profile: func(ctx context.Context) (int, error) {
				ar, err := c.Lidarr.Artist(ctx, g.ArtistID)
				return ar.QualityProfileID, err
			},
			setProfile: func(ctx context.Context, id int) error { return c.Lidarr.SetQualityProfile(ctx, g.ArtistID, id) },
			anyway: func() (url.Values, map[string]any) {
				// One album has its own search; more are found by the artist's.
				if len(want) == 1 {
					return url.Values{"albumId": {strconv.Itoa(want[0])}}, map[string]any{"artistId": g.ArtistID, "albumId": want[0]}
				}
				return url.Values{"artistId": {strconv.Itoa(g.ArtistID)}}, map[string]any{"artistId": g.ArtistID}
			},
		}, g, res)
	}
	if res.OK && left > 0 {
		res.Message += fmt.Sprintf(" Lidarr does not list %d of the albums asked for (see its metadata profile), so it will not import them.", left)
	}
	return res, err
}
