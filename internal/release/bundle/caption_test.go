package bundle

import (
	"slices"
	"testing"
)

func TestCaptionFeatureMask(t *testing.T) {
	a := CaptionFeatures(" The Nebula Part 2 1080p WEB-DL-FOO")
	b := CaptionFeatures(" The 银河 Part 5 720p BluRay-BAR")
	if !slices.Equal(a, b) || !slices.Contains(a, "part # $") || !slices.Contains(a, "@tag") {
		t.Fatalf("%q vs %q", a, b)
	}
	for _, tail := range []string{" Part 2", " The Storm Part 2 of 3", " The Storm Part 1 + Extras", " Only 1", " Extra Material", " WEB Part 2", " Special Features", " Missing Final Minute", " S03 The Storm Part 1"} {
		if span := Caption(tail); span != nil {
			t.Errorf("discarded %q from %q", tail[span[0]:span[1]], tail)
		}
	}
}

func TestContextFeatures(t *testing.T) {
	a := ContextFeatures(" Special Delivery 720p WEB-DL-North")
	b := ContextFeatures(" Special Arrival 1080p BluRay-South")
	if !slices.Equal(a, b) || !slices.Contains(a, "@first=special") || !slices.Contains(a, "@right") {
		t.Fatalf("unmasked or missing context: %q %q", a, b)
	}
	if slices.Equal(a, ContextFeatures(" Delivery Special 1080p WEB")) {
		t.Fatal("lost adjective position")
	}
	for _, tail := range []string{" Special", " Part One", " Special Preview", " Christmas Special", " Extra Material", " Special Arrival + OAD", " A Special Visit Part 2", " The Siege Part 1 of 2"} {
		if m := ContextSpan(tail); m != nil {
			t.Errorf("accepted %q in %q", tail[m[0]:m[1]], tail)
		}
	}
	if m := ContextSpan(" Special Delivery WEB"); m == nil || m[0] != 1 || m[1] != 8 {
		t.Errorf("unexpected removal span %v", m)
	}
}
