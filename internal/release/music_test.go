package release

import (
	"slices"
	"testing"
)

func TestParseMusic(t *testing.T) {
	cases := []struct {
		in   string
		want Music
	}{
		{"Radiohead - OK Computer (1997) [FLAC]", Music{Artist: "Radiohead", Album: "OK Computer", Year: 1997, Format: "FLAC"}},
		{"Radiohead - OK Computer (1997) [FLAC 24-96]", Music{Artist: "Radiohead", Album: "OK Computer", Year: 1997, Format: "FLAC", HiRes: true}},
		{"Radiohead - Kid A [2000] [MP3 320]", Music{Artist: "Radiohead", Album: "Kid A", Year: 2000, Format: "MP3", Bitrate: "320"}},
		{"Radiohead – In Rainbows (2007) V0", Music{Artist: "Radiohead", Album: "In Rainbows", Year: 2007, Format: "MP3", Bitrate: "V0"}},
		{"Radiohead - Discography (1993-2016) [FLAC]", Music{Artist: "Radiohead", Year: 0, Discography: true, YearFrom: 1993, YearTo: 2016, Format: "FLAC"}},
		{"Taylor_Swift-1989-CD-FLAC-2014-PERFECT", Music{Artist: "Taylor Swift", Album: "1989", Year: 2014, Format: "FLAC", Source: "CD", Group: "PERFECT"}},
		{"Daft_Punk-Random_Access_Memories-WEB-2013-ENRiCH", Music{Artist: "Daft Punk", Album: "Random Access Memories", Year: 2013, Source: "WEB", Group: "ENRiCH"}},
		{"Pink Floyd - The Dark Side of the Moon (1973) [Vinyl 24bit-96kHz FLAC]", Music{Artist: "Pink Floyd", Album: "The Dark Side of the Moon", Year: 1973, Format: "FLAC", HiRes: true, Source: "Vinyl"}},
		{"Burial - Untrue 2007 FLAC", Music{Artist: "Burial", Album: "Untrue 2007", Year: 2007, Format: "FLAC"}},
	}
	for _, c := range cases {
		if got := ParseMusic(c.in); got != c.want {
			t.Errorf("%s\n got %+v\nwant %+v", c.in, got, c.want)
		}
	}
}

func TestAlbumsOf(t *testing.T) {
	a := Artist{Names: []string{"Radiohead"}, Albums: []Album{
		{ID: 1, Title: "Pablo Honey", Year: 1993, Studio: true},
		{ID: 2, Title: "OK Computer", Year: 1997, Studio: true},
		{ID: 3, Title: "OK Computer OKNOTOK 1997 2017", Year: 2017},
		{ID: 4, Title: "Kid A", Year: 2000, Studio: true},
		{ID: 5, Title: "I Might Be Wrong: Live Recordings", Year: 2001},
		{ID: 6, Title: "A Moon Shaped Pool", Year: 2016, Studio: true},
	}}
	cases := []struct {
		in   string
		want []int
	}{
		{"Radiohead - OK Computer (1997) [FLAC]", []int{2}},
		{"Radiohead - OK Computer OKNOTOK 1997 2017 (2017) [FLAC]", []int{3}},
		{"Radiohead - OK Computer (Collector's Edition) [FLAC]", []int{2}},
		{"Radiohead - Discography (1993-2000) [FLAC]", []int{1, 2, 4}},
		{"Radiohead - Discography [MP3 320]", []int{1, 2, 4, 6}},
		{"Radiohead - Amnesiac (2001) [FLAC]", nil},
	}
	for _, c := range cases {
		m := ParseMusic(c.in)
		if !a.ArtistMatches(m) {
			t.Errorf("%s: artist does not match", c.in)
		}
		if got := a.AlbumsOf(m); !slices.Equal(got, c.want) {
			t.Errorf("%s: albums %v, want %v", c.in, got, c.want)
		}
	}
	if a.ArtistMatches(ParseMusic("Radiohead Tribute Band - OK Computer [FLAC]")) {
		t.Error("another artist matched")
	}
	the := Artist{Names: []string{"The Beatles"}}
	if !the.ArtistMatches(ParseMusic("Beatles - Abbey Road (1969) [FLAC]")) {
		t.Error(`"The" should not matter`)
	}
}

func TestMusicRankPrefersLosslessThenBitrate(t *testing.T) {
	order := []string{
		"A - B [FLAC]",
		"A - B [FLAC 24-96]",
		"A - B [MP3 320]",
		"A - B [MP3 V2]",
		"A - B [MP3 128]",
	}
	for i := 1; i < len(order); i++ {
		if MusicRank(ParseMusic(order[i-1])) <= MusicRank(ParseMusic(order[i])) {
			t.Errorf("%s should rank above %s", order[i-1], order[i])
		}
	}
}

func TestScoreMusicRejectsTinyAlbums(t *testing.T) {
	m := ParseMusic("A - B (2001) [FLAC]")
	if v := ScoreMusic(Candidate{Title: "A - B", Size: 20e6, Seeders: 5}, m, DefaultPrefs(), 1); !v.Rejected {
		t.Errorf("20 MB FLAC album accepted: %+v", v)
	}
	if v := ScoreMusic(Candidate{Title: "A - B", Size: 300e6, Seeders: 5}, m, DefaultPrefs(), 1); v.Rejected || v.Score <= 0 {
		t.Errorf("300 MB FLAC album: %+v", v)
	}
}

func BenchmarkParseMusic(b *testing.B) {
	for i := 0; i < b.N; i++ {
		ParseMusic("Pink Floyd - The Dark Side of the Moon (1973) [Vinyl 24bit-96kHz FLAC]")
	}
}
