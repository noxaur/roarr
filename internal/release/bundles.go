package release

import (
	"regexp"
	"strings"

	"github.com/noxaur/roarr/internal/release/bundle"
)

const (
	fractionJoin = `(?:/|of|de|sur|av|van|von|di)`
	portionUnit  = `(?:part|parte|pt|cour|dis[ck]|disco|disque|cd|del|deel|teil|vol(?:ume)?|tome|d)`
	mixed        = "mixed"
	collection   = "collection"
	unbounded    = "unbounded"
)

var (
	groupAtEnd       = regexp.MustCompile(`\b[A-Za-z0-9]{2,24} *$`)
	groupCaps        = regexp.MustCompile(`[A-Z][a-z0-9]*[A-Z]`)
	groupSuffix      = regexp.MustCompile(`(?i)^ *(?:$|[+)\]]|(?:\(?[0-9]{3,4}p|nonhi|hi|sub|srt|addic7ed)\b)`)
	languageEnd      = regexp.MustCompile(`(?i)\b(?:en|ja|es|ru|de|it|fr|spa|jpn|pt|ko|zh|he|eng|ita|ger|rus|por|english|spanish|japanese|french|german|italian|portuguese|russian) *$`)
	codecNumber      = regexp.MustCompile(`^ +26[45]\b`)
	firstGroupTag    = regexp.MustCompile(`(?i)^ *([a-z]{2,})\b`)
	groupShape       = regexp.MustCompile(`[a-z0-9]`)
	groupAfter       = regexp.MustCompile(`(?i)(?:web(?:-?dl|rip)?|[0-9]{3,4}p|hdtv|blu[ -]?ray|[xh] *26[45]|hevc|amzn)-[a-z0-9]{2,24} *$`)
	groupSource      = regexp.MustCompile(`(?i)\b(?:\d{3,4}p|web(?:rip|dl)?|hdtv|blu[ -]?ray|dvd(?:rip)?|h *26[45]|x26[45]|hevc)\b`)
	joinedShow       = regexp.MustCompile(`(?i)\p{L}[^+&]*?(?:\band\b|[+&]) +\p{L}|\p{L}[+&]\p{L}`)
	afterEpisodes    = regexp.MustCompile(`(?i)\ball +episodes +- +\p{L}`)
	joinedLabel      = regexp.MustCompile(`\+ *[\[(]? *([\p{L}][\p{L}0-9]*)`)
	multipleShows    = regexp.MustCompile(`(?i)(?:\band\b|[+&]).+\b(?:[2-9]|two|three) +(?:complete|entire|full) +(?:animated +)?(?:tv +)?series\b`)
	secondClaim      = regexp.MustCompile(`(?i)&| - *\d{1,3}\b|\b(?:and|with|pilot|sample|split|disc|disk|cd|promo|commentary|incomplete|segment)\b`)
	episodeEcho      = regexp.MustCompile(`(?i)^[ :\-]*episode +(\d{1,3})\b`)
	echoTags         = regexp.MustCompile(`(?i)^ *(?:$|(?:- +)?(?:\[|\()? *(?:[0-9]{3,4}[pi]|web(?:rip|dl)?|hdtv|pdtv|sdtv|dsr|xvid|divx|bbc|itv|blu[ -]?ray|dvd(?:rip)?|bdrip|nf|amzn|dsnp|atvp|hulu|x26[45]|hevc|h +26[45]|mkv|mp4|avi|srt)\b)`)
	danglingRun      = regexp.MustCompile(`(?i)^ *(?:ao|al|a|to|through|bis) +\d{1,3}\b`)
	brokenRun        = regexp.MustCompile(`(?i)\b\d{1,3} +(?:ao|al|to|through|bis) +\d{1,3}\b`)
	namedPortion     = regexp.MustCompile(`(?i)\b(?:(?:parts|dis[ck]s|volumes|dvds|discos|disques|cour|wave) +\d+|(?:parts?|pt|dis[ck]s?|volumes?|vol|dvds?|cd|discos?|disques?|cour) +(?:i{1,3}|iv|v|vi{1,3}|ix|x|one|two|three|four|five|six|seven|eight|nine|ten|[ab]))\b`)
	leadingSaga      = regexp.MustCompile(`(?i)^saga +\p{L}`)
	countedFilms     = regexp.MustCompile(`(?i)\bcollection +of +\d+\b.*\b(?:movies|films)\b`)
	forTitle         = regexp.MustCompile(`(?i)\bfor +$`)
	seriesNumbers    = regexp.MustCompile(`^ *[\[(]? *\d{1,2} +\d{1,2}\b`)
	secondScope      = regexp.MustCompile(`(?i)\b\d{1,3}e\d{1,4}\b`)
	metadataSep      = regexp.MustCompile(`(?i)^ *(?:\||,) *(?:\[?(?:mkv\b|mp4\b|\d{3,4}[ip]\b|web\b|blu[ -]?ray\b|hdtv\b|x26[45]\b|mux\b))`)
	titleConnector   = regexp.MustCompile(`(?i)(\p{L}{2,}) +(?:to|or|versus|vs|through) +(\p{L}{2,})\b`)
	domainSuffix     = regexp.MustCompile(`(?i)\[[a-z0-9-]+ to\]|\beztvx[ -]to *$`)
	streamingDisc    = regexp.MustCompile(`(?i)\b([0-9]{3,4}p) +disc +(web(?:[ -]?dl|rip)?)\b`)
	countedSeries    = regexp.MustCompile(`(?i)\b(?:all|complete|todas (?:as|las)) +(\d{1,2}) +(seasons|temporadas)\b`)
	extraJoin        = regexp.MustCompile(`(?i)(?:[+&,/]|\b(?:and|with|plus)\b) *\b(?:specials?|extras?|films?|movies?|ova|oad|bonus|(?:the +)?pilot)\b`)
	episodeAdjective = regexp.MustCompile(`(?i)\bspecial +[a-z]{2,}\b`)
	numberedPrefix   = regexp.MustCompile(`[\[(] *\d{1,3} *[\])] *[- ]*[\[(]? *$`)
	bareSeasonEnd    = regexp.MustCompile(`\b[0-9]{1,2} *$`)
	looseEpisode     = regexp.MustCompile(`(?i)\b(?:e|ep(?:isode)? *)(\d{1,4})(?:v\d)?\b`)
	partRun          = regexp.MustCompile(`(?i)\b(?:pt|parts?) *\d{1,3} *(?:-|~|\+|&|and|to) *(?:pt|part)? *\d{1,3}\b`)
	looseAnimeRun    = regexp.MustCompile(`(?:^| +|\])(\d{1,3}) *[-~] *(\d{1,3})(?:$|[+ (\[])`)
	nonEpisodeRange  = regexp.MustCompile(`(?i)\b(?:films?|movies?|collections?|trilogy|part|vol|disc|cd|dvd|book|chapter|saga|t\d{1,2})\b`)
	partialPrefix    = regexp.MustCompile(`(?i)\b(?:part +of|incomplete|partial|best +of|bloopers|except|excluding|without|missing|holiday +episodes)\b`)
	ddChannels       = regexp.MustCompile(`(?i)\bdd\+ *(?:[257] [01])\b`)
	anotherRun       = regexp.MustCompile(`(?i)\b(?:s\d+(?:e\d+)?|ep?\d+|\d{1,2}x\d+)v\d+\b|\b\d{1,3} *[-~+] *\d{1,3}(?:v\d+)?\b|[+&,/] *(?:\[ *)?\d{1,3}\b`)
	airDate          = regexp.MustCompile(`\b(?:19|20)\d{2}[ /-]+(?:0[1-9]|1[0-2])[ /-]+(?:0[1-9]|[12]\d|3[01])\b`)
	yearSpan         = regexp.MustCompile(`\b(?:19|20)\d{2} *- *(?:19|20)\d{2}\b`)
	compilationCue   = regexp.MustCompile(`(?i)\b(?:highlights|anthology|compilation|collection|edits|\d{1,2} *(?:and|,|[+&]) *\d{1,2})\b`)
	allEpisodes      = regexp.MustCompile(`(?i)\b(?:all episodes|sve epizode|alle folgen|tous les [eé]pisodes|todos (?:los|os) epis[oó]dios|tutti gli episodi|completissim[oa])\b`)
	calendarDate     = regexp.MustCompile(`^\d{1,2} +\d{1,2} +(?:19|20)\d{2}\b`)
	dateRun          = regexp.MustCompile(`\b\d{1,4} *- *\d{1,2} *- *\d{1,4}\b`)
	racingRound      = regexp.MustCompile(`(?i)\b(?:ro\d+|round +\d+|day *\d+|week *\d+)\b`)
	portion          = regexp.MustCompile(`(?i)(?:^|[ (\[+/-])(?:[0-9]+ *` + fractionJoin + ` *[0-9]+|(?:` + portionUnit + `|dvd) *[0-9]+ *(?:` + fractionJoin + `|a|al|to|bis) *[0-9]+|dvd(?: +[0-9]+|[0-46-8]|\d{2,})|` + portionUnit + ` *[0-9]+)\b`)
	discCount        = regexp.MustCompile(`(?i)^\d{1,3} +(?:dvd[59]?s?|cds?|dis[ck]s?|blu[ -]?rays|volumes?|parts?|files?|chapters?)\b`)
	countClaim       = regexp.MustCompile(`(?i)\b(\d{1,4}) *(eps?|epis|[eé]pisodes?|episodi|folgen|epis[oó]dios?|cap[ií]tulos?|seasons?|temporadas?)\b`)
	tagAfterComplete = regexp.MustCompile(`(?i)^ *(?:$|[-+,&(\[]|[0-9]+(?:[ip]|bit|k)?\b|web|bluray|dvd|bd|hdtv|x26|dual|eng|batch|box|collection|pack|season|series|film|movie|extra|ova|special)`)
	joinBeforeScope  = regexp.MustCompile(`(?i)\b(?:the +)?(?:complete|full|completa|batch|pack|integrale|intégrale|collection) *[\[( -]*$`)
	extraBeforeScope = regexp.MustCompile(`(?i)\b(?:specials?|extras?|ova|oad|pilot) *[-+([]? *$|(?:[+&]|\bwith\b) *(?:movies?|films?|extras?|ova'?s?|oads?|specials?)\b`)
	wholeSeries      = regexp.MustCompile(`(?i)\b(?:(?:the +)?(?:complete|entire|full) +(?:animated +)?(?:tv +)?series|series +complete|all +seasons|s[eé]r[ií]e +completa|todas +(?:las|as) +temporadas)\b`)
	packWord         = regexp.MustCompile(`(?i)\b(?:(?:the +)?complete|complet[ao]?|integrale|intégrale|batch|pack|box *set|collections?|trilog(?:y|[ií]a)|duology|quadr[io]logy|tetralogy|anthology|filmography|(?:film|entire|complete) +saga|pel[ií]culas|double +feature|movies|films|episodios|episódios|chapters|ova'?s?|oads?|extras|specials|compilation|omnibus|both +shows)\b|全集`)
	filmRange        = regexp.MustCompile(`(?i)\b(?:all +)?(?:movies?|films?|pel[ií]culas?) +\d{1,3} *(?:[-~&+,]|to|through|and|al) *(?:(?:movies?|films?|pel[ií]culas?) *)?\d{1,3}\b`)
	filmSet          = regexp.MustCompile(`(?i)\b(?:trilog(?:y|[ií]a)|duology|quadr[io]logy|tetralogy|filmography|double +feature|(?:film|complete|entire) +saga|(?:movies?|films?) +(?:pack|collection|box *set)|(?:movies|films) *(?:\[|\()? *complete|complete +(?:movies|films)|(?:movies|films)\b.*\b(?:collections?|pack|box *set)|\d+ +(?:films|movies))\b`)
	discImage        = regexp.MustCompile(`(?i)^ +(?:uhd +)?(?:blu[ -]?ray|bd(?:25|50|66|100)|dvd[59]?)\b`)
	unseasonedRun    = regexp.MustCompile(`(?i)\b(?:e|ep(?:isode)?s?|épisodes?|folgen?|afl|epis[oó]dios?|cap(?:[ií]tulos?)?) *(\d{1,4}) *(?:-|~|to|through|al|a) *(?:e|ep(?:isode)?s?)? *(\d{1,4})\b`)
	excluded         = regexp.MustCompile(`(?i)\b(?:except|excluding|without|minus|missing|partial|incomplete)\b`)
)

