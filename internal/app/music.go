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
// it. With Lidarr see lidarr.go. Audiobooks work the same way, with authors
// and books (audiobook.go); what is here serves both.

// musicIDBase offsets the library id of an artist or author (the hash of
// its MBID) past every TMDB and TVDB based id.
const musicIDBase = 1 << 32

// musicMetaMaxAge is how long a stored album or book list is used before
// its source is asked again.
const musicMetaMaxAge = 24 * time.Hour

// MusicEnabled reports whether roarr gets music: MUSIC_ROOT is set or
// Lidarr keeps it.
func (a *App) MusicEnabled() bool {
	return a.Settings.Get().Import.MusicRoot != "" || a.C().Lidarr != nil
}

// ArtistDetail is an artist or author page.
type ArtistDetail struct {
	LibraryItem
	InLibrary        bool          `json:"inLibrary"`
	Overview         string        `json:"overview,omitempty"`
	QualityProfileID int           `json:"qualityProfileId,omitempty"` // Lidarr's
	Albums           []AlbumDetail `json:"albums"`
}

// AlbumDetail is one album on an artist page, or one book on an author's.
type AlbumDetail struct {
	ID        int                `json:"id"`
	MBID      string             `json:"mbid"`
	Title     string             `json:"title"`
	Year      int                `json:"year,omitempty"`
	Type      string             `json:"type,omitempty"` // Album, EP, Live, Compilation, ...
	Studio    bool               `json:"studio"`
	Series    []release.InSeries `json:"series,omitempty"`
	Narrators []string           `json:"narrators,omitempty"`
	Minutes   int                `json:"minutes,omitempty"`
	Wanted    bool               `json:"wanted,omitempty"` // asked for once: missing when not on disk
	Cover     string             `json:"cover,omitempty"`
	HasFile   bool               `json:"hasFile"`
	Tracks    int                `json:"tracks,omitempty"` // on disk; with HasFile false, an album with tracks missing
	Size      int64              `json:"size,omitempty"`
	Queued    bool               `json:"queued,omitempty"`
}

