package release

import (
	"slices"
	"testing"
)

func TestAmbiguousEpisodeSubtitle(t *testing.T) {
	for _, name := range []string{
		"Show.S01E02.The.Siege.Part.2.1080p.WEB-DL",
		"Show S01E02 Episode 02 1080p WEB",
		"Show 1x02 The Missing Link 1080p WEB",
		"Show S01E02 From Russia Without Love 1080p WEB",
		"Show S01E02 Only the Lonely 1080p WEB",
	} {
		got := Parse(name)
		if got.Title != "Show" || !slices.Equal(got.Seasons, []int{1}) || !slices.Equal(got.Episodes, []int{2}) || got.ScopeIssue != "" || got.IsPack() || got.Resolution != 1080 {
			t.Errorf("%s = %+v", name, got)
		}
	}
	for _, tail := range []string{
		"Part 2", "Part One", "The Siege Part 1 of 2", "The Siege Part 1 + Part 2",
		"Episode 3", "Episode 2-4", "Episode 2 WEB-DL + E03", "Episode 2 WEB + Pilot",
		"Episode 2 WEB [2/4]", "Episode 2 WEB and Another Show", "The Siege Part 1 WEB + Song",
		"The Missing Link + OVA", "The Missing Link WEB-DL + Extra", "The Missing Link WEB-DL Disc 2",
		"Special Features", "Special Episode", "Extra Material", "Only Promo", "Missing last minute",
		"The Siege Part 1 1080p + Pilot", "The Siege Part 1 1080p S02E01", "The Siege Part 1 1080p [03/04]",
		"The Siege Part 1 1080p + NCED", "The Siege Part 2 1080p - 03", "The Siege Part 2 WEB CD II",
	} {
		got := Parse("Show S01E02 " + tail + " 1080p WEB")
		if got.ScopeIssue == "" {
			t.Errorf("resolved %s as %+v", tail, got)
		}
	}
}

func TestAmbiguousSeasonOrCollection(t *testing.T) {
	for _, name := range []string{"Show S01 Disc 2", "Show S01 CD II", "Show S01 Parts 2 and 3", "Show S01 [Disc II]", "Show Season 1 Volume One", "Show Complete Series Disc 2", "Show S01 Volumes 3-5"} {
		got := Parse(name)
		if got.ScopeIssue == "" || got.FullSeason || got.Complete || got.Bundle != unbounded || got.SingleMovie() {
			t.Errorf("%s = %+v", name, got)
		}
	}
	for _, name := range []string{"Show S01 DVD9", "Show Season 1 DVD5", "Show S01 1080p WEB"} {
		if got := Parse(name); got.ScopeIssue != "" || !got.FullSeason {
			t.Errorf("%s = %+v", name, got)
		}
	}
	for _, name := range []string{"Saga Hostel", "Collection of 13 Classic Movies", "Show S12 Episodes 282 ao 28"} {
		if got := Parse(name); got.SingleMovie() || got.ScopeIssue == "" {
			t.Errorf("%s = %+v", name, got)
		}
	}
}

func TestTitleAfterReleaseTags(t *testing.T) {
	for _, name := range []string{"Show S01E02 HDTV-GRP+SYNc", "Show S01E02 720p x265-ABx+NVX+CW12"} {
		if got := Parse(name); got.ScopeIssue != "" || !slices.Equal(got.Episodes, []int{2}) {
			t.Errorf("%s = %+v", name, got)
		}
	}
	show := Show{Episodes: []Episode{{ID: 1, Season: 1, Number: 1}, {ID: 2, Season: 1, Number: 2}}}
	for _, name := range []string{
		"Show Complete Series 480p WEB-DL + The Other Story",
		"Show S01 1080p WEB + English + A Second Show",
		"Show S01 720p WEB + [別の作品]",
		"Show S01E02 1080p WEB + Commentary",
		"Show and Another Show 2 Complete Series",
		"Show Complete Series - All Episodes - A Different Series",
		"Show S01E02 WEB-DL-GRP+OVA",
		"Show S01E02 WEB-DL-GRP+SP",
		"Show S01E02 WEB-DL-GRP+The Other Story",
		"Sample Show S01 1080p WEB",
	} {
		if got := Selectable(Parse(name), show); len(got) > 0 {
			t.Errorf("%s selected %v", name, got)
		}
	}
	for _, name := range []string{
		"Show Complete Series HDR10+ BluRay 1080p",
		"Show S01 1080p English + German",
		"Show S01 1080p WEB-DL DD+ Atmos",
		"Show Complete Series 1080p + Subs",
		"Show S01 720p Dolby Vision + HDR10",
		"Show S01 720p Disney+ WEB-DL",
		"Show S01 [HDTV + AC3 + Spanish]",
	} {
		if got := Selectable(Parse(name), show); !slices.Equal(got, []int{1, 2}) {
			t.Errorf("%s selected %v", name, got)
		}
	}
}

