package release

import (
	"regexp"
	"slices"
	"strings"

	"github.com/noxaur/roarr/internal/release/bundle"
	"github.com/noxaur/roarr/internal/release/lexer"
)

const ambiguous = "ambiguous episode or season coverage"
const needsTitle = "complete series needs a matching show title"
const needsSeason = "episode range needs a unique season"

const episodeSuffix = `(?:[ :,(\[-]*(e|eps?|episodes?|episods?|épisodes?|epis[oó]dios?|cap(?:[ií]tulos?)?|folge|серия|aflevering|제) *(?:del +)?([0-9]{1,4})[화회]?|\b)`

var (
	countSingular = regexp.MustCompile(`(?i)\b(?:all|both|total|full|complete|entire|todas?(?: as| las)?) +\d{1,3} +(?:season|temporada|saison|series|staffel)\b`)
	altEpisode    = regexp.MustCompile(`(?i)\b(se|seson|seasson) *(\d{1,2}) +(?:- *)?(e|ep|episodes?) *(\d{1,3})\b`)
	yearEpisode   = regexp.MustCompile(`(?i)\b(s)((?:19|20)\d{2})(e)(\d{1,4})\b`)
	ordinalPrefix = regexp.MustCompile(`(?i)\b(\d{1,2})(?:[ªº°]|&ord[fm];|st|nd|rd|th|[rdtmv]a|a|o|me|ème) *(-|~|a|al|to|and|[+,&]|e|y|et|und) *$`)
	ordinalScope  = regexp.MustCompile(`(?i)\b(\d{1,2})(?:[ªº°]|&ord[fm];|st|nd|rd|th|[rdtmv]a|a|o|me|ème)? +(temporadas?|saisons?|staffel|stagion[ei]|seasons?|seizoen)\b` + episodeSuffix)
	wordScope     = regexp.MustCompile(`(?i)\b(season|series) +(one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b` + episodeSuffix)
	bracketSeason = regexp.MustCompile(`(?i)[(\[]t(\d{1,2})[\])] *(?:- *)?(?:[(\[](\d{1,3}) *[-~] *(\d{1,3})[\])]|[\[(]?completa\b)`)
	wordOrdinal   = regexp.MustCompile(`(?i)\b(\p{L}+) +(season|series|temporada)\b` + episodeSuffix)
	ordinals      = func() map[string]int {
		m := map[string]int{}
		for _, line := range []string{
			"zero first second third fourth fifth sixth seventh eighth ninth tenth eleventh twelfth",
			"zero primeira segunda terceira quarta quinta sexta sétima oitava nona décima",
			"cero primera segunda tercera cuarta quinta sexta séptima octava novena décima",
		} {
			for n, name := range strings.Fields(line) {
				m[name] = n
			}
		}
		return m
	}()
	seasonWords    = strings.Fields("zero one two three four five six seven eight nine ten eleven twelve")
	unnumberedList = regexp.MustCompile(`(?i)^ *(?:and|[+&,~-]) *(?:one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b`)
	trailingYear   = regexp.MustCompile(`^ +(?:19|20)\d{2}\b`)
	clockTime      = regexp.MustCompile(`(?i)^ +- *\d{1,2} +\d{2} *(?:am|pm|a m|p m)\b`)
	clockRange     = regexp.MustCompile(`(?i)^ +- *(?:[01]?\d|2[0-3])(?:[ :.-]?[0-5]\d)? *[ap] *m *(?:-|to) *(?:[01]?\d|2[0-3])(?:[ :.-]?[0-5]\d)? *[ap] *m\b`)
	numericTitle   = regexp.MustCompile(`(?i)^(?::\d{2}|h\d{2}| +(?:years?|days?|hours?|minutes?|seconds?|weeks?|months?|miles?|nights?|jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun[e]?|jul[y]?|aug(?:ust)?|sep(?:tember)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\b)`)
	shortClock     = regexp.MustCompile(`(?i)^ *- *\d{1,2}h\d{2}\b`)
	versionNumber  = regexp.MustCompile(`(?i)^ +- +\d{1,3}v\d\b`)
	fansubNumber   = regexp.MustCompile(`(?i)^ +- +(\d{2,3})(?:v\d)?(?:$| *[\[(])`)
	fansubTags     = regexp.MustCompile(`(?i)^ *(?:\[[^\]]{1,20}\] *){0,3}[\[(][^\])]*\b(?:\d{3,4}p|hevc|avc|x26[45]|aac|flac|webrip)\b`)
	frameSize      = regexp.MustCompile(`(?i)^[\[(](?:[^)\]]{0,24} )?(?:1920x1080|1280x720|3840x2160)\b`)
	shortSeason    = regexp.MustCompile(`(?i)\b(?:t|temp) *(\d{1,2}) +completa\b`)
	wordPrefix     = regexp.MustCompile(`(?i)\b(\p{L}+) *(?:and|[+&,]|e|y) *$`)

	// Keep the season and episode captures in the same positions for all forms.
	scopeStart       = regexp.MustCompile(`(?i)(\b(?:s|seasons?|s[eé]ries?|saisons?|temporadas?(?: +de)?|staffel|seizoen|stagione|stagioni +da)|сезон|시즌) *([0-9]{1,3})` + episodeSuffix)
	eastScope        = regexp.MustCompile(`(第) *(\d{1,3}) *[季期](?: *(第?) *(\d{1,4}) *[集話话])?`)
	shortCross       = regexp.MustCompile(`\b()([1-9][0-9]?)([xX])([1-9])\b`)
	shortCaption     = regexp.MustCompile(`^ +(?:- +)?(?:[Aa] +)?\p{L}{2,}\b`)
	technicalCaption = regexp.MustCompile(`(?i)^ +(?:- +)?(?:dual|multi|audio|tracks?|video|subs?|subtitles?|channels?|files?|discs?|cds?|dvds?|gb|mb|hrs?|minutes?|mins?|bit|hdr|sdr|web|webdl|webrip|hdtv|bluray|dvd|hevc|aac|ac3|dts|remux)\b`)
	delimitedCaption = regexp.MustCompile(`^ +- +\p{L}+ +\p{L}{2,}\b`)
	echoStart        = regexp.MustCompile(`(?i)^ *- *episode +#?\d`)
	crossScope       = regexp.MustCompile(`\b()(\d{1,2})([xX])(\d{2,3})\b`)
	nextSeason       = regexp.MustCompile(`(?i)^ *(?:(-|~|to|through|and|al|a|y|et|und|[+,&/]) *(?:(?:s(?:easons?)?|temporada|saison|staffel|series) *)?|s *)(\d{1,3})\b`)
	nextEpisode      = regexp.MustCompile(`(?i)^ *(?:(-|~|to|through|and|al|a|y|et|und|[+,&]) *(?:(?:s(\d{1,3}) *e|e|(?:ep|episode)s?|(\d{1,2})x) *)?|e *)(\d{1,4})(?:\b|e\d)`)
	bareNumber       = regexp.MustCompile(`^ +[0-9]{1,3}\b`)
	bracketList      = regexp.MustCompile(`(?i)^ *[\[(] *((?:e?\d{1,3}(?: *[-~] *e?\d{1,3})? *[+,] *)+e?\d{1,3}(?: *[-~] *e?\d{1,3})?) *[\])]`)
	listMember       = regexp.MustCompile(`(?i)e?(\d{1,3})(?: *[-~] *e?(\d{1,3}))?`)
	batchEpisodes    = regexp.MustCompile(`(?i)^ *(?:complete *)?[\[(]? *(?:(?:ep(?:isode)?s?|do) *-? *[\[(]? *)?(\d{1,3}) *(?:[-~]|ao) *(\d{1,3})\b[\])]?`)
	fractional       = regexp.MustCompile(`(?i)(?:^|e|(?:eps?|episodes?|épisodes?|epis[oó]dios?|cap(?:[ií]tulos?)?)[ ._]*|[0-9][x~-]| - | #)\d{1,4}\.\d{1,2}(?:v\d)?\b`)
	supplements      = regexp.MustCompile(`(?i)\b(movies?|films?|filmes?|pel[ií]culas?|especiales|especiais|ova'?s?|oav'?s?|oad'?s?|extras?|specials?|bonus|ncop|nced|trailers?|wallpapers?|soundtracks?|ost|featurettes?|outtakes?|interviews?|behind +the +scenes|deleted +scenes?|bloopers?|making +of|(?:creditless|clean) +(?:opening|ending)s?|op *[+&] *ed|music +videos?|unaired +pilot|recaps?|sp\d+|pv\d+)\d*\b`)
	uncertain        = regexp.MustCompile(`(?i)\b(except|excluding|without|minus|instead|or|versus|vs|missing|partial|only|parts?|discs?|disks?|(?:discos?|disques?|wave|cour|pt) *[0-9]+|vol(?:ume)?|either|plus|thru|to|through|seasons?|saison|temporada|staffel|series +\d+|se *\d+ *ep? *\d+|s *\d+(?: *e\d+)?|(?:e(?:p(?:isodes?)?)?|cap(?:[ií]tulos?)?|epis[oó]dios?|folge[n]?) *(?:del +)?\d+|\d{1,2}x\d{1,3})\b|第\d+|시즌|сезон|#\d+|[\[(] *\d{1,3} *[\])]|\band +\d{1,3}\b|[\[(] *\d{1,3} *[-~+,&] *\d{1,3}\b|^[ ]*(?:[+&,~/?|]|- *\d+\b|[\[(]?\d{1,3} *[-~] *\d|\d{1,3} *(?:eps?|episodes?|of)\b)`)
)

