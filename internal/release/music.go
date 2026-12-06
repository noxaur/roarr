package release

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Music is what roarr understands about an audio release title:
//
//	Radiohead - OK Computer (1997) [FLAC 24-96]
//	Radiohead - Discography (1993-2016) [MP3 320]
//	Taylor_Swift-1989-CD-FLAC-2014-PERFECT        (scene)
type Music struct {
	Artist      string `json:"artist"`
	Album       string `json:"album,omitempty"`
	Year        int    `json:"year,omitempty"`
	Discography bool   `json:"discography,omitempty"`
	// YearFrom and YearTo bound a discography ("1993-2016"); 0 when open.
	YearFrom int    `json:"yearFrom,omitempty"`
	YearTo   int    `json:"yearTo,omitempty"`
	Format   string `json:"format,omitempty"`  // FLAC, ALAC, WAV, APE, WavPack, DSD, MP3, AAC, Opus, Vorbis
	Bitrate  string `json:"bitrate,omitempty"` // 320, V0, 256, ... (lossy)
	HiRes    bool   `json:"hiRes,omitempty"`   // 24-bit
	Source   string `json:"source,omitempty"`  // CD, WEB, Vinyl, SACD
	Group    string `json:"group,omitempty"`
}

// Lossless reports a format that keeps every bit of the master.
func (m Music) Lossless() bool {
	switch m.Format {
	case "FLAC", "ALAC", "WAV", "APE", "WavPack", "DSD":
		return true
	}
	return false
}

var (
	musicFormatRe = regexp.MustCompile(`(?i)\b(flac|alac|wav|ape|wavpack|wv|dsd(?:64|128|256)?|dsf|mp3|aac|m4a|opus|ogg|vorbis)\b`)
	// 320, 320kbps, 320 kbps, 256k, V0, V2 (VBR presets)
	musicBitrateRe = regexp.MustCompile(`(?i)\b(?:(v[0-2])|(320|256|224|192|160|128|96)\s?(?:kbps|kbit|k)?)\b`)
	// 24bit, 24-bit, 24B, 24-96, 24-192kHz, 24/96, Hi-Res
	musicHiResRe  = regexp.MustCompile(`(?i)\b24\s?(?:-?bit|b)\b|\b24[-/ ](?:44\.1|48|88\.2|96|176\.4|192)\b|\bhi-?res\b`)
	musicSourceRe = regexp.MustCompile(`(?i)\b(cd|cdda|web|vinyl|lp|sacd)\b`)
	musicDiscogRe = regexp.MustCompile(`(?i)\b(discography|discografia|anthology|complete (?:studio )?albums|studio albums|complete works|the albums)\b`)
	musicRangeRe  = regexp.MustCompile(`\b((?:19|20)\d\d)\s?[-–]\s?((?:19|20)\d\d)\b`)
	musicYearRe   = regexp.MustCompile(`\b((?:19|20)\d\d)\b`)
	musicDashRe   = regexp.MustCompile(`\s+[-–—]\s+`)
	musicGroupRe  = regexp.MustCompile(`^[A-Za-z0-9]{2,}$`)
)

// ParseMusic reads an audio release title.
func ParseMusic(title string) Music {
	var m Music
	t := strings.TrimSpace(title)
	if !strings.Contains(t, " ") && strings.Contains(t, "-") {
		// Scene: fields joined by "-", words by "_", the group last.
		parts := strings.Split(t, "-")
		if last := parts[len(parts)-1]; len(parts) > 2 && musicGroupRe.MatchString(last) && !musicYearRe.MatchString(last) &&
			!musicFormatRe.MatchString(last) && !musicSourceRe.MatchString(last) {
			m.Group = last
		}
		t = strings.ReplaceAll(strings.Join(parts, " - "), "_", " ")
	} else {
		t = sepRe.ReplaceAllString(t, " ")
	}

	if f := musicFormatRe.FindString(t); f != "" {
		m.Format = musicFormat(f)
	}
	if b := musicBitrateRe.FindStringSubmatch(t); b != nil && !m.Lossless() {
		m.Bitrate = strings.ToUpper(b[1]) + b[2]
		if m.Format == "" && (b[1] != "" || b[2] == "320") {
			m.Format = "MP3"
		}
	}
	m.HiRes = m.Lossless() && musicHiResRe.MatchString(t)
	if s := musicSourceRe.FindString(t); s != "" {
		m.Source = musicSource(s)
	}
	m.Discography = musicDiscogRe.MatchString(t)
	if r := musicRangeRe.FindStringSubmatch(t); r != nil {
		m.YearFrom, _ = strconv.Atoi(r[1])
		m.YearTo, _ = strconv.Atoi(r[2])
		if m.YearFrom > m.YearTo {
			m.YearFrom, m.YearTo = m.YearTo, m.YearFrom
		}
	}

	head := t
	if i := strings.IndexAny(head, "([{"); i > 0 {
		head = head[:i]
	}
	// Without an "Artist - Album" separator the album stays unknown rather
	// than guessed.
	fields := musicDashRe.Split(head, -1)
	m.Artist = strings.TrimSpace(fields[0])
	if len(fields) > 1 && !m.Discography {
		m.Album = trimMusicTags(strings.TrimSpace(fields[1]))
	}
	if m.YearFrom == 0 {
		// The release year is the first year that is not the album's name
		// ("Taylor Swift - 1989 (2014)").
		for _, s := range musicYearRe.FindAllString(strings.TrimPrefix(t, m.Artist), -1) {
			if Normalize(m.Album) != s {
				m.Year, _ = strconv.Atoi(s)
				break
			}
		}
	}
	return m
}

