package importer

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/noxaur/roarr/internal/media"
	"github.com/noxaur/roarr/internal/release"
)

// Title is what the importer knows about a show or movie. It comes from
// TMDB (through Seerr) or from Sonarr/Radarr when they are still around.
type Title struct {
	Kind     media.Kind `json:"kind"`
	Title    string     `json:"title"`
	Year     int        `json:"year,omitempty"`
	TmdbID   int        `json:"tmdbId,omitempty"`
	TvdbID   int        `json:"tvdbId,omitempty"`
	ImdbID   string     `json:"imdbId,omitempty"`
	Aliases  []string   `json:"aliases,omitempty"`
	Anime    bool       `json:"anime,omitempty"`
	Episodes []Episode  `json:"episodes,omitempty"`
	// A TMDB id learned after takeover supplies metadata without changing
	// a TVDB key that files and active downloads already reference.
	LinkedTmdbID int `json:"linkedTmdbId,omitempty"`
	// Partial means the episode list may miss whole seasons (a metadata
	// lookup failed). Absolute numbers are then not derived from it, and
	// files named only by an absolute number match nothing.
	Partial bool `json:"partial,omitempty"`

	// Library management (native mode). PutTitle keeps these from the
	// stored title; UpdateTitle changes them.
	Poster string `json:"poster,omitempty"`
	// Added is the day roarr started to track the title (2006-01-02).
	// Episodes that air after it are monitored, like new episodes in
	// Sonarr.
	Added       string `json:"added,omitempty"`
	Unmonitored bool   `json:"unmonitored,omitempty"`
	// Monitor and Ignore are episodes (EpisodeID) monitored, or not
	// monitored, on purpose. Monitor holds every episode that was grabbed.
	Monitor []int `json:"monitor,omitempty"`
	Ignore  []int `json:"ignore,omitempty"`
	// MetaAt is when the episode list was last loaded.
	MetaAt string `json:"metaAt,omitempty"`
	// Folder is the title's folder under the library root when it is not
	// "Title (Year)": a folder taken over from Sonarr/Radarr or found on
	// disk keeps its name, so nothing moves under Jellyfin.
	Folder string `json:"folder,omitempty"`
	// UpgradeAt is when roarr last checked for files below the cutoff (RFC3339).
	UpgradeAt string `json:"upgradeAt,omitempty"`
}

// Episode is one episode in a title's episode list.
type Episode struct {
	Season   int    `json:"season"`
	Number   int    `json:"number"`
	Absolute int    `json:"absolute,omitempty"`
	Title    string `json:"title,omitempty"`
	AirDate  string `json:"airDate,omitempty"`
}

func (t Title) TMDB() int { return cmp.Or(t.TmdbID, t.LinkedTmdbID) }

// Key identifies a title in the store: "tv:tmdb:1399", "movie:tmdb:27205",
// with TVDB/IMDb/name fallbacks when TMDB is unknown.
func (t Title) Key() string {
	switch {
	case t.TmdbID != 0:
		return string(t.Kind) + ":tmdb:" + strconv.Itoa(t.TmdbID)
	case t.TvdbID != 0:
		return string(t.Kind) + ":tvdb:" + strconv.Itoa(t.TvdbID)
	case t.ImdbID != "":
		return string(t.Kind) + ":imdb:" + t.ImdbID
	}
	return fmt.Sprintf("%s:name:%s:%d", t.Kind, release.Normalize(t.Title), t.Year)
}

// EpisodeID is the id an episode gets in the release.Show used for
// matching: season*10000 + number.
func EpisodeID(season, number int) int { return season*10000 + number }

// Show converts the title into the release package's matching model.
// Absolute numbers are filled in from the episode order when the metadata
// has none (TMDB does not number anime absolutely).
func (t Title) Show() release.Show {
	s := release.Show{Titles: append([]string{t.Title}, t.Aliases...), Year: t.Year, Anime: t.Anime}
	eps := append([]Episode(nil), t.Episodes...)
	sort.Slice(eps, func(i, j int) bool {
		if eps[i].Season != eps[j].Season {
			return eps[i].Season < eps[j].Season
		}
		return eps[i].Number < eps[j].Number
	})
	hasAbs := false
	for _, e := range eps {
		hasAbs = hasAbs || e.Absolute > 0
	}
	abs := 0
	for _, e := range eps {
		a := e.Absolute
		if e.Season > 0 {
			abs++
			if !hasAbs && !t.Partial {
				a = abs
			}
		}
		s.Episodes = append(s.Episodes, release.Episode{ID: EpisodeID(e.Season, e.Number), Season: e.Season, Number: e.Number, Absolute: a})
	}
	return s
}

