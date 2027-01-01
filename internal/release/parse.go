// Package release parses indexer release titles and decides how good a
// release is for a given request.
//
// One local reader resolves title language and explicit numeric sets.
package release

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/noxaur/roarr/internal/release/lexer"
)

// Info is everything roarr understands about a release title.
type Info struct {
	Unseasoned   bool   `json:"unseasoned,omitempty"`  // E05 can restart at each season
	WholeSeries  bool   `json:"wholeSeries,omitempty"` // corroborate an explicit season list against the entire series
	EpisodeCount int    `json:"episodeCount,omitempty"`
	SeasonCount  int    `json:"seasonCount,omitempty"`
	ScopeIssue   string `json:"-"`                // unsafe for automatic selection
	Bundle       string `json:"bundle,omitempty"` // mixed, collection or unbounded
	Title        string `json:"title"`            // show / movie name portion, cleaned
	Year         int    `json:"year,omitempty"`
	Seasons      []int  `json:"seasons,omitempty"`
	Episodes     []int  `json:"episodes,omitempty"` // within Seasons[0]
	Absolute     []int  `json:"absolute,omitempty"` // anime absolute numbering
	FullSeason   bool   `json:"fullSeason,omitempty"`
	Complete     bool   `json:"complete,omitempty"` // "complete series" without explicit seasons
	Special      bool   `json:"special,omitempty"`
	seasonDash   bool   // "S02 - 06" can also mean season-local E06

	other, except  seasonSet
	exceptAbsolute []int

	Resolution int    `json:"resolution,omitempty"` // 2160, 1080, 720, 576, 480
	Source     Source `json:"source,omitempty"`
	Codec      string `json:"codec,omitempty"` // x265, x264, av1, xvid
	HDR        string `json:"hdr,omitempty"`   // DV, HDR10+, HDR
	Audio      string `json:"audio,omitempty"` // Atmos, TrueHD, DTS-HD MA, DTS, DDP, DD, AAC, FLAC, Opus
	Channels   string `json:"channels,omitempty"`
	BitDepth10 bool   `json:"tenBit,omitempty"`
	Service    string `json:"service,omitempty"` // AMZN, NF, ATVP ...
	Group      string `json:"group,omitempty"`

	Languages  []string `json:"languages,omitempty"` // explicitly tagged audio languages
	Multi      bool     `json:"multi,omitempty"`     // MULTi / dual audio
	DualAudio  bool     `json:"dualAudio,omitempty"`
	Subtitles  []string `json:"subtitles,omitempty"` // explicitly tagged subtitle languages ("Multi" for multi-sub)
	Subbed     bool     `json:"subbed,omitempty"`
	HardSubbed bool     `json:"hardSubbed,omitempty"`

	Proper   bool `json:"proper,omitempty"`
	Repack   bool `json:"repack,omitempty"`
	Remux    bool `json:"remux,omitempty"`
	Extended bool `json:"extended,omitempty"`
	Sample   bool `json:"sample,omitempty"`
	ThreeD   bool `json:"threeD,omitempty"`
}

// Source is the capture source of a release, ordered roughly by quality.
type Source string

const (
	SourceUnknown Source = ""
	SourceCam     Source = "CAM"
	SourceTS      Source = "TS"
	SourceScreen  Source = "SCR"
	SourceDVD     Source = "DVD"
	SourceHDTV    Source = "HDTV"
	SourceWEBRip  Source = "WEBRip"
	SourceWEB     Source = "WEB"
	SourceWEBDL   Source = "WEB-DL"
	SourceBluRay  Source = "BluRay"
	SourceRemux   Source = "Remux"
)

// IsPack reports whether the release covers more than one episode.
func (i *Info) IsPack() bool {
	return i.Bundle != "" || i.FullSeason || i.Complete || len(i.Seasons) > 1 || len(i.Episodes) > 1 || len(i.Absolute) > 1 ||
		i.except != nil && i.Episodes == nil
}

