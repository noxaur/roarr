package bundle

import (
	"slices"
	"strings"
	"testing"
)

func TestStructuralFeatures(t *testing.T) {
	// Random show names and exact episode values must stay out of the vocabulary.
	a := Features("Albatross.S01+S03.1080p.WEB")
	b := Features("Fjord.S08+S11.1080p.WEB")
	if !slices.Equal(a, b) || strings.Contains(strings.Join(a, " "), "albatross") {
		t.Fatalf("leaking literal title or values: %v", a)
	}
	if slices.Equal(a, Features("Fjord.S08-S11.1080p.WEB")) {
		t.Fatal("lost list vs range distinction")
	}
	if !slices.Equal(a, Features("Fjord.Ｓ０８＋Ｓ１１.1080p.WEB")) {
		t.Fatal("fullwidth syntax")
	}
}
