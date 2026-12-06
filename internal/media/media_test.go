package media

import "testing"

// Every kind must say which indexers carry it, or no search would ever ask one.
func TestEveryKindIsComplete(t *testing.T) {
	for _, k := range Kinds {
		if got, ok := Parse(string(k)); !ok || got != k {
			t.Errorf("Parse(%q) = %q, %v", k, got, ok)
		}
		if len(k.Categories()) == 0 {
			t.Errorf("%s: no categories", k)
		}
	}
	if _, ok := Parse("series"); ok {
		t.Error(`Parse("series") is not a kind`)
	}
}
