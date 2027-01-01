package lexer

import (
	"math"
	"testing"
)

// Reference labels and probabilities from ONNX Runtime on the pinned lexer.
func TestEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset int
		label  string
		prob   float64
	}{
		{"Show S01+S03 1080p", 10, "season_end", .51967},
		{"Show S01+03 1080p", 9, "episode", .99999},
		{"Show S01+03 1080p", 12, "technical", 1},
		{"Show S01 E01-E03 1080p", 14, "episode_end", .99999},
		{"Show Saison 2 Episode 5 1080p", 22, "episode", .99999},
		{"剧名 第2季第5集", 10, "season", 1},
	} {
		r := Evidence(tc.name)[tc.offset]
		if r.Label != tc.label || math.Abs(r.Confidence-tc.prob) > .00005 {
			t.Errorf("%q offset %d: %+v", tc.name, tc.offset, r)
		}
	}
}
