package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/musicbrainz"
	"github.com/noxaur/roarr/internal/release"
)

// Without Lidarr, music is roarr's own library, as native mode is for shows
// and movies: an artist is the title, its albums (MusicBrainz release
// groups) are what a grab covers, and qBittorrent downloads into
// MUSIC_ROOT. It works in either IMPORT_MODE, since nothing else could keep
// it. With Lidarr see lidarr.go.

// musicIDBase offsets the library id of an artist (the hash of its
// MusicBrainz id) past every TMDB and TVDB based id.
const musicIDBase = 1 << 32

// musicMetaMaxAge is how long a stored album list is used before
// MusicBrainz is asked again.
const musicMetaMaxAge = 24 * time.Hour

// MusicEnabled reports whether roarr gets music: MUSIC_ROOT is set or
// Lidarr keeps it.
func (a *App) MusicEnabled() bool {
	return a.Settings.Get().Import.MusicRoot != "" || a.C().Lidarr != nil
}

// ArtistDetail is an artist page.
type ArtistDetail struct {
	LibraryItem
	InLibrary        bool          `json:"inLibrary"`
	Overview         string        `json:"overview,omitempty"`
	QualityProfileID int           `json:"qualityProfileId,omitempty"` // Lidarr's
	Albums           []AlbumDetail `json:"albums"`
}

// AlbumDetail is one album on an artist page.
type AlbumDetail struct {
	ID      int    `json:"id"`
	MBID    string `json:"mbid"`
	Title   string `json:"title"`
	Year    int    `json:"year,omitempty"`
	Type    string `json:"type,omitempty"` // Album, EP, Live, Compilation, ...
	Studio  bool   `json:"studio"`
	Wanted  bool   `json:"wanted,omitempty"` // asked for once: missing when not on disk
	Cover   string `json:"cover,omitempty"`
	HasFile bool   `json:"hasFile"`
	Tracks  int    `json:"tracks,omitempty"` // on disk; with HasFile false, an album with tracks missing
	Size    int64  `json:"size,omitempty"`
	Queued  bool   `json:"queued,omitempty"`
}

// musicTitle loads an artist and its albums from MusicBrainz.
func (a *App) musicTitle(ctx context.Context, mbid string) (importer.Title, string, error) {
	ar, albums, err := a.MusicBrainz.Discography(ctx, mbid)
	if err != nil {
		return importer.Title{}, "", fmt.Errorf("looking up the artist: %w", err)
	}
	t := importer.Title{Kind: media.Music, Title: ar.Name, Year: ar.Year(), MBID: mbid, Aliases: ar.AliasNames(), MetaAt: time.Now().UTC().Format(time.RFC3339)}
	for _, al := range albums {
		t.Albums = append(t.Albums, importer.Album{ID: musicbrainz.AlbumID(al.ID), MBID: al.ID, Title: al.Title, Year: al.Year(), Type: al.Kind(), Studio: al.Studio()})
	}
	return t, ar.Disambiguation, nil
}

// trackedArtist returns the stored artist with mbid, its album list
// reloaded when it is older than musicMetaMaxAge. A failed reload keeps the
// stored list.
func (a *App) trackedArtist(ctx context.Context, mbid string) (importer.Title, bool) {
	key := importer.Title{Kind: media.Music, MBID: mbid}.Key()
	t, ok := a.Native.store.Title(key)
	if at, err := time.Parse(time.RFC3339, t.MetaAt); !ok || err == nil && time.Since(at) < musicMetaMaxAge {
		return t, ok
	}
	if err := a.reloadArtist(ctx, t); err != nil {
		slog.Warn("music: album list not reloaded", "artist", t.Title, "err", err)
		return t, true
	}
	t, _ = a.Native.store.Title(key)
	return t, true
}

// reloadArtist loads a stored artist's albums from MusicBrainz again. The
// name stays, so its folder does not move.
func (a *App) reloadArtist(ctx context.Context, t importer.Title) error {
	fresh, _, err := a.musicTitle(ctx, t.MBID)
	if err != nil {
		return err
	}
	a.Native.keepName(&fresh)
	return a.Native.store.PutTitle(fresh)
}

// Artist is the page of an artist in the library, by library id.
func (a *App) Artist(ctx context.Context, id int) (*ArtistDetail, error) {
	if !a.nativeLib(media.Music) {
		return a.lidarrArtist(ctx, id)
	}
	t, err := a.Native.titleByID(media.Music, id)
	if err != nil {
		return nil, err
	}
	t, _ = a.trackedArtist(ctx, t.MBID)
	return a.Native.artistDetail(t, true, ""), nil
}

// ArtistByMBID is the page of any artist, in the library or not.
func (a *App) ArtistByMBID(ctx context.Context, mbid string) (*ArtistDetail, error) {
	if !a.nativeLib(media.Music) {
		if it, ok := a.Library.FindArtist(mbid); ok {
			return a.lidarrArtist(ctx, it.ID)
		}
	} else if t, ok := a.trackedArtist(ctx, mbid); ok {
		return a.Native.artistDetail(t, true, ""), nil
	}
	t, about, err := a.musicTitle(ctx, mbid)
	if err != nil {
		return nil, err
	}
	return a.Native.artistDetail(t, false, about), nil
}

