package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

func TestNaming(t *testing.T) {
	im, dir, _ := newImporter(t)
	destination := func(kind media.Kind, name string, year, season int, episodes ...int) string {
		t.Helper()
		path, err := im.Destination(Title{Kind: kind, Title: name, Year: year}, Placement{Season: season, Episodes: episodes})
		if err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(strings.TrimPrefix(path, dir))
	}
	cases := []struct{ got, want string }{
		{destination(media.TV, "Severance", 2022, 1, 2), "/tv/Severance (2022)/Season 01/Severance - S01E02"},
		{destination(media.TV, "Show", 0, 3, 4, 5, 6), "/tv/Show/Season 03/Show - S03E04-E06"},
		{destination(media.TV, "Doctor Who", 2005, 0, 1), "/tv/Doctor Who (2005)/Season 00/Doctor Who - S00E01"},
		{destination(media.Movie, "Inception", 2010, 0), "/movies/Inception (2010)/Inception (2010)"},
		{destination(media.Movie, "Mission: Impossible", 1996, 0), "/movies/Mission - Impossible (1996)/Mission - Impossible (1996)"},
		{TitleWithYear("The Office (US)", 2005), "The Office (US) (2005)"},
		{TitleWithYear("Dune (2021)", 2021), "Dune (2021)"},
		{CleanName(`What If...?`), "What If"},
		{CleanName(`AC/DC: Live <at> "River"`), "AC-DC - Live at River"},
		{SubtitleName("/tv/S/Season 01/S - S01E01", SubtitleInfo{Lang: "en", Forced: true}, ".SRT"), "/tv/S/Season 01/S - S01E01.en.forced.srt"},
		{SubtitleName("/m/M (2000)/M (2000)", SubtitleInfo{}, ".ass"), "/m/M (2000)/M (2000).ass"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]FileClass{
		"Show.S01E01.1080p.WEB.mkv":              ClassVideo,
		"Show.S01/Sample/show.s01e01.sample.mkv": ClassSample,
		"Movie.2010.1080p-sample.mkv":            ClassSample,
		"Movie.2010/Featurettes/Making Of.mkv":   ClassExtra,
		"Movie.2010/Movie.2010.Trailer.mp4":      ClassExtra,
		"Movie.2010/Subs/2_English.srt":          ClassSubtitle,
		"Movie.2010/Movie.2010.nfo":              ClassOther,
		"Show.S01E02.mkv.!qB":                    ClassVideo,
		"Samuel.Jackson.Story.2019.mkv":          ClassVideo, // "Sam..." is not a sample
		// A marker word in the title is not an extra.
		"Trailer.Park.Boys.S01E01.720p.WEB.mkv":              ClassVideo,
		"Interview.with.the.Vampire.S01E01.1080p.WEB.mkv":    ClassVideo,
		"The.Interview.2014.1080p.BluRay.x264-GRP.mkv":       ClassVideo,
		"Extras.S01E01.DVDRip.mkv":                           ClassVideo,
		"Bonus.Family.S01E01.SWEDISH.1080p.WEB.mkv":          ClassVideo,
		"Trailer.Park.Boys.S01/Trailer.Park.Boys.S01E02.mkv": ClassVideo,
		"Show - S02E03 - The Interview.mkv":                  ClassVideo, // episode title
		// Real extras: a trailing marker, or the folder.
		"Movie (2014)/Movie (2014)-trailer.mkv":                       ClassExtra,
		"Movie.2010/Movie.2010.Deleted.Scenes.mkv":                    ClassExtra,
		"Movie.2010/Movie.2010.Trailer.2.mkv":                         ClassExtra,
		"Movie.2010/Behind the Scenes.mkv":                            ClassExtra,
		"Trailer.Park.Boys.S01/Extras/Trailer.Park.Boys.S01E01.mkv":   ClassExtra,
		"The.Interview.2014/The.Interview.2014-featurette.mkv":        ClassExtra,
		"Inception.2010/Inception.2010.Trailer.1080p.mkv":             ClassExtra,
		"Inception.2010/Inception.2010.Trailer.2.720p.BluRay-GRP.mkv": ClassExtra,
	}
	for rel, want := range cases {
		if got := Classify(rel); got != want {
			t.Errorf("Classify(%q) = %s, want %s", rel, got, want)
		}
	}
}

func TestQualityRankUsesTheReleaseSourceOrder(t *testing.T) {
	rank := func(source string) int { return QualityRank("Show.S01E01.1080p." + source + ".x264-GRP.mkv") }
	order := []string{"HDTV", "WEB.RIP", "WEB.DL", "Blu.Ray", "BluRay.REMUX"}
	for i := 1; i < len(order); i++ {
		if rank(order[i-1]) >= rank(order[i]) {
			t.Errorf("%s ranks %d, %s ranks %d", order[i-1], rank(order[i-1]), order[i], rank(order[i]))
		}
	}
	if rank("WEB") != rank("WEB-DL") {
		t.Errorf("WEB ranks %d, WEB-DL %d: one must not replace the other", rank("WEB"), rank("WEB-DL"))
	}
	if got := QualityRank("The Show - S01E01.mkv"); got != -1 {
		t.Errorf("no quality in the name: rank %d, want -1", got)
	}
}

func TestParseSubtitle(t *testing.T) {
	cases := []struct {
		rel, video string
		want       SubtitleInfo
	}{
		{"Movie.2010.1080p.en.srt", "Movie.2010.1080p", SubtitleInfo{Lang: "en"}},
		{"Movie.2010.1080p.eng.forced.srt", "Movie.2010.1080p", SubtitleInfo{Lang: "en", Forced: true}},
		{"Show.S01E02.English.SDH.srt", "", SubtitleInfo{Lang: "en", SDH: true}},
		{"Subs/Show.S01E02/3_Spanish.srt", "", SubtitleInfo{Lang: "es"}},
		{"Subs/2_English.srt", "", SubtitleInfo{Lang: "en"}},
		{"Subs/en.srt", "", SubtitleInfo{Lang: "en"}},
		{"It.srt", "It", SubtitleInfo{}},
		{"no.srt", "No", SubtitleInfo{}},
		{"It.2017.srt", "", SubtitleInfo{}}, // "It" is the title, not Italian
		{"It.2017.it.srt", "", SubtitleInfo{Lang: "it"}},
		{"Show.S01E02.hi.srt", "Show.S01E02", SubtitleInfo{SDH: true}},
		{"Show.S01E02.pt-br.srt", "Show.S01E02", SubtitleInfo{Lang: "pt"}},
	}
	for _, c := range cases {
		if got := ParseSubtitle(c.rel, c.video); got != c.want {
			t.Errorf("ParseSubtitle(%q, %q) = %+v, want %+v", c.rel, c.video, got, c.want)
		}
	}
}

func showTitle(seasons ...int) Title {
	t := Title{Kind: media.TV, Title: "The Show", Year: 2020, TmdbID: 42}
	for s, n := range seasons {
		for e := 1; e <= n; e++ {
			t.Episodes = append(t.Episodes, Episode{Season: s + 1, Number: e})
		}
	}
	return t
}

func rels(files ...string) []SourceFile {
	out := make([]SourceFile, len(files))
	for i, f := range files {
		out[i] = SourceFile{Rel: f, Path: "/dl/" + f, Size: int64(1000 + i)}
	}
	return out
}

func placements(ps []Placement) []string {
	var out []string
	for _, p := range ps {
		out = append(out, EpisodeToken(p.Season, p.Episodes))
	}
	return out
}

func TestPlanTVEpisodeSets(t *testing.T) {
	title := showTitle(5, 5)
	for _, tc := range []struct {
		name   string
		season int
		want   []int
	}{
		{"S01E01-E03E05", 1, []int{1, 2, 3, 5}},
		{"S01E01+E03", 1, []int{1, 3}},
		{"S01E02-S01E04", 1, []int{2, 3, 4}},
		{"Season 1 Part 1 (Episodes 01-03)", 1, []int{1, 2, 3}},
		{"Special 02", 0, []int{2}},
		{"S01 except E03", 0, nil},
		{"S01E05+S02E01", 0, nil},
		{"[S01E01] [S02E01]", 0, nil},
		{"S01 + S02E01-E02", 0, nil},
	} {
		name := "The Show " + tc.name + " 1080p"
		ps, skips := PlanTV(rels(name+".mkv"), name, title)
		if len(tc.want) == 0 {
			if len(ps) != 0 || len(skips) != 1 {
				t.Errorf("%q placed as %+v", name, ps)
			}
		} else if len(ps) != 1 || ps[0].Season != tc.season || !reflect.DeepEqual(ps[0].Episodes, tc.want) {
			t.Errorf("%q placed as %+v, want S%d %v", name, ps, tc.season, tc.want)
		}
	}
}

func TestPlanTVCoverageConstraints(t *testing.T) {
	if ps, _ := PlanTV(rels("The Show - 03 [1080p].mkv"), "The Show", showTitle(5)); !slices.Equal(placements(ps), []string{"S01E03"}) {
		t.Fatalf("sole season %v", ps)
	}
	title := showTitle(5, 5)
	ps, _ := PlanTV(rels("Season 1/E01+E03.mkv", "Season 1/E04.mkv", "Season 2/01.mkv"), "Show Complete Series except S02", title)
	if got := placements(ps); !slices.Equal(got, []string{"S01E01E03", "S01E04"}) {
		t.Fatalf("placements %v", got)
	}
	title.Anime = true
	ps, _ = PlanTV(rels("[Grp] Show - 03 [1080p].mkv", "The.Show.S01E04.mkv", "The.Show.S01E05.mkv"), "[Grp] Show (01-05) except #03-04 [1080p]", title)
	if got := placements(ps); !slices.Equal(got, []string{"S01E05"}) {
		t.Fatalf("absolute exceptions %v", got)
	}
	title.Episodes[5].Absolute = 6
	ps, _ = PlanTV(rels("[Grp] Show - 03 [1080p].mkv", "[Grp] Show 06 [1080p].mkv", "[Grp] Show (04-07).mkv", "[Grp] Show - 06 (S02E02).mkv"), "Show", title)
	if got := placements(ps); !slices.Equal(got, []string{"S01E03", "S02E01"}) {
		t.Fatalf("placements %v", got)
	}
	title.Partial = true
	ps, _ = PlanTV(rels("[Grp] Show - 03 [1080p].mkv", "[Grp] Show 06 [1080p].mkv"), "Show", title)
	if got := placements(ps); !slices.Equal(got, []string{"S02E01"}) {
		t.Fatalf("partial metadata %v", got)
	}
}

func TestPlanTVSingleEpisode(t *testing.T) {
	files := rels("Season 1/The.Show.S01E02.1080p.WEB-DL.mkv", "Season 1/Subs/1_English.srt", "Season 1/The.Show.S01E03.en.srt")
	ps, skips := PlanTV(files, "The.Show.S01E02.1080p.WEB-DL", showTitle(8))
	if got := placements(ps); !reflect.DeepEqual(got, []string{"S01E02"}) || len(skips) != 0 {
		t.Fatalf("got %v skips %v", got, skips)
	}
	if subs := ps[0].Subtitles; len(subs) != 1 || subs[0].File != files[1] {
		t.Fatalf("expected only the standalone English track, got %+v", subs)
	}
}

func TestPlanTVSeasonPack(t *testing.T) {
	files := rels(
		"The.Show.S02.1080p.BluRay-GRP/The.Show.S02E01.1080p.BluRay-GRP.mkv",
		"The.Show.S02.1080p.BluRay-GRP/The.Show.S02E02.1080p.BluRay-GRP.mkv",
		"The.Show.S02.1080p.BluRay-GRP/The.Show.S02E03E04.1080p.BluRay-GRP.mkv",
		"The.Show.S02.1080p.BluRay-GRP/Sample/the.show.s02e01.sample.mkv",
		"The.Show.S02.1080p.BluRay-GRP/Featurettes/Behind the Scenes.mkv",
		"The.Show.S02.1080p.BluRay-GRP/The.Show.S02E01.1080p.BluRay-GRP.en.srt",
		"The.Show.S02.1080p.BluRay-GRP/Subs/The.Show.S02E02.1080p.BluRay-GRP/2_English.srt",
		"The.Show.S02.1080p.BluRay-GRP/Subs/The.Show.S02E02.1080p.BluRay-GRP/3_French.srt",
		"The.Show.S02.1080p.BluRay-GRP/GRP.nfo",
	)
	ps, skips := PlanTV(files, "The.Show.S02.1080p.BluRay-GRP", showTitle(8, 6))
	if got := placements(ps); !reflect.DeepEqual(got, []string{"S02E01", "S02E02", "S02E03-E04"}) {
		t.Fatalf("placements %v", got)
	}
	if len(skips) != 2 {
		t.Fatalf("want sample + extra skipped, got %v", skips)
	}
	if n := len(ps[0].Subtitles); n != 1 || ps[0].Subtitles[0].Info.Lang != "en" {
		t.Fatalf("E01 subtitles %+v", ps[0].Subtitles)
	}
	if n := len(ps[1].Subtitles); n != 2 || ps[1].Subtitles[0].Info.Lang != "en" || ps[1].Subtitles[1].Info.Lang != "fr" {
		t.Fatalf("E02 subtitles %+v", ps[1].Subtitles)
	}
}

func TestPlanTVSubtitleMatchesSiblingAcrossSeasons(t *testing.T) {
	files := rels("Season 1/01.mkv", "Season 2/01.mkv", "Season 2/02.mkv",
		"Season 2/01.en.srt", "Season 1/01.fr.srt", "Subs/01.es.srt", `Season 2\Subs\01\2_German.srt`)
	ps, _ := PlanTV(files, "The Show Complete", showTitle(1, 2))
	if len(ps) != 3 || len(ps[0].Subtitles) != 1 || ps[0].Subtitles[0].File != files[4] ||
		len(ps[1].Subtitles) != 2 || ps[1].Subtitles[0].File != files[3] ||
		ps[1].Subtitles[1].Info.Lang != "de" || len(ps[2].Subtitles) != 0 {
		t.Fatalf("subtitles assigned to the wrong season: %+v", ps)
	}
}

func TestPlanTVSubtitleSeasonOutweighsDistantName(t *testing.T) {
	files := rels("Season 1/01.mkv", "Season 2/01.720p.mkv", "Season 2/01.en.srt", "Subs/Season 2/01.fr.srt")
	ps, _ := PlanTV(files, "The Show Complete", showTitle(1, 1))
	if len(ps) != 2 || len(ps[0].Subtitles) != 0 || len(ps[1].Subtitles) != 2 {
		t.Fatalf("subtitles assigned to the wrong season: %+v", ps)
	}
}

func TestPlanTVSubtitleMatchesExplicitEpisodeWithoutMetadata(t *testing.T) {
	title := showTitle()
	title.Partial = true
	files := rels("Show.S01E01.720p.mkv", "Show.S01E02.720p.mkv", "Show.S01E02.en.srt", "Show - 01.fr.srt")
	ps, _ := PlanTV(files, "The Show Complete", title)
	if len(ps) != 2 || len(ps[0].Subtitles) != 0 || len(ps[1].Subtitles) != 1 || ps[1].Subtitles[0].File != files[2] {
		t.Fatalf("expected only the explicitly numbered subtitle: %+v", ps)
	}
}

func TestPlanTVEpisodeOnlyNamesUseFolderSeason(t *testing.T) {
	files := rels(
		"The Show Complete/Season 1/01 - Pilot.mkv",
		"The Show Complete/Season 1/E02 - Second.mkv",
		"The Show Complete/Season 2/Episode 3.mkv",
	)
	ps, skips := PlanTV(files, "The Show Complete Series", showTitle(8, 6))
	if got := placements(ps); !reflect.DeepEqual(got, []string{"S01E01", "S01E02", "S02E03"}) {
		t.Fatalf("placements %v skips %v", got, skips)
	}
}

func TestPlanTVAnimeAbsolute(t *testing.T) {
	ti := showTitle(12, 12)
	ti.Anime = true
	files := rels("[Grp] The Show - 13 (1080p) [ABCD1234].mkv", "[Grp] The Show - 02 (1080p) [ABCD1235].mkv")
	ps, _ := PlanTV(files, "[Grp] The Show (01-24) (1080p)", ti)
	if got := placements(ps); !reflect.DeepEqual(got, []string{"S01E02", "S02E01"}) {
		t.Fatalf("placements %v", got)
	}
}

func TestPlanTVUnknownEpisodeIsUnverified(t *testing.T) {
	ps, _ := PlanTV(rels("The.Show.S03E01.720p.HDTV.mkv"), "The.Show.S03E01.720p.HDTV", showTitle(8))
	if len(ps) != 1 || !ps[0].Unverified || ps[0].Season != 3 {
		t.Fatalf("got %+v", ps)
	}
}

func TestPlanTVDuplicateEpisodeKeepsLarger(t *testing.T) {
	files := []SourceFile{{Rel: "P/The.Show.S01E01.mkv", Size: 10}, {Rel: "P/The.Show.S01E01.proper.mkv", Size: 900}}
	ps, skips := PlanTV(files, "P", showTitle(8))
	if len(ps) != 1 || ps[0].Video.Size != 900 || len(skips) != 1 {
		t.Fatalf("got %+v skips %+v", ps, skips)
	}
}

func TestPlanTVDuplicateKeepsMultiEpisodeFileWithAnEpisodeOfItsOwn(t *testing.T) {
	sized := func(sizes map[string]int64) []SourceFile {
		var out []SourceFile
		for _, rel := range []string{"The.Show.S01E01E02.720p.mkv", "The.Show.S01E01.1080p.mkv", "The.Show.S01E02.1080p.mkv"} {
			if size, ok := sizes[rel]; ok {
				out = append(out, SourceFile{Rel: rel, Path: "/dl/" + rel, Size: size})
			}
		}
		return out
	}
	// The pair loses E01 but is the only copy of E02.
	ps, skips := PlanTV(sized(map[string]int64{"The.Show.S01E01E02.720p.mkv": 1 << 30, "The.Show.S01E01.1080p.mkv": 2 << 30}), "The.Show.S01", showTitle(8))
	got := placements(ps)
	sort.Strings(got) // both start at E01, so PlanTV's order is not fixed
	if !reflect.DeepEqual(got, []string{"S01E01", "S01E01-E02"}) || len(skips) != 0 {
		t.Fatalf("placements %v skips %+v", got, skips)
	}
	// Every episode of the pair has a larger copy.
	ps, skips = PlanTV(sized(map[string]int64{"The.Show.S01E01E02.720p.mkv": 1 << 30, "The.Show.S01E01.1080p.mkv": 2 << 30, "The.Show.S01E02.1080p.mkv": 2 << 30}), "The.Show.S01", showTitle(8))
	if got := placements(ps); !reflect.DeepEqual(got, []string{"S01E01", "S01E02"}) || len(skips) != 1 || skips[0].File.Rel != "The.Show.S01E01E02.720p.mkv" {
		t.Fatalf("placements %v skips %+v", got, skips)
	}
	// The pair is the largest copy of both.
	ps, skips = PlanTV(sized(map[string]int64{"The.Show.S01E01E02.720p.mkv": 5 << 30, "The.Show.S01E01.1080p.mkv": 2 << 30, "The.Show.S01E02.1080p.mkv": 2 << 30}), "The.Show.S01", showTitle(8))
	if got := placements(ps); !reflect.DeepEqual(got, []string{"S01E01-E02"}) || len(skips) != 2 {
		t.Fatalf("placements %v skips %+v", got, skips)
	}
}

func TestPlanMovie(t *testing.T) {
	files := []SourceFile{
		{Rel: "Inception.2010.1080p/Inception.2010.1080p.mkv", Size: 9000},
		{Rel: "Inception.2010.1080p/Inception.2010.1080p.sample.mkv", Size: 50},
		{Rel: "Inception.2010.1080p/Bonus Clip.mkv", Size: 400},
		{Rel: "Inception.2010.1080p/Subs/2_English.srt", Size: 1},
		{Rel: "Inception.2010.1080p/Subs/5_Dutch.srt", Size: 1},
	}
	ps, skips := PlanMovie(files, "Inception.2010.1080p", Title{Kind: media.Movie, Title: "Inception", Year: 2010})
	if len(ps) != 1 || ps[0].Video.Size != 9000 || len(ps[0].Subtitles) != 2 || len(skips) != 2 {
		t.Fatalf("got %+v skips %+v", ps, skips)
	}
}

func TestPathMapRoots(t *testing.T) {
	m, err := ParsePathMap(`/=/mnt/dl,/downloads=/,/windows=D:\,E:\=/mnt/e`)
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"/":                   "/mnt/dl",
		"/windows/":           `D:\`,
		"/downloads/":         "/",
		"/downloads":          "/",
		"/downloads/film.mkv": "/film.mkv",
		"/downloads///":       "/",
		`E:\`:                 "/mnt/e",
		`e:\TV\Film`:          "/mnt/e/TV/Film",
		"/windows":            `D:\`,
		"/windows/film.mkv":   "D:/film.mkv",
		"/tv/film.mkv":        "/mnt/dl/tv/film.mkv",
	} {
		if got, ok := m.Match(in); !ok || got != want {
			t.Errorf("Match(%q) = %q, %v, want %q, true", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "relative/film.mkv", `D:\TV\film.mkv`, `\\server\share\film.mkv`} {
		if got, ok := m.Match(in); ok || got != in {
			t.Errorf("slash rule matched %q as %q", in, got)
		}
	}
}

func TestPathMapKeepsValidRulesNextToABrokenOne(t *testing.T) {
	m, err := ParsePathMap(` /downloads = /data/downloads , broken, /downloads/tv=/tv, /gone=`)
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("want an error naming the broken rule, got %v", err)
	}
	if got := m.Map("/gone/x"); got != "/gone/x" {
		t.Errorf("empty destination stripped the prefix: %q", got)
	}
	if got := m.Map("/downloads/tv/a.mkv"); got != "/tv/a.mkv" {
		t.Errorf("Map = %q, want the valid rules to apply", got)
	}
}

func TestPathMapMatch(t *testing.T) {
	m, err := ParsePathMap(`/downloads/=/data/torrents/, /downloads/tv=/tv-dl ; D:\Torrents\=E:\Media\, /same=/same`)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"/downloads/movies/X", "/data/torrents/movies/X", true},
		{"/downloads/tv/Show S01", "/tv-dl/Show S01", true}, // longest prefix wins
		{"/downloads", "/data/torrents", true},
		{"/downloadsx/a", "/downloadsx/a", false},
		{"/Downloads/a", "/Downloads/a", false}, // only drive letters ignore case
		{`D:\Torrents\Show\e01.mkv`, `E:\Media/Show/e01.mkv`, true},
		{`d:\torrents\Show\e01.mkv`, `E:\Media/Show/e01.mkv`, true},
		{"d:/Torrents", `E:\Media`, true},
		{`D:\TorrentsX\a.mkv`, `D:\TorrentsX\a.mkv`, false},
		{"/same/a.mkv", "/same/a.mkv", true}, // matched, although unchanged
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := m.Match(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("Match(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
		if mapped := m.Map(c.in); mapped != c.want {
			t.Errorf("Map(%q) = %q, want %q", c.in, mapped, c.want)
		}
	}
	if got, ok := (PathMap)(nil).Match("/a/b"); got != "/a/b" || ok {
		t.Errorf("empty map: %q, %v", got, ok)
	}
}

// Callers outside the package bring their own episode ids (Sonarr's), so
// the matcher must not read anything into them.
func TestEpisodesOfWithForeignEpisodeIDs(t *testing.T) {
	show := release.Show{Titles: []string{"The Show"}}
	id := 9000
	for season := 1; season <= 2; season++ {
		for n := 1; n <= 12; n++ {
			id += 7
			show.Episodes = append(show.Episodes, release.Episode{ID: id, Season: season, Number: n, Absolute: (season-1)*12 + n})
		}
	}
	multi := release.Parse("The.Show.S01-S02.1080p.BluRay.x265-GRP")
	single := release.Parse("The.Show.S02.1080p.BluRay.x265-GRP")
	cases := []struct {
		rel      string
		pack     release.Info
		anime    bool
		season   int
		eps      []int
		verified bool
	}{
		{"The.Show.S01-S02/The.Show.S02E03.5.1.1080p.mkv", multi, false, 2, []int{3}, true},
		{"[Grp] The Show S02 - 03 [1080p].mkv", single, true, 0, nil, false},
		{"[Grp] The Show S02 - 15 [1080p].mkv", single, true, 2, []int{3}, true},
		{"The.Show.S01-S02/The.Show.S02E03.1080p.mkv", multi, false, 2, []int{3}, true},
		{"The.Show.S01-S02/The.Show.S02E03E04.1080p.m2ts", multi, false, 2, []int{3, 4}, true},
		{"E03.mkv", release.Parse("The Show S01 Part 2"), false, 1, []int{3}, true},
		{"Season 2/E01+E03 except E03.mkv", multi, false, 2, []int{1}, true},
		{"Season 2/E01-E05 except E03.mkv", multi, false, 2, []int{1, 2, 4, 5}, true},
		{"Season 2/E02 - 5.1.mkv", multi, false, 2, []int{2}, true},
		{"Season 2/Show E02 E04.mkv", multi, false, 2, []int{2, 4}, true},
		{"The.Show.S01-S02/Season 2/Episode 05.mkv", multi, false, 2, []int{5}, true},
		{"The.Show.S01-S02/Season 2/05.mkv", multi, false, 2, []int{5}, true},
		{`The.Show.S01-S02\Season 1\E07.mpg.!qB`, multi, false, 1, []int{7}, true},
		{"The.Show.S02/E05.mkv", single, false, 2, []int{5}, true},
		{"The.Show.S01-S02/E05.mkv", multi, false, 0, nil, false}, // no season to borrow
		{"The.Show.S02/The.Show.S02E13.mkv", single, false, 2, []int{13}, false},
		{"[Grp] The Show (01-24)/[Grp] The Show - 14 (1080p).mkv", release.Parse("[Grp] The Show (01-24) (1080p)"), true, 2, []int{2}, true},
		{"The.Show.S02/Featurette.mkv", single, false, 0, nil, false},
	}
	for _, c := range cases {
		season, eps, verified := EpisodesOf(c.rel, c.pack, show, c.anime)
		if season != c.season || !reflect.DeepEqual(eps, c.eps) || verified != c.verified {
			t.Errorf("EpisodesOf(%q) = S%d %v verified=%v, want S%d %v verified=%v", c.rel, season, eps, verified, c.season, c.eps, c.verified)
		}
	}
}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLibraryScanMatchesOnDisk(t *testing.T) {
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	im := New(Config{MovieRoot: t.TempDir()}, store, nil)
	movie := Title{Kind: media.Movie, Title: "Movie", TmdbID: 1}
	dir := im.TitleFolder(movie)
	a, b, c := filepath.Join(dir, "A.mkv"), filepath.Join(dir, "B.mkv"), filepath.Join(dir, "C.mkv")
	for _, p := range []string{a, b, c} {
		write(t, p, "film")
	}
	if err := store.Put(FileRecord{TitleKey: movie.Key(), Path: c}, FileRecord{TitleKey: movie.Key(), Path: b}); err != nil {
		t.Fatal(err)
	}
	check := func(first string) {
		t.Helper()
		scan := im.LibraryScan()
		got := scan(movie)
		if len(got) != 3 || got[0].Path != first || !reflect.DeepEqual(got, im.OnDisk(movie)) {
			t.Fatalf("scan = %+v, want recorded videos in path order before other videos", got)
		}
	}
	check(b)
	if err := store.Forget(b); err != nil {
		t.Fatal(err)
	}
	check(c)
}

func TestLibraryScanExternalEpisodes(t *testing.T) {
	im, _, _ := newImporter(t)
	show := showTitle()
	dir := filepath.Join(im.TitleFolder(show), SeasonFolder(1))
	path := filepath.Join(dir, "Show.S00E01-E03E05.mkv")
	write(t, path, "old")
	write(t, filepath.Join(dir, "E06.mkv"), "no season")
	check := func(size int64, recorded bool, season int, episodes ...int) {
		t.Helper()
		files := New(im.cfg, im.store, nil).LibraryScan()(show)
		if len(files) != 1 || files[0].Path != path || files[0].Size != size ||
			(files[0].Record != nil) != recorded || files[0].Season != season || !slices.Equal(files[0].Episodes, episodes) {
			t.Fatalf("scan = %+v, want %s size %d recorded=%v season %d episodes %v", files, path, size, recorded, season, episodes)
		}
		if !recorded {
			files[0].Episodes[0] = 99
		}
	}
	check(3, false, 0, 1, 2, 3, 5)
	if _, ok := im.store.episodeNames.byName[filepath.Base(path)]; !ok {
		t.Fatal("missing cached episode numbers for the exact basename")
	}
	write(t, path, "longer")
	check(6, false, 0, 1, 2, 3, 5)
	check(6, false, 0, 1, 2, 3, 5)

	renamed := filepath.Join(dir, "Show.S02E08 + S03E04.mkv")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	path = renamed
	check(6, false, 2, 8)
	if err := im.store.Put(FileRecord{TitleKey: show.Key(), Path: path, Season: 1, Episodes: []int{7}}); err != nil {
		t.Fatal(err)
	}
	check(6, true, 1, 7)
	if err := im.store.Forget(path); err != nil {
		t.Fatal(err)
	}
	check(6, false, 2, 8)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if files := im.OnDisk(show); len(files) != 0 {
		t.Fatalf("after deletion got %+v", files)
	}
}

func TestEpisodeNameCacheBounds(t *testing.T) {
	var cache episodeNameCache
	for _, name := range []string{"Show.S01E01-E1800.mkv", strings.Repeat("a", 256) + ".S01E01.mkv"} {
		got, want := cache.parse(name), release.Parse(name)
		if got.season != want.Seasons[0] || !slices.Equal(got.episodes, want.Episodes) || len(cache.byName) != 0 {
			t.Fatalf("oversized %q should parse without being cached", name)
		}
	}
	for n := 1; n <= maxEpisodeNames+1; n++ {
		name := "S01E" + strconv.Itoa(n) + ".mkv"
		got := cache.parse(name)
		if got.season != 1 || !slices.Equal(got.episodes, []int{n}) {
			t.Fatalf("%s parsed as %+v", name, got)
		}
	}
	if len(cache.byName) != maxEpisodeNames {
		t.Fatalf("cached %d names, want %d", len(cache.byName), maxEpisodeNames)
	}
}

func TestTransferModes(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "dl", "a.mkv")
	write(t, src, "video")

	how, err := Transfer(src, filepath.Join(dir, "lib", "x", "a.mkv"), ModeHardlink)
	if err != nil || how != "hardlink" {
		t.Fatalf("hardlink: %s %v", how, err)
	}
	si, _ := os.Stat(src)
	di, _ := os.Stat(filepath.Join(dir, "lib", "x", "a.mkv"))
	if !os.SameFile(si, di) {
		t.Fatal("hardlink did not link")
	}
	// Importing the same link again is a no-op, not an error.
	if _, err := Transfer(src, filepath.Join(dir, "lib", "x", "a.mkv"), ModeHardlink); err != nil {
		t.Fatalf("relink: %v", err)
	}

	how, err = Transfer(src, filepath.Join(dir, "lib", "copy.mkv"), ModeCopy)
	if err != nil || how != "copy" {
		t.Fatalf("copy: %s %v", how, err)
	}
	ci, _ := os.Stat(filepath.Join(dir, "lib", "copy.mkv"))
	if os.SameFile(si, ci) {
		t.Fatal("copy produced a link")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "lib", "copy.mkv")); string(b) != "video" {
		t.Fatalf("copy content %q", b)
	}

	write(t, filepath.Join(dir, "lib", "taken.mkv"), "other")
	if _, err := Transfer(src, filepath.Join(dir, "lib", "taken.mkv"), ModeCopy); !errors.Is(err, ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}

	mv := filepath.Join(dir, "dl", "b.mkv")
	write(t, mv, "move me")
	dest := filepath.Join(dir, "lib", "b.mkv")
	how, err = Transfer(mv, dest, ModeMove)
	if err != nil || how != "move" {
		t.Fatalf("move: %s %v", how, err)
	}
	if _, err := os.Stat(mv); !os.IsNotExist(err) {
		t.Fatal("move left the source behind")
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "move me" {
		t.Fatalf("moved file: %q, %v", data, err)
	}
}

// TestTransferHardlinkFallsBackToCopy simulates a library on another
// filesystem (or Docker volume): the link fails with EXDEV and the file is
// copied instead.
func TestTransferHardlinkFallsBackToCopy(t *testing.T) {
	orig := linkFile
	defer func() { linkFile = orig }()
	linkFile = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EXDEV} }

	dir := t.TempDir()
	src := filepath.Join(dir, "dl", "a.mkv")
	write(t, src, "data")
	dst := filepath.Join(dir, "lib", "a.mkv")
	how, err := Transfer(src, dst, ModeHardlink)
	if err != nil || how != "copy" {
		t.Fatalf("got %s, %v; want copy", how, err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "data" {
		t.Fatalf("content %q", got)
	}
	si, _ := os.Stat(src)
	di, _ := os.Stat(dst)
	if os.SameFile(si, di) {
		t.Fatal("fallback produced a link")
	}
	if ents, _ := os.ReadDir(filepath.Dir(dst)); len(ents) != 1 {
		t.Fatalf("temporary files left behind: %v", ents)
	}
}

func newImporter(t *testing.T) (*Importer, string, *Hooks) {
	t.Helper()
	dir := t.TempDir()
	st, err := OpenStore(filepath.Join(dir, "config", "library.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := &Hooks{}
	return New(Config{TVRoot: filepath.Join(dir, "tv"), MovieRoot: filepath.Join(dir, "movies"), Mode: ModeHardlink}, st, h), dir, h
}

func TestImportEpisodeWithSubtitlesAndHooks(t *testing.T) {
	im, dir, hooks := newImporter(t)
	var events []Event
	hooks.AfterImport(func(_ context.Context, e Event) { events = append(events, e) })

	dl := filepath.Join(dir, "dl", "The.Show.S01.1080p.WEB-DL-GRP")
	write(t, filepath.Join(dl, "The.Show.S01E02.1080p.WEB-DL-GRP.mkv"), "ep2")
	write(t, filepath.Join(dl, "The.Show.S01E02.1080p.WEB-DL-GRP.en.srt"), "subs")
	write(t, filepath.Join(dl, "The.Show.S01E02.1080p.WEB-DL-GRP.en.forced.srt"), "forced")
	var files []SourceFile
	for _, n := range []string{"The.Show.S01E02.1080p.WEB-DL-GRP.mkv", "The.Show.S01E02.1080p.WEB-DL-GRP.en.srt", "The.Show.S01E02.1080p.WEB-DL-GRP.en.forced.srt"} {
		files = append(files, SourceFile{Rel: "The.Show.S01.1080p.WEB-DL-GRP/" + n, Path: filepath.Join(dl, n)})
	}
	ti := showTitle(8)
	ps, _ := PlanTV(files, "The.Show.S01.1080p.WEB-DL-GRP", ti)
	if len(ps) != 1 {
		t.Fatalf("plan %+v", ps)
	}
	res, err := im.Import(context.Background(), Request{Title: ti, Placement: ps[0], Release: "The.Show.S01.1080p.WEB-DL-GRP", Hash: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "tv", "The Show (2020)", "Season 01", "The Show - S01E02")
	if res.Path != base+".mkv" || res.Method != "hardlink" {
		t.Fatalf("result %+v", res)
	}
	for _, p := range []string{base + ".mkv", base + ".en.srt", base + ".en.forced.srt"} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing %s", p)
		}
	}
	if len(events) != 1 || events[0].Path != res.Path || len(events[0].Subtitles) != 2 || events[0].Hash != "abc" {
		t.Fatalf("events %+v", events)
	}
	if !im.Store().HasEpisode(ti.Key(), 1, 2) {
		t.Fatal("store does not know the import")
	}
	// The store survives a restart.
	st2, err := OpenStore(filepath.Join(dir, "config", "library.json"))
	if err != nil || len(st2.Files(ti.Key())) != 1 {
		t.Fatalf("reopened store: %v %v", err, st2.Files(ti.Key()))
	}

	// Same file again: nothing to do.
	res, err = im.Import(context.Background(), Request{Title: ti, Placement: ps[0], Release: "x"})
	if err != nil || !res.Skipped {
		t.Fatalf("reimport: %+v %v", res, err)
	}
}

func TestImportUpgradeAndDowngrade(t *testing.T) {
	im, dir, _ := newImporter(t)
	ti := showTitle(8)
	place := func(name, body string, replace bool, subs ...SubtitleRef) (Result, error) {
		p := filepath.Join(dir, "dl", name)
		write(t, p, body)
		pl := Placement{Video: SourceFile{Rel: name, Path: p}, Season: 1, Episodes: []int{1}, Subtitles: subs}
		return im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: strings.TrimSuffix(name, ".mkv"), Replace: replace})
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}
	if _, err := place("The.Show.S01E01.720p.HDTV.mkv", "720", false); err != nil {
		t.Fatal(err)
	}
	// Subtitles someone added next to the 720p file.
	old := filepath.Join(dir, "tv", "The Show (2020)", "Season 01", "The Show - S01E01")
	write(t, old+".en.srt", "old subs")
	write(t, old+".fr.srt", "hand fr")

	// An upgrade without subtitles keeps the existing ones.
	res, err := place("The.Show.S01E01.1080p.WEB-DL.mp4", "1080", false)
	if err != nil || res.Skipped || len(res.Replaced) != 1 {
		t.Fatalf("upgrade: %+v %v", res, err)
	}
	if _, err := os.Stat(old + ".mkv"); !os.IsNotExist(err) {
		t.Fatal("old video still there")
	}
	if read(old+".mp4") != "1080" || read(old+".en.srt") != "old subs" || read(old+".fr.srt") != "hand fr" {
		t.Fatalf("after upgrade: video %q en %q fr %q", read(old+".mp4"), read(old+".en.srt"), read(old+".fr.srt"))
	}

	res, err = place("The.Show.S01E01.480p.DVD.mkv", "480", false)
	if err != nil || !res.Skipped {
		t.Fatalf("downgrade should be skipped: %+v %v", res, err)
	}

	// Explicitly chosen, worse, and its subtitle cannot be read: the video
	// is replaced, the old English subtitle stays.
	broken := SubtitleRef{File: SourceFile{Rel: "x.en.srt", Path: filepath.Join(dir, "dl", "missing.en.srt")}, Info: SubtitleInfo{Lang: "en"}}
	res, err = place("The.Show.S01E01.720p.WEBRip.mkv", "720b", true, broken)
	if err != nil || res.Skipped || len(res.SubtitleErrors) != 1 {
		t.Fatalf("explicit replace: %+v %v", res, err)
	}
	if read(old+".mkv") != "720b" || read(old+".en.srt") != "old subs" {
		t.Fatalf("after failed subtitle: video %q en %q", read(old+".mkv"), read(old+".en.srt"))
	}

	// A new English subtitle replaces the old one; French stays.
	subSrc := filepath.Join(dir, "dl", "new.en.srt")
	write(t, subSrc, "new subs")
	good := SubtitleRef{File: SourceFile{Rel: "new.en.srt", Path: subSrc}, Info: SubtitleInfo{Lang: "en"}}
	if res, err = place("The.Show.S01E01.2160p.WEB-DL.mkv", "2160", false, good); err != nil || res.Skipped {
		t.Fatalf("upgrade with subtitle: %+v %v", res, err)
	}
	if read(old+".en.srt") != "new subs" || read(old+".fr.srt") != "hand fr" {
		t.Fatalf("subtitles: en %q fr %q", read(old+".en.srt"), read(old+".fr.srt"))
	}
	ents, _ := os.ReadDir(filepath.Dir(old))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("leftover %s", e.Name())
		}
	}
	if got := im.Existing(ti, 1, []int{1}); len(got) != 1 || !strings.HasSuffix(got[0], "S01E01.mkv") {
		t.Fatalf("existing after replace %v", got)
	}
	if n := len(im.Store().Files(ti.Key())); n != 1 {
		t.Fatalf("store has %d records, want 1", n)
	}
}

func TestUpgradeKeepsImportedSubtitlesThroughDelete(t *testing.T) {
	im, dir, _ := newImporter(t)
	place := func(name string, subs ...SubtitleRef) Result {
		t.Helper()
		src := filepath.Join(dir, "dl", name)
		write(t, src, name)
		pl := Placement{Video: SourceFile{Rel: name, Path: src}, Season: 1, Episodes: []int{1}, Subtitles: subs}
		res, err := im.Import(t.Context(), Request{Title: showTitle(1), Placement: pl})
		if err != nil || res.Skipped {
			t.Fatalf("import %s: %+v %v", name, res, err)
		}
		return res
	}
	sub := filepath.Join(dir, "dl", "old.en.srt")
	write(t, sub, "English")
	first := place("Show.S01E01.720p.mkv", SubtitleRef{File: SourceFile{Rel: "old.en.srt", Path: sub}, Info: SubtitleInfo{Lang: "en"}})
	base := strings.TrimSuffix(first.Path, ".mkv")
	write(t, base+".fr.srt", "by hand")
	upgraded := place("Show.S01E01.1080p.mp4")
	st, err := OpenStore(im.Store().path)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := st.Record(upgraded.Path)
	if !ok || !slices.Equal(rec.Subtitles, []string{base + ".en.srt"}) {
		t.Fatalf("upgraded record after restart: %+v", rec)
	}
	deleted, err := New(im.cfg, st, nil).Delete([]string{upgraded.Path})
	if err != nil || len(deleted.Deleted) != 1 || !slices.Equal(deleted.Subtitles, rec.Subtitles) {
		t.Fatalf("delete after restart: %+v, %v", deleted, err)
	}
	if exists(upgraded.Path) || exists(base+".en.srt") || !exists(base+".fr.srt") {
		t.Fatal("delete should remove the upgraded video and only the imported subtitle")
	}
}

func TestKeepSidecarsDoesNotAdoptManualSubtitle(t *testing.T) {
	dir := t.TempDir()
	old, dest := filepath.Join(dir, "Old.S01E01"), filepath.Join(dir, "Show - S01E01")
	write(t, old+".en.srt", "by hand")
	tx := &pendingImport{}
	tx.keepSidecars([]FileRecord{
		{Path: old + ".mkv"},
		{Path: dest + ".mp4", Subtitles: []string{dest + ".en.srt"}},
	}, dest)
	for _, m := range tx.Carry {
		if err := m.apply(); err != nil {
			t.Fatal(err)
		}
	}
	kept := tx.Record.Subtitles
	if got, err := os.ReadFile(dest + ".en.srt"); err != nil || string(got) != "by hand" || len(kept) != 0 {
		t.Fatalf("manual subtitle after move: %q, %v, recorded %v", got, err, kept)
	}
}

func TestUpgradeRecordsOnlySubtitlesThatFollowTheVideo(t *testing.T) {
	im, dir, _ := newImporter(t)
	title := showTitle(1)
	season := filepath.Join(im.TitleFolder(title), "Season 01")
	old, dest := filepath.Join(season, "Old.S01E01"), filepath.Join(season, "The Show - S01E01")
	other := filepath.Join(season, "unrelated.srt")
	for _, p := range []string{old + ".mkv", old + ".en.srt", old + ".de.srt", old + ".es.srt", old + ".nfo", other} {
		write(t, p, "old")
	}
	write(t, dest+".de.srt", "by hand")
	rec := FileRecord{TitleKey: title.Key(), Season: 1, Episodes: []int{1}, Path: old + ".mkv",
		Subtitles: []string{old + ".en.srt", old + ".de.srt", old + ".es.srt", old + ".missing.srt", old + ".nfo", other}}
	if err := im.Store().Put(rec); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "dl", "new.mkv")
	write(t, src, "video")
	write(t, src+".es.srt", "new")
	pl := Placement{Video: SourceFile{Rel: "new.mkv", Path: src}, Season: 1, Episodes: []int{1},
		Subtitles: []SubtitleRef{{File: SourceFile{Rel: "new.es.srt", Path: src + ".es.srt"}, Info: SubtitleInfo{Lang: "es"}}}}
	res, err := im.Import(t.Context(), Request{Title: title, Placement: pl, Replace: true})
	if err != nil || res.Skipped {
		t.Fatalf("upgrade: %+v %v", res, err)
	}
	got, _ := im.Store().Record(res.Path)
	subs := slices.Clone(got.Subtitles)
	slices.Sort(subs)
	if !slices.Equal(subs, []string{dest + ".en.srt", dest + ".es.srt"}) {
		t.Fatalf("recorded subtitles: %v", subs)
	}
	for p, want := range map[string]string{
		dest + ".en.srt": "old", dest + ".es.srt": "new", dest + ".de.srt": "by hand",
		old + ".de.srt": "old", other: "old",
	} {
		if b, err := os.ReadFile(p); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v, want %q", p, b, err, want)
		}
	}
}

func TestImportMovesSidecarsOfDifferentlyNamedFile(t *testing.T) {
	im, dir, _ := newImporter(t)
	ti := showTitle(8)
	season := filepath.Join(dir, "tv", "The Show (2020)", "Season 01")
	write(t, filepath.Join(season, "The Show - S01E05 - Pilot WEBDL-720p.mkv"), "sonarr")
	write(t, filepath.Join(season, "The Show - S01E05 - Pilot WEBDL-720p.en.srt"), "hand")
	src := filepath.Join(dir, "dl", "The.Show.S01E05.1080p.BluRay.mkv")
	write(t, src, "new")
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{5}}
	res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: "The.Show.S01E05.1080p.BluRay"})
	if err != nil || res.Skipped || len(res.Replaced) != 1 {
		t.Fatalf("upgrade: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(season, "The Show - S01E05.en.srt")); string(b) != "hand" {
		t.Fatalf("sidecar not moved to the new name: %q", b)
	}
}

func TestImportKeepsAnotherEpisodesSubtitleWithTheSameName(t *testing.T) {
	im, dir, _ := newImporter(t)
	show := showTitle(2)
	base := filepath.Join(im.TitleFolder(show), "Season 01", "The Show - S01E01")
	old := FileRecord{TitleKey: show.Key(), Season: 1, Episodes: []int{2}, Path: base + ".mkv", Subtitles: []string{base + ".en.srt"}}
	write(t, old.Path, "two")
	write(t, old.Subtitles[0], "two")
	if err := im.Store().Put(old); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "one.mp4")
	write(t, src, "one")
	write(t, src+".srt", "one")
	p := Placement{Season: 1, Episodes: []int{1}, Video: SourceFile{Rel: "one.mp4", Path: src},
		Subtitles: []SubtitleRef{{File: SourceFile{Rel: "one.srt", Path: src + ".srt"}, Info: SubtitleInfo{Lang: "en"}}}}
	res, err := im.Import(t.Context(), Request{Title: show, Placement: p, ReplaceEpisodes: map[[2]int]bool{{1, 1}: true}})
	if err != nil || !slices.Equal(res.Subtitles, []string{base + ".en.2.srt"}) {
		t.Fatalf("placement: %+v, %v", res, err)
	}
	reopened, err := OpenStore(im.Store().path)
	if err != nil {
		t.Fatal(err)
	}
	for video, want := range map[string]string{old.Path: "two", res.Path: "one"} {
		r, ok := reopened.Record(video)
		if !ok || len(r.Subtitles) != 1 {
			t.Fatalf("subtitle record: %+v", r)
		}
		if b, err := os.ReadFile(r.Subtitles[0]); err != nil || string(b) != want {
			t.Errorf("subtitle for %s: %q, %v", video, b, err)
		}
	}
}

func TestAddSubtitlesLater(t *testing.T) {
	im, dir, _ := newImporter(t)
	ti := showTitle(8)
	src := filepath.Join(dir, "dl", "The.Show.S01E02.1080p.WEB-DL.mkv")
	write(t, src, "v")
	sub1 := filepath.Join(dir, "dl", "a.en.srt")
	write(t, sub1, "first")
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{2},
		Subtitles: []SubtitleRef{{File: SourceFile{Rel: "a.en.srt", Path: sub1}, Info: SubtitleInfo{Lang: "en"}}}}
	res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: "R1", Hash: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	// A second English subtitle arrives later: it must not overwrite the first.
	sub2 := filepath.Join(dir, "dl", "b.en.srt")
	write(t, sub2, "second")
	placed, errs, err := im.AddSubtitles(res.Path, "H1", "R1", []SubtitleRef{{File: SourceFile{Rel: "b.en.srt", Path: sub2}, Info: SubtitleInfo{Lang: "en"}}})
	if err != nil || len(errs) != 0 || len(placed) != 1 || !strings.HasSuffix(placed[0], ".en.2.srt") {
		t.Fatalf("placed %v errs %v err %v", placed, errs, err)
	}
	base := strings.TrimSuffix(res.Path, ".mkv")
	if b, _ := os.ReadFile(base + ".en.srt"); string(b) != "first" {
		t.Fatalf("first subtitle overwritten: %q", b)
	}
	if f := im.Store().Files(ti.Key()); len(f) != 1 || len(f[0].Subtitles) != 2 {
		t.Fatalf("record %+v", f)
	}
}

func TestAddSubtitlesRefusesReplacedVideo(t *testing.T) {
	im, dir, _ := newImporter(t)
	ti := showTitle(8)
	importVideo := func(name, hash string, replace bool) Result {
		src := filepath.Join(dir, "dl", hash, name)
		write(t, src, hash)
		pl := Placement{Video: SourceFile{Rel: name, Path: src}, Season: 1, Episodes: []int{3}}
		res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: strings.TrimSuffix(name, ".mkv"), Hash: hash, Replace: replace})
		if err != nil || res.Skipped {
			t.Fatalf("import %s: %+v %v", hash, res, err)
		}
		return res
	}
	// Release A is imported while its subtitle is still downloading.
	a := importVideo("The.Show.S01E03.720p.HDTV.mkv", "aaa", false)
	// Release B takes the same path; its subtitle (or one added by hand) is there.
	b := importVideo("The.Show.S01E03.1080p.WEB-DL.mkv", "bbb", true)
	if a.Path != b.Path {
		t.Fatalf("paths differ: %s %s", a.Path, b.Path)
	}
	preserved := strings.TrimSuffix(b.Path, ".mkv") + ".en.srt"
	write(t, preserved, "B's subtitle")

	// A's subtitle finishes now: it must not land next to B's video.
	late := filepath.Join(dir, "dl", "a.en.srt")
	write(t, late, "A's subtitle")
	placed, _, err := im.AddSubtitles(a.Path, "aaa", "The.Show.S01E03.720p.HDTV", []SubtitleRef{{File: SourceFile{Rel: "a.en.srt", Path: late}, Info: SubtitleInfo{Lang: "en"}}})
	if !errors.Is(err, ErrVideoReplaced) || len(placed) != 0 {
		t.Fatalf("want ErrVideoReplaced, got %v %v", placed, err)
	}
	if got, _ := os.ReadFile(preserved); string(got) != "B's subtitle" {
		t.Fatalf("preserved subtitle overwritten: %q", got)
	}
}

func TestAddSubtitlesRefusesMismatchedPath(t *testing.T) {
	im, dir, _ := newImporter(t)
	video, other := filepath.Join(dir, "first.mkv"), filepath.Join(dir, "second.mkv")
	src := filepath.Join(dir, "en.srt")
	write(t, video, "first")
	write(t, src, "late")
	im.store.d.Files[video] = &FileRecord{Path: other, Hash: "h1", Release: "R1"}
	im.store.d.Files[other] = &FileRecord{Path: other, Hash: "h2", Release: "R2"}
	sub := SubtitleRef{File: SourceFile{Rel: "en.srt", Path: src}, Info: SubtitleInfo{Lang: "en"}}
	placed, _, err := im.AddSubtitles(video, "h1", "R1", []SubtitleRef{sub})
	rec, _ := im.store.Record(other)
	if !errors.Is(err, ErrVideoReplaced) || len(placed) != 0 || rec.Hash != "h2" || exists(filepath.Join(dir, "first.en.srt")) {
		t.Fatalf("placed %v, err %v, second record %+v", placed, err, rec)
	}
}

func TestImportCombinedEpisodeLeavesOtherSidecars(t *testing.T) {
	im, dir, _ := newImporter(t)
	ti := showTitle(8)
	season := filepath.Join(dir, "tv", "The Show (2020)", "Season 01")
	for i, e := range []string{"01", "02"} {
		src := filepath.Join(dir, "dl", "The.Show.S01E"+e+".720p.HDTV.mkv")
		write(t, src, "old"+e)
		pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{i + 1}}
		if _, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: "x"}); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(season, "The Show - S01E"+e+".en.srt"), "sub"+e)
	}
	src := filepath.Join(dir, "dl", "The.Show.S01E01E02.1080p.WEB-DL.mkv")
	write(t, src, "both")
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{1, 2}}
	res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: "The.Show.S01E01E02.1080p.WEB-DL"})
	if err != nil || res.Skipped || len(res.Replaced) != 2 {
		t.Fatalf("combined upgrade: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(season, "The Show - S01E01-E02.en.srt")); err == nil {
		t.Fatal("a single episode's subtitle was given to the combined video")
	}
	for _, e := range []string{"01", "02"} {
		if b, _ := os.ReadFile(filepath.Join(season, "The Show - S01E"+e+".en.srt")); string(b) != "sub"+e {
			t.Errorf("sidecar of E%s changed: %q", e, b)
		}
	}
}

func TestPlanTVKeepsExplicitEpisodesMissingFromMetadata(t *testing.T) {
	ps, _ := PlanTV(rels("The.Show.S01E01E02.1080p.mkv"), "The.Show.S01E01E02.1080p", showTitle(1))
	if len(ps) != 1 || !reflect.DeepEqual(ps[0].Episodes, []int{1, 2}) || !ps[0].Unverified {
		t.Fatalf("got %+v", ps)
	}
	ps, _ = PlanTV(rels("The.Show.S01E01E02.1080p.mkv"), "x", showTitle(2))
	if len(ps) != 1 || !reflect.DeepEqual(ps[0].Episodes, []int{1, 2}) || ps[0].Unverified {
		t.Fatalf("all known: %+v", ps)
	}
}

func TestPartialMetadataDisablesAbsoluteMatching(t *testing.T) {
	// Season 1 failed to load: only season 2 is known.
	ti := Title{Kind: media.TV, Title: "The Show", Anime: true, Partial: true}
	for e := 1; e <= 12; e++ {
		ti.Episodes = append(ti.Episodes, Episode{Season: 2, Number: e})
	}
	for _, e := range ti.Show().Episodes {
		if e.Absolute != 0 {
			t.Fatalf("absolute number derived from partial metadata: %+v", e)
		}
	}
	ps, skips := PlanTV(rels("[Grp] The Show - 01 (1080p).mkv"), "[Grp] The Show - 01 (1080p)", ti)
	if len(ps) != 0 || len(skips) != 1 {
		t.Fatalf("absolute file matched against partial metadata: %+v", ps)
	}
	// Explicit SxxEyy still works.
	if ps, _ := PlanTV(rels("The.Show.S02E03.mkv"), "x", ti); len(ps) != 1 || ps[0].Season != 2 {
		t.Fatalf("explicit: %+v", ps)
	}
}

func TestImportKeepsUnknownAndMultiEpisodeFiles(t *testing.T) {
	im, dir, _ := newImporter(t)
	ti := showTitle(8)
	season := filepath.Join(dir, "tv", "The Show (2020)", "Season 01")
	write(t, filepath.Join(season, "The Show - S01E01.mkv"), "hand placed")
	write(t, filepath.Join(season, "The Show - S01E02-E03.mkv"), "double")

	src := filepath.Join(dir, "dl", "The.Show.S01E01.1080p.WEB-DL.mkv")
	write(t, src, "new")
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{1}}
	res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: "The.Show.S01E01.1080p.WEB-DL"})
	if err != nil || !res.Skipped || !strings.Contains(res.Reason, "unknown") {
		t.Fatalf("unknown quality: %+v %v", res, err)
	}

	src2 := filepath.Join(dir, "dl", "The.Show.S01E02.1080p.WEB-DL.mkv")
	write(t, src2, "new2")
	pl2 := Placement{Video: SourceFile{Rel: filepath.Base(src2), Path: src2}, Season: 1, Episodes: []int{2}}
	res, err = im.Import(context.Background(), Request{Title: ti, Placement: pl2, Release: "x", Replace: true})
	if err != nil || !res.Skipped || !strings.Contains(res.Reason, "S01E03") {
		t.Fatalf("multi-episode: %+v %v", res, err)
	}
}

func TestImportReplacesOnlySelectedEpisodes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		old    []int // recorded assignment of the old file, nil for a hand-placed video
		wanted map[[2]int]bool
		skip   bool
	}{
		{"hand-placed E02", nil, map[[2]int]bool{{1, 3}: true, {2, 2}: true}, true},
		{"recorded pair", []int{2, 3}, map[[2]int]bool{{1, 3}: true}, true},
		{"no selection", []int{2}, map[[2]int]bool{}, true},
		{"both requested", []int{2, 3}, map[[2]int]bool{{1, 2}: true, {1, 3}: true}, false},
		{"only E03 exists and was requested", []int{3}, map[[2]int]bool{{1, 3}: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			im, dir, hooks := newImporter(t)
			show := showTitle(3)
			write(t, filepath.Join(im.TitleFolder(show), "Season 01", "The.Show.S01E01.mkv"), "one")
			old := filepath.Join(im.TitleFolder(show), "Season 1", "The.Show.S01E02.720p.HDTV.mkv")
			write(t, old, "original")
			if tc.old != nil {
				if err := im.Store().Put(FileRecord{TitleKey: show.Key(), Season: 1, Episodes: tc.old, Path: old, Rank: -1}); err != nil {
					t.Fatal(err)
				}
			}
			src := filepath.Join(dir, "The.Show.S01E02-E03.1080p.WEB-DL.mkv")
			write(t, src, "new")
			p := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{2, 3}}
			checked := false
			hooks.BeforeImport(func(context.Context, Candidate) error { checked = true; return nil })
			res, err := im.Import(t.Context(), Request{Title: show, Placement: p, Hash: "new", ReplaceEpisodes: tc.wanted})
			if err != nil || res.Skipped != tc.skip || checked == tc.skip {
				t.Fatalf("import %+v, %v, before hook ran %t", res, err, checked)
			}
			store, err := OpenStore(im.Store().path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.skip {
				if b, err := os.ReadFile(old); err != nil || string(b) != "original" || !strings.Contains(res.Reason, "S01E02") {
					t.Fatalf("expected to keep E02: %q, %v, %+v", b, err, res)
				}
				if _, ok := store.Record(old); ok != (tc.old != nil) {
					t.Fatalf("ownership changed: %+v", store.Files(show.Key()))
				}
				return
			}
			if _, err := os.Stat(old); !os.IsNotExist(err) {
				t.Fatalf("requested replacement left old file: %v", err)
			}
			if r, ok := store.Record(res.Path); !ok || r.Hash != "new" || !slices.Equal(r.Episodes, p.Episodes) || store.FileCount() != 1 {
				t.Fatalf("replacement ownership: %+v", store.Files(show.Key()))
			}
		})
	}
}

func TestImportMovieAndBeforeHook(t *testing.T) {
	im, dir, hooks := newImporter(t)
	block := true
	hooks.BeforeImport(func(_ context.Context, c Candidate) error {
		if block {
			return ErrRetryLater
		}
		return nil
	})
	src := filepath.Join(dir, "dl", "Inception.2010.1080p.BluRay.mkv")
	write(t, src, "movie")
	ti := Title{Kind: media.Movie, Title: "Inception", Year: 2010, TmdbID: 27205}
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}}
	if _, err := im.Import(context.Background(), Request{Title: ti, Placement: pl}); !errors.Is(err, ErrRetryLater) {
		t.Fatalf("want retry, got %v", err)
	}
	block = false
	res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "movies", "Inception (2010)", "Inception (2010).mkv"); res.Path != want {
		t.Fatalf("path %s, want %s", res.Path, want)
	}
}

func TestImportKeepsBothFilesOfOneDownloadThatShareAnEpisode(t *testing.T) {
	for _, order := range [][]int{{0, 1}, {1, 0}} {
		im, dir, _ := newImporter(t)
		ti := showTitle(8)
		var pls []Placement
		for _, f := range []struct {
			name string
			eps  []int
		}{{"The.Show.S01E01.1080p.WEB-DL.mkv", []int{1}}, {"The.Show.S01E01E02.720p.WEB-DL.mkv", []int{1, 2}}} {
			src := filepath.Join(dir, "dl", f.name)
			write(t, src, f.name)
			pls = append(pls, Placement{Video: SourceFile{Rel: f.name, Path: src}, Season: 1, Episodes: f.eps})
		}
		for _, i := range order {
			res, err := im.Import(context.Background(), Request{Title: ti, Placement: pls[i], Release: "The.Show.S01.WEB-DL", Hash: "h1", Replace: true})
			if err != nil || res.Skipped {
				t.Fatalf("order %v: import %s: %+v %v", order, pls[i].Video.Rel, res, err)
			}
		}
		season := filepath.Join(dir, "tv", "The Show (2020)", "Season 01")
		for _, n := range []string{"The Show - S01E01.mkv", "The Show - S01E01-E02.mkv"} {
			if _, err := os.Stat(filepath.Join(season, n)); err != nil {
				t.Errorf("order %v: %s is gone", order, n)
			}
		}
		// A better E01 from another download replaces the single and
		// leaves the pair, which still holds E02.
		src := filepath.Join(dir, "dl2", "The.Show.S01E01.2160p.WEB-DL.mkv")
		write(t, src, "uhd")
		pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{1}}
		res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: "The.Show.S01E01.2160p.WEB-DL", Hash: "h2", Replace: true})
		if err != nil || res.Skipped || len(res.Replaced) != 1 || filepath.Base(res.Replaced[0]) != "The Show - S01E01.mkv" {
			t.Fatalf("order %v: upgrade: %+v %v", order, res, err)
		}
		if b, _ := os.ReadFile(filepath.Join(season, "The Show - S01E01.mkv")); string(b) != "uhd" {
			t.Errorf("order %v: E01 is %q, want the upgrade", order, b)
		}
		if _, err := os.Stat(filepath.Join(season, "The Show - S01E01-E02.mkv")); err != nil {
			t.Errorf("order %v: the pair is gone", order)
		}
	}
}

// A file Sonarr placed holds the episodes its record lists, whatever its
// name says: an upgrade of one of them must not delete the other.
func TestImportKeepsARecordedMultiEpisodeFileWithAPlainName(t *testing.T) {
	im, dir, _ := newImporter(t)
	ti := showTitle(8)
	old := filepath.Join(dir, "tv", "The Show (2020)", "Season 01", "Pilot.mkv")
	write(t, old, "double")
	if err := im.Store().Put(FileRecord{TitleKey: ti.Key(), Season: 1, Episodes: []int{1, 2}, Path: old, Rank: QualityRank("x.720p.HDTV")}); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "dl", "The.Show.S01E01.1080p.WEB-DL.mkv")
	write(t, src, "new")
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{1}}
	res, err := im.Import(context.Background(), Request{Title: ti, Placement: pl, Release: "The.Show.S01E01.1080p.WEB-DL", Replace: true})
	if err != nil || !res.Skipped || !strings.Contains(res.Reason, "S01E02") {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("the only copy of S01E02 was deleted")
	}
}

func TestImportTrustsRecordedEpisodesOverTheFilename(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		collision, linked, alias bool
	}{
		{"The.Show.S01E01.720p.mkv", false, false, false},
		{"The.Show.S01E01.720p.mkv", false, false, true},
		{"The Show - S01E01.mkv", true, false, false},
		{"The Show - S01E01.mkv", true, true, false},
		{"The Show - S01E01.mkv", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			im, dir, _ := newImporter(t)
			show := showTitle(2)
			old := filepath.Join(im.TitleFolder(show), "Season 01", tc.name)
			write(t, old, "episode two")
			if tc.alias {
				alias := filepath.Join(im.cfg.TVRoot, "mapped")
				if err := os.Symlink(filepath.Dir(old), alias); err != nil {
					t.Fatal(err)
				}
				old = filepath.Join(alias, tc.name)
			}
			if err := im.Store().Put(FileRecord{TitleKey: show.Key(), Path: old, Season: 1, Episodes: []int{2}}); err != nil {
				t.Fatal(err)
			}
			if got := im.Existing(show, 1, []int{1}); len(got) != 0 {
				t.Errorf("episode one already present at %v", got)
			}
			src := filepath.Join(dir, "The.Show.S01E01.mkv")
			if tc.linked {
				if err := os.Link(old, src); err != nil {
					t.Fatal(err)
				}
			} else {
				write(t, src, "episode one")
			}
			pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{1}}
			res, err := im.Import(t.Context(), Request{Title: show, Placement: pl, Replace: true})
			if tc.collision {
				if !errors.Is(err, ErrExists) {
					t.Errorf("destination collision: %+v, %v", res, err)
				}
			} else if err != nil || res.Skipped || !im.Store().HasEpisode(show.Key(), 1, 1) {
				t.Errorf("separate destination: %+v, %v", res, err)
			}
			reopened, err := OpenStore(im.Store().path)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(old); err != nil || string(got) != "episode two" || !reopened.HasEpisode(show.Key(), 1, 2) {
				t.Fatalf("lost episode two: %q, %v", got, err)
			}
		})
	}
}

func TestImportRefusesReplacementOutsideLibrary(t *testing.T) {
	im, dir, _ := newImporter(t)
	movie := Title{Kind: media.Movie, TmdbID: 77, Title: "Film"}
	old := filepath.Join(dir, "archive", "Film.mkv")
	write(t, old, "original")
	if err := im.Store().Put(FileRecord{TitleKey: movie.Key(), Path: old}); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "dl", "Film.1080p.mkv")
	write(t, src, "upgrade")
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}}
	_, err := im.Import(t.Context(), Request{Title: movie, Placement: pl, Replace: true})
	if !errors.Is(err, ErrOutsideLibrary) {
		t.Errorf("upgrade error = %v", err)
	}
	if _, ok := im.Store().Record(old); !ok || !exists(old) {
		t.Error("lost the archived movie or its record")
	}
}

func TestImportRefusesDestinationThroughOutsideFolder(t *testing.T) {
	im, dir, _ := newImporter(t)
	show := showTitle(1)
	old := filepath.Join(im.cfg.TVRoot, "real", "episode.mkv")
	write(t, old, "episode one")
	if err := im.Store().Put(FileRecord{TitleKey: show.Key(), Path: old, Season: 1, Episodes: []int{1}}); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "archive")
	if err := os.Mkdir(archive, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(archive, im.TitleFolder(show)); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "Show.S01E01.mkv")
	write(t, src, "upgrade")
	pl := Placement{Video: SourceFile{Rel: filepath.Base(src), Path: src}, Season: 1, Episodes: []int{1}}
	_, err := im.Import(t.Context(), Request{Title: show, Placement: pl, Replace: true})
	if !errors.Is(err, ErrOutsideLibrary) || !exists(old) || exists(filepath.Join(archive, "Season 01")) {
		t.Fatalf("upgrade through linked folder: %v, original present: %t", err, exists(old))
	}
}

func TestSparseEpisodeName(t *testing.T) {
	eps := []int{3, 1}
	token := EpisodeToken(1, eps)
	if token != "S01E01E03" || !reflect.DeepEqual(eps, []int{3, 1}) {
		t.Fatalf("token %q, input %v", token, eps)
	}
	if got := release.Parse("Show." + token + ".mkv").Episodes; !reflect.DeepEqual(got, []int{1, 3}) {
		t.Fatalf("parsed %q as %v", token, got)
	}
}

func TestMoveRecordsCopyWhenSourceCannotBeRemoved(t *testing.T) {
	im, dir, hooks := newImporter(t)
	im.cfg.Mode = ModeMove
	dl := filepath.Join(dir, "download")
	src := filepath.Join(dl, "Film.mkv")
	write(t, src, "film")
	im.cfg.MovieRoot = ""
	for _, base := range []string{"/dev/shm", "/tmp"} {
		root, err := os.MkdirTemp(base, "roarr-move-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { os.RemoveAll(root) })
		if errors.Is(os.Link(src, filepath.Join(root, "probe")), syscall.EXDEV) {
			im.cfg.MovieRoot = root
			break
		}
	}
	if im.cfg.MovieRoot == "" {
		t.Skip("requires a second writable filesystem")
	}
	if err := os.Chmod(dl, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dl, 0o755) })
	if err := os.WriteFile(filepath.Join(dl, "probe"), nil, 0o600); err == nil {
		t.Skip("download directory remains writable")
	}
	var events []Event
	hooks.AfterImport(func(_ context.Context, e Event) { events = append(events, e) })
	title := Title{Kind: media.Movie, TmdbID: 1, Title: "Film"}
	pl := Placement{Video: SourceFile{Rel: "Film.mkv", Path: src}}
	res, err := im.Import(t.Context(), Request{Title: title, Placement: pl})
	if err != nil || res.Method != "copy" || !exists(src) || len(events) != 1 || events[0].Method != "copy" {
		t.Fatalf("move fallback: %+v, %v, events %+v", res, err, events)
	}
	if data, err := os.ReadFile(res.Path); err != nil || string(data) != "film" {
		t.Fatalf("copy: %q, %v", data, err)
	}
	reopened, err := OpenStore(im.store.path)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := reopened.Record(res.Path); !ok || r.Method != "copy" || r.TitleKey != title.Key() {
		t.Fatalf("reopened copy: %+v", r)
	}
}

func TestHardlinkStorageFailureDoesNotCopy(t *testing.T) {
	orig := linkFile
	defer func() { linkFile = orig }()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "dest")
	write(t, src, "data")
	for _, cause := range []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EIO} {
		linkFile = func(string, string) error { return &os.LinkError{Op: "link", Err: cause} }
		if _, err := Transfer(src, dst, ModeHardlink); !errors.Is(err, cause) {
			t.Fatalf("expected %v, got %v", cause, err)
		}
		if ents, err := os.ReadDir(dir); err != nil || len(ents) != 1 || ents[0].Name() != "source" {
			t.Fatalf("files=%v err=%v", ents, err)
		}
	}
}

func TestImportRestoresOldVideoWhenRecordCannotBeSaved(t *testing.T) {
	for _, mode := range []Mode{ModeHardlink, ModeCopy, ModeMove} {
		t.Run(string(mode), func(t *testing.T) {
			im, dir, _ := newImporter(t)
			im.cfg.Mode = mode
			title := Title{Kind: media.Movie, Title: "Film", TmdbID: 7}
			src := filepath.Join(dir, "downloads", "film.mkv")
			write(t, src, "new")
			p := Placement{Video: SourceFile{Rel: "film.mkv", Path: src}}
			dst, err := im.Destination(title, p)
			if err != nil {
				t.Fatal(err)
			}
			write(t, dst, "old")
			sub := strings.TrimSuffix(dst, ".mkv") + ".en.srt"
			write(t, sub, "old subtitle")
			write(t, src+".srt", "new subtitle")
			p.Subtitles = []SubtitleRef{{File: SourceFile{Rel: "film.en.srt", Path: src + ".srt"}, Info: SubtitleInfo{Lang: "en"}}}
			before := map[string]os.FileInfo{}
			for _, path := range []string{dst, src, sub, src + ".srt"} {
				before[path], err = os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := im.store.Put(FileRecord{TitleKey: title.Key(), Path: dst, Hash: "old", Subtitles: []string{sub}}); err != nil {
				t.Fatal(err)
			}
			tmp := im.store.path + ".tmp"
			if err := os.Mkdir(tmp, 0700); err != nil {
				t.Fatal(err)
			}
			req := Request{Title: title, Placement: p, Hash: "new", Replace: true}
			if _, err := im.Import(t.Context(), req); err == nil {
				t.Fatal("reported successful import")
			}
			for path, want := range map[string]string{src: "new", dst: "old", sub: "old subtitle", src + ".srt": "new subtitle"} {
				if now, err := os.Stat(path); err != nil || !os.SameFile(before[path], now) {
					t.Fatalf("rollback changed %s: %v", path, err)
				}
				if b, err := os.ReadFile(path); err != nil || string(b) != want {
					t.Fatalf("%s: %q %v", path, b, err)
				}
			}
			reopened, err := OpenStore(im.store.path)
			if err != nil {
				t.Fatal(err)
			}
			if rec, _ := reopened.Record(dst); rec.Hash != "old" || !slices.Equal(rec.Subtitles, []string{sub}) {
				t.Fatalf("lost ownership %+v", rec)
			}
			if err := os.Remove(tmp); err != nil {
				t.Fatal(err)
			}
			late := SubtitleRef{File: SourceFile{Rel: "film.fr.srt", Path: src + ".fr.srt"}, Info: SubtitleInfo{Lang: "fr"}}
			write(t, late.File.Path, "late")
			add := func(hash string) error {
				_, _, err := im.AddSubtitles(dst, hash, "", []SubtitleRef{late})
				return err
			}
			if err := add("new"); !errors.Is(err, ErrVideoReplaced) || !exists(late.File.Path) {
				t.Fatalf("attached new track to restored original: %v", err)
			}
			if _, err := im.Import(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if err := add("old"); !errors.Is(err, ErrVideoReplaced) || !exists(late.File.Path) {
				t.Fatalf("attached original track to replacement: %v", err)
			}
			if err := add("new"); err != nil {
				t.Fatal(err)
			}
			reloaded, err := OpenStore(im.store.path)
			if err != nil {
				t.Fatal(err)
			}
			french := strings.TrimSuffix(dst, ".mkv") + ".fr.srt"
			if rec, _ := reloaded.Record(dst); rec.Hash != "new" || !slices.Equal(rec.Subtitles, []string{sub, french}) {
				t.Fatalf("wrong owner after retry %+v", rec)
			}
			if b, err := os.ReadFile(french); err != nil || string(b) != "late" {
				t.Fatalf("late track: %q %v", b, err)
			}
		})
	}
}

func TestImportReplayChecksFileIdentity(t *testing.T) {
	im, dir, hooks := newImporter(t)
	im.cfg.Mode = ModeCopy
	src := filepath.Join(dir, "dl", "Show.S01E01.mkv")
	write(t, src, "movie")
	req := Request{Title: showTitle(1), Hash: "one", Release: "show", Replace: true,
		Placement: Placement{Video: SourceFile{Rel: "Show.S01E01.mkv", Path: src}, Season: 1, Episodes: []int{1}}}
	count := 0
	hooks.AfterImport(func(context.Context, Event) { count++ })
	res, err := im.Import(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	// A late subtitle can also commit before the job records it.
	s1 := SubtitleRef{File: SourceFile{Rel: "a.en.srt", Path: src + ".srt"}, Info: SubtitleInfo{Lang: "en"}}
	s2 := SubtitleRef{File: SourceFile{Rel: "b.en.srt", Path: src + ".2.srt"}, Info: SubtitleInfo{Lang: "en"}}
	write(t, s1.File.Path, "track")
	write(t, s2.File.Path, "other")
	tracks := []SubtitleRef{s1, s2}
	paths, errs, err := im.AddSubtitles(res.Path, req.Hash, req.Release, tracks)
	if err != nil || len(errs) > 0 || len(paths) != 2 || paths[0] == paths[1] {
		t.Fatalf("%v %v %v", paths, errs, err)
	}
	st, err := OpenStore(im.store.path)
	if err != nil {
		t.Fatal(err)
	}
	im = New(im.cfg, st, hooks)
	if err := os.Remove(s1.File.Path); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if got, errs, err := im.AddSubtitles(res.Path, req.Hash, req.Release, tracks); err != nil || len(errs) != 0 || !slices.Equal(got, paths) {
		t.Fatalf("replayed subtitles: %v %v %v", got, errs, err)
	}
	if now, err := os.Stat(paths[0]); err != nil || !os.SameFile(original, now) {
		t.Fatal("subtitle copied again")
	}
	// Both impostors have the original length and modification time.
	replace := func(path string) {
		t.Helper()
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		write(t, path+".new", "other")
		if err := os.Chtimes(path+".new", st.ModTime(), st.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	replace(paths[0])
	if _, errs, err := im.AddSubtitles(res.Path, req.Hash, req.Release, tracks); err != nil || errs[s1.File.Rel] == "" {
		t.Fatalf("adopted changed subtitle: %v %v", errs, err)
	}
	replace(res.Path)
	if _, err := im.Import(t.Context(), req); err == nil || count != 1 {
		t.Fatalf("adopted changed video: %v, hooks %d", err, count)
	}
	if _, _, err := im.AddSubtitles(res.Path, req.Hash, req.Release, tracks); err == nil {
		t.Fatalf("added subtitles to changed video: %v", err)
	}
	for _, path := range []string{res.Path, paths[0]} {
		if b, err := os.ReadFile(path); err != nil || string(b) != "other" {
			t.Fatalf("overwrote %s: %q %v", path, b, err)
		}
	}
}
