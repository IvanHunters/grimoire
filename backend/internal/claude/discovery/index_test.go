package discovery

import (
	"strings"
	"testing"
)

func TestExtractSearchable_KeepsProseDropsNoise(t *testing.T) {
	// Mixed transcript: metadata, a user string message, an assistant
	// text+tool_use array, and a user tool_result dump. Only the real
	// prose (user line 3, assistant text on line 4) is searchable.
	jsonl := strings.Join([]string{
		`{"type":"permission-mode","mode":"bypassPermissions"}`,
		`{"type":"file-history-snapshot","content":"metadata noise"}`,
		`{"type":"user","message":{"role":"user","content":"deploy kubernetes now"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"rolling it out"},{"type":"tool_use","name":"bash"}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"huge git diff dump"}]}}`,
	}, "\n") + "\n"

	units, err := ExtractSearchable(strings.NewReader(jsonl))
	if err != nil {
		t.Fatalf("ExtractSearchable: %v", err)
	}
	if len(units) != 2 {
		t.Fatalf("expected 2 searchable units (user prose + assistant text), got %d: %#v", len(units), units)
	}

	if units[0].Role != "user" || units[0].SourceLine != 3 || units[0].Text != "deploy kubernetes now" {
		t.Errorf("unit[0] = %#v, want user/line3/\"deploy kubernetes now\"", units[0])
	}
	if units[1].Role != "assistant" || units[1].SourceLine != 4 {
		t.Errorf("unit[1] = %#v, want assistant/line4", units[1])
	}
	// tool_use and tool_result text must not leak into the searchable prose.
	for _, u := range units {
		if strings.Contains(u.Text, "git diff dump") || strings.Contains(u.Text, "bash") {
			t.Errorf("tool output leaked into searchable text: %q", u.Text)
		}
	}
}

// The cache and the live scan must agree on what a line contains: both
// run through extractLineText. This pins that a line the live matcher
// would surface for a query is present verbatim in the extracted units
// (so a cache scan over the same text finds the same match).
func TestExtractSearchable_AgreesWithLiveMatch(t *testing.T) {
	line := []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"the KUBERNETES rollout finished"}]}}`)

	units, err := ExtractSearchable(strings.NewReader(string(line) + "\n"))
	if err != nil {
		t.Fatalf("ExtractSearchable: %v", err)
	}
	if len(units) != 1 {
		t.Fatalf("expected 1 unit, got %d", len(units))
	}

	// The live matcher finds "kubernetes" (case-insensitive) in this line.
	role, _, ok := extractMatchedTextLine(line, "kubernetes")
	if !ok {
		t.Fatal("live matcher unexpectedly missed the term")
	}
	// The same term must be findable in the cached unit's text with the
	// same case-insensitive substring semantics.
	if role != units[0].Role {
		t.Errorf("role mismatch: live %q vs cached %q", role, units[0].Role)
	}
	if !strings.Contains(strings.ToLower(units[0].Text), "kubernetes") {
		t.Errorf("cached text %q does not contain the term the live matcher found", units[0].Text)
	}
}

func TestExtractSearchable_Empty(t *testing.T) {
	units, err := ExtractSearchable(strings.NewReader(""))
	if err != nil {
		t.Fatalf("ExtractSearchable: %v", err)
	}
	if len(units) != 0 {
		t.Fatalf("expected no units for empty input, got %d", len(units))
	}
}
