package model

import (
	"strings"
	"testing"
)

// A generated value has its length, letters and digits alone, and at least its minimums of each;
// over many values every character of the set comes up (none is left out by the draw).
func TestAGeneratedValueKeepsItsRules(t *testing.T) {
	t.Parallel()
	seen := map[rune]bool{}
	for _, g := range []Generate{
		{Length: 24, MinUpper: 2, MinLower: 2, MinDigits: 2},
		{Length: 12, MinUpper: 4, MinLower: 4, MinDigits: 4}, // the minimums are the whole length
		{Length: 12},
		{Length: 128, MinDigits: 100},
	} {
		for range 300 {
			v, err := g.New()
			if err != nil {
				t.Fatal(err)
			}
			if len(v) != g.Length {
				t.Fatalf("%+v: %q", g, v)
			}
			var u, l, d int
			for _, c := range v {
				seen[c] = true
				switch {
				case strings.ContainsRune(upper, c):
					u++
				case strings.ContainsRune(lower, c):
					l++
				case strings.ContainsRune(digits, c):
					d++
				default:
					t.Fatalf("%+v: %q holds %q", g, v, c)
				}
			}
			if u < g.MinUpper || l < g.MinLower || d < g.MinDigits {
				t.Fatalf("%+v: %q", g, v)
			}
		}
	}
	if len(seen) != len(upper+lower+digits) {
		t.Fatalf("%d characters of %d came up", len(seen), len(upper+lower+digits))
	}
}

// Its bounds, both sides of each.
func TestAGenerateOutOfBoundsIsRefused(t *testing.T) {
	t.Parallel()
	for g, ok := range map[Generate]bool{
		{Length: 11}:  false,
		{Length: 12}:  true,
		{Length: 128}: true,
		{Length: 129}: false,
		{Length: 12, MinUpper: 5, MinLower: 4, MinDigits: 4}: false,
		{Length: 13, MinUpper: 5, MinLower: 4, MinDigits: 4}: true,
		{Length: 12, MinUpper: -1}:                           false,
	} {
		_, err := g.New()
		if (err == nil) != ok {
			t.Errorf("%+v: %v", g, err)
		}
	}
}
