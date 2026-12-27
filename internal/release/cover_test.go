package release

import (
	"slices"
	"testing"
)

func TestTitleMatchesYearSuffix(t *testing.T) {
	for _, c := range []struct {
		parsed, title string
		year          int
		want          bool
	}{
		{"Cafe 2020", "The Café", 2020, true},
		{"Cafe", "The Café (2020)", 2020, true},
		{"Cafe", "The Café (2020)", 0, false},
		{"Cafe 2021", "Cafe", 2020, false},
		{"Cafe2020", "Cafe", 2020, false},
		{"Cafe 2020 2020", "Cafe", 2020, false},
		{"...", "!", 2020, false},
	} {
		if got := TitleMatches(c.parsed, []string{c.title}, c.year); got != c.want {
			t.Errorf("TitleMatches(%q, %q, %d) = %v, want %v", c.parsed, c.title, c.year, got, c.want)
		}
	}
}

func TestNamedCoverage(t *testing.T) {
	show := Show{Anime: true}
	for season := 1; season <= 3; season++ {
		for ep := 1; ep <= 5; ep++ {
			show.Episodes = append(show.Episodes, Episode{ID: season*100 + ep, Season: season, Number: ep, Absolute: (season-1)*5 + ep})
		}
	}
	for _, tc := range []struct {
		title string
		want  []int
	}{
		{"Show.S01E02.5.1.1080p.WEB-DL", []int{102}},
		{"Show S01E02 4 Things", []int{102}},
		{"Show S01E02-04", []int{102, 103, 104}},
		{"Show S01E02 - 04", []int{102, 103, 104}},
		{"Show S01E02 - E04", []int{102, 103, 104}},
		{"Show S01E02-1080p", []int{102}},
		{"Show S01E02 - 3.1GB", []int{102}},
		{"Show S01E02 - 5.1.1080p", []int{102}},
		{"Show.S01E02-04.3GB", []int{102, 103, 104}},
		{"Show Season 2 Episodes 3-4 1080p", []int{203, 204}},
		{"Show.Season.2.Episode.3.1GB", []int{203}},
		{"Show.Season.2.3GB", []int{201, 202, 203, 204, 205}},
		{"Show S01E01 E03", []int{101, 103}},
		{"Show Season 2 Episode 3 1080p", []int{203}},
		{"Show.Season.2.Ep.3", []int{203}},
		{"Show Seasons 1 & 3", []int{101, 102, 103, 104, 105, 301, 302, 303, 304, 305}},
		{"Show Season 1 and 3", []int{101, 102, 103, 104, 105, 301, 302, 303, 304, 305}},
		{"Show Season 1 + 3", []int{101, 102, 103, 104, 105, 301, 302, 303, 304, 305}},
		{"Show Seasons 1 to 3", []int{101, 102, 103, 104, 105, 201, 202, 203, 204, 205, 301, 302, 303, 304, 305}},
		{"Show Season 1-3 S01-S03 1080p", []int{101, 102, 103, 104, 105, 201, 202, 203, 204, 205, 301, 302, 303, 304, 305}},
		{"[Grp] Show Season 2 (01-05) [1080p]", nil},
		{"[Grp] Show S02 - 03 [1080p]", nil},
		{"[Grp] Show S02 - 06 [1080p]", []int{201}},
		{"[Grp] Show S02 - 12 [1080p]", nil},
		{"[Grp] Show Season 2 01~05 [1080p]", nil},
		{"[Grp] Show Season 2 06~08 [1080p]", []int{201, 202, 203}},
		{"[Grp] Show Season 2 (06-08) [1080p]", []int{201, 202, 203}},
		{"[Grp] Show 01~07 [1080p]", []int{101, 102, 103, 104, 105, 201, 202}},
	} {
		info := Parse(tc.title)
		if ids := Covers(info, show); info.Title != "Show" || !slices.Equal(ids, tc.want) {
			t.Errorf("%q: title %q, coverage %v, want %v", tc.title, info.Title, ids, tc.want)
		}
	}
	for i := range show.Episodes {
		show.Episodes[i].Absolute = 0
	}
	if ids := Covers(Parse("[Grp] Show Season 2 (01-05)"), show); len(ids) > 0 {
		t.Errorf("fell back to a different season: %v", ids)
	}
	for _, s := range []string{"[Grp] Show 2020~2022", "[Grp] Show 720~1080", "[Grp] Show - 01~1080", "[Grp] Show - 01~2021", "Film 01~12"} {
		if got := Parse(s); len(got.Absolute) != 0 {
			t.Errorf("treated %q as a batch: %v", s, got.Absolute)
		}
	}
}
