package release

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		in   string
		want Info
	}{
		{"Everybody.Except.Me.S02E01.1080p", Info{Title: "Everybody Except Me", Seasons: []int{2}, Episodes: []int{1}, Resolution: 1080}},
		{"A.Complete.Unknown.2024.1080p.WEB-DL", Info{Title: "A Complete Unknown", Year: 2024, Resolution: 1080, Source: SourceWEBDL}},
		{"Show.Complete.Series.2020.1080p", Info{Title: "Show", Complete: true, Year: 2020, Resolution: 1080}},
		{"Show.ENGSUB.1080p", Info{Title: "Show ENGSUB", Subtitles: []string{"English"}, Subbed: true, Resolution: 1080}},
		{"Show.VOSTFR", Info{Title: "Show VOSTFR", Subtitles: []string{"French"}, Subbed: true}},
		{"Show.S01E02.5.1.3GB", Info{Title: "Show", Seasons: []int{1}, Episodes: []int{2}, Channels: "5.1"}},
		{"[Grp] Show S02 - 06 [1080p]", Info{Title: "Show", Seasons: []int{2}, Absolute: []int{6}, seasonDash: true, Group: "Grp", Resolution: 1080}},
		{"Show.Complete.1080p.WEB", Info{Title: "Show", Bundle: unbounded, ScopeIssue: "pack has no reliable episode boundaries", Resolution: 1080, Source: SourceWEB}},
		{"Show.S01E02.1080p.HDR10+.DD5.1", Info{Title: "Show", Seasons: []int{1}, Episodes: []int{2}, Resolution: 1080, HDR: "HDR10+", Audio: "DD", Channels: "5.1"}},
		{"Show.2024.1080p.AAC5.1.HDR10+", Info{Title: "Show", Year: 2024, Resolution: 1080, HDR: "HDR10+", Audio: "AAC", Channels: "5.1"}},
		{"Show.2024.1080p.DV.HDR10+.3.1GB", Info{Title: "Show", Year: 2024, Resolution: 1080, HDR: "DV"}},
		{"Show_2024_3.1GiB_1080p_DDP5.1", Info{Title: "Show", Year: 2024, Resolution: 1080, Audio: "DDP", Channels: "5.1"}},
		{"Show.S01E02.1.5GB.1080p", Info{Title: "Show", Seasons: []int{1}, Episodes: []int{2}, Resolution: 1080}},
		{"Show.2024.3GB.1080p", Info{Title: "Show", Year: 2024, Resolution: 1080}},
		{"The.Expanse.S02E05.1080p.AMZN.WEB-DL.DDP5.1.H.264-NTb", Info{Title: "The Expanse", Seasons: []int{2}, Episodes: []int{5}, Resolution: 1080, Source: SourceWEBDL, Codec: "x264", Audio: "DDP", Channels: "5.1", Service: "AMZN", Group: "NTb"}},
		{"Severance.S01E03.2160p.WEB-DL.DV.HDR.DDP5.1.Atmos.H.265-FLUX", Info{Title: "Severance", Seasons: []int{1}, Episodes: []int{3}, Resolution: 2160, Source: SourceWEBDL, Codec: "x265", HDR: "DV", Audio: "Atmos", Channels: "5.1", Group: "FLUX"}},
		{"Breaking.Bad.S05E01E02.720p.HDTV.x264-KILLERS", Info{Title: "Breaking Bad", Seasons: []int{5}, Episodes: []int{1, 2}, Resolution: 720, Source: SourceHDTV, Codec: "x264", Group: "KILLERS"}},
		{"Breaking.Bad.S05E01-E04.1080p.BluRay.x264-ROVERS", Info{Title: "Breaking Bad", Seasons: []int{5}, Episodes: []int{1, 2, 3, 4}, Resolution: 1080, Source: SourceBluRay, Codec: "x264", Group: "ROVERS"}},
		{"The.Expanse.S03.1080p.BluRay.x265.10bit.AAC.5.1-Silence", Info{Title: "The Expanse", Seasons: []int{3}, FullSeason: true, Resolution: 1080, Source: SourceBluRay, Codec: "x265", BitDepth10: true, Audio: "AAC", Channels: "5.1", Group: "Silence"}},
		{"The Expanse (2015) Season 1-6 S01-S06 (1080p BluRay x265 HEVC 10bit AAC 5.1 Silence) [QxR]", Info{Title: "The Expanse", Year: 2015, Seasons: []int{1, 2, 3, 4, 5, 6}, FullSeason: true, Resolution: 1080, Source: SourceBluRay, Codec: "x265", BitDepth10: true, Audio: "AAC", Channels: "5.1", Group: "QxR"}},
		{"The.Expanse.S01-S06.COMPLETE.1080p.WEB-DL.DDP5.1.H.264-NTb", Info{Title: "The Expanse", Seasons: []int{1, 2, 3, 4, 5, 6}, FullSeason: true, Resolution: 1080, Source: SourceWEBDL, Codec: "x264", Audio: "DDP", Channels: "5.1", Group: "NTb"}},
		{"Breaking.Bad.Complete.Series.1080p.BluRay.x265.10bit.AAC.5.1-Silence", Info{Title: "Breaking Bad", Complete: true, Resolution: 1080, Source: SourceBluRay, Codec: "x265", BitDepth10: true, Audio: "AAC", Channels: "5.1", Group: "Silence"}},
		{"Severance (2022) Season 2 S02 (1080p ATVP WEB-DL x265 HEVC 10bit EAC3 Atmos 5.1 Silence) [QxR]", Info{Title: "Severance", Year: 2022, Seasons: []int{2}, FullSeason: true, Resolution: 1080, Source: SourceWEBDL, Codec: "x265", BitDepth10: true, Audio: "Atmos", Channels: "5.1", Service: "ATVP", Group: "QxR"}},
		{"[SubsPlease] Sousou no Frieren - 05 (1080p) [ABCD1234].mkv", Info{Title: "Sousou no Frieren", Absolute: []int{5}, Resolution: 1080, Group: "SubsPlease"}},
		{"[Erai-raws] Sousou no Frieren - 27v2 [1080p][Multiple Subtitle]", Info{Title: "Sousou no Frieren", Absolute: []int{27}, Resolution: 1080, Group: "Erai-raws", Subtitles: []string{"Multi"}, Subbed: true}},
		{"[Judas] Sousou no Frieren (Season 1) [1080p][HEVC x265 10bit][Multi-Subs] (Batch)", Info{Title: "Sousou no Frieren", Seasons: []int{1}, FullSeason: true, Resolution: 1080, Codec: "x265", BitDepth10: true, Group: "Judas", Subtitles: []string{"Multi"}, Subbed: true}},
		{"[Anime Time] Kuroko No Basket Complete Series (S01+S02+S03+Movies+OVAs+OAD) [BD] [Dual Audio][1080p][HEVC 10bit x265][AAC][Eng Sub] (Kuroko's Basketball)", Info{Title: "Kuroko No Basket", WholeSeries: true, Bundle: mixed, ScopeIssue: "includes supplementary material or exclusions", Seasons: []int{1, 2, 3}, FullSeason: true, Resolution: 1080, Source: SourceBluRay, Codec: "x265", BitDepth10: true, Audio: "AAC", Group: "Anime Time", DualAudio: true, Multi: true, Subtitles: []string{"English"}, Subbed: true}},
		{"Show Name (S01+S02-S04) 1080p", Info{Title: "Show Name", Seasons: []int{1, 2, 3, 4}, FullSeason: true, Resolution: 1080}},
		{"Show Name (S01+Movies+S02+S03) 1080p", Info{Title: "Show Name", Bundle: mixed, ScopeIssue: "includes supplementary material or exclusions", Seasons: []int{1, 2, 3}, FullSeason: true, Resolution: 1080}},
		{"Show Seasons 1 & 3 & 5 1080p", Info{Title: "Show", Seasons: []int{1, 3, 5}, FullSeason: true, Resolution: 1080}},
		{"Show Seasons 1-2 and 4 1080p", Info{Title: "Show", Seasons: []int{1, 2, 4}, FullSeason: true, Resolution: 1080}},
		{"Show.S01E02.AAC5.1.3GB", Info{Title: "Show", Seasons: []int{1}, Episodes: []int{2}, Channels: "5.1", Audio: "AAC"}},
		{"Show Name S01 + S03 1080p", Info{Title: "Show Name", Seasons: []int{1, 3}, FullSeason: true, Resolution: 1080}},
		{"[Anime Time] Sousou no Frieren (01-28) [Dual Audio][1080p][HEVC 10bit x265][AAC][Eng Sub] [Batch]", Info{Title: "Sousou no Frieren", Absolute: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28}, Resolution: 1080, Codec: "x265", BitDepth10: true, Audio: "AAC", Group: "Anime Time", DualAudio: true, Multi: true, Subtitles: []string{"English"}, Subbed: true}},
		{"Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.HDR.HEVC.TrueHD.Atmos.7.1-FraMeSToR", Info{Title: "Dune Part Two", Year: 2024, Resolution: 2160, Source: SourceRemux, Codec: "x265", HDR: "DV", Audio: "Atmos", Channels: "7.1", Group: "FraMeSToR", Remux: true}},
		{"The Matrix (1999) [1080p] [BluRay] [x265] [10bit] [5.1] [YTS.MX]", Info{Title: "The Matrix", Year: 1999, Resolution: 1080, Source: SourceBluRay, Codec: "x265", BitDepth10: true, Channels: "5.1", Group: "YTS.MX"}},
		{"Blade.Runner.2049.2017.1080p.BluRay.x264-SPARKS", Info{Title: "Blade Runner 2049", Year: 2017, Resolution: 1080, Source: SourceBluRay, Codec: "x264", Group: "SPARKS"}},
		{"1923.S02E01.1080p.WEB.h264-ETHEL", Info{Title: "1923", Seasons: []int{2}, Episodes: []int{1}, Resolution: 1080, Source: SourceWEB, Codec: "x264", Group: "ETHEL"}},
		{"Dune.2021.FRENCH.1080p.WEB.x264-FW", Info{Title: "Dune", Year: 2021, Resolution: 1080, Source: SourceWEB, Codec: "x264", Group: "FW", Languages: []string{"French"}}},
		{"Some.Movie.2023.HDCAM.x264-NOGRP", Info{Title: "Some Movie", Year: 2023, Source: SourceCam, Codec: "x264", Group: "NOGRP"}},
		{"Show.Name.1x05.HDTV.XviD-LOL", Info{Title: "Show Name", Seasons: []int{1}, Episodes: []int{5}, Source: SourceHDTV, Codec: "xvid", Group: "LOL"}},
		{"Show Name S01 S02 S03 1080p WEB-DL", Info{Title: "Show Name", Seasons: []int{1, 2, 3}, FullSeason: true, Resolution: 1080, Source: SourceWEBDL}},
		{"Pluribus.2025.S01E04.1080p.WEB.H264-GLHF", Info{Title: "Pluribus", Year: 2025, Seasons: []int{1}, Episodes: []int{4}, Resolution: 1080, Source: SourceWEB, Codec: "x264", Group: "GLHF"}},
		{"The.French.Dispatch.2021.1080p.WEB-DL.DDP5.1.H.264-NTb", Info{Title: "The French Dispatch", Year: 2021, Resolution: 1080, Source: SourceWEBDL, Codec: "x264", Audio: "DDP", Channels: "5.1", Group: "NTb"}},
		{"Dune.2021.MULTi.VFF.ENGLISH.1080p.WEB.x264-FW", Info{Title: "Dune", Year: 2021, Resolution: 1080, Source: SourceWEB, Codec: "x264", Group: "FW", Languages: []string{"French", "English"}, Multi: true}},
		{"Dune.2021.VOSTFR.1080p.WEB.x264-FW", Info{Title: "Dune", Year: 2021, Resolution: 1080, Source: SourceWEB, Codec: "x264", Group: "FW", Subtitles: []string{"French"}, Subbed: true}},
		{"Squid.Game.S01E01.1080p.NF.WEB-DL.DDP5.1.x264.NLSUBS-GROUP", Info{Title: "Squid Game", Seasons: []int{1}, Episodes: []int{1}, Resolution: 1080, Source: SourceWEBDL, Codec: "x264", Audio: "DDP", Channels: "5.1", Service: "NF", Group: "GROUP", Subtitles: []string{"Dutch"}, Subbed: true}},
		{"Severance.S01E01.REPACK.1080p.WEB.H264-GLHF", Info{Title: "Severance", Seasons: []int{1}, Episodes: []int{1}, Resolution: 1080, Source: SourceWEB, Codec: "x264", Group: "GLHF", Repack: true}},
	}
	for _, c := range cases {
		got := Parse(c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Parse(%q)\n got  %+v\n want %+v", c.in, got, c.want)
		}
	}
}