// A title can give useful pack evidence without giving enough information
// to authorize a download. A subtitle can qualify one word only after an episode is established.
func (i *Info) readBundle(raw, flat string, start, end int) int {
	full := wholeSeries.FindStringIndex(flat)
	if full != nil && strings.EqualFold(flat[full[0]:full[1]], "all seasons") && forTitle.MatchString(flat[:full[0]]) {
		full = nil
	}
	cut := len(flat)
	if full == nil && start < 0 {
		if count := countedSeries.FindStringSubmatchIndex(flat); count != nil {
			i.SeasonCount = atoi(flat[count[2]:count[3]])
			if i.SeasonCount == 0 {
				i.ScopeIssue = ambiguous
			}
			full = count[:2]
		}
	}
	if full != nil {
		cut = full[0]
		if start < 0 {
			i.Complete = true
			start, end = full[0], full[1]
		} else if i.FullSeason && (len(i.Seasons) > 1 || full[1] <= start || full[0] >= end) {
			i.WholeSeries = true
		} else {
			i.ScopeIssue = ambiguous
		}
	}
	if start >= 0 {
		if loc := joinBeforeScope.FindStringIndex(flat[:start]); loc != nil {
			cut = min(cut, loc[0])
		}
		if i.Complete && (multipleShows.MatchString(flat) || afterEpisodes.MatchString(flat[end:])) {
			i.Bundle = unbounded
		}
		if i.FullSeason || i.Complete {
			// A numbered file can carry its parent pack's seasons.
			if numberedPrefix.MatchString(flat[:start]) {
				i.ScopeIssue = ambiguous
			}
			if portion.MatchString(flat[:start]) || namedPortion.MatchString(flat[:start]) {
				i.Bundle = unbounded
			} else if unseasonedRun.MatchString(flat[:start]) || partialPrefix.MatchString(flat[:start]) {
				i.ScopeIssue = ambiguous
			}
		}
		if extraBeforeScope.MatchString(flat[:start]) || len(i.Absolute) > 0 && supplements.MatchString(flat[:start]) {
			i.Bundle = mixed
		}
	}
	if start < 0 && !i.IsPack() && partRun.MatchString(flat) {
		i.Bundle = unbounded
	}
	if end >= 0 {
		tail := flat[end:]
		if strings.Contains(tail, "+") {
			tail = ddChannels.ReplaceAllString(tail, " ")
		}
		// Resolve a single title word before checking the remainder. A
		// conflicting number or a second scope must still veto the result.
		supplementary := supplements.MatchString(flat[min(cut, start):])
		if i.Special && len(i.Episodes) > 0 {
			supplementary = supplements.MatchString(tail)
		}
		if i.ScopeIssue == "" && i.Bundle == "" && len(i.Absolute) == 0 &&
			len(i.Seasons) == 1 && i.Seasons[0] > 0 && len(i.Episodes) == 1 && i.Episodes[0] > 0 {
			if span := i.captionSpan(tail); span != nil && !secondClaim.MatchString(tail) && !i.joinedTitle(tail) {
				tail = tail[:span[0]] + " " + tail[span[1]:]
				supplementary = supplements.MatchString(flat[min(cut, start):end]) || supplements.MatchString(tail)
			}
		}
		// Check "3 of 8 Episodes" before consuming the count.
		isPortion := portion.MatchString(tail)
		if (i.FullSeason || i.Complete) && i.Bundle == "" && (isPortion || namedPortion.MatchString(tail) || brokenRun.MatchString(tail)) {
			i.Bundle = unbounded
		}
		if isPortion || secondScope.MatchString(tail) || i.Complete && seriesNumbers.MatchString(tail) ||
			(len(i.Episodes) > 0 || len(i.Absolute) > 0) && (anotherRun.MatchString(tail) || danglingRun.MatchString(tail)) {
			i.ScopeIssue = ambiguous
		}
		for _, m := range countClaim.FindAllStringSubmatch(tail, -1) {
			count := atoi(m[1])
			unit := strings.ToLower(m[2])
			if strings.HasPrefix(unit, "season") || strings.HasPrefix(unit, "temporada") {
				if i.SeasonCount != 0 && i.SeasonCount != count {
					i.ScopeIssue = ambiguous
				}
				i.SeasonCount = count
			} else {
				if i.EpisodeCount != 0 && i.EpisodeCount != count {
					i.ScopeIssue = ambiguous
				}
				i.EpisodeCount = count
			}
			if count == 0 {
				i.ScopeIssue = ambiguous
			}
		}
		if i.SeasonCount > 0 || i.EpisodeCount > 0 {
			tail = countClaim.ReplaceAllString(tail, " ")
		}
		if metadataSep.MatchString(tail) {
			tail = strings.TrimLeft(tail, " |,")
		}
		// A connective in an episode name (e.g. "Road to Winter")
		// does not join numeric endpoints. Check the rest of the tail too.
		unclear := uncertain.MatchString(tail)
		if len(i.Episodes) > 0 && unclear {
			original := tail
			if strings.Contains(tail, "[") || strings.Contains(strings.ToLower(tail), "eztvx") {
				tail = domainSuffix.ReplaceAllString(tail, " ")
			}
			if streamingDisc.MatchString(tail) {
				tail = streamingDisc.ReplaceAllString(tail, "$1 $2")
			}
			if titleConnector.MatchString(tail) && bundle.Qualified(raw) {
				tail = titleConnector.ReplaceAllString(tail, "$1 $2")
			}
			if tail != original {
				unclear = uncertain.MatchString(tail)
			}
		}
		additional := extraJoin.MatchString(tail) || excluded.MatchString(tail) || i.joinedTitle(tail)
		if len(i.Episodes) == 1 && !additional && episodeAdjective.MatchString(tail) {
			i.ScopeIssue = "possible supplementary material"
		} else if supplementary || additional {
			i.Bundle = mixed
		} else if unclear || (i.FullSeason && racingRound.MatchString(tail)) || len(i.Absolute) > 0 && len(i.Seasons) > 0 && !i.UsesAbsolute() {
			i.ScopeIssue = ambiguous
		}
		if i.Bundle == "" && (len(i.Episodes) == 1 || len(i.Absolute) == 1) && packWord.MatchString(tail) {
			i.ScopeIssue = ambiguous
		}
	}
	if start < 0 && i.Bundle == "" {
		// Air dates identify daily shows without giving an episode number.
		// A range of years needs another cue before it suggests a collection.
		if airDate.MatchString(flat) {
			i.ScopeIssue = "date without an episode number"
		}
		if allEpisodes.MatchString(flat) || yearSpan.MatchString(flat) && compilationCue.MatchString(flat) {
			i.Bundle = unbounded
		}
	}
	if start < 0 && i.Bundle == "" {
		if leadingSaga.MatchString(flat) && !strings.HasPrefix(strings.ToLower(flat), "saga of ") {
			i.Bundle = unbounded
		} else if run := filmRange.FindStringIndex(flat); run != nil {
			i.Bundle = collection
			cut = run[0]
		} else if word := packWord.FindStringIndex(flat); word != nil {
			i.Bundle = looseBundle(raw, flat, word)
			if i.Bundle != "" {
				cut = word[0]
			}
		}
	}
	if start < 0 && i.Bundle == "" {
		if m := countClaim.FindStringIndex(flat); m != nil {
			i.Bundle = unbounded
			cut = min(cut, m[0])
		}
	}
	if start >= 0 && (i.Complete || i.WholeSeries) && i.ScopeIssue == "" && joinedShow.MatchString(flat[:min(cut, start)]) {
		i.ScopeIssue = needsTitle
	}
	switch i.Bundle {
	case mixed:
		i.ScopeIssue = "includes supplementary material or exclusions"
	case collection:
		i.ScopeIssue = "movie collection"
	case unbounded:
		i.FullSeason, i.Complete = false, false
		i.ScopeIssue = "pack has no reliable episode boundaries"
	}
	return cut
}

