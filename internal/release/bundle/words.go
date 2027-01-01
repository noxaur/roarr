package bundle

import (
	_ "embed"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

//go:embed words.json
var wordData []byte

var wordModel struct {
	Weights        map[string]float64
	Counts         map[string][2]int
	Prior, Minimum float64
}

func init() {
	if err := json.Unmarshal(wordData, &wordModel); err != nil {
		panic(err)
	}
	if wordModel.Prior <= 0 || wordModel.Minimum <= 0 || wordModel.Minimum > 1 || len(wordModel.Weights) == 0 {
		panic("invalid caption word model")
	}
}

var (
	wordToken   = regexp.MustCompile(`^[a-z]{3,24}$`)
	capitalNoun = regexp.MustCompile(`^ +([A-Za-z]{3,24})\b`)
	eventLabel  = regexp.MustCompile(`(?i)\b(?:news|reports?|programming|celebration|events?|broadcasts?|airing|edition|release|channel|streaming|concert|limited|appearances?|performance|screening|music|festival|live|guest|guests|session|episodes?|feature|cut|broadcasting|remastered|dubbed|bonus|preview|season|annual|compilation|original|documentary|extended|version|cast|commentary|directors?|previewing|recaps?|highlights?|coverage|roundtable|discussion|videos?|announcement|archive|archives|deleted|alternate|alternative|promotional|specials?|supplements?|interviews?|series|clips?|trailers?|film|short|subtitles?)\b`)
)

// Character evidence backs off for unseen words. Each known series casts
// at most one vote per word and role, regardless of its episode count.
func captionWord(token string) float64 {
	if wordModel.Minimum == 1 {
		return 0
	}
	w := strings.ToLower(token)
	if !wordToken.MatchString(w) {
		return 0
	}
	count := wordModel.Counts[w]
	if len(w) < 6 && count[1] < 2 {
		return 0
	}
	score := wordModel.Weights["@"] + wordModel.Weights[strconv.Itoa(min(10, len(w)))]
	w = "^" + w + "$"
	for width := 2; width <= 4; width++ {
		for j := 0; j+width <= len(w); j++ {
			score += wordModel.Weights[w[j:j+width]]
		}
	}
	p := (float64(count[1]) + wordModel.Prior/(1+math.Exp(-score))) / (float64(count[0]+count[1]) + wordModel.Prior)
	return p
}

func captionNoun(after string) bool {
	if captionSource.MatchString(after) {
		return false
	}
	if adjectiveNoun.MatchString(after) {
		return true
	}
	m := capitalNoun.FindStringSubmatch(after)
	return m != nil && !eventLabel.MatchString(after) && captionWord(m[1]) >= wordModel.Minimum
}

// A repeated 'to' or 'or' can be prose. Only consider a single alphabetic
// phrase before a technical boundary. Every coordinate stays visible.
func Prose(tail string) []int {
	if len(tail) > 512 || wordModel.Minimum == 1 {
		return nil
	}
	text, _ := captionText(tail)
	if len(text) < 7 || !proseText.MatchString(text) || !infinitive.MatchString(text) || contextRisk.MatchString(connector.ReplaceAllString(verbLive.ReplaceAllString(text, " "), " ")) {
		return nil
	}
	fields := strings.Fields(strings.Trim(text, " -"))
	if len(fields) < 3 || connector.MatchString(fields[len(fields)-1]) {
		return nil
	}
	strong, confidence := 0, 0.0
	for _, w := range fields {
		if connector.MatchString(w) || len(w) < 3 {
			continue
		}
		p := captionWord(w)
		if p < 0.90 {
			return nil
		}
		strong++
		confidence += math.Log1p(-p)
	}
	if strong < 2 || confidence > float64(strong)*math.Log1p(-wordModel.Minimum) {
		return nil
	}
	return []int{0, len(text)}
}

var (
	verbLive   = regexp.MustCompile(`(?i)\bto +live\b`)
	proseText  = regexp.MustCompile(`^ *(?:- +)?[A-Za-z]+(?: +[A-Za-z]+)* *$`)
	connector  = regexp.MustCompile(`(?i)\b(?:to|or|thru)\b`)
	infinitive = regexp.MustCompile(`(?i)\b(?:to|thru) +[a-z]`)
)