var (
	// A set can bind different episode lists to different seasons.
	// Choose the grammar before interpreting any numbers.
	structuredSet       = regexp.MustCompile(`(?i)\bseasons +\d+ *(?:[+,&-]|and\b|to\b)|\bspecial +\d+|\b(?:s(?:easons? *)?\d+(?: *e\d+)*|\d+x\d{2,3})\b *(?:[)\]]? *[+&,]? *[\[(]? *s\d|[\[(] *(?:part|episodes?|e?\d+)|part |[-~] *e?\d+e\d|e\d|[+&,] *e\d)`)
	episodeDash         = regexp.MustCompile(`(?i)\b(?:s\d+e\d+|\d+x\d{2,3}) +- +\d{1,3} *(?:$|\d{3,4}p\b|web\b|hdtv\b)`)
	unmarkedEndpoint    = regexp.MustCompile(`(?:^|\D)\d{1,4} *$`)
	explicitPlus        = regexp.MustCompile(`(?i)\+ *[\[(]? *s(?:easons? *)?\d+`)
	channelsAfterNumber = regexp.MustCompile(`(?i)(?:e|\d+x)\d+\.[1-9]\.[01]\b`)
	brokenAccents       = strings.NewReplacer("Âª", "ª", "Âº", "º", "Ã³", "ó", "Ã©", "é", "Ã­", "í")
	coordinateEcho      = regexp.MustCompile(`(?i)\b(?:s(\d{1,2})e(\d{1,3})|(\d{1,2})x(\d{1,3}))([ ._-]+episode[ ._]+#?(\d{1,2})\.(\d{1,3}))\b`)
	clockSubtitle       = regexp.MustCompile(`(?i) +- *\d{1,2}[.: ]?\d{2} *[ap]\.? *m\.? *(?:-|to) *\d{1,2}[.: ]?\d{2} *[ap]\.? *m\b`)
	// Separators are normalised to spaces before matching.
	sepRe = regexp.MustCompile(`[._]+`)

	completeRe = regexp.MustCompile(`(?i)\b((?:the\s+)?complete(?:\s+series)?|integrale|all\s+seasons)\b`)

	// Anime: "[Group] Title - 05 (1080p)", "Title - 05v2", "Title - 01-28", "Title 01~12"
	animeTildeRe = regexp.MustCompile(`\b(\d{1,4})\s*~\s*(\d{1,4})\b`)
	animeBareRe  = regexp.MustCompile(`\s(\d{2,4})(?:v\d)?(?:\s*[\[(]|$)`)
	animeEpRe    = regexp.MustCompile(`(?i)(?:\s-\s|\s#|\sE|\sEp\s?)(\d{1,4})(?:v\d)?(?:\s*[-~]\s*(\d{1,4})(?:v\d)?)?(?:\s|$|\[|\()`)
	animeBatchRe = regexp.MustCompile(`[\[(](\d{1,4})\s*[-~]\s*(\d{1,4})[\])]`)
	leadingGroup = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*`)
	hashSuffix   = regexp.MustCompile(`\[[0-9A-Fa-f]{8}\]`)

	resRe        = regexp.MustCompile(`(?i)\b(2160p|4k|uhd|1080[pi]|720p|576[pi]|480[pi]|3840x2160|1920x1080|1280x720)\b`)
	trailingGrp  = regexp.MustCompile(`-\s?([A-Za-z0-9][A-Za-z0-9&@$!]{1,24})(?:\s*\[[^\]]*\])*\s*(?:\.(?:mkv|mp4|avi))?$`)
	bracketGroup = regexp.MustCompile(`\[([A-Za-z0-9.&\- ]{2,24})\]\s*$`)
	sizeHints    = regexp.MustCompile(`(?i)\b(\d{1,3}\.)?\d+\s?(?:GB|MB|GiB|MiB)\b`)
	numberPrefix = regexp.MustCompile(`(?i)(?:\b(?:seasons?|episodes?|eps?|e)[. ]+|\d[-~+&]|(?:^|\D)[1-9]\.)$`)
)

type flagRule struct {
	re  *regexp.Regexp
	set func(*Info)
}

// flagRules run on the title after sepRe, so a tag written "WEB.DL" reads
// "WEB DL" here: tags made of two words allow a space as well as a hyphen.
var flagRules = []flagRule{
	{regexp.MustCompile(`(?i)\b(?:bd)?remux\b`), func(i *Info) { i.Remux = true }},
	{regexp.MustCompile(`(?i)\b(blu[ -]?ray|b[dr][ -]?rip|bd(?:25|50)?|uhd\s?bd)\b`), func(i *Info) { setSource(i, SourceBluRay) }},
	{regexp.MustCompile(`(?i)\bweb[ -]?dl\b`), func(i *Info) { setSource(i, SourceWEBDL) }},
	{regexp.MustCompile(`(?i)\bweb[ -]?rip\b`), func(i *Info) { setSource(i, SourceWEBRip) }},
	{regexp.MustCompile(`(?i)\bweb\b`), func(i *Info) { setSource(i, SourceWEB) }},
	{regexp.MustCompile(`(?i)\b(hdtv|pdtv|sdtv|dsr|tvrip|hdtvrip)\b`), func(i *Info) { setSource(i, SourceHDTV) }},
	{regexp.MustCompile(`(?i)\b(dvd[ -]?rip|dvdr|dvd5|dvd9|dvd)\b`), func(i *Info) { setSource(i, SourceDVD) }},
	{regexp.MustCompile(`(?i)\b(hdcam|cam[ -]?rip|cam)\b`), func(i *Info) { setSource(i, SourceCam) }},
	{regexp.MustCompile(`(?i)\b(telesync|hdts|ts[ -]?rip|pdvd|ts)\b`), func(i *Info) { setSource(i, SourceTS) }},
	{regexp.MustCompile(`(?i)\b(dvdscr|screener|scr)\b`), func(i *Info) { setSource(i, SourceScreen) }},

	{regexp.MustCompile(`(?i)\b(x ?265|h ?265|hevc)\b`), func(i *Info) { setCodec(i, "x265") }},
	{regexp.MustCompile(`(?i)\b(x ?264|h ?264|avc)\b`), func(i *Info) { setCodec(i, "x264") }},
	{regexp.MustCompile(`(?i)\bav1\b`), func(i *Info) { setCodec(i, "av1") }},
	{regexp.MustCompile(`(?i)\b(xvid|divx)\b`), func(i *Info) { setCodec(i, "xvid") }},

	{regexp.MustCompile(`(?i)\b(dv|dovi|dolby\s?vision)\b`), func(i *Info) { i.HDR = "DV" }},
	{regexp.MustCompile(`(?i)\bhdr10(?:\+|plus\b)`), func(i *Info) { setHDR(i, "HDR10+") }},
	{regexp.MustCompile(`(?i)\bhdr(10)?\b`), func(i *Info) { setHDR(i, "HDR") }},
	{regexp.MustCompile(`(?i)\b10-?bit\b|\bhi10p?\b`), func(i *Info) { i.BitDepth10 = true }},

	{regexp.MustCompile(`(?i)\batmos\b`), func(i *Info) { setAudio(i, "Atmos") }},
	{regexp.MustCompile(`(?i)\btrue[ -]?hd\b`), func(i *Info) { setAudio(i, "TrueHD") }},
	{regexp.MustCompile(`(?i)\bdts[ -]?(hd|x)([ -]?ma)?\b`), func(i *Info) { setAudio(i, "DTS-HD MA") }},
	{regexp.MustCompile(`(?i)\bdts\b`), func(i *Info) { setAudio(i, "DTS") }},
	{regexp.MustCompile(`(?i)\b(ddp|dd\+|e[ -]?ac[ -]?3)`), func(i *Info) { setAudio(i, "DDP") }},
	{regexp.MustCompile(`(?i)\b(dd|ac[ -]?3|dolby\s?digital)(?:\d [01])?\b`), func(i *Info) { setAudio(i, "DD") }},
	{regexp.MustCompile(`(?i)\bflac\b`), func(i *Info) { setAudio(i, "FLAC") }},
	{regexp.MustCompile(`(?i)\bopus\b`), func(i *Info) { setAudio(i, "Opus") }},
	{regexp.MustCompile(`(?i)\baac(?:\d [01])?\b`), func(i *Info) { setAudio(i, "AAC") }},

	{regexp.MustCompile(`(?i)\bproper\b`), func(i *Info) { i.Proper = true }},
	{regexp.MustCompile(`(?i)\b(repack|rerip)\d?\b`), func(i *Info) { i.Repack = true }},
	{regexp.MustCompile(`(?i)\b(extended|uncut|directors?\s?cut)\b`), func(i *Info) { i.Extended = true }},
	{regexp.MustCompile(`(?i)\bsample\b`), func(i *Info) { i.Sample = true }},
	{regexp.MustCompile(`(?i)\b(3d|hsbs|h-sbs|half-ou)\b`), func(i *Info) { i.ThreeD = true }},
	{regexp.MustCompile(`(?i)\b(multi(?:[\s-]?audio)?|multi-?lang)\b`), func(i *Info) { i.Multi = true }},
	{regexp.MustCompile(`(?i)\bdual[\s-]?(audio|lang(uage)?)?\b|\b(eng|en)[\s+&-](jap?|jpn|ja)\b|\b(jap?|jpn|ja)[\s+&-](eng|en)\b`), func(i *Info) { i.DualAudio, i.Multi = true, true }},
	{regexp.MustCompile(`(?i)\b(hc|hardsub(bed|s)?|korsub)\b`), func(i *Info) { i.HardSubbed = true }},
	{regexp.MustCompile(`(?i)\b(subbed|multi-?subs?|eng-?subs?|softsubs?|subs?)\b`), func(i *Info) { i.Subbed = true }},
}

var services = map[string]string{
	"amzn": "AMZN", "amazon": "AMZN", "nf": "NF", "netflix": "NF", "atvp": "ATVP", "dsnp": "DSNP", "dsny": "DSNP",
	"hmax": "MAX", "max": "MAX", "hulu": "HULU", "pcok": "PCOK", "pmtp": "PMTP", "cr": "CR", "crunchyroll": "CR",
	"stan": "STAN", "sho": "SHO", "hbo": "HBO", "red": "RED", "cc": "CC", "bcore": "BCORE", "mubi": "MUBI", "ip": "iP",
}

var languageTokens = map[string]string{
	"english": "English", "eng": "English",
	"french": "French", "vff": "French", "vfq": "French", "truefrench": "French",
	"german": "German", "ger": "German", "deutsch": "German",
	"spanish": "Spanish", "esp": "Spanish", "castellano": "Spanish", "latino": "Spanish",
	"italian": "Italian", "ita": "Italian",
	"russian": "Russian", "rus": "Russian",
	"portuguese": "Portuguese", "por": "Portuguese", "dublado": "Portuguese",
	"polish": "Polish", "pl": "Polish", "pldub": "Polish",
	"dutch": "Dutch", "nl": "Dutch", "flemish": "Dutch",
	"swedish": "Swedish", "swe": "Swedish", "danish": "Danish", "norwegian": "Norwegian", "nor": "Norwegian", "finnish": "Finnish",
	"hindi": "Hindi", "tamil": "Tamil", "telugu": "Telugu", "korean": "Korean", "kor": "Korean",
	"chinese": "Chinese", "chs": "Chinese", "cht": "Chinese", "mandarin": "Chinese",
	"japanese": "Japanese", "jpn": "Japanese", "turkish": "Turkish", "tur": "Turkish", "hungarian": "Hungarian", "hun": "Hungarian",
	"czech": "Czech", "cz": "Czech", "greek": "Greek", "arabic": "Arabic", "hebrew": "Hebrew", "ukrainian": "Ukrainian", "ukr": "Ukrainian",
}

var sourceRank = map[Source]int{SourceCam: 1, SourceTS: 2, SourceScreen: 3, SourceDVD: 4, SourceHDTV: 5, SourceWEBRip: 6, SourceWEB: 7, SourceWEBDL: 7, SourceBluRay: 8, SourceRemux: 9}

// SourceRank orders sources from worst to best; an unknown source is 0. WEB
// and WEB-DL rank the same: a scene "WEB" release is an untouched stream.
// The importer stores the numbers in library.json, so do not renumber them.
func SourceRank(s Source) int { return sourceRank[s] }

// Source rules run in priority order. A remux overrides them after parsing.
func setSource(i *Info, s Source) {
	if i.Source == SourceUnknown {
		i.Source = s
	}
}

func setCodec(i *Info, c string) {
	if i.Codec == "" {
		i.Codec = c
	}
}

func setHDR(i *Info, h string) {
	if i.HDR == "" {
		i.HDR = h
	}
}

func setAudio(i *Info, a string) {
	if i.Audio == "" {
		i.Audio = a
	}
}

var (
	channelsRe = regexp.MustCompile(`(?:^|[^0-9])([1-9])\.([01])(?:[^0-9]|$)`)
	multiAnyRe = regexp.MustCompile(`(?i)\bmulti`)
	multiSubRe = regexp.MustCompile(`(?i)\bmulti(?:ple)?[\s-]?sub`)

	subSuffix = regexp.MustCompile(`(?i)^([a-z]+)(?:subs?|subtitles?|subbed)$`)
	subPrefix = regexp.MustCompile(`(?i)^subs?([a-z]+)$`)
)

var subLangNames = map[string]string{
	"eng": "English", "en": "English", "english": "English", "nl": "Dutch", "dutch": "Dutch",
	"swe": "Swedish", "swedish": "Swedish", "dk": "Danish", "dan": "Danish", "danish": "Danish",
	"nor": "Norwegian", "norwegian": "Norwegian", "fin": "Finnish", "finnish": "Finnish",
	"ger": "German", "german": "German", "ita": "Italian", "italian": "Italian",
	"spa": "Spanish", "spanish": "Spanish", "esp": "Spanish", "por": "Portuguese", "pt": "Portuguese", "ptbr": "Portuguese", "portuguese": "Portuguese",
	"fr": "French", "fre": "French", "french": "French", "kor": "Korean", "korean": "Korean",
	"chs": "Chinese", "cht": "Chinese", "chi": "Chinese", "chinese": "Chinese", "jp": "Japanese", "jpn": "Japanese", "japanese": "Japanese",
	"ara": "Arabic", "arabic": "Arabic", "heb": "Hebrew", "hebrew": "Hebrew", "pl": "Polish", "pol": "Polish", "polish": "Polish",
	"rus": "Russian", "russian": "Russian", "tur": "Turkish", "turkish": "Turkish", "multi": "Multi", "multiple": "Multi",
}

// Parse extracts structured information from a release title.
func Parse(raw string) Info {
	return ParseInSeason(raw, -1)
}

// ParseInSeason lets a folder or pack supply the season in "E01+E03.mkv".
// A negative season means there is no such context.
func ParseInSeason(raw string, season int) Info {
	var info Info
	s := lexer.Normalize(strings.TrimSpace(raw))
	if strings.ContainsAny(s, "ÂÃ") {
		s = brokenAccents.Replace(s)
	}
	for _, ext := range []string{".mkv", ".mp4", ".avi", ".torrent", ".nzb"} {
		if len(s) > len(ext) && strings.EqualFold(s[len(s)-len(ext):], ext) {
			s = s[:len(s)-len(ext)]
		}
	}

	// Leading [Group] is the anime convention.
	animeStyle := false
	if m := leadingGroup.FindStringSubmatch(s); m != nil {
		info.Group = strings.TrimSpace(m[1])
		if scopeStart.MatchString(info.Group) {
			info.ScopeIssue = ambiguous
		}
		s = s[len(m[0]):]
		animeStyle = true
	}
	s = hashSuffix.ReplaceAllString(s, " ")

	// Group from a trailing -GROUP before separators are flattened.
	if info.Group == "" {
		if m := trailingGrp.FindStringSubmatch(s); m != nil && !looksLikeTag(m[1]) {
			info.Group = m[1]
		} else if m := bracketGroup.FindStringSubmatch(s); m != nil && !looksLikeTag(m[1]) {
			info.Group = strings.TrimSpace(m[1])
		}
	}

	// Compare both printed coordinates before flattening the decimal
	// separator. A real fractional episode elsewhere remains a veto.
	if strings.Contains(strings.ToLower(s), "episode") {
		if x := coordinateEcho.FindStringSubmatchIndex(s); x != nil {
			k := 2
			if x[k] < 0 {
				k = 6
			}
			rest := sepRe.ReplaceAllString(s[x[1]:], " ")
			if atoi(s[x[k]:x[k+1]]) == atoi(s[x[12]:x[13]]) && atoi(s[x[k+2]:x[k+3]]) == atoi(s[x[14]:x[15]]) &&
				echoTags.MatchString(rest) && !secondClaim.MatchString(rest) && !info.joinedTitle(rest) {
				s = s[:x[10]] + " " + s[x[1]:]
			}
		}
	}
	s = strings.ReplaceAll(s, "_", " ")
	// A dot can separate tokens (Season.2.3GB) or belong to a size (3.1GB).
	sizes := sizeHints.FindAllStringSubmatchIndex(s, -1)
	for i := len(sizes) - 1; i >= 0; i-- {
		m := sizes[i]
		start := m[0]
		if m[2] >= 0 && numberPrefix.MatchString(s[:start]) {
			start = m[3]
		}
		s = s[:start] + " " + s[m[1]:]
	}
	if m := channelsRe.FindStringSubmatchIndex(s); m != nil {
		info.Channels = s[m[2]:m[5]]
		// A channel pair after a dash is not an episode range.
		if strings.HasSuffix(strings.TrimSpace(s[:m[2]]), "-") {
			s = s[:m[2]] + " " + s[m[5]:]
		}
	}

	flat := sepRe.ReplaceAllString(s, " ")

	candidates := flagCandidates(flat)
	for n, r := range flagRules {
		if candidates&(1<<n) != 0 && r.re.MatchString(flat) {
			r.set(&info)
		}
	}
	if info.Remux {
		info.Source = SourceRemux
	}
	if info.Multi && !info.DualAudio && len(multiAnyRe.FindAllStringIndex(flat, -1)) == len(multiSubRe.FindAllStringIndex(flat, -1)) {
		info.Multi = false // "Multi-Subs" is about subtitles, not audio
	}

	if season >= 0 && !animeStyle {
		if loc := episodeOnlyTag.FindStringIndex(flat); loc != nil && !firstTag.MatchString(flat) && !exceptTag.MatchString(flat[:loc[0]]) {
			flat = flat[:loc[0]] + "S" + strconv.Itoa(season) + flat[loc[0]:]
		}
	}
	positive := flat
	exception := exceptTag.FindStringIndex(flat)
	if exception != nil {
		before := flat[:exception[0]]
		if firstTag.MatchString(before) || completeRe.MatchString(before) ||
			animeBatchRe.MatchString(before) || animeEpRe.MatchString(before) || animeStyle && animeTildeRe.MatchString(before) {
			positive = before
		} else {
			exception = nil
		}
	}
	seasonText := positive
	var animeEp []int
	if animeStyle {
		animeEp = animeEpRe.FindStringSubmatchIndex(positive)
		if animeEp != nil && strings.HasPrefix(positive[animeEp[0]:], " - ") && firstTag.MatchString(positive[:animeEp[0]]) {
			seasonText = positive[:animeEp[0]]
		}
	}
	titleEnd, seasonEnd := len(positive), 0
	if exception != nil || animeStyle && firstTag.MatchString(seasonText) || structuredSet.MatchString(seasonText) || episodeDash.MatchString(seasonText) {
		if countSingular.MatchString(seasonText) {
			info.Bundle = unbounded
		} else {
			titleEnd, seasonEnd = info.parseSeasons(seasonText, animeStyle)
		}
	} else {
		if start, end := info.parseScope(seasonText, raw, animeStyle); start >= 0 {
			titleEnd, seasonEnd = start, end
		}
	}
	info.FullSeason = len(info.Seasons) > 0 && info.Episodes == nil && len(info.other) == 0 && exception == nil
	cut := func(idx int) { titleEnd = min(titleEnd, idx) }
	scopeStartAt, scopeEnd := -1, -1
	if seasonEnd > 0 {
		scopeStartAt, scopeEnd = titleEnd, seasonEnd
	}

	if seasonEnd == 0 || animeStyle {
		// Anime absolute numbering.
		loc := animeBatchRe.FindStringSubmatchIndex(positive)
		if loc == nil && animeStyle && len(info.Episodes) == 0 {
			loc = animeTildeRe.FindStringSubmatchIndex(positive)
			if loc != nil && loc[0] < seasonEnd {
				loc = nil
			}
		}
		if loc == nil && (len(info.Episodes) == 0 || animeEp != nil && animeEp[0] < titleEnd) {
			if !animeStyle {
				animeEp = animeEpRe.FindStringSubmatchIndex(positive)
			}
			loc = animeEp
			if loc == nil && animeStyle && seasonEnd == 0 {
				loc = animeBareRe.FindStringSubmatchIndex(positive)
			}
		}
		if loc != nil {
			// A dash after another number may end a range. A standalone
			// release count or a film collection cannot identify an episode.
			prefix := positive[:loc[0]]
			if !animeStyle && (unmarkedEndpoint.MatchString(prefix) || nonEpisodeRange.MatchString(prefix) || packWord.MatchString(prefix) || looseEpisode.MatchString(prefix)) {
				info.ScopeIssue = ambiguous
			}
			a := atoi(flat[loc[2]:loc[3]])
			b := a
			if len(loc) > 4 && loc[4] >= 0 {
				b = atoi(flat[loc[4]:loc[5]])
			}
			// "[Grp] Show - 720 [1080p]" has a separate resolution tag.
			numbered := animeStyle && a == b && strings.HasPrefix(flat[loc[0]:], " - ") && resRe.MatchString(flat[loc[3]:])
			if b >= a && b-a < 2000 && !isYear(a) && !isYear(b) && (numbered || !isResolution(a) && !isResolution(b)) {
				if count := countClaim.FindStringIndex(positive[loc[2]:]); count != nil && count[0] == 0 || discCount.MatchString(positive[loc[2]:]) || calendarDate.MatchString(positive[loc[2]:]) ||
					!animeStyle && b > a && a > 1 && b <= 12 && !strings.Contains(strings.ToLower(positive), "batch") {
					info.ScopeIssue = ambiguous
				}
				if !animeStyle && looseEpisode.MatchString(positive[loc[0]:loc[1]]) {
					info.Unseasoned = true
				}
				info.Absolute = rangeInts(a, b)
				info.seasonDash = len(info.Seasons) == 1 && strings.HasPrefix(flat[loc[0]:], " - ")
				cut(loc[0])
				scopeStartAt, scopeEnd = titleEnd, max(scopeEnd, loc[1])
			}
		}
		if len(info.Absolute) > 0 {
			info.FullSeason = false
		}
	}

	if seasonEnd == 0 && len(info.Absolute) == 0 && !animeStyle {
		if m := unseasonedRun.FindStringSubmatchIndex(positive); m != nil {
			a, b := atoi(positive[m[2]:m[3]]), atoi(positive[m[4]:m[5]])
			if b > a && b-a <= 2000 && !isYear(a) && !isYear(b) && !isResolution(b) {
				info.Absolute = rangeInts(a, b)
				info.Unseasoned = true
				scopeStartAt, scopeEnd = m[0], m[1]
				cut(m[0])
			}
			info.ScopeIssue = ambiguous
		} else if m := looseEpisode.FindStringSubmatchIndex(positive); m != nil {
			n := atoi(positive[m[2]:m[3]])
			if !isYear(n) && !isResolution(n) {
				info.Absolute = []int{n}
				info.Unseasoned = true
				scopeStartAt, scopeEnd = m[0], m[1]
				cut(m[0])
			}
		}
	}
	if len(info.Seasons) > 1 && (info.Episodes != nil || len(info.other) > 0) && !explicitPlus.MatchString(positive) {
		// Different numbering systems can be printed side by side.
		// Preserve the sets for inspection. Only an explicit sum joins them.
		info.ScopeIssue = ambiguous
	}
	if len(info.Seasons) == 1 && info.Seasons[0] == 0 {
		info.Special = true
	}

	if len(info.Episodes)+len(info.Absolute) > 0 && strings.Contains(s, ".") && fractional.MatchString(s) &&
		!channelsAfterNumber.MatchString(s) && fractional.MatchString(clockSubtitle.ReplaceAllString(s, "")) {
		info.ScopeIssue = "fractional episode number"
	}
	year, at := lastYear(flat[:titleEnd])
	cut(info.readBundle(raw, positive, scopeStartAt, scopeEnd))
	if len(info.Episodes) == 0 && len(info.Absolute) == 0 {
		if loc := completeRe.FindStringIndex(flat[:titleEnd]); loc != nil && !forTitle.MatchString(flat[:loc[0]]) {
			// "Complete Series" is a tag even before a year. "A Complete Unknown" is a title.
			if year == 0 || at < loc[0] || strings.HasSuffix(strings.ToLower(flat[loc[0]:loc[1]]), "series") {
				info.Complete = seasonEnd == 0 && info.Bundle == "" && wholeSeries.MatchString(positive)
				cut(loc[0])
			}
		}
	}
	if exception != nil && !info.parseExceptions(flat[exception[1]:]) {
		info.Seasons, info.Episodes, info.Absolute = nil, nil, nil
		info.Complete, info.FullSeason = false, false
	}
	if year != 0 {
		info.Year = year
		cut(at)
	}
	if loc := resRe.FindStringIndex(flat); loc != nil {
		info.Resolution = resolution(flat[loc[0]:loc[1]])
		cut(loc[0])
	}
	info.Title = cleanTitle(flat[:titleEnd])

	// Keep title words such as "French" out of the audio tags.
	parseTags(&info, flat, titleEnd)
	return info
}

func parseTags(info *Info, tags string, titleEnd int) {
	// A compound group such as ITA&Co is not a language pair.
	if a, b, ok := strings.Cut(info.Group, "&"); ok && (subLangNames[strings.ToLower(a)] == "" || subLangNames[strings.ToLower(b)] == "") {
		tags = strings.TrimSuffix(tags, info.Group)
	}
	tokens := strings.FieldsFunc(tags, func(r rune) bool { return strings.ContainsRune(" -[]()+&,", r) })
	token := func(i int) string {
		if i < 0 || i >= len(tokens) {
			return ""
		}
		return strings.ToLower(tokens[i])
	}
	subMarker := func(t string) bool {
		switch t {
		case "sub", "subs", "subtitle", "subtitles", "subbed":
			return true
		}
		return false
	}
	subRun := false
	end := 0
	for i, raw := range tokens {
		end += strings.Index(tags[end:], raw) + len(raw)
		t := token(i)
		if sv := services[t]; sv != "" && info.Service == "" && isUpper(raw) {
			info.Service = sv
		}
		lang := subLangNames[t]
		inRun := subRun && lang != ""
		subRun = false
		var sub string
		switch {
		case t == "vost" || t == "vostfr":
			sub = "French"
		case t == "vosta":
			sub = "English"
		case subMarker(t):
			subRun = t != "subbed"
			continue
		case inRun:
			sub = lang
			subRun = true
		case lang != "" && subMarker(token(i+1)) && (lang == "Multi" || subLangNames[token(i+2)] == ""):
			// ENG SUB means English subtitles. In ENG SUB ITA, ENG is audio.
			sub = lang
		case strings.Contains(t, "sub"):
			if m := subPrefix.FindStringSubmatch(t); m != nil {
				sub = subLangNames[m[1]]
			}
			if m := subSuffix.FindStringSubmatch(t); m != nil {
				sub = subLangNames[m[1]]
			}
		default:
			if end <= titleEnd {
				continue
			}
			// An explicit capture tag after the title outweighs a WEB label.
			switch t {
			case "hdcam", "camrip":
				info.Source = SourceCam
			case "hdts", "telesync", "tsrip":
				info.Source = SourceTS
			}
			audio := languageTokens[t]
			// An isolated FR can be a group. ENG&FR and FR+ENG name both tracks.
			if audio == "" && lang != "" && lang != "Multi" && (languageTokens[token(i-1)] != "" || languageTokens[token(i+1)] != "") {
				audio = lang
			}
			if audio == "German" && token(i+1) == "dl" {
				info.DualAudio, info.Multi = true, true
			}
			// A short lower-case group suffix (-jpn) is not a track label.
			if len(raw) == 3 && raw == info.Group && !isUpper(raw) && subLangNames[token(i-1)] == "" {
				continue
			}
			if audio != "" && (isUpper(raw) || len(raw) >= 3) && !slices.Contains(info.Languages, audio) {
				info.Languages = append(info.Languages, audio)
			}
		}
		if sub != "" && !slices.Contains(info.Subtitles, sub) {
			info.Subtitles = append(info.Subtitles, sub)
			info.Subbed = true
		}
	}
}

// lastYear finds the final standalone 19xx/20xx token that is not the first
// word, returning it and its byte offset.
func lastYear(s string) (int, int) {
	year, at := 0, -1
	start := -1
	for i := 0; i <= len(s); i++ {
		boundary := i == len(s) || s[i] == ' ' || s[i] == '(' || s[i] == ')' || s[i] == '[' || s[i] == ']'
		if !boundary {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 && i-start == 4 && start > 0 && strings.TrimSpace(s[:start]) != "" {
			if n := atoi(s[start:i]); isYear(n) && strings.Trim(s[:start], " ([") != "" {
				year, at = n, start
				for at > 0 && (s[at-1] == ' ' || s[at-1] == '(' || s[at-1] == '[') {
					at--
				}
			}
		}
		start = -1
	}
	return year, at
}

func cleanTitle(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, " -[](){}")
	return strings.Join(strings.Fields(s), " ")
}

func looksLikeTag(s string) bool {
	l := strings.ToLower(s)
	switch l {
	case "dl", "rip", "web", "hd", "ma", "x", "audio", "sub", "subs", "hdr", "dv", "atmos", "mkv", "mp4", "bit", "10bit", "8bit", "uhd", "remux":
		return true
	}
	if resRe.MatchString(s) {
		return true
	}
	if _, err := strconv.Atoi(s); err == nil {
		return true
	}
	return false
}

func rangeInts(a, b int) []int {
	if b < a || b-a > 2000 {
		return []int{a}
	}
	out := make([]int, 0, b-a+1)
	for i := a; i <= b; i++ {
		out = append(out, i)
	}
	return out
}

func resolution(m string) int {
	l := strings.ToLower(m)
	switch {
	case strings.HasPrefix(l, "2160"), l == "4k", l == "uhd", l == "3840x2160":
		return 2160
	case strings.HasPrefix(l, "1080"), l == "1920x1080":
		return 1080
	case strings.HasPrefix(l, "720"), l == "1280x720":
		return 720
	case strings.HasPrefix(l, "576"):
		return 576
	case strings.HasPrefix(l, "480"):
		return 480
	}
	return 0
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func isYear(n int) bool       { return n >= 1920 && n <= 2099 }
func isResolution(n int) bool { return n == 480 || n == 576 || n == 720 || n == 1080 || n == 2160 }

func isUpper(s string) bool {
	return s == strings.ToUpper(s)
}

func containsAny(xs, ys []string) bool {
	for _, y := range ys {
		if slices.Contains(xs, y) {
			return true
		}
	}
	return false
}

// Normalize folds case and common accents, expands "&" and removes a leading "the".
func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := true
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			space = false
		case r == '&':
			if !space {
				b.WriteByte(' ')
			}
			b.WriteString("and ")
			space = true
		case r == '\'' || r == '’':
			// drop apostrophes: "Frieren's" -> "frierens"
		case r > 127:
			b.WriteRune(foldRune(r))
			space = false
		default:
			if !space {
				b.WriteByte(' ')
				space = true
			}
		}
	}
	out := strings.TrimSpace(b.String())
	out = strings.TrimPrefix(out, "the ")
	return out
}

func foldRune(r rune) rune {
	switch r {
	case 'à', 'á', 'â', 'ã', 'ä', 'å':
		return 'a'
	case 'è', 'é', 'ê', 'ë':
		return 'e'
	case 'ì', 'í', 'î', 'ï':
		return 'i'
	case 'ò', 'ó', 'ô', 'õ', 'ö', 'ø':
		return 'o'
	case 'ù', 'ú', 'û', 'ü':
		return 'u'
	case 'ñ':
		return 'n'
	case 'ç':
		return 'c'
	}
	return r
}