// Placement is one video file and where its episodes are.
type Placement struct {
	Video     SourceFile    `json:"video"`
	Season    int           `json:"season,omitempty"`
	Episodes  []int         `json:"episodes,omitempty"` // empty for movies
	Subtitles []SubtitleRef `json:"subtitles,omitempty"`
	// Unverified is true when the file names an episode the metadata does
	// not list (yet); it is placed by the numbers in its name.
	Unverified bool `json:"unverified,omitempty"`
}

// SubtitleRef is a subtitle file that belongs to a placement's video.
type SubtitleRef struct {
	File SourceFile   `json:"file"`
	Info SubtitleInfo `json:"info"`
}

// Skip is a file the importer will not place, and why.
type Skip struct {
	File   SourceFile `json:"file"`
	Reason string     `json:"reason"`
}

// PlanTV maps the files of a download to episodes of t. releaseTitle is the
// torrent name; it supplies the season for files that only say "E05".
// Samples, extras, files that match no episode and non-media files are
// returned as skips. Two files claiming the same episode keep the larger.
func PlanTV(files []SourceFile, releaseTitle string, t Title) ([]Placement, []Skip) {
	ps, skips, _ := PlanTVSelection(files, releaseTitle, t, nil, nil)
	return ps, skips
}

// PlanTVSelection also checks which unrequested episodes are on disk.
// A larger file that overlaps one must not crowd out a usable alternative.
func PlanTVSelection(files []SourceFile, releaseTitle string, t Title, im *Importer, wanted map[[2]int]bool) ([]Placement, []Skip, map[[2]int]bool) {
	show := t.Show()
	pack := release.Parse(releaseTitle)
	var out []Placement
	var skips []Skip
	var subs []SourceFile
	unrequested := map[int][]int{}
	for _, f := range files {
		switch Classify(f.Rel) {
		case ClassSubtitle:
			subs = append(subs, f)
			continue
		case ClassSample:
			skips = append(skips, Skip{f, "sample"})
			continue
		case ClassExtra:
			skips = append(skips, Skip{f, "extra"})
			continue
		case ClassOther:
			continue
		}
		season, eps, verified := EpisodesOf(f.Rel, pack, show, t.Anime)
		if len(eps) == 0 {
			skips = append(skips, Skip{f, "matches no episode of " + t.Title})
			continue
		}
		out = append(out, Placement{Video: f, Season: season, Episodes: eps, Unverified: !verified})
		if im != nil {
			for _, e := range eps {
				if !wanted[[2]int{season, e}] {
					unrequested[season] = append(unrequested[season], e)
				}
			}
		}
	}
	var protected map[[2]int]bool
	if len(unrequested) > 0 {
		protected = im.ExistingEpisodes(t, unrequested)
	}
	out, dup := dedupe(out, protected)
	skips = append(skips, dup...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Episodes[0] < out[j].Episodes[0]
	})
	attachSubtitles(out, subs, pack, show, t.Anime)
	return out, skips, protected
}

// dedupe keeps the largest usable copy of each episode. A file blocked
// at planning time can still be the only copy, so Import checks again.
func dedupe(ps []Placement, protected map[[2]int]bool) ([]Placement, []Skip) {
	best := map[int]int{} // episode id -> index into ps
	blocked := make([]bool, len(ps))
	for i, p := range ps {
		for _, e := range p.Episodes {
			if protected[[2]int{p.Season, e}] {
				blocked[i] = true
				break
			}
		}
		for _, e := range p.Episodes {
			id := EpisodeID(p.Season, e)
			j, ok := best[id]
			if !ok || (blocked[j] && !blocked[i]) || (blocked[j] == blocked[i] && p.Video.Size > ps[j].Video.Size) {
				best[id] = i
			}
		}
	}
	keep := make([]bool, len(ps))
	for _, i := range best {
		keep[i] = true
	}
	var out []Placement
	var skips []Skip
	for i, p := range ps {
		if !keep[i] {
			skips = append(skips, Skip{p.Video, "another file in the download has the same episode"})
			continue
		}
		out = append(out, p)
	}
	return out, skips
}