// creatorTitle loads an artist and its albums, or an author and its books.
func (a *App) creatorTitle(ctx context.Context, kind media.Kind, ref string) (importer.Title, string, error) {
	if kind == media.Audiobook {
		return a.authorTitle(ctx, ref)
	}
	return a.musicTitle(ctx, ref)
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

// trackedArtist returns the stored artist or author with mbid, its works
// reloaded when they are older than musicMetaMaxAge. A failed reload keeps
// the stored list.
func (a *App) trackedArtist(ctx context.Context, kind media.Kind, mbid string) (importer.Title, bool) {
	key := importer.Title{Kind: kind, MBID: mbid}.Key()
	t, ok := a.Native.store.Title(key)
	if at, err := time.Parse(time.RFC3339, t.MetaAt); !ok || err == nil && time.Since(at) < musicMetaMaxAge {
		return t, ok
	}
	if err := a.reloadArtist(ctx, t); err != nil {
		slog.Warn("works not reloaded", "kind", kind, "title", t.Title, "err", err)
		return t, true
	}
	t, _ = a.Native.store.Title(key)
	return t, true
}

// reloadArtist loads a stored artist's albums, or an author's books, again.
// The name stays, so its folder does not move.
func (a *App) reloadArtist(ctx context.Context, t importer.Title) error {
	fresh, _, err := a.creatorTitle(ctx, t.Kind, t.MBID)
	if err != nil {
		return err
	}
	a.Native.keepName(&fresh)
	// A work that left the metadata stays while files of it are on disk,
	// placed by roarr or not; the store keeps those roarr placed or that
	// were asked for.
	for _, f := range a.Native.Importer().OnDisk(t) {
		if len(f.Episodes) != 1 {
			continue
		}
		if _, ok := fresh.Album(f.Episodes[0]); !ok {
			if al, ok := t.Album(f.Episodes[0]); ok {
				fresh.Albums = append(fresh.Albums, al)
			}
		}
	}
	return a.Native.store.PutTitle(fresh)
}

// Artist is the page of an artist or author in the library, by library id.
func (a *App) Artist(ctx context.Context, kind media.Kind, id int) (*ArtistDetail, error) {
	if !a.nativeLib(kind) {
		return a.lidarrArtist(ctx, id)
	}
	t, err := a.Native.titleByID(kind, id)
	if err != nil {
		return nil, err
	}
	t, _ = a.trackedArtist(ctx, kind, t.MBID)
	return a.Native.artistDetail(t, true, ""), nil
}

// ArtistByMBID is the page of any artist or author, in the library or not.
func (a *App) ArtistByMBID(ctx context.Context, kind media.Kind, mbid string) (*ArtistDetail, error) {
	if !a.nativeLib(kind) {
		if it, ok := a.Library.FindArtist(mbid); ok {
			return a.lidarrArtist(ctx, it.ID)
		}
	} else if t, ok := a.trackedArtist(ctx, kind, mbid); ok {
		return a.Native.artistDetail(t, true, ""), nil
	}
	t, about, err := a.creatorTitle(ctx, kind, mbid)
	if err != nil {
		return nil, err
	}
	return a.Native.artistDetail(t, false, about), nil
}

// workCover is the cover of an album or book.
func workCover(al importer.Album) string {
	if al.Cover != "" {
		return al.Cover
	}
	return musicbrainz.Cover(al.MBID)
}

// artistDetail shows which works of t are on disk and downloading.
func (n *Native) artistDetail(t importer.Title, inLib bool, about string) *ArtistDetail {
	d := &ArtistDetail{LibraryItem: n.libraryItem(t), InLibrary: inLib, Overview: about}
	for _, al := range t.Albums {
		if d.Poster == "" && al.Studio { // neither source has pictures of artists
			d.Poster = workCover(al)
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
			Series: al.Series, Narrators: al.Narrators, Minutes: al.Minutes,
			Wanted: slices.Contains(t.Monitor, al.ID), Cover: workCover(al), HasFile: h.tracks > 0, Tracks: h.tracks, Size: h.size, Queued: h.tracks == 0 && queued[[2]int{0, al.ID}]})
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

// creatorTarget resolves a music or audiobook grab: the artist or author,
// stored with its works.
func (a *App) creatorTarget(ctx context.Context, g GrabRequest) (*nativeTarget, error) {
	if root, setting := a.Native.Importer().Config().Root(g.Kind); root == "" {
		return nil, fmt.Errorf("roarr needs a %s library folder: set %s", g.Kind, setting)
	}
	mbid := g.MBID
	if g.ArtistID > 0 {
		if t, err := a.Native.titleByID(g.Kind, g.ArtistID); err == nil {
			mbid = t.MBID
		}
	}
	if mbid == "" {
		return nil, errors.New("need the artist's MusicBrainz id or the author's name")
	}
	t, ok := a.trackedArtist(ctx, g.Kind, mbid)
	if !ok {
		var err error
		if t, _, err = a.creatorTitle(ctx, g.Kind, mbid); err != nil {
			return nil, err
		}
	}
	tg := &nativeTarget{Title: t, Href: "/" + string(g.Kind) + "/" + strconv.Itoa(NativeID(t))}
	for _, id := range g.AlbumIDs {
		if al, ok := t.Album(id); ok {
			tg.Wanted = append(tg.Wanted, [2]int{0, id})
			if tg.Poster == "" {
				tg.Poster = workCover(al)
			}
		}
	}
	if len(tg.Wanted) == 0 {
		return nil, fmt.Errorf("none of these works is %s's", t.Title)
	}
	return tg, nil
}

// artistForMatching converts an artist page into the release package's
// matching model.
func artistForMatching(d *ArtistDetail) release.Artist {
	a := release.Artist{Names: append([]string{d.Title}, d.Aliases...)}
	for _, al := range d.Albums {
		a.Albums = append(a.Albums, release.Album{ID: al.ID, Title: al.Title, Year: al.Year, Studio: al.Studio, Series: al.Series})
	}
	return a
}
