package media

import "testing"

// Every kind must say which indexers carry it, or no search would ever ask one.
func TestEveryKindIsComplete(t *testing.T) {
	for _, k := range Kinds {
		if got, ok := Parse(string(k)); !ok || got != k {
			t.Errorf("Parse(%q) = %q, %v", k, got, ok)
		}
		lo, hi, query := k.Categories()
		if lo <= 0 || hi <= lo || len(query) == 0 || query[0] < lo || query[0] >= hi {
			t.Errorf("%s: categories [%d, %d) %v", k, lo, hi, query)
		}
	}
	if _, ok := Parse("series"); ok {
		t.Error(`Parse("series") is not a kind`)
	}
}
