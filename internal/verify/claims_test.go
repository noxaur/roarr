package verify

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/noxaur/roarr/internal/release"
)

func loadProbe(t *testing.T, name string) *Probe {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseProbe(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseClaims(t *testing.T) {
	cases := []struct {
		title string
		want  Claims
	}{
		{"The.Expanse.S01E01.1080p.WEB-DL.DDP5.1.H.264-NTb", Claims{Resolution: 1080, Codec: "x264"}},
		{"Dune.Part.Two.2024.MULTi.TRUEFRENCH.2160p.UHD.BluRay.x265.10bit.HDR.DTS-HD.MA.7.1-GROUP", Claims{Resolution: 2160, Codec: "x265", HDR: "HDR", TenBit: true, Multi: true, Audio: []string{"fra"}}},
		{"Show.S02E03.720p.HDTV.x264.ENG.SUBS-GRP", Claims{Resolution: 720, Codec: "x264", AnySubs: true, Subs: []string{"eng"}}},
		{"Movie.2019.1080p.WEBRip.x264.ESub-GRP", Claims{Resolution: 1080, Codec: "x264", AnySubs: true, Subs: []string{"eng"}}},
		{"Le.Film.2021.VOSTFR.1080p.WEB.H264-GRP", Claims{Resolution: 1080, Codec: "x264", AnySubs: true, Subs: []string{"fra"}}},
		{"Der.Film.2020.German.DL.1080p.BluRay.x264-GRP", Claims{Resolution: 1080, Codec: "x264", Multi: true, Audio: []string{"deu"}}},
		{"[SubsPlease] Frieren - 05 (1080p) [ABCD1234].mkv", Claims{Resolution: 1080}},
		{"Anime.S01.1080p.BluRay.x265.Dual.Audio.Multi-Subs-GRP", Claims{Resolution: 1080, Codec: "x265", Multi: true, MultiSubs: true, AnySubs: true}},
		{"Film.2022.1080p.WEB-DL.ITA.ENG.Sub.ITA.ENG-GRP", Claims{Resolution: 1080, Multi: true, Audio: []string{"ita", "eng"}, AnySubs: true, Subs: []string{"ita", "eng"}}},
		{"Film.2021.1080p.Sub.French.mkv", Claims{Resolution: 1080, AnySubs: true, Subs: []string{"fra"}}},
		{"Film.2021.ENG.Sub.French", Claims{Audio: []string{"eng"}, AnySubs: true, Subs: []string{"fra"}}},
		{"Film.2021.French", Claims{Audio: []string{"fra"}}},
		{"Film.2021.French.VF2", Claims{Audio: []string{"fra"}, Multi: true}},
		{"[Anime Time] Show - 02 [1080p][Eng Sub]", Claims{Resolution: 1080, AnySubs: true, Subs: []string{"eng"}}},
		{"Movie.2021.1080p.PTBR.SUBS.mkv", Claims{Resolution: 1080, AnySubs: true, Subs: []string{"por"}}},
		{"Movie.2021.DKSub.Jp.Subtitles", Claims{AnySubs: true, Subs: []string{"dan", "jpn"}}},
		{"[Erai-raws] Show - 27v2 [1080p][Multiple Subtitle]", Claims{Resolution: 1080, AnySubs: true, MultiSubs: true}},
		{"Show.S01E01.1080p.WEB.x264-FR&Co.mkv", Claims{Resolution: 1080, Codec: "x264"}},
		{"Show.S01E01.1080p.WEB.x264-FR&Co.m4v", Claims{Resolution: 1080, Codec: "x264"}},
		{" Show.S01E01.1080p.WEB.x264.SUBS-FR&Co.M4V ", Claims{Resolution: 1080, Codec: "x264", AnySubs: true}},
		{"Show.S01E01.1080p.WEB.x264-FR.mkv", Claims{Resolution: 1080, Codec: "x264"}},
		{"Show.S01E01.1080p.WEB.x264-FR [ABCD1234].mkv", Claims{Resolution: 1080, Codec: "x264"}},
		{"Show.S01E01.1080p.WEB.x264-FR [WEB].mkv", Claims{Resolution: 1080, Codec: "x264"}},
		{"Show.S01E01.1080p.WEB.x264[FR].mkv", Claims{Resolution: 1080, Codec: "x264"}},
		{"Show.S01E01.1080p.WEB.x264- FR.mkv", Claims{Resolution: 1080, Codec: "x264"}},
		{"[FR] Show.S01E01.1080p.WEB-DL.FR.mkv", Claims{Resolution: 1080, Audio: []string{"fra"}}},
		{"Show.S01E01.FR.1080p.WEB.x264-FR.mkv", Claims{Resolution: 1080, Codec: "x264", Audio: []string{"fra"}}},
		{"Show.S01E01.1080p.WEB-DL.FR.mkv", Claims{Resolution: 1080, Audio: []string{"fra"}}},
		{"Show.S01E01.WEB-DL.ENG-FR", Claims{Multi: true, Audio: []string{"eng", "fra"}}},
		{"Show.S01E01.WEB-DL-ENG&FR", Claims{Multi: true, Audio: []string{"eng", "fra"}}},
		{"Show.S01E01.WEB-DL.ENG-SUBS", Claims{AnySubs: true, Subs: []string{"eng"}}},
		// Language-looking title words do not count.
		{"It.2017.1080p.BluRay.x264-GRP", Claims{Resolution: 1080, Codec: "x264"}},
		{"Show.S01E01.It.Is.No.Game.1080p.WEB-DL", Claims{Resolution: 1080}},
		{"The.Office.UK.S01E01.720p.WEB-DL-GRP", Claims{Resolution: 720}},
		{"Show.S01E01.1080p.WEB-DL.x264.HC-GRP", Claims{Resolution: 1080, Codec: "x264", HardSubbed: true}},
	}
	for _, c := range cases {
		got := ParseClaims(c.title)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.title, got, c.want)
		}
		info := release.Parse(c.title)
		if got := ParseClaimsWithInfo(c.title, &info); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s with parsed info:\n got %+v\nwant %+v", c.title, got, c.want)
		}
	}
}

