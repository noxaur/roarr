// Package media names the kinds of title roarr gets, and the facts a kind
// fixes for every layer: which indexer categories carry it and how it is
// spelled in URLs, JSON and stored state.
package media

import "slices"

// Kind is a kind of title. Its value is the spelling used in URLs
// (/api/{kind}/{id}), the API and the files in /config, so it never changes.
type Kind string

const (
	TV    Kind = "tv"
	Movie Kind = "movie"
)

// Kinds lists every kind, in the order roarr shows them.
var Kinds = []Kind{TV, Movie}

func (k Kind) Valid() bool { return slices.Contains(Kinds, k) }

// Parse returns the kind spelled s.
func Parse(s string) (Kind, bool) {
	k := Kind(s)
	if k.Valid() {
		return k, true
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
	}
	return nil
}
