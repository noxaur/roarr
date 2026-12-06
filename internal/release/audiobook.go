package release

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Audiobook is what roarr reads from an audiobook release name. Which
// books it holds is not parsed: names put the author and the title in any
// order ("Andy Weir - Project Hail Mary", "Project Hail Mary by Andy Weir",
// "Mistborn 01 - The Final Empire"), so the matcher looks for the author's
// books in the name instead (Artist.BooksIn).
type Audiobook struct {
	Format   string `json:"format,omitempty"`  // M4B, MP3, AAC, FLAC, Opus
	Bitrate  int    `json:"bitrate,omitempty"` // kbps
	Abridged bool   `json:"abridged,omitempty"`
	// Languages are those tagged in brackets ("[ENG / M4B]", "[German]").
	// Only brackets count: "The French Lieutenant's Woman" is English.
	Languages []string `json:"languages,omitempty"`
	// Ebook is a book to read, not to listen to ("EPUB", "AZW3"): trackers
	// file both under Books.
	Ebook bool `json:"ebook,omitempty"`
	// Partial is one part of a book ("(1 of 5)", "[Part 2/3]"): never the
	// book, so it neither fills nor replaces one.
	Partial bool `json:"partial,omitempty"`
}

// BookLanguages are the languages audiobooks are wanted in: the user's,
// English when none are set. The catalog and scoring use the same ones.
func BookLanguages(langs []string) []string {
	if len(langs) == 0 {
		return []string{"English"}
	}
	return langs
}

var (
	bookFormatRe   = regexp.MustCompile(`(?i)\b(m4b|m4a|aac|mp3|flac|opus|ogg)\b`)
	bookBitrateRe  = regexp.MustCompile(`(?i)\b(\d{2,3})\s?k(?:bps|bit|bs)?\b`)
	bookAbridgedRe = regexp.MustCompile(`(?i)\babridged\b`) // not "unabridged"
	bookEbookRe    = regexp.MustCompile(`(?i)\b(epub|azw3?|mobi|pdf|cbz|cbr|e[- ]?book)\b`)
	bookAudioRe    = regexp.MustCompile(`(?i)\baudio ?books?\b`)
	bookPartialRe  = regexp.MustCompile(`(?i)[\[(]\s*(?:part|pt\.?|disc|cd)?\s*\d+\s*(?:of|/)\s*\d+\s*[\])]|\bpart \d+ of \d+\b`)
)

// ParseAudiobook reads the format of an audiobook release.
func ParseAudiobook(title string) Audiobook {
	var b Audiobook
	// "Project_Hail_Mary_EPUB": the tags are words, as the matcher reads them.
	title = strings.ReplaceAll(title, "_", " ")
	if f := bookFormatRe.FindString(title); f != "" {
		b.Format = strings.ToUpper(f)
		switch b.Format {
		case "M4A":
			b.Format = "AAC"
		case "OGG":
			b.Format = "Opus"
		}
	}
	if m := bookBitrateRe.FindStringSubmatch(title); m != nil {
		b.Bitrate, _ = strconv.Atoi(m[1])
	}
	b.Abridged = bookAbridgedRe.MatchString(title)
	b.Partial = bookPartialRe.MatchString(title)
	// "[Audiobook + EPUB]" is a book to listen to that comes with the text.
	b.Ebook = bookEbookRe.MatchString(title) && b.Format == "" && !bookAudioRe.MatchString(title)
	for _, tag := range bookTagRe.FindAllString(title, -1) {
		for _, tok := range strings.FieldsFunc(tag, func(r rune) bool {
			return r == ' ' || r == '/' || r == ',' || r == '-' || r == '[' || r == ']' || r == '(' || r == ')'
		}) {
			if lang, ok := languageTokens[strings.ToLower(tok)]; ok && !contains(b.Languages, lang) {
				b.Languages = append(b.Languages, lang)
			}
		}
	}
	return b
}

var bookTagRe = regexp.MustCompile(`[\[(][^\])]*[\])]`)

// AuthorIn reports whether a release name credits the author, by any of
// its names: "Brandon Sanderson", "Sanderson, Brandon", "JRR Tolkien" for
// "J.R.R. Tolkien".
func (a Artist) AuthorIn(name string) bool {
	n := strings.ReplaceAll(Normalize(name), " ", "")
	for _, au := range a.Names {
		w := strings.Fields(Normalize(au))
		if len(w) == 0 {
			continue
		}
		last := append([]string{w[len(w)-1]}, w[:len(w)-1]...)
		if strings.Contains(n, strings.Join(w, "")) || strings.Contains(n, strings.Join(last, "")) {
			return true
		}
	}
	return false
}