// trimMusicTags cuts quality tags off an album name ("Untrue 2007 FLAC" ->
// "Untrue 2007"). A year stays: it can be part of the name.
func trimMusicTags(s string) string {
	words := strings.Fields(s)
	for len(words) > 1 {
		w := words[len(words)-1]
		if musicFormatRe.MatchString(w) || musicBitrateRe.MatchString(w) || musicSourceRe.MatchString(w) || musicHiResRe.MatchString(w) {
			words = words[:len(words)-1]
			continue
		}
		break
	}
	return strings.Join(words, " ")
}

func musicFormat(s string) string {
	switch l := strings.ToLower(s); {
	case l == "flac":
		return "FLAC"
	case l == "alac":
		return "ALAC"
	case l == "wav":
		return "WAV"
	case l == "ape":
		return "APE"
	case l == "wavpack" || l == "wv":
		return "WavPack"
	case strings.HasPrefix(l, "dsd") || l == "dsf":
		return "DSD"
	case l == "mp3":
		return "MP3"
	case l == "aac" || l == "m4a":
		return "AAC"
	case l == "opus":
		return "Opus"
	}
	return "Vorbis"
}

func musicSource(s string) string {
	switch strings.ToLower(s) {
	case "cd", "cdda":
		return "CD"
	case "web":
		return "WEB"
	case "vinyl", "lp":
		return "Vinyl"
	}
	return "SACD"
}

// Album is one album of an artist, or one book of an author, as the
// matcher sees it.
type Album struct {
	ID     int
	Title  string
	Year   int
	Studio bool       // not a compilation, live album, soundtrack or remix; a book the author wrote alone
	Series []InSeries // a book's series
}

// InSeries places a book in a series: "The Mistborn Saga" "1". A book can
// be in several ("Wax and Wayne" 2 is "The Mistborn Saga" 5). Seq is a
// number ("2.5" for a novella between two books), a range for a box set
// ("1-3"), or empty.
type InSeries struct {
	Name string `json:"name"`
	Seq  string `json:"seq,omitempty"`
}

// Artist is an artist and its albums, as the matcher sees it.
type Artist struct {
	Names  []string
	Albums []Album
}

// ArtistMatches reports whether a release names the artist ("The" aside).
func (a Artist) ArtistMatches(m Music) bool {
	p := artistKey(m.Artist)
	for _, n := range a.Names {
		if p != "" && p == artistKey(n) {
			return true
		}
	}
	return false
}

func artistKey(s string) string { return strings.TrimPrefix(Normalize(s), "the ") }

// AlbumsOf lists the albums a release holds: every studio album in its
// years for a discography, else the album its name gives. A name that
// gives no album of the artist covers nothing.
func (a Artist) AlbumsOf(m Music) []int {
	var out []int
	if m.Discography {
		for _, al := range a.Albums {
			if !al.Studio || m.YearFrom > 0 && (al.Year < m.YearFrom || al.Year > m.YearTo) {
				continue
			}
			out = append(out, al.ID)
		}
		return out
	}
	if id := a.AlbumNamed(m.Album, m.Year); id != 0 {
		out = append(out, id)
	}
	return out
}