// Dots are separators, so a tag split by one is the same tag.
func TestParseSourceAndAudioSeparators(t *testing.T) {
	sources := map[string]Source{
		"Show.S01E01.1080p.WEB.DL.H264-GRP":    SourceWEBDL,
		"Show.S01E01.1080p.WEB-DL.H264-GRP":    SourceWEBDL,
		"Show S01E01 1080p WEB DL H264-GRP":    SourceWEBDL,
		"Show.S01E01.1080p.WEBDL.H264-GRP":     SourceWEBDL,
		"Show.S01E01.1080p.WEB.RIP.x264-GRP":   SourceWEBRip,
		"Show.S01E01.1080p.WEBRip.x264-GRP":    SourceWEBRip,
		"Show.S01E01.1080p.WEB.x264-GRP":       SourceWEB,
		"Movie.2010.1080p.Blu.Ray.x264-GRP":    SourceBluRay,
		"Movie.2010.1080p.Blu-Ray.x264-GRP":    SourceBluRay,
		"Movie.2010.720p.BR.Rip.x264-GRP":      SourceBluRay,
		"Movie.2010.720p.BD.Rip.x264-GRP":      SourceBluRay,
		"Movie.2010.DVD.Rip.XviD-GRP":          SourceDVD,
		"Movie.2010.CAM.Rip.x264-GRP":          SourceCam,
		"Movie.2010.TS.Rip.x264-GRP":           SourceTS,
		"Blu.S01E01.720p.HDTV.x264-GRP":        SourceHDTV,
		"Movie.2010.1080p.Blu.Ray.REMUX.AVC-X": SourceRemux,
	}
	for in, want := range sources {
		if got := Parse(in).Source; got != want {
			t.Errorf("Parse(%q).Source = %q, want %q", in, got, want)
		}
	}
	audio := map[string]string{
		"Movie.2010.1080p.BluRay.DTS.HD.MA.5.1.x264-GRP": "DTS-HD MA",
		"Movie.2010.1080p.BluRay.DTS-HD.MA.5.1.x264-GRP": "DTS-HD MA",
		"Movie.2010.1080p.BluRay.DTS-HD MA 5.1 x264-GRP": "DTS-HD MA",
		"Movie.2010.1080p.BluRay.DTS.X.7.1.x265-GRP":     "DTS-HD MA",
		"Movie.2010.1080p.BluRay.DTS.5.1.x264-GRP":       "DTS",
		"Movie.2010.1080p.BluRay.DTS.x264-GRP":           "DTS",
		"Movie.2010.1080p.BluRay.True.HD.7.1.x264-GRP":   "TrueHD",
		"Movie.2010.1080p.WEB-DL.E.AC.3.5.1.x264-GRP":    "DDP",
		"Movie.2010.1080p.WEB-DL.AC.3.5.1.x264-GRP":      "DD",
	}
	for in, want := range audio {
		if got := Parse(in).Audio; got != want {
			t.Errorf("Parse(%q).Audio = %q, want %q", in, got, want)
		}
	}
}

