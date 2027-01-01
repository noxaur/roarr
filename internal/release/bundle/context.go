package bundle

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"strings"
)

//go:embed context.json
var contextData []byte

var contextModel struct {
	Bias    float64
	Weights map[string]float64
	Groups  map[string]bool
	Minimum float64
}

func init() {
	if err := json.Unmarshal(contextData, &contextModel); err != nil {
		panic(err)
	}
	if contextModel.Minimum <= 0 || contextModel.Minimum > 1 {
		panic("invalid subtitle context model")
	}
}

var (
	contextCue        = regexp.MustCompile(`(?i)\b(?:special|extra|bonus|seasons?|to|(?:part|pt) *(?:0?[1-9]|1[0-2]|i{1,3}|iv|v|one|two|three|four|five|six|seven|eight|nine|ten))\b`)
	contextRisk       = regexp.MustCompile(captionHazard.String() + `|[|=]|\b(?:part|pt|of +(?:the +)?(?:set|series)|dvd|editions|interviews|bts|unseen|behind|outtakes?|production|content|added|additional|videos?|program(?:me)?|broadcast|live|stream|event|show|screening|uncensored|making|reunion|holiday|christmas|aired|finale|tribute|prologue|prelude|special|plus|missing|only|without|or|through|to|featurettes?|sneak|retrospective|documentary|animated|omnibus|anniversary|companion|soundtracks?|recuts?|bloopers?|introduction|message|intermission|prequel|premiere|supplements?|supplementary|promotional|entire|abridged|unfinished|beginning|look|message[s]?|material)\b`)
	unfinishedCaption = regexp.MustCompile(`(?i)\b(?:the|and|from|for|of|to|with|or|at|in|by|on|a|an) *$`)
	taggedLanguage    = regexp.MustCompile(`(?i) *(?:\[|\()? *(?:english|danish|norwegian|finnish|french|spanish|swedish|german|dutch|arabic|italian|portuguese|russian|polish|hebrew|turkish|japanese|chinese|korean|hindi) *(?:\]|\))? *$`)
	adjectiveNoun     = regexp.MustCompile(`^ +\p{L}\p{Ll}{2,}\b`)
	captionSource     = regexp.MustCompile(`(?i)^ +(?:xvid|divx|hdtv|pdtv|sdtv|dsr|dsrip|dtv|tvrip|webrip|dvdrip|bbc|itv|nbc|cbs|netflix|amazon|hulu|disney|apple|sky|rip|remux|proper|repack|internal|aac|avc|vostfr|dub|sub|[a-z]{2,3}subs)\b`)
	contextLetter     = regexp.MustCompile(`\p{L}{3}`)
	contextNumber     = regexp.MustCompile(`\p{N}`)
	splitClaim        = regexp.MustCompile(`(?i)^(?:of|de|sur|van|von|di|out of|of the|through|to|and|end|final|first|second|only|full|last|continued|conclusion|half|[ab])\b`)
)

// SourceGroup reports corroborated technical group codes, independent
// of whether the subtitle classifier is enabled.
func SourceGroup(lower string) bool { return contextModel.Groups[lower] }

func contextText(tail string) (string, bool) {
	text, meta := captionText(tail)
	return taggedLanguage.ReplaceAllString(text, ""), meta
}

// ContextFeatures uses the same masked vocabulary as the earlier reader.
// Position distinguishes a title adjective from a trailing event label.
func ContextFeatures(tail string) []string {
	text, meta := contextText(tail)
	features := captionFeatures(text, meta)
	if unfinishedCaption.MatchString(text) {
		features = append(features, "@unfinished")
	}
	if m := contextCue.FindStringIndex(text); m != nil {
		cue := strings.ToLower(text[m[0]:m[1]])
		if strings.HasPrefix(cue, "part") || strings.HasPrefix(cue, "pt") {
			cue = "part"
		}
		features = append(features, "@cue="+cue)
		if strings.Trim(text[:m[0]], " -:(") == "" {
			features = append(features, "@first="+cue)
		}
		if strings.Trim(text[m[1]:], " -:)") == "" {
			features = append(features, "@last="+cue)
		}
		if contextLetter.MatchString(text[:m[0]]) {
			features = append(features, "@left")
		}
		if contextLetter.MatchString(text[m[1]:]) {
			features = append(features, "@right")
		}
		if contextNumber.MatchString(text[:m[0]]) || contextNumber.MatchString(text[m[1]:]) {
			features = append(features, "@number")
		}
		if contextRisk.MatchString(text[:m[0]]) || contextRisk.MatchString(text[m[1]:]) {
			features = append(features, "@conflict")
		}
	}
	return features
}

// ContextSpan can qualify one phrase after a single established coordinate.
// Leave every other part of the name visible to the pack and exclusion checks.
func ContextSpan(tail string) []int {
	if contextModel.Minimum == 1 || len(tail) > 512 {
		return nil
	}
	m := contextCue.FindStringIndex(tail)
	if m == nil {
		return nil
	}
	text, _ := contextText(tail)
	if m[1] > len(text) {
		return nil
	}
	before, after := text[:m[0]], text[m[1]:]
	if unfinishedCaption.MatchString(text) || contextRisk.MatchString(before) || contextRisk.MatchString(after) || contextNumber.MatchString(before+after) {
		return nil
	}
	left, right := contextLetter.MatchString(before), contextLetter.MatchString(after)
	switch strings.ToLower(text[m[0]:m[1]]) {
	case "special", "extra", "bonus":
		// A codec, channel or release group after a terminal event label
		// must not supply its missing noun.
		if !captionNoun(after) {
			return nil
		}
	case "season", "seasons":
		if !left {
			return nil
		}
	case "to":
		if !right {
			return nil
		}
	default:
		if !left && !right || splitClaim.MatchString(strings.Trim(after, " -():,")) {
			return nil
		}
	}
	if probability(contextModel.Bias, contextModel.Weights, ContextFeatures(tail)) < contextModel.Minimum {
		return nil
	}
	return m
}