var (
	// After a series' name: "1-3", "Books 1 to 4", "Vol. 01".
	bookSeqRe = regexp.MustCompile(`^(?:book |books |bk |vol |volume |volumes |no )?(\d{1,2}(?:p\d)?)(?: (?:to |thru |through |and )?(\d{1,2}))?\b`)
	// A series named with one of these, and no numbers, is all of it.
	bookWholeRe   = regexp.MustCompile(`\b(complete|collection|box set|boxed set|omnibus|trilogy)\b`)
	bookDecimalRe = regexp.MustCompile(`(\d)\.(\d)`)
	// Words around a title that are not part of it: "It by Stephen King [M4B]".
	bookNoiseRe = regexp.MustCompile(`\b(by|read by|unabridged|audiobook|m4b|m4a|mp3|aac|flac|\d{2,3} ?kbps|\d{2,3}k)\b`)
	// What a series' name may end in that release names leave out: "The
	// Mistborn Saga" is "Mistborn".
	seriesWordRe = regexp.MustCompile(` (saga|series|sequence|chronicles|cycle|trilogy|books|novels)$`)
)

// shortTitle is what a normalized name holds besides its author ("|") and
// tags: "it" for "Stephen King - It M4B".
func shortTitle(short string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(bookNoiseRe.ReplaceAllString(short, " "), "|", " ")), " ")
}

// seriesNames are the ways a release names a series: "The Mistborn Saga"
// as "mistborn saga" and "mistborn".
func seriesNames(series string) []string {
	s := strings.TrimPrefix(Normalize(series), "the ")
	names := []string{s}
	if short := seriesWordRe.ReplaceAllString(s, ""); short != s && short != "" {
		names = append(names, short)
	}
	return names
}

// seriesRange is the numbers of series a normalized release name n holds,
// by the series' name and what follows it: "mistborn 1 3", "the stormlight
// archive book 2", "mistborn trilogy". It returns from > to when n holds
// none.
func seriesRange(n, series string) (from, to float64) {
	for _, s := range seriesNames(series) {
		for at := 0; ; {
			i := strings.Index(n[at:], " "+s+" ")
			if i < 0 {
				break
			}
			i += at
			rest := n[i+len(s)+2:]
			at = i + 1
			if m := bookSeqRe.FindStringSubmatch(rest); m != nil {
				from, _ = strconv.ParseFloat(strings.Replace(m[1], "p", ".", 1), 64)
				to = from
				if m[2] != "" {
					to, _ = strconv.ParseFloat(m[2], 64)
				}
				if from > 0 && to >= from {
					return from, to
				}
			}
			switch w := bookWholeRe.FindString(n[:i] + " " + rest); w {
			case "":
			case "trilogy":
				return 1, 3
			default:
				return 1, math.Inf(1)
			}
		}
	}
	return 1, 0
}

// BooksIn lists the books of the author a release name holds: each book
// whose title it names, and the books of a series it names with numbers
// ("Mistborn 1-3", "The Stormlight Archive Book 2") or as a whole
// ("Mistborn Trilogy", "Complete Series"). A title inside a longer one it
// names counts once ("Dune" in "Dune Messiah"). The author's name is not
// required here; the annotator checks it with AuthorIn.
func (a Artist) BooksIn(name string) []int {
	// "3.5" stays one number ("3p5"), not the range 3 to 5.
	name = bookDecimalRe.ReplaceAllString(name, "${1}p$2")
	head := name
	if i := strings.IndexAny(head, "([{"); i > 0 {
		head = head[:i]
	}
	n := " " + Normalize(name) + " "
	short := " " + Normalize(head) + " "
	for _, au := range a.Names {
		w := strings.Fields(Normalize(au))
		if len(w) == 0 {
			continue
		}
		// "Stephen King" and "King, Stephen".
		for _, an := range []string{strings.Join(w, " "), strings.Join(append([]string{w[len(w)-1]}, w[:len(w)-1]...), " ")} {
			n = strings.ReplaceAll(n, " "+an+" ", " | ")
			short = strings.ReplaceAll(short, " "+an+" ", " | ")
		}
	}
	type span struct{ id, from, to int }
	var spans []span
	for _, b := range a.Albums {
		t := Normalize(b.Title)
		if t == "" {
			continue
		}
		// A title of one short word ("It") is a book only when it is all
		// the name holds besides the author.
		if len(t) < 4 && !strings.Contains(t, " ") {
			if shortTitle(short) == t {
				spans = append(spans, span{b.ID, 0, len(n)})
			}
			continue
		}
		forms := []string{t}
		// "Martian The": a leading article moved to the end, as file names
		// sort titles.
		for _, art := range []string{"the ", "a ", "an "} {
			if rest, ok := strings.CutPrefix(t, art); ok {
				forms = append(forms, rest+" "+strings.TrimSpace(art))
			}
		}
		for _, f := range forms {
			if i := strings.Index(n, " "+f+" "); i >= 0 {
				spans = append(spans, span{b.ID, i, i + len(f) + 2})
				break
			}
		}
	}
	// A series' name holds no book: "Dune" in "Dune Chronicles 1-3". Named
	// with a number, not even a book of the same name: "Dune 02" is book 2
	// of the series Dune, not the book Dune.
	numbered := map[[2]int]bool{}
	for _, b := range a.Albums {
		for _, sr := range b.Series {
			for _, name := range seriesNames(sr.Name) {
				for at := 0; ; {
					i := strings.Index(n[at:], " "+name+" ")
					if i < 0 {
						break
					}
					sp := span{0, at + i, at + i + len(name) + 2}
					spans = append(spans, sp)
					if bookSeqRe.MatchString(n[sp.to:]) {
						numbered[[2]int{sp.from, sp.to}] = true
					}
					at += i + 1
				}
			}
		}
	}
	var out []int
	add := func(id int) {
		for _, o := range out {
			if o == id {
				return
			}
		}
		out = append(out, id)
	}
	for _, s := range spans {
		inside := false
		for _, o := range spans {
			inside = inside || o.id != s.id && o.from <= s.from && s.to <= o.to && o.to-o.from > s.to-s.from
		}
		if !inside && s.id != 0 && !numbered[[2]int{s.from, s.to}] {
			add(s.id)
		}
	}
	ranges := map[string][2]float64{}
	for _, b := range a.Albums {
		for _, s := range b.Series {
			if _, ok := ranges[s.Name]; !ok {
				from, to := seriesRange(n, s.Name)
				ranges[s.Name] = [2]float64{from, to}
			}
		}
	}
	for _, b := range a.Albums {
		for _, s := range b.Series {
			r := ranges[s.Name]
			seq, err := strconv.ParseFloat(s.Seq, 64)
			switch {
			case err != nil:
			case r[0] == r[1] && r[0] != math.Trunc(r[0]): // "3.5" is the novella 3.5
				if seq == r[0] {
					add(b.ID)
				}
			// Else only whole numbers: "Mistborn 1-3" leaves out the novella 2.5.
			case seq == math.Trunc(seq) && seq >= r[0] && seq <= r[1]:
				add(b.ID)
			}
		}
	}
	return out
}