// The order decides which release replaces a library file, and the numbers
// are stored in library.json.
func TestSourceRank(t *testing.T) {
	order := []Source{SourceUnknown, SourceCam, SourceTS, SourceScreen, SourceDVD, SourceHDTV, SourceWEBRip, SourceWEBDL, SourceBluRay, SourceRemux}
	for i, s := range order {
		if got := SourceRank(s); got != i {
			t.Errorf("SourceRank(%q) = %d, want %d", s, got, i)
		}
	}
	if SourceRank(SourceWEB) != SourceRank(SourceWEBDL) {
		t.Errorf("WEB ranks %d, WEB-DL %d: a scene WEB release is a WEB-DL", SourceRank(SourceWEB), SourceRank(SourceWEBDL))
	}
}

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"The Expanse":                   "expanse",
		"Frieren: Beyond Journey's End": "frieren beyond journeys end",
		"Law & Order":                   "law and order",
		"Pokémon":                       "pokemon",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

var benchTitles = []string{
	"The.Expanse.S02E05.1080p.AMZN.WEB-DL.DDP5.1.H.264-NTb",
	"The Expanse (2015) Season 1-6 S01-S06 (1080p BluRay x265 HEVC 10bit AAC 5.1 Silence) [QxR]",
	"[SubsPlease] Sousou no Frieren - 05 (1080p) [ABCD1234].mkv",
	"Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.HDR.HEVC.TrueHD.Atmos.7.1-FraMeSToR",
}

func BenchmarkParse(b *testing.B) {
	for i := 0; i < b.N; i++ {
		Parse(benchTitles[i%len(benchTitles)])
	}
}
