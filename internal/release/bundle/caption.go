package bundle

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strings"
)

//go:embed caption.json
var captionData []byte

var caption struct {
	Bias    float64
	Weights map[string]float64
	Minimum float64
}

func init() {
	if err := json.Unmarshal(captionData, &caption); err != nil {
		panic(err)
	}
	if caption.Minimum <= 0 || caption.Minimum > 1 {
		panic("invalid episode title model")
	}
}

var (
	captionCue    = regexp.MustCompile(`(?i)\b(?:part|pt|special|missing|without|only|movie|film|through|plus|vs|versus)\b`)
	captionMeta   = regexp.MustCompile(`(?i)\b(?:[0-9]{3,4}[pi]|web(?:rip|dl)?|blu[ -]?ray|dvd(?:rip)?|bdrip|hdtv|pdtv|x26[45]|hevc|aac|ddp?|nf|dsnp|atvp|amzn|hulu|hmax|nonhi|h +26[45]|proper|repack|internal|mkv|mp4|avi|srt)\b`)
	captionToken  = regexp.MustCompile(`\p{L}+|[0-9]+|[+&,/#()\[\]-]`)
	captionPart   = regexp.MustCompile(`(?i)\b(?:part|pt) *(?:0?[1-9]|1[0-2]|i{1,3}|iv|v|one|two|three|four|five|six|seven|eight|nine|ten) *(?:\))? *$`)
	captionHazard = regexp.MustCompile(`(?i)[+&/#\[\]]|\b(?:and|with|including|disc|disk|parts|cut|cd|bonus|pilot|episodes?|ep|edition|features?|footage|extended|shorts?|trailer|extras?|ova|oad|specials|compilation|collection|pack|batch|volume|complete|seasons?|exclusive|excludes?|excluding|except|incomplete|partial|minus|sample|deleted|sneak|scenes?|clips?|credits?|recaps?|release|chapter|ending|intro|outro|version|truncated|highlights?|segment|dub|english|subbed|uncut|files?|tracks?|split|half|sections?|acts?|mins?|minutes?|seconds?|opening|presentation|promos?|materials?|teasers?|previews?|subtitles?|subs?|audio|dubbed|commentary|interview)\b`)
)

var terms = func() map[string]bool {
	terms := map[string]bool{}
	for _, t := range strings.Fields("the an a of to in is on and at by as for it me my his her with or from out one two three four i ii iii iv v new bonus series cut extra extras special specials behind pilot complete extended edition episode episodes dvd disc season movie film part parts pt missing only without except plus vs versus through footage deleted preview trailer scenes features pack first last final start end half beginning minutes minute short segment opening closing section act present presentation ending scene interviews uncut split truncated exclusive clip version incomplete") {
		terms[t] = true
	}
	return terms
}()

// CaptionFeatures retains the shape of an episode subtitle, without the show
// name, episode coordinates, release group or vocabulary of proper names.
func CaptionFeatures(tail string) []string {
	return captionFeatures(captionText(tail))
}

func captionText(tail string) (string, bool) {
	if m := captionMeta.FindStringIndex(tail); m != nil {
		return tail[:m[0]], true
	}
	return tail, false
}

func captionFeatures(text string, meta bool) []string {
	tokens := []string{"^"}
	for _, word := range captionToken.FindAllString(strings.ToLower(text), -1) {
		if word[0] >= '0' && word[0] <= '9' {
			word = "#"
		} else if !terms[word] && !strings.Contains("+&,/#()[]-", word) {
			word = "?"
		}
		tokens = append(tokens, word)
	}
	tokens = append(tokens, "$")
	features := make([]string, 0, len(tokens)*3+2)
	if meta {
		features = append(features, "@tag")
	}
	if captionHazard.MatchString(text) {
		features = append(features, "@risk")
	}
	for j := range tokens {
		for w := 1; w <= 3 && w <= j+1; w++ {
			features = append(features, strings.Join(tokens[j+1-w:j+1], " "))
		}
	}
	return features
}

// Caption returns the span of one ambiguous word or numbered part in a
// coherent episode title. Never consume a second claim or an arbitrary digit.
func Caption(tail string) []int {
	if caption.Minimum == 1 || len(tail) > 512 {
		return nil
	}
	m := captionCue.FindStringIndex(tail)
	if m == nil {
		return nil
	}
	text, meta := captionText(tail)
	if m[1] > len(text) || captionCue.MatchString(text[m[1]:]) || captionHazard.MatchString(text) {
		return nil
	}
	before, after := strings.Trim(text[:m[0]], " -(),:"), strings.Trim(text[m[1]:], " -(),:")
	switch strings.ToLower(text[m[0]:m[1]]) {
	case "part", "pt":
		if len(before) < 3 || !captionPart.MatchString(text[m[0]:]) {
			return nil
		}
		m[1] = len(text)
		after = ""
	case "special", "movie", "film", "plus":
		if len(after) < 3 {
			return nil
		}
	default:
		if len(before)+len(after) < 3 {
			return nil
		}
	}
	if strings.ContainsAny(before+after, "0123456789") {
		return nil
	}
	if probability(caption.Bias, caption.Weights, captionFeatures(text, meta)) < caption.Minimum {
		return nil
	}
	return m
}
