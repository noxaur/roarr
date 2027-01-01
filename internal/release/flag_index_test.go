package release

import (
	"strings"
	"testing"
)

func TestAllFlagsReachable(t *testing.T) {
	matched := make([]bool, len(flagRules))
	// Exercise alternatives in isolation so one tag cannot mask a missing prefix.
	for _, tags := range []string{
		"remux", "bdremux", "BluRay", "UHD BD", "WEB-DL", "WEB Rip", "WEB",
		"HDTV", "PDTV", "SDTV", "DSR", "TVRip", "DVD", "HDCAM", "Cam", "TS",
		"telesync", "PDVD", "DVDSCR", "screener", "x265", "H 264", "HEVC", "avc",
		"AV1", "XVID", "divx", "DV", "Dolby Vision", "HDR10+", "HDR", "10-bit", "hi10p",
		"Atmos", "TRUE-HD", "DTS HD MA", "DTS", "DD+", "DD", "E-AC-3", "AC3",
		"FLAC", "OPUS", "AAC5 1", "PROPER", "REPACK", "EXTENDED", "uncut",
		"directors cut", "sample", "3D", "H-SBS", "hsbs", "half-ou", "multi",
		"dual audio", "eng-jpn", "ja-en", "KORSUB", "HC", "hardsub", "SUBBED",
		"softsubs", "KORſub", "ſample", "S01E02 第三季 WEB-DL", "", "x",
	} {
		for _, s := range []string{tags, strings.ToLower(tags), strings.ToUpper(tags)} {
			candidates := flagCandidates(s)
			for n, rule := range flagRules {
				if rule.re.MatchString(s) {
					matched[n] = true
					if candidates&(1<<n) == 0 {
						t.Errorf("skipped %v for %q", rule.re, s)
					}
				}
			}
		}
	}
	for n, ok := range matched {
		if !ok {
			t.Errorf("no positive control for %v", flagRules[n].re)
		}
	}
}