// A second title after a quality tag can be the only evidence of an
// additional work. Check each join separately, including after a language.
func (i *Info) joinedTitle(tail string) bool {
	if !strings.Contains(tail, "+") {
		return false
	}
	for _, m := range joinedLabel.FindAllStringSubmatchIndex(tail, -1) {
		word := strings.ToLower(tail[m[2]:m[3]])
		if _, ok := languageTokens[word]; ok {
			continue
		}
		switch word {
		case "en", "ja", "es", "ru", "de", "it", "fr", "spa", "jpn", "pt", "ko", "zh", "he":
			if !languageEnd.MatchString(tail[:m[0]]) {
				return true
			}
			continue
		case "dd", "dd5", "dd7", "dd2", "ddp5", "ddp7", "ddp2":
			if !strings.HasSuffix(strings.ToLower(strings.TrimSpace(tail[:m[0]])), "hdr10") {
				return true
			}
			continue
		case "h", "x":
			if !codecNumber.MatchString(tail[m[3]:]) {
				return true
			}
			continue
		case "proper", "repack", "amzn", "nf", "dsnp", "atvp", "hulu",
			"web", "webdl", "webrip", "hdtv", "bluray", "ac3", "eac3", "tv", "h264", "h265",
			"sub", "subs", "subtitles", "audio", "dub", "dubbed", "dual", "multi", "multisub", "multisubs", "hdr", "hdr10", "dv", "atmos", "dts", "aac", "ddp", "hevc", "avc", "x264", "x265", "srt":
			continue
		}
		// Subtitle releases often join two source group codes, e.g.
		// "BluRay-GRP+SYNC". An added title or an extra remains a veto.
		left := strings.TrimSpace(groupAtEnd.FindString(tail[:m[0]]))
		right := tail[m[2]:m[3]]
		suffix := tail[m[3]:]
		language := false
		if f := firstGroupTag.FindStringSubmatch(suffix); f != nil {
			code := strings.ToLower(f[1])
			_, language = languageTokens[code]
			language = language || code == "en" || code == "es" || code == "he" || code == "fr" || code == "de" || code == "it" || code == "pt"
		}
		// A bare uppercase word after a source or codec can be a film.
		// Require evidence of a preceding group and a technical ending.
		group := !strings.EqualFold(left, "DL") && !groupSource.MatchString(left) &&
			(groupAfter.MatchString(tail[:m[0]]) || groupCaps.MatchString(left) || bundle.SourceGroup(strings.ToLower(left)))
		code := word == "sync" || (bundle.SourceGroup(word) && right[0] >= 'A' && right[0] <= 'Z') ||
			(groupCaps.MatchString(right) && (groupShape.MatchString(right) || len(right) <= 3))
		if len(i.Episodes) == 1 && (groupSuffix.MatchString(suffix) || language) && code && (group || language && len(left) > 2 && groupShape.MatchString(left)) {
			switch word {
			case "sp", "cd", "dvd", "xmas", "ova", "oad", "ost", "pv", "op", "ed", "pilot", "sample", "song", "extra", "bonus", "trailer", "movie", "film", "commentary", "special", "promo", "music", "all", "disc", "part", "other", "short", "clip", "recap", "interview", "specials":
				return true
			}
			continue
		}
		return true
	}
	return false
}

