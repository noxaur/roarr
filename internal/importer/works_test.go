package importer

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/noxaur/roarr/internal/media"
)

func radiohead() Title {
	return Title{Kind: media.Music, Title: "Radiohead", Year: 1985, MBID: "a74b1b7f", Albums: []Album{
		{ID: 1, Title: "Pablo Honey", Year: 1993, Studio: true},
		{ID: 2, Title: "OK Computer", Year: 1997, Studio: true},
		{ID: 3, Title: "Kid A", Year: 2000, Studio: true},
	}}
}

func TestPlanWorks(t *testing.T) {
	type got struct {
		album  int
		within string
	}
	cases := []struct {
		name    string
		release string
		files   []string
		want    []got
		skipped int
	}{
		{
			name:    "one album, its folder named",
			release: "Radiohead - OK Computer (1997) [FLAC]",
			files:   []string{"Radiohead - OK Computer (1997) [FLAC]/01 - Airbag.flac", "Radiohead - OK Computer (1997) [FLAC]/cover.jpg", "Radiohead - OK Computer (1997) [FLAC]/rip.log"},
			want:    []got{{2, "01 - Airbag.flac"}, {2, "cover.jpg"}},
		},
		{
			name:    "one album, a folder that names nothing, disc folders",
			release: "Radiohead - OK Computer (1997) [FLAC]",
			files:   []string{"RH-OKC-FLAC/CD1/01 - Airbag.flac", "RH-OKC-FLAC/CD2/01 - Lull.flac"},
			want:    []got{{2, "CD1/01 - Airbag.flac"}, {2, "CD2/01 - Lull.flac"}},
		},
		{
			name:    "a single file, no folder",
			release: "Radiohead - Kid A (2000) [MP3 320]",
			files:   []string{"Everything In Its Right Place.mp3"},
			want:    []got{{3, "Everything In Its Right Place.mp3"}},
		},
		{
			name:    "discography: each album from its folder",
			release: "Radiohead - Discography (1993-2000) [FLAC]",
			files: []string{
				"Radiohead - Discography/1993 - Pablo Honey/01 - You.flac",
				"Radiohead - Discography/1997 - OK Computer/CD1/01 - Airbag.flac",
				"Radiohead - Discography/Kid A (2000)/01 - Everything.flac",
				"Radiohead - Discography/Kid A (2000)/folder.jpg",
				"Radiohead - Discography/2001 - Amnesiac/01 - Packt.flac",
				"Radiohead - Discography/Artwork/poster.jpg",
			},
			want:    []got{{1, "01 - You.flac"}, {2, "CD1/01 - Airbag.flac"}, {3, "01 - Everything.flac"}, {3, "folder.jpg"}},
			skipped: 1, // Amnesiac is not one of the artist's albums here
		},
	}
	for _, c := range cases {
		var src []SourceFile
		for _, f := range c.files {
			src = append(src, SourceFile{Rel: f})
		}
		ps, skips := PlanWorks(src, c.release, radiohead())
		var out []got
		for _, p := range ps {
			out = append(out, got{p.Episodes[0], p.Within})
		}
		if !reflect.DeepEqual(out, c.want) || len(skips) != c.skipped {
			t.Errorf("%s:\n got %v, %d skipped (%v)\nwant %v, %d skipped", c.name, out, len(skips), skips, c.want, c.skipped)
		}
	}
}

