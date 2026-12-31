package release

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestScoreCodecAndSizePrefs(t *testing.T) {
	base := Candidate{Info: Parse("Show.S01E01.1080p.WEB-DL.Opus.AV1-GRP"), Size: 1e9, Seeders: 50}
	for _, field := range []string{"video", "audio", "size"} {
		p := DefaultPrefs()
		other := base
		switch field {
		case "video":
			other.Info.Codec = "x264"
			p.VideoCodecs = []string{"x264", "av1"}
		case "audio":
			other.Info.Audio = "DDP"
			p.AudioCodecs = []string{"DDP", "Opus"}
		case "size":
			other.Size = 3e9
			p.Size = "larger"
		}
		if Score(base, DefaultPrefs(), 60).Score <= Score(other, DefaultPrefs(), 60).Score || Score(base, p, 60).Score >= Score(other, p, 60).Score {
			t.Errorf("changing only %s preference did not reverse the ranking", field)
		}
	}
}

func TestSeederAndGroupScores(t *testing.T) {
	c := Candidate{Info: Parse("Show.S01E01.1080p.WEB-DL-TEAM"), Size: 1e9, Seeders: 5}
	p := DefaultPrefs()
	base := Score(c, p, 45)
	p.PreferredGroups = []string{"TEAM"}
	once := Score(c, p, 45)
	if once.Score != base.Score+12 {
		t.Errorf("group bonus: got %v from %v", once, base)
	}
	p.PreferredGroups = append(p.PreferredGroups, "team")
	if twice := Score(c, p, 45); once.Score != twice.Score {
		t.Errorf("repeated group bonus: %v versus %v", once, twice)
	}
	for _, n := range []int{-1, -3} {
		c.Seeders = n
		v := Score(c, p, 45)
		if _, err := json.Marshal(v); !v.Rejected || err != nil {
			t.Errorf("%d seeders: %+v, err %v", n, v, err)
		}
	}
}

func TestScoreLanguages(t *testing.T) {
	cand := func(title string) Candidate {
		return Candidate{Title: title, Size: 2e9, Seeders: 10, Protocol: "torrent", Info: Parse(title)}
	}
	french := cand("Show.S01E01.FRENCH.1080p.WEB.x264-GRP")
	p := DefaultPrefs()
	if !Score(french, p, 45).Rejected {
		t.Error("French-only release allowed for English")
	}
	p.Languages = []string{"English", "French"}
	if Score(french, p, 45).Rejected {
		t.Errorf("French-only release rejected with French allowed: %v", Score(french, p, 45).Reasons)
	}
	p.Languages = nil
	if Score(french, p, 45).Rejected {
		t.Error("no languages should allow any")
	}
}

func TestExplicitSourceAndAudioTags(t *testing.T) {
	for _, tc := range []struct {
		title  string
		reason string
	}{
		{"Show.S01E01.1080p.HDCAM.WEB-DL", "cam/telesync"},
		{"Show.S01E01.1080p.WEB-DL.ita", "Italian audio"},
		{"Show.S01E01.1080p.WEB-DL.JPN", "Japanese audio"},
		{"Show.S01E01.1080p.WEB-DL-jpn", ""},
		{"Show.S01E01.1080p.WEB-DL.JPN.ENG", ""},
		{"Show.S01E01.1080p.WEB-DL.ENG.SUB.JPN", ""},
		{"Cam.2018.1080p.WEB-DL", ""},
		{"Ita.S01E01.1080p.WEB-DL", ""},
	} {
		v := Score(Candidate{Title: tc.title, Info: Parse(tc.title), Seeders: 20}, DefaultPrefs(), 45)
		if v.Rejected != (tc.reason != "") || v.Rejected && !slices.Contains(v.Reasons, tc.reason) {
			t.Errorf("%s: %v, want %q", tc.title, v.Reasons, tc.reason)
		}
	}
}

func TestCompoundRemuxHonorsPreference(t *testing.T) {
	for _, tag := range []string{"BDREMUX", "BD.REMUX", "BluRay.REMUX"} {
		title := "Show.S01E01.1080p." + tag + ".x265"
		c := Candidate{Title: title, Info: Parse(title), Size: 2e9, Seeders: 5}
		p := DefaultPrefs()
		if !Score(c, p, 45).Rejected || c.Info.Source != SourceRemux || !c.Info.Remux {
			t.Errorf("accepted %s: %+v", tag, c.Info)
		}
		p.AllowRemux = true
		if v := Score(c, p, 45); v.Rejected {
			t.Errorf("rejected %s with remuxes allowed: %v", tag, v.Reasons)
		}
	}
}

func TestGroupOrAudioPair(t *testing.T) {
	p := DefaultPrefs()
	p.Languages = []string{"French"}
	for _, tag := range []string{"-ENG&FR", ".ENG-FR", ".FR+ENG"} {
		title := "Show.S01E01.1080p.WEB-DL" + tag
		info := Parse(title)
		v := Score(Candidate{Title: title, Info: info, Seeders: 5}, p, 45)
		if v.Rejected || !slices.Contains(info.Languages, "French") || !slices.Contains(info.Languages, "English") {
			t.Errorf("%s: audio %v, rejections %v", tag, info.Languages, v.Reasons)
		}
	}
	if got := Parse("Show.S01E01.1080p.x264-ITA&Co"); len(got.Languages) != 0 {
		t.Errorf("read a release group as audio: %+v", got)
	}
}

func TestSubtitleAndAudioTags(t *testing.T) {
	for _, tc := range []struct {
		tags         string
		audio, subs  []string
		dual, reject bool
	}{
		{"ENG.SUB.ITA", []string{"English"}, []string{"Italian"}, false, false},
		{"SUB.ITA", nil, []string{"Italian"}, false, false},
		{"ENG.SUB.ITA.FRE", []string{"English"}, []string{"Italian", "French"}, false, false},
		{"SUBITA", nil, []string{"Italian"}, false, false},
		{"ENG.SUB", nil, []string{"English"}, false, false},
		{"ENG.SUBS", nil, []string{"English"}, false, false},
		{"ITA.ENG.SUB.ITA.ENG", []string{"Italian", "English"}, []string{"Italian", "English"}, false, false},
		{"SUB.ITA.FRE", nil, []string{"Italian", "French"}, false, false},
		{"GERMAN.DL", []string{"German"}, nil, true, false},
		{"GERMAN.WEB-DL", []string{"German"}, nil, false, true},
	} {
		title := "Show.S02E07.1080p." + tc.tags + ".x264-GRP"
		info := Parse(title)
		verdict := Score(Candidate{Title: title, Info: info, Seeders: 5, Size: 2e9}, DefaultPrefs(), 45)
		if !slices.Equal(info.Languages, tc.audio) || !slices.Equal(info.Subtitles, tc.subs) || info.DualAudio != tc.dual || verdict.Rejected != tc.reject {
			t.Errorf("%s: audio %v, subtitles %v, dual %t, rejections %v", tc.tags, info.Languages, info.Subtitles, info.DualAudio, verdict.Reasons)
		}
	}
}