// FolderSeason returns the nearest parent naming a single season, or -1.
func FolderSeason(rel string) int {
	for d := path.Dir(rel); d != "." && d != "/"; d = path.Dir(d) {
		if seasons := release.Parse(path.Base(d)).Seasons; len(seasons) == 1 {
			return seasons[0]
		}
	}
	return -1
}

// EpisodesOf works out which episodes a file in a TV download holds: the
// season and the episode numbers in it. rel is the file's path inside the
// torrent and pack the parsed torrent name. It tries the file name, then
// the parent folders ("Season 2/05.mkv"), then the pack's season. verified
// is false when the episode is taken from the name although show does not
// list it. Episodes are matched by season and number, so show may carry
// any ids (Sonarr's as well as EpisodeID's).
func EpisodesOf(rel string, pack release.Info, show release.Show, anime bool) (season int, eps []int, verified bool) {
	rel = strings.TrimSuffix(strings.ReplaceAll(rel, `\`, "/"), ".!qB")
	base := path.Base(rel)
	info := release.Parse(base)
	dirSeason := FolderSeason(rel)
	if dirSeason < 0 && len(pack.Seasons) == 1 {
		dirSeason = pack.Seasons[0]
	}
	switch {
	case len(info.Seasons) > 0 && len(info.Episodes) > 0:
	case len(info.Absolute) > 0 && !anime && dirSeason >= 0:
		// "Season 2/Show - 05.mkv": a number inside a known season.
		info.Seasons, info.Episodes, info.Absolute = []int{dirSeason}, info.Absolute, nil
	case len(info.Absolute) > 0:
	case dirSeason >= 0:
		if n := episodeOnly(base); n > 0 {
			info.Seasons, info.Episodes = []int{dirSeason}, []int{n}
		} else if n := leadingNumber(base); n > 0 {
			info.Seasons, info.Episodes = []int{dirSeason}, []int{n}
		}
	}
	if len(info.Episodes) == 0 && len(info.Absolute) == 0 {
		return 0, nil, false // a file never stands for a whole season
	}
	if len(info.Seasons) > 0 && len(info.Episodes) > 0 {
		// Explicit numbers in the name are kept as they are, even the ones
		// the metadata does not list (yet): a S01E01E02 file holds E02 too.
		season = info.Seasons[0]
		known := map[int]bool{}
		for _, e := range show.Episodes {
			known[EpisodeID(e.Season, e.Number)] = true
		}
		verified = true
		seen := map[int]bool{}
		for _, e := range info.Episodes {
			if seen[e] {
				continue
			}
			seen[e] = true
			eps = append(eps, e)
			verified = verified && known[EpisodeID(season, e)]
		}
		sort.Ints(eps)
		return season, eps, verified
	}
	// Absolute numbers only mean something against a complete, absolutely
	// numbered episode list.
	hasAbs := false
	for _, e := range show.Episodes {
		hasAbs = hasAbs || e.Absolute > 0
	}
	if !hasAbs {
		return 0, nil, false
	}
	ids := release.Covers(info, show)
	if len(ids) == 0 {
		return 0, nil, false
	}
	byID := map[int]release.Episode{}
	for _, e := range show.Episodes {
		byID[e.ID] = e
	}
	season = byID[ids[0]].Season
	for _, id := range ids {
		if e := byID[id]; e.Season == season {
			eps = append(eps, e.Number)
		}
	}
	sort.Ints(eps)
	return season, eps, true
}

// episodeOnly finds a lone "E05" / "Ep05" / "Episode 5" in a name.
func episodeOnly(name string) int {
	l := strings.ToLower(name)
	for _, prefix := range []string{"episode", "ep", "e"} {
		for i := 0; i+len(prefix) < len(l); i++ {
			if !strings.HasPrefix(l[i:], prefix) || (i > 0 && l[i-1] >= 'a' && l[i-1] <= 'z') {
				continue
			}
			k := i + len(prefix)
			for k < len(l) && (l[k] == ' ' || l[k] == '.' || l[k] == '_') && prefix != "e" {
				k++
			}
			n, digits := 0, 0
			for k < len(l) && l[k] >= '0' && l[k] <= '9' && digits < 4 {
				n = n*10 + int(l[k]-'0')
				k++
				digits++
			}
			if digits > 0 && (k == len(l) || l[k] < '0' || l[k] > '9') {
				return n
			}
		}
	}
	return 0
}

// leadingNumber reads "01 - Pilot.mkv" / "05.mkv" style names: one to
// three digits at the start, followed by a separator or the extension.
func leadingNumber(name string) int {
	n, k := 0, 0
	for k < len(name) && k < 3 && name[k] >= '0' && name[k] <= '9' {
		n = n*10 + int(name[k]-'0')
		k++
	}
	if k == 0 || k == len(name) {
		return 0
	}
	switch name[k] {
	case ' ', '.', '-', '_':
		return n
	}
	return 0
}

// PlanMovie picks the main video of a movie download: the largest video
// that is not a sample or extra. Other videos are skipped as extras.
func PlanMovie(files []SourceFile, releaseTitle string, t Title) ([]Placement, []Skip) {
	var main *SourceFile
	var skips []Skip
	var subs, videos []SourceFile
	for _, f := range files {
		switch Classify(f.Rel) {
		case ClassSubtitle:
			subs = append(subs, f)
		case ClassSample:
			skips = append(skips, Skip{f, "sample"})
		case ClassExtra:
			skips = append(skips, Skip{f, "extra"})
		case ClassVideo:
			videos = append(videos, f)
		}
	}
	for i := range videos {
		if main == nil || videos[i].Size > main.Size {
			main = &videos[i]
		}
	}
	if main == nil {
		return nil, skips
	}
	for _, v := range videos {
		if v.Rel != main.Rel {
			skips = append(skips, Skip{v, "extra"})
		}
	}
	out := []Placement{{Video: *main}}
	attachSubtitles(out, subs, release.Info{}, release.Show{}, false)
	return out, skips
}

func attachSubtitles(ps []Placement, subs []SourceFile, pack release.Info, show release.Show, anime bool) {
	if len(ps) == 0 {
		return
	}
	for _, s := range subs {
		rel := strings.ReplaceAll(s.Rel, `\`, "/")
		i, stem := subtitleOwner(ps, rel, pack, show, anime)
		if i >= 0 {
			ps[i].Subtitles = append(ps[i].Subtitles, SubtitleRef{File: s, Info: ParseSubtitle(rel, stem)})
		}
	}
}

func subtitleOwner(ps []Placement, rel string, pack release.Info, show release.Show, anime bool) (int, string) {
	dir := path.Dir(rel)
	name := strings.ToLower(strings.TrimSuffix(path.Base(rel), path.Ext(rel)))
	owner, stem, matches := -1, "", 0
	for i, p := range ps {
		video := strings.ReplaceAll(p.Video.Rel, `\`, "/")
		base := strings.TrimSuffix(path.Base(video), path.Ext(video))
		v := strings.ToLower(base)
		switch {
		case name == v || strings.HasPrefix(name, v+".") || strings.HasPrefix(name, v+"_"):
			if path.Dir(video) == dir {
				return i, base
			}
			owner, stem = i, base
		case strings.EqualFold(path.Base(dir), base):
			owner, stem = i, ""
		default:
			continue
		}
		matches++
	}
	if len(ps[0].Episodes) == 0 {
		return 0, stem // movie
	}

	// A loose Subs/2_English.srt can be track 2 of a single video.
	// Require an episode in the name itself to override that video.
	if len(ps) == 1 && matches == 0 && strings.EqualFold(path.Base(dir), "Subs") {
		rel = path.Base(rel)
	}
	if matches > 0 || len(ps) == 1 {
		// A season in the path can disambiguate a name. An assumed pack
		// season or a derived absolute number cannot.
		pack, show = release.Info{}, release.Show{}
	}
	// In Subs/<video>/2_English.srt the number identifies a track.
	var season int
	var eps []int
	byFolder := matches > 0 && stem == ""
	if byFolder || strings.EqualFold(path.Base(path.Dir(dir)), "Subs") {
		season, eps, _ = EpisodesOf(dir+path.Ext(rel), pack, show, anime)
	}
	if !byFolder && len(eps) == 0 {
		season, eps, _ = EpisodesOf(rel, pack, show, anime)
	}
	if len(eps) > 0 {
		for i, p := range ps {
			if p.Season == season && slices.Equal(p.Episodes, eps) {
				return i, stem
			}
		}
		return -1, ""
	}
	if matches > 1 {
		return -1, ""
	}
	if len(ps) == 1 {
		return 0, stem
	}
	return owner, stem
}