// A discography folder names the artist, not a self-titled album, so a
// folder inside it that names nothing is not that album.
func TestPlanMusicSelfTitledAlbum(t *testing.T) {
	art := Title{Kind: media.Music, Title: "Weezer", MBID: "w", Albums: []Album{{ID: 1, Title: "Weezer", Year: 1994, Studio: true}, {ID: 2, Title: "Pinkerton", Year: 1996, Studio: true}}}
	src := []SourceFile{{Rel: "Weezer - Discography [FLAC]/Unknown Folder/01.flac"}, {Rel: "Weezer - Discography [FLAC]/1996 - Pinkerton/01 - Tired of Sex.flac"}}
	ps, skips := PlanWorks(src, "Weezer - Discography [FLAC]", art)
	if len(ps) != 1 || ps[0].Episodes[0] != 2 || len(skips) != 1 {
		t.Fatalf("got %+v, skipped %v", ps, skips)
	}
	// The year before the name picks between two self-titled albums.
	art.Albums = append(art.Albums, Album{ID: 3, Title: "Weezer", Year: 2001, Studio: true})
	ps, _ = PlanWorks([]SourceFile{{Rel: "Weezer - Discography [FLAC]/2001 - Weezer/01 - Don't Let Go.flac"}}, "Weezer - Discography [FLAC]", art)
	if len(ps) != 1 || ps[0].Episodes[0] != 3 {
		t.Fatalf("2001 folder: %+v", ps)
	}
	art.Albums = art.Albums[:2]
	// A folder that is only the album's name still is that album.
	ps, _ = PlanWorks([]SourceFile{{Rel: "Weezer (1994)/01 - My Name Is Jonas.flac"}}, "Weezer - Discography [FLAC]", art)
	if len(ps) != 1 || ps[0].Episodes[0] != 1 {
		t.Fatalf("self-titled folder: %+v", ps)
	}
}

func TestImportMusicReplacesAWorseRelease(t *testing.T) {
	im, dir, _ := newImporter(t)
	im.cfg.MusicRoot = filepath.Join(dir, "music")
	art := radiohead()
	if err := im.store.PutTitle(art); err != nil {
		t.Fatal(err)
	}
	place := func(release, hash string, names ...string) []Result {
		var out []Result
		for _, n := range names {
			src := filepath.Join(dir, "dl", hash, n)
			write(t, src, release+n)
			res, err := im.Import(context.Background(), Request{Title: art, Release: release, Hash: hash,
				Placement: Placement{Video: SourceFile{Rel: n, Path: src}, Episodes: []int{2}, Within: n}})
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, res)
		}
		return out
	}
	album := filepath.Join(dir, "music", "Radiohead", "OK Computer (1997)")

	mp3 := place("Radiohead - OK Computer (1997) [MP3 320]", "aaa", "01 Airbag.mp3", "02 Paranoid Android.mp3")
	if mp3[0].Path != filepath.Join(album, "01 Airbag.mp3") || mp3[1].Skipped {
		t.Fatalf("first import: %+v", mp3)
	}

	// The same album in FLAC replaces every MP3, and its tracks do not
	// replace each other.
	flac := place("Radiohead - OK Computer (1997) [FLAC]", "bbb", "01 Airbag.flac", "02 Paranoid Android.flac")
	if len(flac[0].Replaced) != 2 || flac[1].Skipped || len(flac[1].Replaced) != 0 {
		t.Fatalf("flac import: %+v", flac)
	}
	ents, _ := os.ReadDir(album)
	if len(ents) != 2 || filepath.Ext(ents[0].Name()) != ".flac" {
		t.Fatalf("album folder holds %v", ents)
	}

	// A worse release afterwards is turned away.
	if again := place("Radiohead - OK Computer (1997) [MP3 V2]", "ccc", "01 Airbag.mp3"); !again[0].Skipped {
		t.Fatalf("worse release imported: %+v", again)
	}
	if got := im.Existing(art, 0, []int{2}); len(got) != 2 {
		t.Fatalf("existing: %v", got)
	}
}

// A work that leaves the metadata stays while it has files or was asked
// for; the rest go, as when the user changes their languages.
func TestPutTitleDropsWorksNobodyHas(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "library.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := Title{Kind: media.Audiobook, Title: "Brandon Sanderson", MBID: "Brandon Sanderson", Monitor: []int{2},
		Albums: []Album{{ID: 1, Title: "The Final Empire"}, {ID: 2, Title: "The Well of Ascension"}, {ID: 3, Title: "The Hero of Ages"}}}
	if err := s.PutTitle(old); err != nil {
		t.Fatal(err)
	}
	_ = s.Put(FileRecord{TitleKey: old.Key(), Episodes: []int{1}, Path: "/books/a.m4b"})
	fresh := old
	fresh.Albums = []Album{{ID: 4, Title: "El imperio final"}}
	if err := s.PutTitle(fresh); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Title(old.Key())
	var ids []int
	for _, a := range got.Albums {
		ids = append(ids, a.ID)
	}
	if !slices.Equal(ids, []int{4, 1, 2}) {
		t.Fatalf("works %v, want the new one, the one with files and the one asked for", ids)
	}
}