func bookFloorMB(minutes []int) float64 {
	mb := 0.0
	for _, m := range minutes {
		if m > 0 {
			mb += float64(m) * 0.12
		} else {
			mb += 10
		}
	}
	return mb
}

// AudiobookRank orders audiobook releases: one M4B file with chapters
// first, then MP3 and AAC by bitrate. 0 means the name says nothing.
func AudiobookRank(b Audiobook) int {
	switch {
	case b.Format == "M4B":
		return 100
	case b.Format == "FLAC":
		return 70 // the same narration at many times the size
	case b.Bitrate >= 64 || b.Format == "AAC" && b.Bitrate == 0:
		return 80
	case b.Bitrate > 0:
		return 50
	case b.Format != "":
		return 60
	}
	return 0
}

// ScoreAudiobook rates an audiobook release that holds books of the given
// lengths in minutes (0 for a length unknown).
func ScoreAudiobook(c Candidate, b Audiobook, p Prefs, minutes []int) Verdict {
	var v Verdict
	if r := AudiobookRank(b); r > 0 {
		q := b.Format
		if b.Bitrate > 0 {
			q = strings.TrimSpace(fmt.Sprintf("%s %dk", q, b.Bitrate))
		}
		v.Score += float64(r) * 0.4
		v.Notes = append(v.Notes, fmt.Sprintf("%+.0f %s", float64(r)*0.4, q))
	} else {
		v.Score += 8
		v.Notes = append(v.Notes, "+8 unknown format")
	}
	if b.Abridged {
		v.Rejected = true
		v.Reasons = append(v.Reasons, "abridged")
	}
	if b.Ebook {
		v.Rejected = true
		v.Reasons = append(v.Reasons, "ebook")
	}
	if b.Partial {
		v.Rejected = true
		v.Reasons = append(v.Reasons, "part of a book")
	}
	if len(b.Languages) > 0 && !containsAny(b.Languages, BookLanguages(p.Languages)) {
		v.Rejected = true
		v.Reasons = append(v.Reasons, strings.Join(b.Languages, "/")+" audio")
	}
	// Speech at 16 kbps, less than any audiobook is encoded at, is 0.12 MB
	// a minute: a release under that for its books' length is a sample, an
	// excerpt or a fake. A book of unknown length counts 10 MB.
	if floor := bookFloorMB(minutes); c.Size > 0 && float64(c.Size)/1e6 < floor {
		v.Rejected = true
		v.Reasons = append(v.Reasons, fmt.Sprintf("suspiciously small (%.0f MB, at least %.0f MB expected)", float64(c.Size)/1e6, floor))
	}
	scoreAudio(&v, c, p, "")
	return v
}