func (i *Info) captionSpan(tail string) []int {
	if echo := episodeEcho.FindStringSubmatchIndex(tail); echo != nil &&
		atoi(tail[echo[2]:echo[3]]) == i.Episodes[0] && echoTags.MatchString(tail[echo[1]:]) {
		return echo[:2]
	}
	if m := bundle.Caption(tail); m != nil {
		return m
	}
	if m := bundle.Prose(tail); m != nil {
		return m
	}
	return bundle.ContextSpan(tail)
}

// A bare run in an unfamiliar format can look like a date, title
// or version. Even a confident hint only allows displaying its numbers.
func (i *Info) looseRun(raw, flat string, anime bool) []int {
	bounds := looseAnimeRun.FindStringSubmatchIndex(flat)
	if bounds == nil || dateRun.MatchString(flat) {
		return nil
	}
	if !anime {
		switch bundle.Predict(raw) {
		case "p", "x":
			i.ScopeIssue = ambiguous
		default:
			return nil
		}
	}
	// Preserve a trailing '+' so another member cannot be dropped.
	bounds[1] = bounds[5]
	return bounds
}

func looseBundle(raw, flat string, word []int) string {
	marker := strings.ToLower(flat[word[0]:word[1]])
	suffix := flat[word[1]:]
	if filmSet.MatchString(flat) || countedFilms.MatchString(flat) {
		return collection
	}
	// A movie can be titled "The Collection", and COMPLETE BLURAY
	// describes a disc format. Neither alone implies other films.
	if word[0] == 0 || strings.EqualFold(strings.TrimSpace(flat[:word[0]]), "the") {
		return ""
	}
	if strings.HasSuffix(marker, "complete") {
		if !tagAfterComplete.MatchString(suffix) || discImage.MatchString(suffix) {
			if packWord.MatchString(suffix) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(suffix)), "edition") {
				return unbounded
			}
			return ""
		}
		marker = "complete"
	}
	switch marker {
	case "ovas", "ova", "oad", "oads", "specials", "extras":
		return mixed
	case "batch", "complete":
		if supplements.MatchString(suffix) {
			return mixed
		}
	}
	switch bundle.Predict(raw) {
	case "x":
		return mixed
	case "m":
		return collection
	case "u", "c", "p":
		return unbounded
	}
	switch marker {
	case "complete", "completo", "completa", "complet", "integrale", "intégrale",
		"compilation", "omnibus", "both shows", "batch", "pack", "boxset", "box set", "collection", "collections", "全集":
		return unbounded
	}
	return ""
}

// SingleMovie excludes collections and episodic releases even when the
// indexer supplied the requested movie's ID for the entire bundle.
func (i Info) SingleMovie() bool {
	return i.ScopeIssue == "" && !i.IsPack() && len(i.Seasons)+len(i.Episodes)+len(i.Absolute) == 0
}