// AlbumNamed finds the album called name: an exact name first (the one
// with the nearest year when several share it), then the name without the
// years at its end ("Untrue 2007"), else the longest album name that starts
// it ("OK Computer Collectors Edition"). It returns 0 when none fits.
func (a Artist) AlbumNamed(name string, year int) int {
	n := Normalize(name)
	if n == "" {
		return 0
	}
	if id := a.albumNamed(n, year); id != 0 {
		return id
	}
	if short := strings.TrimSpace(musicTrailingYearsRe.ReplaceAllString(n, "")); short != n && short != "" {
		return a.albumNamed(short, year)
	}
	return 0
}

var musicTrailingYearsRe = regexp.MustCompile(`(\s(19|20)\d\d)+$`)

func (a Artist) albumNamed(n string, year int) int {
	exact, exactGap, prefix, prefixLen := 0, math.MaxInt, 0, 0
	for _, al := range a.Albums {
		t := Normalize(al.Title)
		switch {
		case t == "":
		case t == n:
			gap := math.MaxInt - 1
			if year > 0 && al.Year > 0 {
				gap = max(al.Year-year, year-al.Year)
			}
			if gap < exactGap {
				exact, exactGap = al.ID, gap
			}
		case strings.HasPrefix(n, t+" ") && len(t) > prefixLen:
			prefix, prefixLen = al.ID, len(t)
		}
	}
	if exact != 0 {
		return exact
	}
	return prefix
}

// MusicRank orders audio releases: lossless first, then lossy by bitrate.
// 0 means the name says nothing about quality.
func MusicRank(m Music) int {
	switch m.Format {
	case "FLAC", "ALAC", "WAV", "APE", "WavPack":
		if m.HiRes {
			return 90
		}
		return 100 // CD quality beats hi-res: the same music at a third of the size
	case "DSD":
		return 80
	}
	switch m.Bitrate {
	case "320", "V0":
		return 60
	case "256", "V1", "224":
		return 50
	case "V2", "192":
		return 40
	case "":
		if m.Format != "" {
			return 30
		}
		return 0
	}
	return 20
}

// ScoreMusic rates an audio release that holds the given number of albums.
func ScoreMusic(c Candidate, m Music, p Prefs, albums int) Verdict {
	var v Verdict
	add := func(pts float64, note string) {
		v.Score += pts
		v.Notes = append(v.Notes, fmt.Sprintf("%+.0f %s", pts, note))
	}
	reject := func(reason string) {
		v.Rejected = true
		v.Reasons = append(v.Reasons, reason)
	}
	if r := MusicRank(m); r > 0 {
		q := strings.TrimSpace(m.Format + " " + m.Bitrate)
		if m.HiRes {
			q += " 24-bit"
		}
		add(float64(r)*0.4, q)
	} else {
		add(8, "unknown format")
	}
	switch m.Source {
	case "CD":
		add(6, "CD")
	case "WEB":
		add(5, "WEB")
	case "SACD":
		add(4, "SACD")
	case "Vinyl":
		add(2, "vinyl rip")
	}
	// A whole album in less than this is a sample, a single or a fake.
	if albums > 0 && c.Size > 0 {
		per := float64(c.Size) / float64(albums) / 1e6
		floor := 15.0
		if m.Lossless() {
			floor = 60
		}
		if per < floor {
			reject(fmt.Sprintf("suspiciously small (%.0f MB per album)", per))
		}
	}
	scoreAudio(&v, c, p, m.Group)
	return v
}

// scoreAudio adds what counts the same for every audio release, music or
// audiobook: seeders, a preferred group and blocked terms.
func scoreAudio(v *Verdict, c Candidate, p Prefs, group string) {
	if c.Protocol != "usenet" {
		if c.Seeders < p.MinSeeders {
			v.Rejected = true
			v.Reasons = append(v.Reasons, fmt.Sprintf("%d seeders", c.Seeders))
		}
		pts := math.Min(20, 20*math.Log2(1+float64(c.Seeders))/math.Log2(201))
		v.Score += pts
		v.Notes = append(v.Notes, fmt.Sprintf("%+.0f seeders", pts))
	}
	for _, g := range p.PreferredGroups {
		if g != "" && strings.EqualFold(g, group) {
			v.Score += 12
			v.Notes = append(v.Notes, "+12 preferred group")
		}
	}
	lt := strings.ToLower(c.Title)
	for _, b := range p.BlockedTerms {
		if b != "" && strings.Contains(lt, strings.ToLower(b)) {
			v.Rejected = true
			v.Reasons = append(v.Reasons, "blocked: "+b)
		}
	}
	v.Score = math.Round(v.Score*10) / 10
}
