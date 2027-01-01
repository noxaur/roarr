package release

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	episodeRun = `(\d{1,4}(?:E\d{1,4})*)`
	episodeTag = `E(?:p(?:isode)?s?)?\s*` + episodeRun
	seasonTag  = `(?:S(?:easons?\s*)?(\d{1,2})(?:[ -]*` + episodeTag + `)?|(\d{1,2})x(\d{2,3})|Special\s+(\d{1,3}))`
	listJoin   = `(?:\+(?:\s*(?:movies?|ovas?|oads?)\s*\+)*|&|and|,)`
)

var (
	firstTag          = regexp.MustCompile(`(?i)\b` + seasonTag + `\b`)
	nextTag           = regexp.MustCompile(`(?i)^[\s)\]]*(?:([-–~]|to)|(` + listJoin + `))?[\s(\[]*(?:` + seasonTag + `|` + episodeTag + `|` + episodeRun + `)\b`)
	partTag           = regexp.MustCompile(`(?i)^[ -]*(?:[\[(]\s*)?(?:(?:part|pt)\s*(?:\d+|[ivx]+|one|two)?|partial)\b[\])]?`)
	subsetTag         = regexp.MustCompile(`(?i)^\s*[\[(]\s*(\d{1,4})\s*(?:[-–~,+&]|and\b|to\b)`)
	episodeOnlyTag    = regexp.MustCompile(`(?i)\b` + episodeTag + `\b`)
	absoluteException = regexp.MustCompile(`^#(\d{1,4})(?:\s*[-–~]\s*#?(\d{1,4}))?\b`)
	exceptTag         = regexp.MustCompile(`(?i)\b(?:except|excluding)\b`)
)

// A nil list means the whole season. An empty list is a part with
// unknown contents. Its season still helps place numbered files.
type seasonSet map[int][]int

func (i *Info) addSeason(sn int, episodes []int) {
	if !slices.Contains(i.Seasons, sn) {
		i.Seasons = append(i.Seasons, sn)
	}
	if episodes == nil {
		return
	}
	if prev := i.episodesIn(sn); prev != nil {
		episodes = append(prev, episodes...)
	}
	if sn == i.Seasons[0] {
		i.Episodes = episodes
	} else {
		if i.other == nil {
			i.other = seasonSet{}
		}
		i.other[sn] = episodes
	}
}

// Each separator joins just two terms. Bare numbers need an explicit
// separator, otherwise an episode title or an audio channel becomes an ID.
func (i *Info) parseSeasons(s string, anime bool) (start, end int) {
	loc := firstTag.FindStringIndex(s)
	if loc == nil {
		return len(s), 0
	}
	start, end = loc[0], loc[0]
	season, previous := -1, -1
	for {
		rest := s[end:]
		m := nextTag.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		field := func(n int) string {
			if m[2*n] < 0 {
				return ""
			}
			return rest[m[2*n]:m[2*n+1]]
		}
		span, list := field(1) != "", field(2) != ""
		sn, ep := season, ""
		switch {
		case field(3) != "": // S01 or S01E02
			sn, ep = atoi(field(3)), field(4)
		case field(5) != "": // 1x02
			sn, ep = atoi(field(5)), field(6)
		case field(7) != "":
			sn, ep = 0, field(7)
		case field(8) != "":
			ep = field(8)
		case !span && !list:
			return start, end
		case previous >= 0:
			ep = field(9)
			if n := atoi(ep); isYear(n) || isResolution(n) {
				return start, end
			}
		case len(field(9)) <= 2:
			sn = atoi(field(9))
		default:
			return start, end
		}
		// A union with an entire season cannot shrink to one episode.
		// Parentheses without a list join can still qualify a season.
		if list && slices.Contains(i.Seasons, sn) && (i.episodesIn(sn) == nil) != (ep == "") {
			i.ScopeIssue = ambiguous
		}
		end += m[1]
		if ep == "" {
			if span && previous < 0 {
				for n := season + 1; n < sn; n++ {
					i.addSeason(n, nil)
				}
			}
			season, previous = sn, -1
			// A part number never implies a full season. An anime batch
			// without an episode marker uses absolute numbers instead.
			part := partTag.FindString(s[end:])
			end += len(part)
			sub := subsetTag.FindStringSubmatchIndex(s[end:])
			switch {
			case sub != nil && (!anime || part != ""):
				previous = atoi(s[end+sub[2] : end+sub[3]])
				end += sub[3]
				if isYear(previous) || isResolution(previous) {
					return start, end
				}
				i.addSeason(sn, []int{previous})
			case part != "":
				i.addSeason(sn, []int{})
			default:
				i.addSeason(sn, nil)
			}
			continue
		}
		ep = strings.ToUpper(ep)
		for ep != "" {
			v, rest, _ := strings.Cut(ep, "E")
			ep = rest
			n := atoi(v)
			if span && sn == season && previous >= 0 && n > previous && n-previous < 2000 {
				i.addSeason(sn, rangeInts(previous+1, n))
			} else {
				i.addSeason(sn, []int{n})
			}
			season, previous, span = sn, n, false
		}
	}
	return start, end
}

