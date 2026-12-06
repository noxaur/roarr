package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/noxaur/roarr/internal/audible"
	"github.com/noxaur/roarr/internal/importer"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// Audiobooks are roarr's own library, as music without Lidarr is: an author
// is the title, its books are what a grab covers, and qBittorrent downloads
// into AUDIOBOOK_ROOT. Readarr, the *arr for books, is retired, so there is
// nothing else to keep them. An author's MBID is its name as Audible spells
// it: Audible's catalog lists books by author name, not by author page.

// AudiobooksEnabled reports whether roarr gets audiobooks: AUDIOBOOK_ROOT
// is set.
func (a *App) AudiobooksEnabled() bool { return a.Settings.Get().Import.AudiobookRoot != "" }

// authorTitle loads an author and its books from Audible, in the languages
// the user understands.
func (a *App) authorTitle(ctx context.Context, name string) (importer.Title, string, error) {
	ps, err := a.Audible.ByAuthor(ctx, name)
	if err != nil {
		return importer.Title{}, "", fmt.Errorf("looking up the author: %w", err)
	}
	t := importer.Title{Kind: media.Audiobook, Title: name, MBID: name, MetaAt: time.Now().UTC().Format(time.RFC3339)}
	for _, b := range audible.Books(ps, name, a.Settings.Get().Prefs.Languages) {
		t.Albums = append(t.Albums, importer.Album{ID: b.ID, MBID: b.ASIN, Title: b.Title, Year: b.Year, Studio: b.Own,
			Series: b.Series, Narrators: b.Narrators, Minutes: b.Minutes, Cover: b.Cover})
	}
	return t, "", nil
}

// DiscoverAudiobooks finds authors on Audible by an author's name or a
// book's title. Each author shows the books that matched.
func (a *App) DiscoverAudiobooks(ctx context.Context, q string) ([]DiscoverItem, error) {
	if !a.AudiobooksEnabled() {
		return nil, fmt.Errorf("audiobooks %w (set AUDIOBOOK_ROOT)", ErrNotConfigured)
	}
	ps, err := a.Audible.Search(ctx, q)
	if err != nil {
		return nil, err
	}
	langs := a.Settings.Get().Prefs.Languages
	var out []DiscoverItem
	books := map[string][]string{}
	for _, p := range ps {
		if p.ContentType != "Product" || !p.InLanguage(langs) {
			continue
		}
		for _, au := range p.Authors {
			if !p.Author(au.Name) {
				continue // a translator or the writer of a foreword
			}
			k := release.Normalize(au.Name)
			if _, ok := books[k]; !ok {
				it := DiscoverItem{Kind: media.Audiobook, Title: au.Name, MBID: au.Name, Poster: p.Cover(), Work: p.Title}
				t := importer.Title{Kind: media.Audiobook, MBID: au.Name}
				if _, ok := a.Native.store.Title(t.Key()); ok {
					it.InLibrary, it.LibraryID = true, NativeID(t)
				}
				out = append(out, it)
			}
			if len(books[k]) < 3 && !slices.Contains(books[k], p.Title) {
				books[k] = append(books[k], p.Title)
			}
		}
	}
	for i := range out {
		out[i].Overview = strings.Join(books[release.Normalize(out[i].Title)], ", ")
	}
	return out, nil
}
