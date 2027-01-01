package app

import (
	"slices"
	"testing"

	"github.com/noxaur/roarr/internal/arr"
	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

func TestReaderSeasonBoundary(t *testing.T) {
	d := &SeriesDetail{LibraryItem: LibraryItem{Title: "Kuroko No Basket", TvdbID: 42}}
	for n := 1; n <= 3; n++ {
		sn := SeasonDetail{Number: n}
		for k := 1; k <= 3; k++ {
			sn.Episodes = append(sn.Episodes, EpisodeDetail{ID: 100*n + k, Season: n, Number: k, Aired: true})
		}
		d.Seasons = append(d.Seasons, sn)
	}
	an := newAnnotator(Target{Kind: media.TV, Series: d}, release.DefaultPrefs(), noLanguages)
	wanted := []int{101, 102, 103}
	for _, tc := range []struct {
		name string
		ids  []int
		ok   bool
	}{
		{"[Anime Time] Kuroko No Basket Complete Series (S01+S02+S03+Movies+OVAs+OAD) [BD] [Dual Audio][1080p][HEVC 10bit x265][AAC][Eng Sub] (Kuroko's Basketball)", wanted, false},
		{"Kuroko No Basket S01-S03 1080p", wanted, false},
		{"Kuroko No Basket S02 1080p", wanted, false},
		{"Kuroko No Basket S01 1080p", wanted, true},
		{"Kuroko No Basket S02E03 SPECIAL DELIVERY 1080p", []int{203}, true},
		{"Kuroko No Basket S02E03 Episode 2.3 1080p", []int{203}, true},
		{"Kuroko No Basket S02E03 Episode 2.4 1080p", []int{203}, false},
		{"Kuroko No Basket S02E03 SPECIAL FEATURES 1080p", []int{203}, false},
		{"Kuroko No Basket S01E02 + S02E03 1080p", []int{102, 203}, true},
		{"Kuroko No Basket S01 except E02 1080p", []int{101, 103}, true},
		{"Kuroko No Basket S01 except E02 + Movies", []int{101, 103}, false},
		{"Kuroko No Basket S01 except E02 + OAD", []int{101, 103}, false},
		{"Kuroko No Basket S01 except E02 + Another Show", []int{101, 103}, false},
		{"Kuroko No Basket S01 except E02 + Season 2", []int{101, 103}, false},
	} {
		row := an.annotate(arr.SearchResult{Title: tc.name, TvdbID: 42, Size: 2 << 30, Protocol: "torrent", Seeders: ptr(50), MagnetURL: "magnet:?xt=urn:btih:" + goodHash}, nil)
		if ok := row.Match && release.WithinSelection(tc.ids)(row.Covers) && slices.Equal(row.Covers, tc.ids); ok != tc.ok {
			t.Errorf("%s: match=%v covers=%v issue=%s", tc.name, row.Match, row.Covers, row.Info.ScopeIssue)
		}
		g := GrabRequest{Kind: media.TV, EpisodeIDs: tc.ids, Release: Release{Title: tc.name, Covers: tc.ids, Info: release.Info{Seasons: []int{1}}}}
		got, covers := realEpisodes(d, g)
		if err := g.checkSelection(d, got, covers); (err == nil) != tc.ok {
			t.Errorf("submit %s: %v", tc.name, err)
		}
	}
}
