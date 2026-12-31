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

func TestEpisodeSets(t *testing.T) {
	var show Show
	for sn, count := range []int{2, 5, 5, 5} {
		for n := 1; n <= count; n++ {
			show.Episodes = append(show.Episodes, Episode{ID: 100*sn + n, Season: sn, Number: n})
		}
	}
	sparse := []int{101, 103}
	gap := []int{101, 102, 103, 104, 105, 301, 302, 303, 304, 305}
	for _, tc := range []struct {
		tag  string
		want []int
	}{
		{"S01E01-03E05", []int{101, 102, 103, 105}},
		{"S01E01-E03E05", []int{101, 102, 103, 105}},
		{"S01E01E03-E05", []int{101, 103, 104, 105}},
		{"S01E01-E03-E05", []int{101, 102, 103, 104, 105}},
		{"S01E01+E03", sparse},
		{"S01 (01 and 03)", sparse},
		{"Season 1 (S01E01-E03)", []int{101, 102, 103}},
		{"[S01E01] [S02E01]", []int{101, 201}},
		{"S01-S03 except S01 (E02) + S03", []int{101, 103, 104, 105, 201, 202, 203, 204, 205}},
		{"S01E01,E03", sparse},
		{"S01E01.S01E03", sparse},
		{"S01E02-S01E04", []int{102, 103, 104}},
		{"S01E05+S02E01", []int{105, 201}},
		{"Season 1 Episodes 1 and 3", sparse},
		{"S01 + S02E01-E02", []int{101, 102, 103, 104, 105, 201, 202}},
		{"S01E01 + S03", []int{101, 301, 302, 303, 304, 305}},
		{"S01 & S03", gap},
		{"S01,S03", gap},
		{"S01 and S03", gap},
		{"Complete Series except S02", gap},
		{"S01-S03 except S02", gap},
		{"S01 except E03", []int{101, 102, 104, 105}},
		{"S01 except E02-E04", []int{101, 105}},
		{"S01 except unknown", nil},
		{"S01 Part 1", nil},
		{"S01 (Part 1)", nil},
		{"Season 1 (Part 1 - Episodes 1–3)", []int{101, 102, 103}},
		{"Complete Series S01 Part 1", nil},
		{"S01 (Episodes 1 and 3)", sparse},
		{"S01 (English)", []int{101, 102, 103, 104, 105}},
		{"S01E01-720", []int{101}},
		{"S01E01-E05 except E03", []int{101, 102, 104, 105}},
		{"Season 1 Part 1 (Episodes 01-03)", []int{101, 102, 103}},
		{"S01 (01-03)", []int{101, 102, 103}},
		{"S02 (01-03)", []int{201, 202, 203}},
		{"Special 02", []int{2}},
		{"S01 + S00", []int{1, 2, 101, 102, 103, 104, 105}},
	} {
		i := Parse("Show " + tc.tag + " 1080p WEB-DL")
		if got := Covers(i, show); i.Title != "Show" || !slices.Equal(got, tc.want) {
			t.Errorf("%q parsed title %q, covers %v, want %v", tc.tag, i.Title, got, tc.want)
		}
	}
}

func TestAbsoluteCoverage(t *testing.T) {
	show := Show{Anime: true, Episodes: []Episode{
		{ID: 12, Season: 1, Number: 2}, {ID: 21, Season: 2, Number: 1}, {ID: 1, Season: 0, Number: 1}, {ID: 11, Season: 1, Number: 1},
	}}
	check := func(tag string, want ...int) {
		t.Helper()
		i := Parse("[Grp] Show " + tag + " [1080p]")
		if got := Covers(i, show); i.Title != "Show" || !slices.Equal(got, want) {
			t.Errorf("%q parsed title %q, covers %v, want %v", tag, i.Title, got, want)
		}
	}
	check("- 03", 21)
	show.Partial = true
	check("- 03")
	show.Partial = false
	check("03", 21)
	check("e03", 21)
	check("(02-03)", 12, 21)
	check("(01-03) except #02", 11, 21)
	check("- 03 (S02E01)", 21)
	check("- 03 (S02E02)")
	show.Episodes[1].Absolute = 3
	check("- 02", 12)
	show.Episodes[1].Absolute = 720
	check("- 720", 21)
	check("- 02")
	show.Episodes[2].Absolute = 720
	check("- 720")
	check("S02 #720", 21)
	show.Episodes[2].Absolute = 16
	check("- 16", 1)
	show.Episodes[1].Absolute = 0
	show.Episodes[0].Number = 3
	check("- 03")
	show.Episodes[0].Number = 2
	show.Episodes[1].Season = 3
	check("- 03")
}

func TestAmbiguousSeasonNumber(t *testing.T) {
	s := Show{Anime: true, Episodes: []Episode{
		{ID: 21, Season: 2, Number: 1, Absolute: 6},
		{ID: 22, Season: 2, Number: 2, Absolute: 7},
		{ID: 26, Season: 2, Number: 6, Absolute: 11},
		{ID: 27, Season: 2, Number: 7, Absolute: 12},
	}}
	for name, want := range map[string][]int{
		"[Grp] Show S02 - 06 [1080p]":    nil,
		"[Grp] Show S02 - 06-07 [1080p]": nil,
		"[Grp] Show S02 #06 [1080p]":     {21},
		"[Grp] Show S02E06 [1080p]":      {26},
	} {
		if got := Covers(Parse(name), s); !slices.Equal(got, want) {
			t.Errorf("%s covers %v, want %v", name, got, want)
		}
	}
}
