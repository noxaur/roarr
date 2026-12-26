package release

import "testing"

func TestTitleMatchesYearSuffix(t *testing.T) {
	for _, c := range []struct {
		parsed, title string
		year          int
		want          bool
	}{
		{"Cafe 2020", "The Café", 2020, true},
		{"Cafe", "The Café (2020)", 2020, true},
		{"Cafe", "The Café (2020)", 0, false},
		{"Cafe 2021", "Cafe", 2020, false},
		{"Cafe2020", "Cafe", 2020, false},
		{"Cafe 2020 2020", "Cafe", 2020, false},
		{"...", "!", 2020, false},
	} {
		if got := TitleMatches(c.parsed, []string{c.title}, c.year); got != c.want {
			t.Errorf("TitleMatches(%q, %q, %d) = %v, want %v", c.parsed, c.title, c.year, got, c.want)
		}
	}
}