func checkByName(cs []Check, name string) (Check, bool) {
	for _, c := range cs {
		if c.Name == name {
			return c, true
		}
	}
	return Check{}, false
}

func TestCompareClaimsMatches(t *testing.T) {
	p := loadProbe(t, "multi.json")
	cl := ParseClaims("Movie.2024.MULTi.VFF.1080p.BluRay.x265.10bit.HDR.ENG.SUBS-GRP")
	cs := CompareClaims(cl, p, Sidecars{})
	for _, name := range []string{"resolution", "codec", "hdr", "bitdepth", "audio", "subtitles"} {
		c, ok := checkByName(cs, name)
		if !ok {
			t.Fatalf("no %s check in %+v", name, cs)
		}
		if c.Level != Pass {
			t.Errorf("%s = %s: %s", name, c.Level, c.Reason)
		}
	}
	// The cover art is not the video stream.
	coverFirst := &Probe{Streams: []Stream{p.Streams[len(p.Streams)-1], p.Streams[0]}}
	if v, _ := coverFirst.Video(); v.CodecName != "hevc" {
		t.Fatalf("video stream = %s", v.CodecName)
	}
}

func TestCompareClaimsMismatches(t *testing.T) {
	p := loadProbe(t, "fake.json")
	cl := ParseClaims("Big.Movie.2023.MULTi.2160p.WEB-DL.x265.ENG.SUBS-FAKE")
	cs := CompareClaims(cl, p, Sidecars{})
	want := map[string]Level{"resolution": Fail, "codec": Warn, "audio": Fail, "subtitles": Fail}
	for name, lvl := range want {
		c, ok := checkByName(cs, name)
		if !ok {
			t.Fatalf("no %s check", name)
		}
		if c.Level != lvl {
			t.Errorf("%s = %s (%s), want %s", name, c.Level, c.Reason, lvl)
		}
	}
	if c, _ := checkByName(cs, "subtitles"); !strings.Contains(c.Reason, "empty") {
		t.Errorf("subtitle reason = %q", c.Reason)
	}
	if d := p.Duration(); d != 6730 {
		t.Errorf("duration from DURATION tag = %v", d)
	}
}

func TestDolbyVisionClaim(t *testing.T) {
	p := loadProbe(t, "multi.json")
	claim := ParseClaims("Film.2020.1080p.DV")
	c, _ := checkByName(CompareClaims(claim, p, Sidecars{}), "hdr")
	if c.Level != Warn || !strings.Contains(c.Reason, "cannot confirm Dolby Vision") {
		t.Errorf("PQ alone: %+v", c)
	}
	p.Streams[0].SideData = []map[string]any{{"side_data_type": "DOVI configuration record"}}
	if c, _ := checkByName(CompareClaims(claim, p, Sidecars{}), "hdr"); c.Level != Pass {
		t.Errorf("with Dolby Vision metadata: %+v", c)
	}
}

