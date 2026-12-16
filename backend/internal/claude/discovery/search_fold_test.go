package discovery

import (
	"strings"
	"testing"
)

// containsFold is the per-line pre-filter in the hot search path: it
// decides whether a JSONL line is worth JSON-parsing. Its contract is
// load-bearing for correctness, not just speed: it MUST NOT report false
// (skip a line) for any line whose decoded text would match, or the hit
// is silently lost. The authoritative match in extractMatchedTextLine is
// Unicode-case-insensitive (strings.ToLower), so the pre-filter has to be
// at least as permissive, Cyrillic included — the user searches in
// Russian. These tests pin that contract so a later no-alloc rewrite
// cannot quietly narrow it to ASCII-only folding.
//
// Callers always pass an already-lowercased needle (lowerQ), so every
// case here does too.
func TestContainsFold_Contract(t *testing.T) {
	cases := []struct {
		name   string
		hay    string
		needle string
		want   bool
	}{
		{"empty needle matches anything", "whatever", "", true},
		{"needle longer than haystack", "hi", "hello", false},
		{"ascii case-insensitive", `{"text":"Deploy KUBERNETES now"}`, "kubernetes", true},
		{"ascii no match", `{"text":"nothing here"}`, "kubernetes", false},
		{"match at start", "KubErnetes rest", "kubernetes", true},
		{"match at end", "rest kuberneteS", "kubernetes", true},
		// The user writes in Russian. An uppercase-Cyrillic line must
		// still pre-pass for a lowercase-Cyrillic query, exactly as the
		// authoritative matcher would. This is the case an ASCII-only
		// fold would wrongly skip.
		{"cyrillic case-insensitive", `{"text":"Деплой КЛАСТЕРА готов"}`, "кластера", true},
		{"cyrillic no match", `{"text":"совсем другое"}`, "кластера", false},
		// Multibyte around an ASCII needle must not confuse byte offsets.
		{"ascii needle amid utf8", `текст PR review текст`, "review", true},
		// Non-ASCII runes whose Unicode lowercase IS an ASCII letter must
		// still pre-pass for the ASCII query, exactly as strings.ToLower
		// would. An ASCII-only fold wrongly skips these; the no-alloc fast
		// path must defer them to the Unicode path.
		{"kelvin sign folds to ascii k", "reading 300 K today", "k", true},
		{"capital I with dot folds to ascii i", "İ marks the spot", "i", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := containsFold([]byte(c.hay), c.needle); got != c.want {
				t.Errorf("containsFold(%q, %q) = %v, want %v", c.hay, c.needle, got, c.want)
			}
		})
	}
}

// The pre-filter's one hard safety property: it must never return false
// for a line the authoritative matcher would accept. The authoritative
// matcher is strings.ToLower(text) + substring. This pins that invariant
// across ASCII, Cyrillic, mixed scripts and the folds-to-ASCII runes, so
// the fast path can be trusted to never lose a hit. Over-acceptance (true
// when the reference is false) is allowed: it only costs a JSON parse.
func TestContainsFold_NeverFalseNegativeVsToLower(t *testing.T) {
	hays := []string{
		"Deploy KUBERNETES to the cluster",
		"деплой КЛАСТЕРА в прод",
		"mixed текст with Review and РЕВЬЮ",
		"temperature 300 K and a dotted İ here",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"PR #2729 review done"}]}}`,
		"nothing relevant at all",
		"",
	}
	needles := []string{"kubernetes", "кластера", "review", "ревью", "k", "i", "pr #2729", "zzz-absent", ""}

	for _, hay := range hays {
		for _, raw := range needles {
			needle := strings.ToLower(raw) // callers always pass a lowered needle
			reference := strings.Contains(strings.ToLower(hay), needle)
			got := containsFold([]byte(hay), needle)
			if reference && !got {
				t.Errorf("FALSE NEGATIVE: containsFold(%q, %q)=false but authoritative matcher accepts it", hay, needle)
			}
		}
	}
}
