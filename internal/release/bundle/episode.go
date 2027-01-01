package bundle

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/noxaur/roarr/internal/release/lexer"
)

//go:embed episode.json
var episodeData []byte

var episode struct {
	Bias    float64
	Weights map[string]float64
	Minimum float64
}

func init() {
	if err := json.Unmarshal(episodeData, &episode); err != nil {
		panic(err)
	}
	if episode.Minimum <= 0 || episode.Minimum > 1 {
		panic("invalid episode model")
	}
}

var episodeCues = []struct {
	key string
	re  *regexp.Regexp
}{
	{"@code", regexp.MustCompile(`(?i)\b(?:s *\d{1,4} *e *\d+|\d{1,2}x\d{2,3})`)},
	{"@marked", regexp.MustCompile(`(?i)\b(?:eps?|episodes?|épisodes?|epis[oó]dios?|cap(?:[ií]tulos?)?|folgen?) *[-([]* *\d+`)},
	{"@dash", regexp.MustCompile(`(?i)\b(?:s|season) *\d+ +- +\d+\b`)},
	{"@padded", regexp.MustCompile(` - +0\d{1,2}\b`)},
	{"@bracket", regexp.MustCompile(`^ *\[[^\]]+\].*\b[Ss]\d+ +- +\d+ *[([]`)},
	{"@timed", regexp.MustCompile(`(?i)\b[ap] *m\b.*\b[ap] *m\b`)},
	{"@division", regexp.MustCompile(`(?i)\b(?:parts?|pt|dis[ck]s?|volume|vol|cd) *\d+\b`)},
	{"@additional", regexp.MustCompile(`(?i)\b(?:extra|special|ova|oad|movie|film|bonus|except|excluding|partial|missing|incomplete)`)},
	{"@count", regexp.MustCompile(`(?i)\b\d+ *(?:episodes|eps|seasons)\b`)},
}

// EpisodeFeatures augments the original masked vocabulary. Keep spacing
// and zero padding, which distinguish fansub numbers from season ranges.
func EpisodeFeatures(name string) []string {
	features := Features(name)
	flat := strings.NewReplacer(".", " ", "_", " ").Replace(lexer.Normalize(name))
	for _, cue := range episodeCues {
		if cue.re.MatchString(flat) {
			features = append(features, cue.key)
		}
	}
	return features
}

// Qualified only corroborates a season and episode already found in the
// name. It cannot provide missing numbers or clear an unsafe pack marker.
func Qualified(name string) bool {
	if episode.Minimum == 1 || len(name) > 512 {
		return false
	}
	return probability(episode.Bias, episode.Weights, EpisodeFeatures(name)) >= episode.Minimum
}