func TestCompareAudioLanguage(t *testing.T) {
	p := loadProbe(t, "fake.json")
	c := compareAudio(ParseClaims("Film.2020.GERMAN.1080p.BluRay.x264-GRP"), p)
	if c.Level != Fail || !strings.Contains(c.Reason, "German") {
		t.Fatalf("german claim vs russian audio: %s %s", c.Level, c.Reason)
	}
	// Untagged audio cannot be confirmed either way.
	p.Streams[1].Tags = nil
	c = compareAudio(ParseClaims("Film.2020.GERMAN.1080p.BluRay.x264-GRP"), p)
	if c.Level != Warn {
		t.Fatalf("untagged: %s %s", c.Level, c.Reason)
	}
	// No claim: one track is fine.
	if c := compareAudio(ParseClaims("Film.2020.1080p.BluRay.x264-GRP"), p); c.Level != Pass {
		t.Fatalf("no claim: %s %s", c.Level, c.Reason)
	}
	multi := ParseClaims("Film.2020.MULTi.TRUEFRENCH.1080p")
	if c := compareAudio(multi, p); c.Level != Fail {
		t.Errorf("one untagged track cannot be MULTi: %+v", c)
	}
	p.Streams = append(p.Streams, Stream{CodecType: "audio", Tags: map[string]string{"language": "eng"}})
	if c := compareAudio(multi, p); c.Level != Warn {
		t.Errorf("second language unconfirmed: %+v", c)
	}
}

func TestMultipleSubtitleLanguages(t *testing.T) {
	cl := ParseClaims("Film.2021.Multi.Subs")
	eng := Stream{CodecType: "subtitle", Tags: map[string]string{"language": "eng"}}
	for _, tc := range []struct {
		second string
		frames string
		want   Level
	}{
		{"en", "20", Warn},
		{"fr", "0", Warn},
		{"", "20", Warn},
		{"fr", "20", Pass},
	} {
		p := &Probe{Streams: []Stream{eng, {CodecType: "subtitle", NbFrames: tc.frames, Tags: map[string]string{"language": tc.second}}}}
		got, ran := compareSubs(cl, p, Sidecars{})
		if !ran || got.Level != tc.want {
			t.Errorf("second language %q, %s frames: %+v, want %s", tc.second, tc.frames, got, tc.want)
		}
	}
}

func TestSubtitleChecks(t *testing.T) {
	p := loadProbe(t, "multi.json")
	// Only a forced French track: claim of full French subs is a warning.
	c, _ := compareSubs(ParseClaims("Film.2020.1080p.BluRay.x264.SUBFRENCH-GRP"), p, Sidecars{})
	if c.Level != Warn || !strings.Contains(c.Reason, "forced") {
		t.Fatalf("forced only: %s %s", c.Level, c.Reason)
	}
	c, _ = compareSubs(ParseClaims("Film.2020.1080p.BluRay.x264.Sub.SPANISH-GRP"), p, Sidecars{})
	if c.Level != Fail {
		t.Fatalf("missing spanish: %s %s", c.Level, c.Reason)
	}
	if _, ok := compareSubs(ParseClaims("Film.2020.1080p.BluRay.x264-GRP"), p, Sidecars{}); ok {
		t.Fatal("no claim should produce no subtitle check")
	}
	// Hardsubs need no track.
	p.Streams = p.Streams[:4]
	c, _ = compareSubs(ParseClaims("Show.S01E01.1080p.WEB.x264.HC.SUBBED-GRP"), p, Sidecars{})
	if c.Level != Pass {
		t.Fatalf("hardsubbed: %s %s", c.Level, c.Reason)
	}
}

func TestResolutionTier(t *testing.T) {
	cases := map[[2]int]int{{3840, 2160}: 2160, {3840, 1600}: 2160, {1920, 800}: 1080, {1440, 1080}: 1080, {1280, 720}: 720, {1280, 534}: 720, {720, 576}: 576, {720, 480}: 480, {640, 360}: 480}
	for wh, want := range cases {
		if got := resolutionTier(wh[0], wh[1]); got != want {
			t.Errorf("%dx%d = %d, want %d", wh[0], wh[1], got, want)
		}
	}
}

