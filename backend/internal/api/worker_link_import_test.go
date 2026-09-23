package api

import "testing"

// The shapes are verbatim from a running daemon. This parser is the one
// place a worker name is read, and only to seed the link table for
// workers that predate it.
func TestLegacyParentFromName(t *testing.T) {
	cases := map[string]string{
		"grimoire-resume-b8e8c849-0bed-4f99-bd6d-732e389c6b44": "b8e8c849-0bed-4f99-bd6d-732e389c6b44",
		"grimoire-fork-40924626-e577-4773-a4d5-f09cf03a4b2c":   "40924626-e577-4773-a4d5-f09cf03a4b2c",
		"grimoire-global-d37yly":                               "global-d37yly",
		"cozystack pr #4386 review":                            "",
		"":                                                     "",
		"grimoire-":                                            "",
	}
	for name, want := range cases {
		if got := legacyParentFromName(name); got != want {
			t.Fatalf("legacyParentFromName(%q) = %q, want %q", name, got, want)
		}
	}
}
