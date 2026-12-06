package release

import (
	"reflect"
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
	// Audible names Herbert's first series after its first book.
	dune := Artist{Names: []string{"Frank Herbert"}, Albums: []Album{
		{ID: 1, Title: "Dune", Series: []InSeries{{Name: "Dune", Seq: "1"}}},
		{ID: 2, Title: "Dune Messiah", Series: []InSeries{{Name: "Dune", Seq: "2"}}},
	}}
	stormlight := Artist{Names: []string{"Brandon Sanderson"}, Albums: []Album{
		{ID: 3, Title: "Oathbringer", Series: []InSeries{{Name: "The Stormlight Archive", Seq: "3"}}},
		{ID: 4, Title: "Dawnshard", Series: []InSeries{{Name: "The Stormlight Archive", Seq: "3.5"}}},
		{ID: 5, Title: "Rhythm of War", Series: []InSeries{{Name: "The Stormlight Archive", Seq: "4"}}},
	}}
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
		{king, "It by Stephen King [M4B]", []int{10}},
		{king, "Stephen King - It M4B", []int{10}},
		{dune, "Frank Herbert - Dune 02 [M4B]", []int{2}}, // book 2 of the series Dune, not the book Dune
		{dune, "Dune 02 - Dune Messiah", []int{2}},        // a folder name
		{dune, "Frank Herbert - Dune (1965)", []int{1}},
		{stormlight, "The Stormlight Archive 3.5 - Dawnshard", []int{4}}, // a novella, not books 3 to 5
		{stormlight, "Brandon Sanderson - Stormlight Archive 3.5 [M4B]", []int{4}},
		{stormlight, "Brandon Sanderson - Stormlight Archive 3-4 [M4B]", []int{3, 5}},
		{king, "King, Stephen - It [M4B]", []int{10}},
		{king, "Shining The Stephen King 2012", []int{11}},              // the article moved to the end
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
		"Andy Weir - Project Hail Mary [ENG / M4A]":  {Format: "AAC", Languages: []string{"English"}},
	} {
		if got := ParseAudiobook(name); !reflect.DeepEqual(got, want) {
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
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 5e6, Seeders: 10}, Audiobook{Format: "MP3"}, p, []int{0}); !v.Rejected {
		t.Error("a 5 MB book accepted")
	}
	// A 16-hour book in 43 MB is an excerpt; in 230 MB (32 kbps) it is whole.
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 43e6, Seeders: 10}, Audiobook{}, p, []int{970}); !v.Rejected {
		t.Error("43 MB accepted for 16 hours")
	}
	// One known length does not drop the floor of a book of unknown length.
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 8e6, Seeders: 10}, Audiobook{}, p, []int{60, 0}); !v.Rejected {
		t.Error("8 MB accepted for an hour and a book of unknown length")
	}
	for name, ebook := range map[string]bool{
		"Andy_Weir_-_Project_Hail_Mary_EPUB_AZW3":    true,
		"Stephen King - The Stand [E-Book]":          true,
		"Project Hail Mary [Audiobook + EPUB]":       false,
		"Project Hail Mary by Andy Weir [ENG / MP3]": false,
	} {
		if got := ParseAudiobook(name).Ebook; got != ebook {
			t.Errorf("%s: ebook %v, want %v", name, got, ebook)
		}
	}
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 230e6, Seeders: 10}, Audiobook{}, p, []int{970}); v.Rejected {
		t.Errorf("230 MB rejected for 16 hours: %v", v.Reasons)
	}
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 500e6, Seeders: 10}, Audiobook{Abridged: true}, p, []int{0}); !v.Rejected {
		t.Error("an abridged book accepted")
	}
	for _, name := range []string{"Frank Herbert - Dune [German M4B]", "Frank Herbert - Dune [German-M4B]"} {
		if b := ParseAudiobook(name); !ScoreAudiobook(Candidate{Title: "x", Size: 500e6, Seeders: 10}, b, p, []int{0}).Rejected {
			t.Errorf("%s accepted for English", name)
		}
		// No languages set means English, as the catalog lists.
		if b := ParseAudiobook(name); !ScoreAudiobook(Candidate{Title: "x", Size: 500e6, Seeders: 10}, b, Prefs{}, []int{0}).Rejected {
			t.Errorf("%s accepted with no languages set", name)
		}
	}
	if b := ParseAudiobook("Project Hail Mary by Andy Weir EPUB"); !b.Ebook || !ScoreAudiobook(Candidate{Title: "x", Size: 500e6, Seeders: 10}, b, p, []int{0}).Rejected {
		t.Error("an ebook accepted")
	}
	for _, name := range []string{"Brandon Sanderson - The Way of Kings (1 of 5) [M4B]", "The Way of Kings [Part 2/3]", "The Way of Kings Part 1 of 2"} {
		if b := ParseAudiobook(name); !b.Partial || !ScoreAudiobook(Candidate{Title: "x", Size: 300e6, Seeders: 10}, b, p, []int{0}).Rejected {
			t.Errorf("%s accepted as a whole book", name)
		}
	}
	if b := ParseAudiobook("John Fowles - The French Lieutenant's Woman [M4B]"); len(b.Languages) > 0 {
		t.Errorf("a language read from the title: %v", b.Languages)
	}
	if v := ScoreAudiobook(Candidate{Title: "x", Size: 500e6, Seeders: 10}, Audiobook{Format: "M4B"}, p, []int{0}); v.Rejected {
		t.Errorf("a good book rejected: %v", v.Reasons)
	}
}
