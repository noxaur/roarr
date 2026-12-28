package media

import (
	"slices"
	"testing"
)

func TestEveryKindIsComplete(t *testing.T) {
	if !slices.Equal(Kinds, []Kind{TV, Movie}) {
		t.Fatalf("registered kinds: %v", Kinds)
	}
	for name, want := range map[string]struct {
		kind     Kind
		category int
	}{"tv": {TV, 5000}, "movie": {Movie, 2000}} {
		k, ok := Parse(name)
		if !ok || k != want.kind || !slices.Equal(k.Categories(), []int{want.category}) {
			t.Errorf("%q: kind %q categories %v", name, k, k.Categories())
		}
	}
	if _, ok := Parse("series"); ok {
		t.Error(`Parse("series") is not a kind`)
	}
}
