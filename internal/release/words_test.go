package release

import (
	"slices"
	"testing"
)

func TestCaptionCaseAndClaims(t *testing.T) {
	for _, suffix := range []string{"SPECIAL DELIVERY", "Special Delivery", "SPECIAL CIRCUMSTANCES", "A SPECIAL INVITATION", "TO LIVE IS TO SUFFER", "Episode #2.3 DSR", "Episode 2.03 BBC", "Episode 3 XviD", "Pilot 1080p HDR10+.DD5.1", "After Hours 1080p DISC WEB-DL"} {
		q := Parse("Riverbank.S02E03." + suffix)
		if q.ScopeIssue != "" || q.Bundle != "" || !slices.Equal(q.Episodes, []int{3}) || !slices.Equal(q.Seasons, []int{2}) {
			t.Errorf("%s: %+v", suffix, q)
		}
	}
	for _, suffix := range []string{"WINTER SPECIAL XVID", "SUMMER SPECIAL DSR", "SPECIAL BROADCAST", "SPECIAL NEWS", "SPECIAL FEATURES", "SPECIAL INTERVIEW", "SPECIAL DELIVERY + S03", "Special Counsel + OAD", "Episode #2.3 WEB + Pilot", "Episode 2.04 BBC", "Episode 3 XviD + E09", "Episode 3 HDTV + A Second Title", "A SPECIAL INVITATION 1080p WEB-DL-GRP+LOST", "SPECIAL DELIVERY HDR10+MOVIE", "TO LIVE OR TO DIE + E08"} {
		q := Parse("Riverbank.S02E03." + suffix)
		if q.ScopeIssue == "" {
			t.Errorf("unqualified %+v for %q", q, suffix)
		}
	}
}

func TestSeasonCountsAndBareBatches(t *testing.T) {
	for _, name := range []string{"Riverbank All 3 Season Complete", "Riverbank Both 2 Season 1080p", "Riverbank Complete 5 Season Series", "Riverbank Entire 3 Season Pack", "Riverbank Full 3 Season Collection", "Riverbank Todas las 4 Temporada", "[Crew] Riverbank - Batch [720][AAC][MP4"} {
		i := Parse(name)
		if i.ScopeIssue == "" || i.Complete || len(i.Seasons) > 0 {
			t.Errorf("unexpected season from %q: %+v", name, i)
		}
	}
}

func TestOverlappingClaims(t *testing.T) {
	show := Show{}
	for s := 1; s <= 3; s++ {
		for e := 1; e <= 3; e++ {
			show.Episodes = append(show.Episodes, Episode{ID: s*10 + e, Season: s, Number: e})
		}
	}
	for _, tag := range []string{"S01 + S01E02", "S01E02 + S01", "S01 - S03 + S02E02", "All 3 Season S1+S3", "S01 except E09", "S01E01-E02 except E03", "[078] - [Seasons 1 & 2]"} {
		i := Parse("Show " + tag + " 1080p")
		if ids := Selectable(i, show); len(ids) > 0 {
			t.Errorf("unexpected IDs for %s: %v", tag, ids)
		}
	}
	for tag, ids := range map[string][]int{"S01 + S02E02": {11, 12, 13, 22}, "S01E02 + S01E03": {12, 13}, "S01 except E02": {11, 13}, "S01-S03 except S02": {11, 12, 13, 31, 32, 33}, "Season 1 (S01E01-E03)": {11, 12, 13}} {
		if got := Selectable(Parse("Show "+tag+" 1080p"), show); !slices.Equal(got, ids) {
			t.Errorf("%s: %v", tag, got)
		}
	}
}

func TestMovieEligibilityWithoutCoordinates(t *testing.T) {
	for _, name := range []string{"Morning Desk 2019 06 30 XviD", "Evening.Report.2025.11.01.1080p", "Show 2026-12-02 WEB", "Tide 1, 2, 3 1990-2000", "Tide 1 and 2 (2001-2010)", "The Race Highlights [2012-2018]", "Tide (Completissimo)", "Tide Sve Epizode"} {
		i := Parse(name)
		if i.SingleMovie() || i.ScopeIssue == "" {
			t.Errorf("expected review for %s: %+v", name, i)
		}
	}
	for _, name := range []string{"Tide 2 (2019) 1080p", "The Evening Report 2025 1080p WEB-DL", "After the Race (2020) DD5.1 720p", "2001 A Space Odyssey 1968 BluRay"} {
		if i := Parse(name); !i.SingleMovie() {
			t.Errorf("lost movie %s: %+v", name, i)
		}
	}
}