// A name may advertise more than Info can represent (e.g. S01E02+S02E04).
// Preserve the visible evidence but never authorize a grab from a prefix.
func (i *Info) parseScope(name, raw string, fansub bool) (start, end int) {
	if countSingular.MatchString(name) {
		// A publisher may write "all 3 season". Reading the count as
		// an ordinal would turn the complete pack into season three.
		i.Bundle = unbounded
		return -1, -1
	}
	m := scopeStart.FindStringSubmatchIndex(name)
	if m == nil {
		m = yearEpisode.FindStringSubmatchIndex(name)
	}
	if m == nil {
		m = altEpisode.FindStringSubmatchIndex(name)
	}
	ordinal, word := false, false
	// In "2nd Season 01-12", Season belongs to the preceding ordinal.
	if m == nil || m[3]-m[2] > 1 {
		o := ordinalScope.FindStringSubmatchIndex(name)
		// In "all 3 seasons 5.1ch" the plural belongs to the count.
		if o != nil && m != nil && o[4] == m[0] {
			if count := countedSeries.FindStringSubmatchIndex(name); count != nil && count[4] == m[0] {
				return -1, -1
			}
		}
		if o != nil && (m == nil || o[4] == m[0] && strings.TrimSpace(name[o[3]:o[4]]) != "") {
			m = o
			// "2 seasons" is a count. "2nd season" is an ordinal.
			if strings.HasSuffix(strings.ToLower(name[m[4]:m[5]]), "s") && strings.TrimSpace(name[m[3]:m[4]]) == "" {
				return -1, -1
			}
			m[2], m[3], m[4], m[5] = m[4], m[5], m[2], m[3]
			ordinal = true
		} else if m == nil {
			m = wordScope.FindStringSubmatchIndex(name)
			word = m != nil
		}
	}
	if m == nil {
		if o := wordOrdinal.FindStringSubmatchIndex(name); o != nil && ordinals[strings.ToLower(name[o[2]:o[3]])] > 0 {
			m, ordinal, word = o, true, true
			m[2], m[3], m[4], m[5] = o[4], o[5], o[2], o[3]
		}
	}
	if m == nil && strings.Contains(name, "第") {
		m = eastScope.FindStringSubmatchIndex(name)
	}
	if m == nil {
		m = crossScope.FindStringSubmatchIndex(name)
		if m == nil && strings.ContainsAny(name, "xX") {
			if x := shortCross.FindStringSubmatchIndex(name); x != nil && x[0] > 0 {
				m = x
				prefix, tail := name[:m[0]], name[m[1]:]
				caption := shortCaption.MatchString(tail) && !technicalCaption.MatchString(tail) && (groupSource.MatchString(tail) || delimitedCaption.MatchString(tail))
				if name[m[4]:m[5]] == name[m[8]:m[9]] || groupSource.MatchString(prefix) || !caption {
					i.ScopeIssue = ambiguous
				}
			}
		}
	}
	if m == nil {
		if t := shortSeason.FindStringSubmatchIndex(name); t != nil {
			i.Seasons = []int{atoi(name[t[2]:t[3]])}
			i.FullSeason = true
			return t[0], t[1]
		}
		// T alone is ambiguous. Require a delimited temporada marker
		// with a separate episode range or an explicit completeness tag.
		if b := bracketSeason.FindStringSubmatchIndex(name); b != nil {
			i.Seasons = []int{atoi(name[b[2]:b[3]])}
			i.FullSeason = b[4] < 0
			if !i.FullSeason {
				a, z := atoi(name[b[4]:b[5]]), atoi(name[b[6]:b[7]])
				if z < a {
					i.ScopeIssue = ambiguous
				}
				i.Episodes = rangeInts(a, z)
			}
			return b[0], b[1]
		}
		return -1, -1
	}
	start, end = m[0], m[1]
	season := atoi(name[m[4]:m[5]])
	if word && ordinal {
		season = ordinals[strings.ToLower(name[m[4]:m[5]])]
	} else if word {
		season = slices.Index(seasonWords, strings.ToLower(name[m[4]:m[5]]))
	}
	i.Seasons = []int{season}
	i.FullSeason = m[8] < 0
	if ordinal {
		for {
			before := name[:start]
			if word {
				if p := wordPrefix.FindStringSubmatchIndex(before); p != nil {
					if a := ordinals[strings.ToLower(before[p[2]:p[3]])]; a > 0 {
						if !i.FullSeason || a >= i.Seasons[0] {
							i.ScopeIssue = ambiguous
							break
						}
						i.Seasons = append([]int{a}, i.Seasons...)
						start = p[0]
						continue
					}
				}
			}
			p := ordinalPrefix.FindStringSubmatchIndex(before)
			if p == nil {
				break
			}
			start = p[0]
			a := atoi(before[p[2]:p[3]])
			z := i.Seasons[0]
			if !i.FullSeason || a >= z {
				i.ScopeIssue = ambiguous
				break
			}
			switch strings.ToLower(before[p[4]:p[5]]) {
			case "-", "~", "a", "al", "to":
				i.Seasons = append(rangeInts(a, z-1), i.Seasons...)
			default:
				i.Seasons = append([]int{a}, i.Seasons...)
			}
		}
	}
	values := &i.Seasons
	next := nextSeason
	if !i.FullSeason {
		i.Episodes = []int{atoi(name[m[8]:m[9]])}
		values, next = &i.Episodes, nextEpisode
	}

	// Numeric roles disambiguate lists, localized markers and bracketed
	// ranges. Explicit delimiters always decide which numbers are included.
	var roles map[int]lexer.Role
	check := func(pos int, isSeason bool) {
		if roles == nil {
			roles = lexer.Evidence(name)
		}
		r := roles[pos]
		if (isSeason && r.Season < .98) || (!isSeason && r.Episode < .98) {
			i.ScopeIssue = ambiguous
		}
	}
	unit := strings.ToLower(name[m[2]:m[3]])
	if i.FullSeason && unit == "series" && wholeSeries.MatchString(name[:m[4]]) {
		if c := countClaim.FindStringIndex(name[m[4]:]); c != nil && c[0] == 0 {
			i.Seasons, i.FullSeason = nil, false
			return -1, -1
		}
	}
	if i.FullSeason && (unit == "s" || unit == "season") && !ordinal && !word {
		tail := name[end:]
		if d := fansubNumber.FindStringSubmatchIndex(tail); d != nil &&
			(fansub && fansubTags.MatchString(tail[d[3]:]) || frameSize.MatchString(strings.TrimSpace(tail[d[3]:]))) {
			n := atoi(tail[d[2]:d[3]])
			if n > 0 && !isResolution(n) && bundle.Qualified(raw) {
				i.FullSeason = false
				i.Episodes = []int{n}
				return start, end + d[3]
			}
			i.ScopeIssue = ambiguous
			return start, end
		}
	}
	plain := ordinal || word
	switch unit {
	case "", "series", "serie", "série":
		plain = true
	case "s":
		plain = i.FullSeason || m[7]-m[6] == 1
	case "season", "seasons":
		plain = true
	case "stagione", "saison", "temporada", "temporadas", "temporadas de", "saisons", "stagioni da", "staffel":
		plain = plain || i.FullSeason
	}
	if !plain && (i.FullSeason || !bundle.Qualified(raw)) {
		check(m[4], true)
		if !i.FullSeason {
			check(m[8], false)
		}
	}
	if i.FullSeason {
		if list := bracketList.FindStringSubmatchIndex(name[end:]); list != nil {
			for _, member := range listMember.FindAllStringSubmatch(name[end+list[2]:end+list[3]], -1) {
				a, z := atoi(member[1]), atoi(member[2])
				if member[2] == "" {
					z = a
				}
				if z < a || isResolution(z) || a < 1 || len(i.Episodes) > 0 && a <= i.Episodes[len(i.Episodes)-1] {
					i.ScopeIssue = ambiguous
					return start, end
				}
				i.Episodes = append(i.Episodes, rangeInts(a, z)...)
			}
			i.FullSeason = false
			return start, end + list[1]
		}
		if unnumberedList.MatchString(name[end:]) || unit == "season" && trailingYear.MatchString(name[end:]) {
			i.ScopeIssue = ambiguous
		}
		if b := batchEpisodes.FindStringSubmatchIndex(name[end:]); b != nil {
			if !bundle.Qualified(raw) {
				check(m[4], true)
				check(end+b[2], false)
				check(end+b[4], false)
			}
			a, z := atoi(name[end+b[2]:end+b[3]]), atoi(name[end+b[4]:end+b[5]])
			if z < a || isResolution(z) {
				i.ScopeIssue = ambiguous
			}
			i.Episodes, i.FullSeason = rangeInts(a, z), false
			return start, end + b[1]
		}
	}
	for {
		tail := name[end:]
		if !i.FullSeason {
			// A subtitle like "- Episode 2-111" repeats the first
			// number. Never extend the original range through that echo.
			if m[7]-m[6] == 1 && echoStart.MatchString(tail) {
				break
			}
			if clock := clockRange.FindStringIndex(tail); clock != nil {
				return start, end + clock[1]
			}
		}
		if (!i.FullSeason && shortClock.MatchString(tail)) || (i.FullSeason && versionNumber.MatchString(tail)) {
			i.ScopeIssue = ambiguous
			break
		}
		if !i.FullSeason && clockTime.MatchString(tail) {
			i.ScopeIssue = ambiguous
			break
		}
		n := next.FindStringSubmatchIndex(tail)
		if n == nil {
			if i.FullSeason && bareNumber.MatchString(tail) && !countClaim.MatchString(tail) {
				i.ScopeIssue = ambiguous
			}
			if !i.FullSeason && len(tail) > 0 && (tail[0] >= '0' && tail[0] <= '9' || tail[0] >= 'A' && tail[0] <= 'Z' || tail[0] >= 'a' && tail[0] <= 'z') {
				i.ScopeIssue = ambiguous
			}
			break
		}
		sep := ""
		if n[2] >= 0 {
			sep = strings.ToLower(tail[n[2]:n[3]])
		}
		pos := n[len(n)-2]
		if discCount.MatchString(tail[pos:]) {
			i.ScopeIssue = ambiguous
			break
		}
		if count := countClaim.FindStringIndex(tail[pos:]); count != nil && count[0] == 0 {
			// Season 3 - 12 episodes gives a count, not seasons 3–12.
			if !i.FullSeason || sep != "-" || strings.TrimSpace(tail[:pos]) != "-" {
				i.ScopeIssue = ambiguous
			}
			break
		}
		v := atoi(tail[pos:n[len(n)-1]])
		prev := (*values)[len(*values)-1]
		if !i.FullSeason {
			for _, k := range []int{4, 6} {
				if n[k] >= 0 && atoi(tail[n[k]:n[k+1]]) != season {
					i.Bundle = unbounded
					i.ScopeIssue = ambiguous
					return start, end
				}
			}
		}
		if sep == "-" && strings.TrimSpace(tail[:pos]) == "-" &&
			(numericTitle.MatchString(tail[n[len(n)-1]:]) ||
				strings.Contains(tail[:pos], " ") && (!i.FullSeason && !strings.HasSuffix(strings.ToLower(name[m[6]:m[7]]), "s") ||
					i.FullSeason && unit != "seasons" && tail[pos] == '0')) {
			// A spaced dash also introduces episode titles such as "98 Seconds".
			i.ScopeIssue = ambiguous
			return start, end
		}
		switch sep {
		case "-", "~", "to", "through", "al", "a":
			// A bare endpoint in "S2 - 09" may be an anime episode.
			// Only expand it when the network also reads it as a season.
			if i.FullSeason && !strings.ContainsAny(tail[n[3]:pos], "sS") && unit == "s" && sep != "to" && sep != "through" {
				check(end+pos, true)
				if i.ScopeIssue != "" {
					return start, end
				}
			}
			if v < prev || v-prev > 2000 || !i.FullSeason && (isYear(v) || isResolution(v)) {
				i.ScopeIssue = ambiguous
				return start, end
			}
			for x := prev + 1; x <= v; x++ {
				*values = append(*values, x)
			}
		default:
			if sep == "/" {
				i.ScopeIssue = ambiguous
			}
			// The unit and consecutive numbers make "Seasons 1 and 2"
			// explicit. Bare suffixes such as "S01+02" still need evidence.
			sequence := i.FullSeason && (unit == "season" || unit == "seasons" || unit == "temporadas" || unit == "saisons") && v == prev+1 && (sep == "and" || sep == "&" || sep == "," || sep == "+")
			explicitEpisodes := sep != "" && !i.FullSeason && (strings.ContainsAny(tail[n[3]:pos], "eExX") ||
				strings.HasSuffix(strings.ToLower(name[m[6]:m[7]]), "s") && (sep == "and" || sep == "," || sep == "&" || sep == "+"))
			if sep != "" && !sequence && !explicitEpisodes {
				check(m[4], true)
				// A repeated S explicitly disambiguates a season list.
				if !i.FullSeason || !strings.ContainsAny(tail[n[3]:pos], "sS") {
					check(end+pos, i.FullSeason)
				}
			}
			if !slices.Contains(*values, v) {
				*values = append(*values, v)
			}
		}
		end += n[len(n)-1]
	}
	return start, end
}
