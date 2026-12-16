package discovery

import "testing"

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
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := containsFold([]byte(c.hay), c.needle); got != c.want {
				t.Errorf("containsFold(%q, %q) = %v, want %v", c.hay, c.needle, got, c.want)
			}
		})
	}
}