func TestStreamLang(t *testing.T) {
	s := Stream{Tags: map[string]string{"language": "und", "title": "English (SDH)"}}
	if s.Lang() != "eng" {
		t.Fatalf("title fallback = %q", s.Lang())
	}
	s = Stream{Tags: map[string]string{"LANGUAGE": "pt-BR"}}
	if s.Lang() != "por" {
		t.Fatalf("region tag = %q", s.Lang())
	}
	if (Stream{}).Lang() != "" {
		t.Fatal("untagged should be empty")
	}
}

// These rules are shared with internal/transcode.
func TestProbeRules(t *testing.T) {
	pic := func(codec string, attached int) Stream {
		return Stream{CodecType: "video", CodecName: codec, Disposition: map[string]int{"attached_pic": attached}}
	}
	for _, c := range []struct {
		s    Stream
		want bool
	}{
		{pic("hevc", 0), true},
		{pic("hevc", 1), false},  // flagged cover art
		{pic("mjpeg", 0), false}, // cover art without the flag
		{pic("png", 0), false},
		{Stream{CodecType: "audio", CodecName: "aac"}, false},
	} {
		if got := c.s.IsPicture(); got != c.want {
			t.Errorf("IsPicture(%s, attached %d) = %v", c.s.CodecName, c.s.Disposition["attached_pic"], got)
		}
	}
	for label, want := range map[string]bool{
		"DOVI configuration record":    true,
		"Dolby Vision Metadata":        true,
		"Mastering display metadata":   false,
		"Content light level metadata": false,
	} {
		s := Stream{SideData: []map[string]any{{"side_data_type": label}}}
		if got := s.DolbyVision(); got != want {
			t.Errorf("DolbyVision(%q) = %v", label, got)
		}
		if hdr, known := s.HDR(); hdr != want || known != want {
			t.Errorf("HDR(%q) = %v, %v", label, hdr, known)
		}
	}
	// The container's duration wins; without one, the longest stream's.
	p := &Probe{Format: Format{Duration: "100.5"}, Streams: []Stream{{Duration: "90"}}}
	if d := p.Duration(); d != 100.5 {
		t.Errorf("duration = %v, want the container's", d)
	}
	p = &Probe{Streams: []Stream{{Duration: "90"}, {Tags: map[string]string{"DURATION": "00:01:40.500000000"}}}}
	if d := p.Duration(); d != 100.5 {
		t.Errorf("duration = %v, want the longest stream's", d)
	}
}

func TestCheckLanguage(t *testing.T) {
	probe := func(tracks ...string) *Probe {
		p := &Probe{}
		for i, l := range tracks {
			s := Stream{Index: i, CodecType: "audio"}
			if l != "" {
				s.Tags = map[string]string{"language": l}
			}
			p.Streams = append(p.Streams, s)
		}
		return p
	}
	cases := []struct {
		name  string
		p     *Probe
		want  []string
		level Level
		ran   bool
	}{
		{"French and Japanese, English wanted", probe("fre", "jpn"), []string{"English"}, Fail, true},
		{"English among others", probe("fre", "eng"), []string{"English"}, Pass, true},
		{"either of two", probe("jpn"), []string{"English", "Japanese"}, Pass, true},
		{"untagged", probe("fre", ""), []string{"English"}, "", false},
		{"any language", probe("fre"), nil, "", false},
		{"no audio", probe(), []string{"English"}, "", false},
	}
	for _, c := range cases {
		got, ran := CheckLanguage(c.p, c.want)
		if ran != c.ran || got.Level != c.level {
			t.Errorf("%s: got %+v (ran %v), want %s (ran %v)", c.name, got, ran, c.level, c.ran)
		}
	}
	if got, _ := CheckLanguage(probe("fre", "jpn"), []string{"English"}); got.Reason != "audio is French, Japanese, not English" {
		t.Errorf("reason = %q", got.Reason)
	}
}

