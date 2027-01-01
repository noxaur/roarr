package release

import (
	"cmp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Episode is the minimum the coverage logic needs to know about an episode.
type Episode struct {
	ID       int  `json:"id"`
	Season   int  `json:"season"`
	Number   int  `json:"number"`
	Absolute int  `json:"absolute,omitempty"`
	HasFile  bool `json:"hasFile"`
}

// Show describes a series for matching purposes.
type Show struct {
	Titles   []string // canonical title first, then aliases
	Year     int
	Anime    bool
	Partial  bool // season or episode counts may be missing
	Episodes []Episode
}

// TitleMatches reports whether a parsed release title names this show (or
// movie). Comparison is on normalised titles, tolerant of a trailing year
// and of "Title Year" vs "Title (Year)".
func TitleMatches(parsed string, titles []string, year int) bool {
	p := Normalize(parsed)
	if p == "" {
		return false
	}
	for _, t := range titles {
		if SameNormalizedTitle(p, Normalize(t), year) {
			return true
		}
	}
	return false
}

// SameNormalizedTitle compares two results of Normalize. Either title
// may include the year, as in "Severance 2022".
func SameNormalizedTitle(a, b string, year int) bool {
	if a == "" || b == "" {
		return false
	}
	if len(a) == len(b) {
		return a == b
	}
	if len(a) < len(b) {
		a, b = b, a
	}
	suffix, ok := strings.CutPrefix(a, b)
	return ok && year > 0 && suffix == " "+strconv.Itoa(year)
}

func intSet(ids []int) map[int]bool {
	set := make(map[int]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

// Covers returns the IDs of the show's episodes that a release contains.
// Specials (season 0) are only covered when the release names them.
func Covers(i Info, s Show) []int {
	var out []int
	if i.UsesAbsolute() {
		out = absoluteIDs(i, s)
	} else {
		for _, e := range s.Episodes {
			if i.Complete {
				if e.Season == 0 {
					continue
				}
			} else {
				if !slices.Contains(i.Seasons, e.Season) {
					continue
				}
				if eps := i.episodesIn(e.Season); eps != nil && !slices.Contains(eps, e.Number) {
					continue
				}
			}
			if !i.excludesEpisode(e.Season, e.Number) {
				out = append(out, e.ID)
			}
		}
	}
	sort.Ints(out)
	return slices.Compact(out)
}

// Selectable returns only complete, unambiguous plans. Covers also
// serves the file matcher, which can use partial evidence during import.
func Selectable(i Info, s Show) []int {
	if i.Sample || i.Bundle != "" || (i.ScopeIssue != "" && !(i.ScopeIssue == needsTitle && TitleMatches(i.Title, s.Titles, s.Year))) ||
		(s.Partial && (i.Complete || i.WholeSeries || i.FullSeason || len(i.Seasons) > 1)) {
		return nil
	}
	ids := Covers(i, s)
	if len(ids) == 0 || i.EpisodeCount > 0 && i.EpisodeCount != len(ids) {
		return nil
	}
	for sn, omitted := range i.except {
		if s.Partial || !slices.ContainsFunc(s.Episodes, func(e Episode) bool { return e.Season == sn }) {
			return nil
		}
		named := i.episodesIn(sn)
		for _, n := range omitted {
			if named != nil && !slices.Contains(named, n) || !slices.ContainsFunc(s.Episodes, func(e Episode) bool { return e.Season == sn && e.Number == n }) {
				return nil
			}
		}
	}
	if i.UsesAbsolute() {
		if s.Partial || len(ids) != len(i.Absolute) || i.Unseasoned && slices.ContainsFunc(s.Episodes, func(e Episode) bool { return e.Season > 1 }) {
			return nil
		}
		return ids
	}
	if i.Complete || i.WholeSeries {
		seasons := make(map[int]bool)
		for _, e := range s.Episodes {
			if e.Season <= 0 {
				continue
			}
			seasons[e.Season] = true
			if i.WholeSeries && !slices.Contains(i.Seasons, e.Season) {
				return nil
			}
		}
		if i.SeasonCount > 0 && len(seasons) != i.SeasonCount {
			return nil
		}
	} else if i.SeasonCount > 0 && len(i.Seasons) != i.SeasonCount {
		return nil
	}
	for _, sn := range i.Seasons {
		eps := i.episodesIn(sn)
		if eps == nil {
			if !slices.ContainsFunc(s.Episodes, func(e Episode) bool { return e.Season == sn }) {
				return nil
			}
			continue
		}
		if len(eps) == 0 {
			return nil
		}
		pending := intSet(eps)
		for _, e := range s.Episodes {
			if e.Season != sn {
				continue
			}
			if missing, named := pending[e.Number]; named {
				if !missing {
					return nil
				}
				pending[e.Number] = false
			}
		}
		for _, missing := range pending {
			if missing {
				return nil
			}
		}
	}
	return ids
}

// Excludes checks a file against a pack's explicit exceptions, even
// when the pack and the file use different numbering systems.
func (i *Info) Excludes(s Show, season, number int) bool {
	if len(i.exceptAbsolute) == 0 {
		return i.excludesEpisode(season, number)
	}
	ids := absoluteIDs(Info{Seasons: i.Seasons, Absolute: i.exceptAbsolute}, s)
	return slices.ContainsFunc(s.Episodes, func(e Episode) bool {
		return e.Season == season && e.Number == number && slices.Contains(ids, e.ID)
	})
}

// UsesAbsolute includes names carrying both a leading absolute number
// and an explicit episode, which must agree before we can place the file.
func (i *Info) UsesAbsolute() bool {
	return len(i.Absolute) > 0 && (len(i.Episodes) == 0 || i.seasonDash)
}

// A supplied absolute number can identify even a special. Deriving a
// missing one is safe only if the regular episodes form one continuous
// sequence from S01E01 and every supplied number agrees with that order.
func absoluteIDs(i Info, s Show) []int {
	want := intSet(i.Absolute)
	explicit := make(map[int]Episode)
	for _, e := range s.Episodes {
		if e.Absolute <= 0 || !want[e.Absolute] {
			continue
		}
		if len(i.Seasons) > 0 && !slices.Contains(i.Seasons, e.Season) {
			continue
		}
		if _, ok := explicit[e.Absolute]; ok {
			delete(want, e.Absolute) // two episodes claim the same number
		} else {
			explicit[e.Absolute] = e
		}
	}
	var regular []Episode
	if !s.Partial && len(explicit) < len(i.Absolute) {
		regular = s.regularSequence()
	}
	var out []int
	for n := range want {
		e, ok := explicit[n]
		if !ok {
			if n <= 0 || n > len(regular) {
				continue
			}
			e = regular[n-1]
		}
		if len(i.Seasons) > 0 && !slices.Contains(i.Seasons, e.Season) {
			continue
		}
		if len(i.Episodes) > 0 && !slices.Contains(i.Episodes, e.Number) {
			continue
		}
		if i.seasonDash && len(i.Episodes) == 0 && n != e.Number && slices.ContainsFunc(s.Episodes, func(local Episode) bool {
			return local.Season == e.Season && local.Number == n
		}) {
			continue
		}
		if !i.excludesEpisode(e.Season, e.Number) {
			out = append(out, e.ID)
		}
	}
	return out
}

func (s Show) regularSequence() []Episode {
	regular := s.Episodes
	order := func(a, b Episode) int {
		return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.Number, b.Number))
	}
	if !slices.IsSortedFunc(regular, order) {
		regular = slices.Clone(regular)
		slices.SortFunc(regular, order)
	}
	for len(regular) > 0 && regular[0].Season == 0 {
		regular = regular[1:]
	}
	// For a conventional show a bare number needs a single known season.
	if !s.Anime && len(regular) > 0 && regular[len(regular)-1].Season > 1 {
		return nil
	}
	season, number := 1, 0
	for pos, e := range regular {
		if e.Season == season+1 && number > 0 {
			season, number = e.Season, 0
		}
		number++
		if e.Season != season || e.Number != number || e.Absolute > 0 && e.Absolute != pos+1 {
			return nil
		}
	}
	for _, e := range s.Episodes {
		if e.Season == 0 && e.Absolute > 0 && e.Absolute <= len(regular) {
			return nil
		}
	}
	return regular
}

// Kind classifies what a release is relative to its show.
type Kind string

const (
	KindEpisode     Kind = "episode"      // one episode
	KindMultiEp     Kind = "multi"        // a few episodes in one file/release
	KindSeason      Kind = "season"       // one full season
	KindMultiSeason Kind = "multi-season" // several seasons
	KindComplete    Kind = "complete"     // whole show
	KindMovie       Kind = "movie"
	KindUnknown     Kind = "unknown"
)

// Classify names the shape of a TV release.
func Classify(i Info) Kind {
	switch {
	case i.Complete:
		return KindComplete
	case len(i.Seasons) > 1:
		return KindMultiSeason
	case i.FullSeason:
		return KindSeason
	case len(i.Episodes) == 1 || len(i.Absolute) == 1:
		return KindEpisode
	case len(i.Episodes) > 1 || len(i.Absolute) > 1 || i.except != nil:
		return KindMultiEp
	}
	return KindUnknown
}

// SeasonSelection protects the season boundary while allowing the planner
// to use several files from a pack for gaps within a requested season.
func (s Show) SeasonSelection(wanted []int) func([]int) bool {
	ids := intSet(wanted)
	seasons := map[int]bool{}
	for _, e := range s.Episodes {
		if ids[e.ID] {
			seasons[e.Season] = true
		}
	}
	allowed := map[int]bool{}
	for _, e := range s.Episodes {
		if seasons[e.Season] {
			allowed[e.ID] = true
		}
	}
	return func(covers []int) bool {
		return len(covers) > 0 && !slices.ContainsFunc(covers, func(id int) bool { return !allowed[id] })
	}
}

// WithinSelection applies to the original request. Individual assignments
// can overlap when one pack covers an episode assigned to a better release.
func WithinSelection(wanted []int) func([]int) bool {
	allowed := intSet(wanted)
	return func(covers []int) bool {
		return len(covers) > 0 && !slices.ContainsFunc(covers, func(id int) bool { return !allowed[id] })
	}
}
