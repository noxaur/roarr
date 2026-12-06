package release

import (
	"slices"
	"testing"
)

func TestBooksIn(t *testing.T) {
	herbert := Artist{Names: []string{"Frank Herbert"}, Albums: []Album{
		{ID: 1, Title: "Dune", Series: []InSeries{{Name: "Dune Chronicles", Seq: "1"}}},
		{ID: 2, Title: "Dune Messiah", Series: []InSeries{{Name: "Dune Chronicles", Seq: "2"}}},
		{ID: 3, Title: "Children of Dune", Series: []InSeries{{Name: "Dune Chronicles", Seq: "3"}}},
		{ID: 4, Title: "The Road to Dune", Series: []InSeries{{Name: "Dune Chronicles", Seq: "3.5"}}},
	}}
	king := Artist{Names: []string{"Stephen King"}, Albums: []Album{{ID: 10, Title: "It"}, {ID: 11, Title: "The Shining"}}}
	for _, c := range []struct {
		a     Artist
		name  string
		books []int
	}{
		{herbert, "Frank Herbert - Dune Messiah [M4B]", []int{2}},              // not Dune as well
		{herbert, "Dune by Frank Herbert (Unabridged)", []int{1}},              // title first
		{herbert, "Frank Herbert - Dune Chronicles 1-3", []int{1, 2, 3}},       // range, without the novella 3.5
		{herbert, "Frank Herbert - Dune Chronicles Books 2 to 3", []int{2, 3}}, // words between
		{herbert, "Frank Herbert - Dune Chronicles Complete", []int{1, 2, 3}},  // the whole series
		{herbert, "Frank Herbert - Dune Chronicles 02", []int{2}},              // a number alone
		{king, "Stephen King - It (1986)", []int{10}},
		{king, "Stephen King - The Shining - read it again", []int{11}}, // "it" inside a name is not It
	} {
		if got := c.a.BooksIn(c.name); !slices.Equal(got, c.books) {
			t.Errorf("BooksIn(%q) = %v, want %v", c.name, got, c.books)
		}
	}
}

func TestAuthorIn(t *testing.T) {
	tolkien := Artist{Names: []string{"J.R.R. Tolkien"}}
	for name, want := range map[string]bool{
		"J.R.R. Tolkien - The Hobbit":       true,
		"JRR Tolkien - The Hobbit":          true,
		"Tolkien, J.R.R. - The Hobbit":      true,
		"The Hobbit by Christopher Tolkien": false,
	} {
		if got := tolkien.AuthorIn(name); got != want {
			t.Errorf("AuthorIn(%q) = %v", name, got)
		}
	}
}

func TestParseAudiobook(t *testing.T) {
	for name, want := range map[string]Audiobook{
		"Andy Weir - Project Hail Mary [M4B 64kbps]": {Format: "M4B", Bitrate: 64},
		"Project Hail Mary (Unabridged) MP3 128k":    {Format: "MP3", Bitrate: 128},
		"Project Hail Mary [Abridged]":               {Abridged: true},
		"Andy Weir - Project Hail Mary [ENG / M4A]":  {Format: "AAC"},
	} {
		if got := ParseAudiobook(name); got != want {
			t.Errorf("ParseAudiobook(%q) = %+v, want %+v", name, got, want)
		}
	}
	if !(AudiobookRank(Audiobook{Format: "M4B"}) > AudiobookRank(Audiobook{Format: "MP3", Bitrate: 128}) &&
		AudiobookRank(Audiobook{Format: "MP3", Bitrate: 64}) > AudiobookRank(Audiobook{Format: "MP3", Bitrate: 32})) {
		t.Error("M4B over MP3, and MP3 by bitrate")
	}
}

func TestScoreAudiobookRejects(t *testing.T) {
	p := DefaultPrefs()
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 5e6, Seeders: 10}, Audiobook{Format: "MP3"}, p, 1); !v.Rejected {
		t.Error("a 5 MB book accepted")
	}
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 500e6, Seeders: 10}, Audiobook{Abridged: true}, p, 1); !v.Rejected {
		t.Error("an abridged book accepted")
	}
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 500e6, Seeders: 10}, Audiobook{Format: "M4B"}, p, 1); v.Rejected {
		t.Errorf("a good book rejected: %v", v.Reasons)
	}
}
