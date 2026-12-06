// Package media names the kinds of title roarr gets, and the facts a kind
// fixes for every layer: which indexer categories carry it and how it is
// spelled in URLs, JSON and stored state.
package media

// Kind is a kind of title. Its value is the spelling used in URLs
// (/api/{kind}/{id}), the API and the files in /config, so it never changes.
type Kind string

const (
	TV    Kind = "tv"
	Movie Kind = "movie"
	Music Kind = "music"
	// Audiobook titles are authors; their items are books.
	Audiobook Kind = "audiobook"
)

// Kinds lists every kind, in the order roarr shows them.
var Kinds = []Kind{TV, Movie, Music, Audiobook}

// ByCreator reports a kind whose title is a creator (an artist, an author)
// and whose items are works (albums, books): what a release covers, the
// way an episode is for a show.
func (k Kind) ByCreator() bool { return k == Music || k == Audiobook }

// Parse returns the kind spelled s.
func Parse(s string) (Kind, bool) {
	for _, k := range Kinds {
		if string(k) == s {
			return k, true
		}
	}
	return "", false
}

// Categories are the Newznab categories a query for this kind names. An
// indexer is asked when it carries any of their top-level groups (Carries).
func (k Kind) Categories() []int {
	switch k {
	case Movie:
		return []int{2000}
	case TV:
		return []int{5000}
	case Music:
		return []int{3000}
	case Audiobook:
		// Audio/Audiobook first, then Audio, Books and Other: public
		// trackers file most audiobooks under Other or Books, next to
		// ebooks. The matcher tells books from music, and ebooks are
		// rejected by name.
		return []int{3030, 3000, 7000, 8000}
	}
	return nil
}