// artistDetail shows which albums of t are on disk and downloading.
func (n *Native) artistDetail(t importer.Title, inLib bool, about string) *ArtistDetail {
	d := &ArtistDetail{LibraryItem: n.libraryItem(t), InLibrary: inLib, Overview: about}
	for _, al := range t.Albums {
		if d.Poster == "" && al.Studio { // MusicBrainz has no artist pictures
			d.Poster = musicbrainz.Cover(al.MBID)
		}
	}
	type disk struct {
		tracks int
		size   int64
	}
	have := map[int]disk{}
	if inLib {
		for _, f := range n.Importer().OnDisk(t) {
			if len(f.Episodes) == 1 && importer.IsAudio(f.Path) {
				h := have[f.Episodes[0]]
				h.tracks++
				h.size += f.Size
				have[f.Episodes[0]] = h
			}
		}
	}
	queued := n.queued(t.Key())
	for _, al := range t.Albums {
		h := have[al.ID]
		d.Albums = append(d.Albums, AlbumDetail{ID: al.ID, MBID: al.MBID, Title: al.Title, Year: al.Year, Type: al.Type, Studio: al.Studio,
			Wanted: slices.Contains(t.Monitor, al.ID), Cover: musicbrainz.Cover(al.MBID), HasFile: h.tracks > 0, Tracks: h.tracks, Size: h.size, Queued: h.tracks == 0 && queued[[2]int{0, al.ID}]})
	}
	return d
}

// artistState counts the albums of t on disk, out of those on disk or
// asked for. An album nobody asked for is not missing.
func (n *Native) artistState(t importer.Title) (have, total int, size int64) {
	on := map[int]bool{}
	for _, f := range n.Importer().OnDisk(t) {
		if len(f.Episodes) == 1 {
			on[f.Episodes[0]] = true
			size += f.Size
		}
	}
	for _, al := range t.Albums {
		if on[al.ID] {
			have++
		}
		if on[al.ID] || slices.Contains(t.Monitor, al.ID) {
			total++
		}
	}
	return have, total, size
}

// missingAlbums are the albums of d to get when none are named: those asked
// for and not on disk, or for an artist nobody got anything of, its studio
// albums.
func missingAlbums(d *ArtistDetail) []int {
	asked := slices.ContainsFunc(d.Albums, func(al AlbumDetail) bool { return al.Wanted })
	var out []int
	for _, al := range d.Albums {
		if (al.Wanted || !asked && al.Studio) && !al.HasFile && !al.Queued {
			out = append(out, al.ID)
		}
	}
	return out
}

// DiscoverMusic finds artists by name on MusicBrainz.
func (a *App) DiscoverMusic(ctx context.Context, q string) ([]DiscoverItem, error) {
	if !a.MusicEnabled() {
		return nil, fmt.Errorf("music %w (set MUSIC_ROOT or connect Lidarr)", ErrNotConfigured)
	}
	found, err := a.MusicBrainz.SearchArtists(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]DiscoverItem, 0, len(found))
	for _, ar := range found {
		it := DiscoverItem{Kind: media.Music, Title: ar.Name, Year: ar.Year(), Overview: ar.Disambiguation, MBID: ar.ID}
		t := importer.Title{Kind: media.Music, MBID: ar.ID}
		if !a.nativeLib(media.Music) {
			if li, ok := a.Library.FindArtist(ar.ID); ok {
				it.InLibrary, it.LibraryID = true, li.ID
			}
		} else if _, ok := a.Native.store.Title(t.Key()); ok {
			it.InLibrary, it.LibraryID = true, NativeID(t)
		}
		out = append(out, it)
	}
	return out, nil
}

// musicTarget resolves a music grab: the artist, stored with its albums.
func (a *App) musicTarget(ctx context.Context, g GrabRequest) (*nativeTarget, error) {
	if a.Settings.Get().Import.MusicRoot == "" {
		return nil, errors.New("roarr needs a music library folder: set MUSIC_ROOT")
	}
	mbid := g.MBID
	if g.ArtistID > 0 {
		if t, err := a.Native.titleByID(media.Music, g.ArtistID); err == nil {
			mbid = t.MBID
		}
	}
	if mbid == "" {
		return nil, errors.New("need the artist's MusicBrainz id")
	}
	t, ok := a.trackedArtist(ctx, mbid)
	if !ok {
		var err error
		if t, _, err = a.musicTitle(ctx, mbid); err != nil {
			return nil, err
		}
	}
	tg := &nativeTarget{Title: t, Href: "/music/" + strconv.Itoa(NativeID(t))}
	for _, id := range g.AlbumIDs {
		if al, ok := t.Album(id); ok {
			tg.Wanted = append(tg.Wanted, [2]int{0, id})
			if tg.Poster == "" {
				tg.Poster = musicbrainz.Cover(al.MBID)
			}
		}
	}
	if len(tg.Wanted) == 0 {
		return nil, errors.New("none of these albums is the artist's")
	}
	return tg, nil
}

// artistForMatching converts an artist page into the release package's
// matching model.
func artistForMatching(d *ArtistDetail) release.Artist {
	a := release.Artist{Names: append([]string{d.Title}, d.Aliases...)}
	for _, al := range d.Albums {
		a.Albums = append(a.Albums, release.Album{ID: al.ID, Title: al.Title, Year: al.Year, Studio: al.Studio})
	}
	return a
}