func (i *Info) episodesIn(sn int) []int {
	if len(i.Seasons) > 0 && sn == i.Seasons[0] {
		return i.Episodes
	}
	return i.other[sn]
}

func (i *Info) excludesEpisode(season, number int) bool {
	episodes, ok := i.except[season]
	return ok && (episodes == nil || slices.Contains(episodes, number))
}

func (i *Info) parseExceptions(s string) bool {
	s = strings.TrimSpace(s)
	// Parsing an exclusion must not hide a second claim or supplementary
	// material. Keep the raw exception set for checking files at import.
	checkTail := func(tail string) {
		if supplements.MatchString(s) || packWord.MatchString(tail) || uncertain.MatchString(tail) || i.joinedTitle(tail) || secondClaim.MatchString(tail) || portion.MatchString(tail) {
			i.ScopeIssue = ambiguous
		}
	}
	if len(i.Absolute) > 0 {
		if m := absoluteException.FindStringSubmatch(s); m != nil {
			first, last := atoi(m[1]), atoi(m[1])
			if m[2] != "" {
				last = atoi(m[2])
			}
			if last < first || last-first >= 2000 {
				return false
			}
			checkTail(s[len(m[0]):])
			i.exceptAbsolute = rangeInts(first, last)
			if slices.ContainsFunc(i.exceptAbsolute, func(n int) bool { return !slices.Contains(i.Absolute, n) }) {
				i.ScopeIssue = ambiguous
			}
			i.Absolute = slices.DeleteFunc(i.Absolute, func(n int) bool { return first <= n && n <= last })
			return len(i.Absolute) > 0
		}
	}
	if len(i.Seasons) == 1 && (strings.HasPrefix(s, "E") || strings.HasPrefix(s, "e")) {
		s = "S" + strconv.Itoa(i.Seasons[0]) + " " + s
	}
	var excluded Info
	start, end := excluded.parseSeasons(s, false)
	if start != 0 || len(excluded.Seasons) == 0 {
		return false
	}
	checkTail(s[end:])
	if excluded.ScopeIssue != "" {
		i.ScopeIssue = ambiguous
	}
	i.except = seasonSet{}
	for _, sn := range excluded.Seasons {
		if !i.Complete && !slices.Contains(i.Seasons, sn) {
			i.ScopeIssue = ambiguous
		}
		eps := excluded.episodesIn(sn)
		if eps != nil && len(eps) == 0 {
			return false
		}
		i.except[sn] = eps
	}
	return true
}

// NumberCount bounds the storage used by the parsed title cache.
func (i *Info) NumberCount() int {
	n := len(i.Seasons) + len(i.Episodes) + len(i.Absolute) + len(i.exceptAbsolute)
	for _, eps := range i.other {
		n += len(eps)
	}
	for _, eps := range i.except {
		n += 1 + len(eps)
	}
	return n
}
