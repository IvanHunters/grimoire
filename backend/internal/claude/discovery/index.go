package discovery

import (
	"bufio"
	"io"
)

// SearchableUnit is one searchable prose fragment extracted from a
// transcript: the user/assistant text of a single JSONL line, tagged
// with the role and the 1-based source line it came from so a snippet
// taken from the cache still points at the right place in the original.
type SearchableUnit struct {
	SourceLine int    `json:"l"`
	Role       string `json:"r"` // "user" | "assistant"
	Text       string `json:"t"`
}

// ExtractSearchable reads a transcript JSONL and returns only its
// searchable prose, one unit per user/assistant line that has text.
// Metadata events and tool-result dumps are dropped, exactly as the live
// scan drops them (both go through extractLineText), so the content cache
// built from this and a direct scan agree on what a session contains.
//
// This is the extraction half of the content cache: the result is far
// smaller than the raw JSONL (no JSON structure, no tool output), which
// is what makes a cache scan read hundreds of MB instead of gigabytes.
func ExtractSearchable(r io.Reader) ([]SearchableUnit, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var units []SearchableUnit
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		role, text, ok := extractLineText(scanner.Bytes())
		if !ok {
			continue
		}
		units = append(units, SearchableUnit{SourceLine: lineNum, Role: role, Text: text})
	}
	return units, scanner.Err()
}