func TestSubtitleContext(t *testing.T) {
	for _, title := range []string{
		"S01E02 Special Delivery", "S01E02 A Very Special Day", "1x2 The Morning",
		"S01E02 The Siege Part1", "S01E02 The Siege - Part 2", "S01E02 To the Summit",
		"S01E02 Episode #1.2", "S01E02 - Episode 1.02", "1x02 Episode 1.2",
		"S01E02 1080p WEB-DL-GRP + RBB", "S01E02 NTb+ION10+MiNX+Torrentgalaxy",
		"S01E02 The Siege Part 2 720p WEB-GRP+SYNC", "S01E02 TBS + BAMBOOZLE.English",
		"S01E02 Eng+Spa", "S01E02 JA+EN+PT+ES+RU",
	} {
		i := Parse("Show " + title + " 1080p WEB")
		if i.ScopeIssue != "" || i.Title != "Show" || !slices.Equal(i.Seasons, []int{1}) || !slices.Equal(i.Episodes, []int{2}) {
			t.Errorf("%q = %+v", title, i)
		}
	}
	for _, title := range []string{
		"1x2", "2x5 - Dual Audio 1080p", "2x5 - Two Discs", "4x4 Adventures WEB", "WEB 2x5 Audio 720p", "S01E02.5 Episode 1.2",
		"S01E02 Episode #2.2", "S01E02 Episode 1.3", "S01E02 - Episode 3", "S01E02 - Episode 2-111",
		"S01E02 Episode 1.2 720p E03", "S01E02 Episode #1.2 720p + Pilot", "S01E02 Episode #1.2 [2/4]",
		"S01E02 720p WEB + IT", "S01E02 720p WEB + DUNE", "S01E02 1080p WEB-GRP+LOST",
		"S01E02 720p WEB-GRP + SYNC + Song", "S01E02 JA+EN+PT+ES+RU+SP",
		"S01E02 Bonus Content", "S01E02 Christmas Special", "S01E02 Special Trailer",
		"S01E02 Special Delivery + Movie", "S01E02 Special Delivery WEB with the Pilot",
		"S01E02 The Siege Part 2 of 4", "S01E02 Part 2", "S01E02 Special Preview",
		"S01E02 Special Featurette", "S01E02 Special Episode", "S01E02 Special Features",
		"Complete Animated TV Series + Extras",
	} {
		if i := Parse("Show " + title); i.ScopeIssue == "" || i.SingleMovie() {
			t.Errorf("accepted %q as %+v", title, i)
		}
	}
	if i := Parse("Show 1x02 - Episode 2-111"); !slices.Equal(i.Episodes, []int{2}) || i.ScopeIssue == "" {
		t.Fatalf("expanded a repeated marker into a range: %+v", i)
	}
	for _, name := range []string{"Show S01 Episode 2 - Episode 5", "Show S01E02-E05"} {
		if i := Parse(name); i.ScopeIssue != "" || !slices.Equal(i.Episodes, []int{2, 3, 4, 5}) {
			t.Errorf("lost explicit range: %+v", i)
		}
	}
}

func TestWholeSeriesWithConjunction(t *testing.T) {
	for _, name := range []string{"Lake and Sky", "Lake & Sky", "Lake + Sky"} {
		i := Parse(name + " Complete Series 1080p")
		show := Show{Episodes: []Episode{{ID: 1, Season: 1, Number: 1}, {ID: 2, Season: 2, Number: 1}}}
		if !i.Complete || i.ScopeIssue != needsTitle || len(Selectable(i, show)) > 0 {
			t.Errorf("missing identity: %+v", i)
		}
		show.Titles = []string{"Lake", "Sky"}
		if len(Selectable(i, show)) > 0 {
			t.Errorf("combination accepted: %+v", i)
		}
		show.Titles = []string{name}
		if !slices.Equal(Selectable(i, show), []int{1, 2}) {
			t.Errorf("lost genuine title: %+v", i)
		}
		show.Partial = true
		if len(Selectable(i, show)) > 0 {
			t.Errorf("partial show accepted: %+v", i)
		}
	}
}

func TestEventAndMetadataBoundaries(t *testing.T) {
	for _, tag := range []string{"DSR", "XviD-GRP", "BBC 720p", "DivX", "HDTV", "ABC", "WEB-DL", "Netflix 720p", "H.265", "720p", "PDTV", "TVRip"} {
		for _, event := range []string{"Winter Special", "Charity Special", "Summer Special"} {
			if i := Parse("Show S02E05 " + event + " " + tag); i.ScopeIssue == "" {
				t.Errorf("event accepted as episode: %+v, %s", i, tag)
			}
		}
	}
	for _, name := range []string{"Show - 1x2 - A New Horizon", "Show 1x2 - Light Rain", "Show S01E02 - Episode 2 - 720p WEB", "Show S01E02 2160p WEB HDR10+.H.265-GRP"} {
		if i := Parse(name); i.ScopeIssue != "" || !slices.Equal(i.Episodes, []int{2}) {
			t.Errorf("missed %q: %+v", name, i)
		}
	}
	for _, name := range []string{"Show S01E02 HDR10+ H Other", "Show 4x4 - Off Road", "Show S01E02 - Episode 2 - 4", "Show S01E02 - Episode 2-111"} {
		if i := Parse(name); i.ScopeIssue == "" {
			t.Errorf("accepted %q", name)
		}
	}
}