func TestCheckSubtitleLanguage(t *testing.T) {
	probe := func(tracks ...string) *Probe {
		p := &Probe{}
		for i, l := range tracks {
			s := Stream{Index: i, CodecType: "subtitle", Tags: map[string]string{}}
			if l, forced := strings.CutSuffix(l, "!"); forced {
				s.Disposition = map[string]int{"forced": 1}
				s.Tags["language"] = l
			} else if l != "" {
				s.Tags["language"] = l
			}
			p.Streams = append(p.Streams, s)
		}
		return p
	}
	en := []string{"English"}
	cases := []struct {
		name  string
		p     *Probe
		sc    Sidecars
		hard  bool
		want  []string
		level Level
		ran   bool
	}{
		{"only French", probe("fre"), Sidecars{}, false, en, Fail, true},
		{"none at all", probe(), Sidecars{}, false, en, Fail, true},
		{"English embedded", probe("fre", "eng"), Sidecars{}, false, en, Pass, true},
		{"English sidecar", probe("fre"), Sidecars{Matched: []Sidecar{{Name: "Show.en.srt", Lang: "eng", Size: 4000}}}, false, en, Pass, true},
		{"forced English only", probe("eng!"), Sidecars{}, false, en, Fail, true},
		{"untagged track", probe("fre", ""), Sidecars{}, false, en, "", false},
		{"unmatched sidecar", probe("fre"), Sidecars{Other: 1}, false, en, "", false},
		{"hardsubbed", probe(), Sidecars{}, true, en, "", false},
		{"none needed", probe("fre"), Sidecars{}, false, nil, "", false},
	}
	for _, c := range cases {
		got, ran := CheckSubtitleLanguage(c.p, c.sc, c.hard, c.want)
		if ran != c.ran || got.Level != c.level {
			t.Errorf("%s: got %+v (ran %v), want %s (ran %v)", c.name, got, ran, c.level, c.ran)
		}
	}
	if got, _ := CheckSubtitleLanguage(probe("fre"), Sidecars{}, false, en); got.Reason != "subtitles are French, not English" {
		t.Errorf("reason = %q", got.Reason)
	}
}

func TestCheckSubtitleLanguageIgnoresUntaggedForced(t *testing.T) {
	p := &Probe{Streams: []Stream{
		{Index: 0, CodecType: "subtitle", Tags: map[string]string{"language": "fre"}},
		{Index: 1, CodecType: "subtitle", Disposition: map[string]int{"forced": 1}},
	}}
	if got, ran := CheckSubtitleLanguage(p, Sidecars{}, false, []string{"English"}); !ran || got.Level != Fail {
		t.Fatalf("got %+v (ran %v), want a failure", got, ran)
	}
}

func TestSubtitleTagsFromScene(t *testing.T) {
	for title, want := range map[string][]string{
		"Film.2020.1080p.WEB.x264.FRENCHSUBS.VOSTA-GRP": {"fra", "eng"},
		"Film.2020.1080p.WEB.x264.FRENCH.SUBS-GRP":      {"fra"},
	} {
		cl := ParseClaims(title)
		if !reflect.DeepEqual(cl.Subs, want) || len(cl.Audio) != 0 {
			t.Errorf("%s: subs %v audio %v, want subs %v and no audio", title, cl.Subs, cl.Audio, want)
		}
	}
}

func TestCheckSubtitleLanguageEdges(t *testing.T) {
	en := []string{"English"}
	forced := &Probe{Streams: []Stream{{Index: 0, CodecType: "subtitle", Disposition: map[string]int{"forced": 1}}}}
	if _, ran := CheckSubtitleLanguage(forced, Sidecars{}, true, en); ran {
		t.Error("hardsubbed file with only a forced track was judged")
	}
	idx := Sidecars{Matched: []Sidecar{{Name: "Film.en.idx", Lang: "eng", Size: 900}}}
	if got, ran := CheckSubtitleLanguage(&Probe{}, idx, false, en); !ran || got.Level != Fail {
		t.Errorf("idx without .sub: %+v (ran %v), want a failure", got, ran)
	}
	claim := ParseClaims("Film.2021.ENG.SUBS")
	if got, _ := compareSubs(claim, &Probe{}, idx); got.Level != Fail {
		t.Errorf("claim with index alone: %+v", got)
	}
	idx.Matched = append(idx.Matched, Sidecar{Name: "Film.en.sub", Lang: "eng"})
	if got, _ := compareSubs(claim, &Probe{}, idx); got.Level != Fail {
		t.Errorf("claim with empty data: %+v", got)
	}
	idx.Matched[1].Size = 4e6
	if got, _ := CheckSubtitleLanguage(&Probe{}, idx, false, en); got.Level != Pass {
		t.Errorf("idx with .sub: %+v, want a pass", got)
	}
	if got, _ := compareSubs(Claims{AnySubs: true}, &Probe{}, idx); got.Level != Pass || !strings.HasPrefix(got.Reason, "1 subtitle track") {
		t.Errorf("index and data should count once: %+v", got)
	}
	if got, _ := compareSubs(claim, &Probe{}, Sidecars{Matched: idx.Matched[1:]}); got.Level != Pass {
		t.Errorf("standalone .sub: %+v", got)
	}
}
