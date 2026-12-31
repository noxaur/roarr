package release

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	episodeTag = `E(?:p(?:isode)?s?)?\s*(\d{1,4}(?:E\d{1,4})*)`
	seasonTag  = `(?:S(?:easons?\s*)?(\d{1,2})(?:[ -]*` + episodeTag + `)?|(\d{1,2})x(\d{2,3})|Special\s+(\d{1,3}))`
	listJoin   = `(?:\+(?:\s*(?:movies?|ovas?|oads?)\s*\+)*|&|and|,)`
)

var (
	firstTag       = regexp.MustCompile(`(?i)\b` + seasonTag + `\b`)
	nextTag        = regexp.MustCompile(`(?i)^\s*(?:(-|~|to)|(` + listJoin + `))?\s*(?:` + seasonTag + `|` + episodeTag + `|(\d{1,4}))\b`)
	partTag        = regexp.MustCompile(`(?i)^[ -]*(?:(?:part|pt)\s*(?:\d+|[ivx]+|one|two)?|partial)\b`)
	subsetTag      = regexp.MustCompile(`(?i)^\s*[\[(]\s*(?:(E(?:p(?:isode)?s?)?\s*\d)|(\d{1,4})\s*[-~,+&])`)
	episodeOnlyTag = regexp.MustCompile(`(?i)\b` + episodeTag + `\b`)
	exceptTag      = regexp.MustCompile(`(?i)\b(?:except|excluding)\b`)
)

// A nil list means the whole season. Keep the common single-season list
// in Info.Episodes. Only mixed packs need lists for subsequent seasons.
type seasonSet map[int][]int

func (i *Info) addSeason(sn int, episodes []int) {
	if !slices.Contains(i.Seasons, sn) {
		i.Seasons = append(i.Seasons, sn)
	}
	if len(episodes) == 0 {
		return
	}
	if sn == i.Seasons[0] {
		i.Episodes = append(i.Episodes, episodes...)
	} else {
		if i.other == nil {
			i.other = seasonSet{}
		}
		i.other[sn] = append(i.other[sn], episodes...)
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
		m := nextTag.FindStringSubmatch(s[end:])
		if m == nil {
			break
		}
		span := m[1] != ""
		sn, ep := season, ""
		switch {
		case m[3] != "":
			sn, ep = atoi(m[3]), m[4]
		case m[5] != "":
			sn, ep = atoi(m[5]), m[6]
		case m[7] != "":
			sn, ep = 0, m[7]
		case m[8] != "":
			ep = m[8]
		case !span && m[2] == "":
			return start, end
		case previous >= 0:
			if n := atoi(m[9]); isYear(n) || isResolution(n) {
				return start, end
			}
			ep = m[9]
		case len(m[9]) <= 2:
			sn = atoi(m[9])
		default:
			return start, end
		}
		end += len(m[0])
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
			case sub != nil && sub[2] >= 0:
				end += sub[2] // parse the E... list on the next iteration
			case sub != nil && (!anime || part != ""):
				previous = atoi(s[end+sub[4] : end+sub[5]])
				end += sub[5]
				if isYear(previous) || isResolution(previous) {
					return start, end
				}
				i.addSeason(sn, []int{previous})
			case part == "":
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

// EpisodesInSeason applies the same list grammar to "Season 2/E01+E03.mkv".
func EpisodesInSeason(name string, season int) []int {
	s := sepRe.ReplaceAllString(name, " ")
	loc := episodeOnlyTag.FindStringIndex(s)
	if loc == nil {
		return nil
	}
	var info Info
	info.parseSeasons("S"+strconv.Itoa(season)+s[loc[0]:], false)
	if len(info.Seasons) != 1 {
		return nil
	}
	return info.Episodes
}

func (i *Info) episodesIn(sn int) []int {
	if len(i.Seasons) > 0 && sn == i.Seasons[0] {
		return i.Episodes
	}
	return i.other[sn]
}

// Excludes reports only an explicit exception. A pack without an
// enumeration says nothing about other files found in the download.
func (i *Info) Excludes(season, number int) bool {
	episodes, ok := i.except[season]
	return ok && (len(episodes) == 0 || slices.Contains(episodes, number))
}

func (i *Info) parseExceptions(s string) bool {
	s = strings.TrimSpace(s)
	if len(i.Seasons) == 1 && (strings.HasPrefix(s, "E") || strings.HasPrefix(s, "e")) {
		s = "S" + strconv.Itoa(i.Seasons[0]) + " " + s
	}
	var excluded Info
	if start, _ := excluded.parseSeasons(s, false); start != 0 || len(excluded.Seasons) == 0 {
		return false
	}
	i.except = seasonSet{}
	for _, sn := range excluded.Seasons {
		i.except[sn] = excluded.episodesIn(sn)
	}
	return true
}

// NumberCount bounds the storage used by the parsed title cache.
func (i *Info) NumberCount() int {
	n := len(i.Seasons) + len(i.Episodes) + len(i.Absolute)
	for _, eps := range i.other {
		n += len(eps)
	}
	for _, eps := range i.except {
		n += 1 + len(eps)
	}
	return n
}
