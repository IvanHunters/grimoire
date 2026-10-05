package compact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// Synthetic transcript covering the patterns Compact must preserve:
//   - ai-title metadata line (no message body)
//   - assistant turn with text + tool_use
//   - user turn with tool_result (long content; must be evicted)
//   - recent user turn with tool_result that must STAY
//   - tool_use_id pairing across line boundaries
//
// Build by hand to keep the test hermetic — no dependency on real
// transcripts.
func writeFixture(t *testing.T, dir string, lines []map[string]any) string {
	t.Helper()
	path := filepath.Join(dir, "fixture.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create fixture: %v", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close fixture: %v", err)
		}
	}()
	enc := json.NewEncoder(f)
	for _, m := range lines {
		if err := enc.Encode(m); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}
	return path
}

func TestCompact_PreservesRecentEvictsOld(t *testing.T) {
	dir := t.TempDir()
	bigOld := strings.Repeat("A", 5000)
	bigRecent := strings.Repeat("B", 5000)

	fixture := []map[string]any{
		{"type": "ai-title", "aiTitle": "test", "sessionId": "s1"},
		{
			"type":      "assistant",
			"uuid":      "u1",
			"sessionId": "s1",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "reading file"},
					map[string]any{"type": "tool_use", "id": "tool_old", "name": "Read", "input": map[string]any{"file_path": "/a.go"}},
				},
			},
		},
		{
			"type":      "user",
			"uuid":      "u2",
			"sessionId": "s1",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "tool_old", "content": bigOld},
				},
			},
			"toolUseResult": map[string]any{"summary": "huge mirror"},
		},
		{
			"type":      "assistant",
			"uuid":      "u3",
			"sessionId": "s1",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "tool_use", "id": "tool_recent", "name": "Bash", "input": map[string]any{"command": "ls"}},
				},
			},
		},
		{
			"type":      "user",
			"uuid":      "u4",
			"sessionId": "s1",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "tool_recent", "content": bigRecent},
				},
			},
		},
	}

	path := writeFixture(t, dir, fixture)
	var ledger bytes.Buffer
	res, err := Compact(path, Options{KeepRecentToolResults: 1, MaxStubBytes: 50, DropToolUseResultMirror: true}, &ledger)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}

	if res.Stats.ToolResults != 2 {
		t.Errorf("ToolResults: got %d, want 2", res.Stats.ToolResults)
	}
	if res.Stats.ToolResultsEvicted != 1 {
		t.Errorf("ToolResultsEvicted: got %d, want 1", res.Stats.ToolResultsEvicted)
	}
	if res.Stats.BytesAfter >= res.Stats.BytesBefore {
		t.Errorf("BytesAfter (%d) should be < BytesBefore (%d)", res.Stats.BytesAfter, res.Stats.BytesBefore)
	}
	if _, err := os.Stat(res.Stats.ArchivePath); err != nil {
		t.Errorf("archive not created at %s: %v", res.Stats.ArchivePath, err)
	}

	// Re-read compacted file and check invariants.
	out, err := readLines(path)
	if err != nil {
		t.Fatalf("read compacted: %v", err)
	}
	if len(out) != len(fixture) {
		t.Fatalf("line count changed from %d to %d", len(fixture), len(out))
	}

	// Line 2 (old tool_result) — content must be evicted to a stub,
	// tool_use_id intact, and toolUseResult mirror gone.
	var line2 map[string]any
	if err := json.Unmarshal([]byte(out[2]), &line2); err != nil {
		t.Fatalf("unmarshal line2: %v", err)
	}
	if _, ok := line2["toolUseResult"]; ok {
		t.Errorf("toolUseResult should have been dropped on evicted line")
	}
	c := line2["message"].(map[string]any)["content"].([]any)[0].(map[string]any)
	if c["tool_use_id"] != "tool_old" {
		t.Errorf("tool_use_id lost: %v", c["tool_use_id"])
	}
	body := c["content"].(string)
	if strings.Contains(body, bigOld) {
		t.Errorf("evicted body still contains original payload")
	}
	if !isEvictedStub(body) {
		t.Errorf("evicted body missing stub marker: %s", body)
	}

	// Line 4 (recent tool_result) — must be untouched.
	var line4 map[string]any
	if err := json.Unmarshal([]byte(out[4]), &line4); err != nil {
		t.Fatalf("unmarshal line4: %v", err)
	}
	c4 := line4["message"].(map[string]any)["content"].([]any)[0].(map[string]any)
	if c4["content"].(string) != bigRecent {
		t.Errorf("recent tool_result modified (should stay verbatim)")
	}

	// Line 0 (ai-title) — must be untouched.
	var line0 map[string]any
	if err := json.Unmarshal([]byte(out[0]), &line0); err != nil {
		t.Fatalf("unmarshal line0: %v", err)
	}
	if line0["aiTitle"] != "test" {
		t.Errorf("ai-title line was modified")
	}

	// Ledger sanity: should mention both tool calls by name + target.
	led := ledger.String()
	if !strings.Contains(led, "Read") || !strings.Contains(led, "/a.go") {
		t.Errorf("ledger missing Read entry: %s", led)
	}
	if !strings.Contains(led, "Bash") || !strings.Contains(led, "ls") {
		t.Errorf("ledger missing Bash entry: %s", led)
	}
}

func TestCompact_NoEvictionWhenUnderWindow(t *testing.T) {
	dir := t.TempDir()
	fixture := []map[string]any{
		{
			"type":      "assistant",
			"sessionId": "s1",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "tool_use", "id": "t1", "name": "Read", "input": map[string]any{"file_path": "/x"}},
				},
			},
		},
		{
			"type":      "user",
			"sessionId": "s1",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "small"},
				},
			},
		},
	}
	path := writeFixture(t, dir, fixture)
	res, err := Compact(path, Options{KeepRecentToolResults: 10}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.Stats.ToolResultsEvicted != 0 {
		t.Errorf("nothing should be evicted; got %d", res.Stats.ToolResultsEvicted)
	}
}

// Dropping a whole event that sits IN the parentUuid chain must splice
// it out and re-point its child at the nearest surviving ancestor, not
// leave a dangling parentUuid. A broken chain makes claude --resume lose
// the conversation ("session started fresh"). Regression guard for the
// incident where compacting a 35MB session dropped 115 chain links and
// the resumed worker had no context.
func TestCompact_ChainRepairOnDrop(t *testing.T) {
	dir := t.TempDir()
	fixture := []map[string]any{
		{"type": "assistant", "uuid": "A", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "hi"},
		}}},
		// droppable meta event sitting between the two turns
		{"type": "mode", "uuid": "M", "parentUuid": "A", "mode": "default"},
		{"type": "user", "uuid": "U", "parentUuid": "M", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "continue"},
		}}},
	}
	path := writeFixture(t, dir, fixture)

	res, err := Compact(path, Options{DropMetaSidecar: true, KeepRecentToolResults: 10}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.Stats.MetaSidecarDropped != 1 {
		t.Fatalf("expected 1 meta-sidecar dropped, got %d", res.Stats.MetaSidecarDropped)
	}

	lines, err := readLines(path)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	parentByUUID := map[string]string{}
	for _, line := range lines {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		u, _ := m["uuid"].(string)
		if u != "" {
			ids[u] = true
		}
		if p, ok := m["parentUuid"].(string); ok {
			parentByUUID[u] = p
		}
	}
	if ids["M"] {
		t.Fatal("meta event M must be dropped")
	}
	if parentByUUID["U"] != "A" {
		t.Fatalf("U.parentUuid must be spliced to A (was M), got %q", parentByUUID["U"])
	}
	for u, p := range parentByUUID {
		if p != "" && !ids[p] {
			t.Fatalf("dangling parentUuid %q on %q (chain break)", p, u)
		}
	}
}

// Pasted screenshots (inline image blocks in user/assistant messages, NOT
// inside a tool_result) are the heaviest single thing a transcript carries
// and the main reason a small-looking session fills the context window.
// Compaction must evict the old ones to a stub while keeping the most
// recent KeepRecentImages verbatim.
func TestCompact_EvictsOldInlineImages(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("A", 5000)
	img := func(data string) map[string]any {
		return map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": "image/png", "data": data,
		}}
	}
	fixture := []map[string]any{
		{"type": "user", "uuid": "U1", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "old shot"}, img(big),
		}}},
		{"type": "user", "uuid": "U2", "parentUuid": "U1", "message": map[string]any{"role": "user", "content": []any{
			img(big),
		}}},
		{"type": "user", "uuid": "U3", "parentUuid": "U2", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "recent shot"}, img(big),
		}}},
	}
	path := writeFixture(t, dir, fixture)

	res, err := Compact(path, Options{KeepRecentImages: 1}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.Stats.ImagesEvicted != 2 {
		t.Fatalf("ImagesEvicted = %d, want 2 (U1,U2 evicted, U3 kept)", res.Stats.ImagesEvicted)
	}

	lines, err := readLines(path)
	if err != nil {
		t.Fatal(err)
	}
	imagesLeft := 0
	keptBig := false
	for _, l := range lines {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) != nil {
			continue
		}
		if strings.Contains(l, big) {
			keptBig = true // only the kept image still carries the payload
		}
		msg, _ := m["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, b := range content {
			if bm, ok := b.(map[string]any); ok && bm["type"] == "image" {
				imagesLeft++
			}
		}
	}
	if imagesLeft != 1 {
		t.Errorf("imagesLeft = %d, want 1 (only the most recent)", imagesLeft)
	}
	if !keptBig {
		t.Error("the kept recent image lost its payload")
	}
}

// Several images in ONE message must evict correctly: eviction mutates the
// block in place (image -> text at the same index), so a second image in
// the same message keeps its index. Guards the index-aliasing assumption.
func TestCompact_EvictsMultipleImagesInOneMessage(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("Z", 5000)
	img := func() map[string]any {
		return map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": "image/png", "data": big,
		}}
	}
	fixture := []map[string]any{
		{"type": "user", "uuid": "U1", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "three shots"}, img(), img(), img(),
		}}},
	}
	path := writeFixture(t, dir, fixture)

	res, err := Compact(path, Options{KeepRecentImages: 1}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.Stats.ImagesEvicted != 2 {
		t.Fatalf("ImagesEvicted = %d, want 2", res.Stats.ImagesEvicted)
	}
	lines, _ := readLines(path)
	imagesLeft := strings.Count(strings.Join(lines, "\n"), `"type":"image"`)
	if imagesLeft != 1 {
		t.Errorf("imagesLeft = %d, want 1", imagesLeft)
	}
}

// Compaction must NOT drop ai-title events, even with DropMetaSidecar on.
// They are how the session gets its display name (last ai-title wins in
// discovery.ReadHeader); dropping them silently renames every compacted
// session to its first user prompt. Other meta events still drop.
func TestCompact_PreservesAITitle(t *testing.T) {
	dir := t.TempDir()
	fixture := []map[string]any{
		{"type": "ai-title", "uuid": "T1", "aiTitle": "мап flokinet", "sessionId": "s1"},
		{"type": "mode", "uuid": "M", "parentUuid": "T1", "mode": "default"},
		{"type": "assistant", "uuid": "A", "parentUuid": "M", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "hi"},
		}}},
	}
	path := writeFixture(t, dir, fixture)

	res, err := Compact(path, Options{DropMetaSidecar: true, KeepRecentToolResults: 10}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.Stats.MetaSidecarDropped != 1 { // only the mode event, not ai-title
		t.Fatalf("expected 1 meta-sidecar dropped (mode only), got %d", res.Stats.MetaSidecarDropped)
	}

	lines, err := readLines(path)
	if err != nil {
		t.Fatal(err)
	}
	foundTitle := false
	for _, line := range lines {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["type"] == "ai-title" && m["aiTitle"] == "мап flokinet" {
			foundTitle = true
		}
		if m["type"] == "mode" {
			t.Fatal("mode meta event must still be dropped")
		}
	}
	if !foundTitle {
		t.Fatal("ai-title event was dropped; compacted session would lose its name")
	}
}

// A compact that evicts/drops nothing must be a TRUE no-op: no archive
// sidecar created, source left byte-identical, Stats.NoChange set.
// Regression guard for repeated "Compact" clicks piling up identical
// multi-MB archives on an already-minimal transcript.
func TestCompact_NoOpWhenNothingToEvict(t *testing.T) {
	dir := t.TempDir()
	fixture := []map[string]any{
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "hello, nothing evictable here"},
		}}},
		{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "small"},
		}}},
	}
	path := writeFixture(t, dir, fixture)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	res, err := Compact(path, Options{KeepRecentToolResults: 10}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !res.Stats.NoChange {
		t.Errorf("expected NoChange=true on a no-op compact")
	}
	if res.Stats.ArchivePath != "" {
		t.Errorf("no-op compact must not set ArchivePath, got %q", res.Stats.ArchivePath)
	}
	if archives, _ := filepath.Glob(filepath.Join(dir, "*.archive.*")); len(archives) != 0 {
		t.Errorf("no-op compact must not create archive sidecars, found %v", archives)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("no-op compact must leave source byte-identical")
	}
}

// Write tool_use with a large `content` field must be evicted to a
// sentinel-tagged stub, while small fields (file_path) stay verbatim.
// This is the symmetry fix for the original gap where only tool_result
// was shrunk.
func TestCompact_EvictsLargeToolUseInput(t *testing.T) {
	dir := t.TempDir()
	huge := strings.Repeat("X", 5000)

	fixture := []map[string]any{
		{
			"type": "assistant", "sessionId": "s1",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type": "tool_use", "id": "t_old", "name": "Write",
						"input": map[string]any{"file_path": "/foo.go", "content": huge},
					},
				},
			},
		},
		{
			"type": "user", "sessionId": "s1",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t_old", "content": "ok"},
				},
			},
		},
		// recent tool_use that must stay
		{
			"type": "assistant", "sessionId": "s1",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type": "tool_use", "id": "t_recent", "name": "Write",
						"input": map[string]any{"file_path": "/bar.go", "content": huge},
					},
				},
			},
		},
		{
			"type": "user", "sessionId": "s1",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "t_recent", "content": "ok"},
				},
			},
		},
	}
	path := writeFixture(t, dir, fixture)
	res, err := Compact(path, Options{KeepRecentToolUses: 1, LargeFieldBytes: 100}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.Stats.ToolUsesEvicted != 1 {
		t.Errorf("ToolUsesEvicted: got %d, want 1", res.Stats.ToolUsesEvicted)
	}

	out, _ := readLines(path)
	var line0 map[string]any
	if err := json.Unmarshal([]byte(out[0]), &line0); err != nil {
		t.Fatalf("unmarshal line0: %v", err)
	}
	input := line0["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["input"].(map[string]any)
	if input["file_path"] != "/foo.go" {
		t.Errorf("file_path lost: %v", input["file_path"])
	}
	contentStr := input["content"].(string)
	if strings.Contains(contentStr, huge) {
		t.Errorf("content field not evicted, still contains payload")
	}
	if !isEvictedStub(contentStr) {
		t.Errorf("content stub missing sentinel marker: %s", contentStr)
	}

	// Recent tool_use untouched.
	var line2 map[string]any
	if err := json.Unmarshal([]byte(out[2]), &line2); err != nil {
		t.Fatalf("unmarshal line2: %v", err)
	}
	recentInput := line2["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["input"].(map[string]any)
	if recentInput["content"].(string) != huge {
		t.Errorf("recent tool_use input was modified")
	}
}

// tool_result with an array-of-blocks content (text + image) must
// produce a stub that captures both text and a placeholder for the
// image source data without dragging the base64 along.
func TestCompact_EvictsImageInToolResult(t *testing.T) {
	dir := t.TempDir()
	b64 := strings.Repeat("Z", 4000)

	fixture := []map[string]any{
		// OLD pair with image — should be evicted.
		{
			"type": "assistant", "sessionId": "s1",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "t1", "name": "Read", "input": map[string]any{"file_path": "/img.png"}},
			}},
		},
		{
			"type": "user", "sessionId": "s1",
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{
					"type": "tool_result", "tool_use_id": "t1",
					"content": []any{
						map[string]any{"type": "text", "text": "screenshot follows"},
						map[string]any{"type": "image", "source": map[string]any{
							"type": "base64", "media_type": "image/png", "data": b64,
						}},
					},
				},
			}},
		},
		// RECENT pair — keeps the window full so the old one gets evicted.
		{
			"type": "assistant", "sessionId": "s1",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "t2", "name": "Read", "input": map[string]any{"file_path": "/x.txt"}},
			}},
		},
		{
			"type": "user", "sessionId": "s1",
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": "ok"},
			}},
		},
	}
	path := writeFixture(t, dir, fixture)
	res, err := Compact(path, Options{KeepRecentToolResults: 1, MaxStubBytes: 60}, nil)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.Stats.ToolResultsEvicted != 1 {
		t.Errorf("ToolResultsEvicted: got %d, want 1", res.Stats.ToolResultsEvicted)
	}

	out, _ := readLines(path)
	if strings.Contains(out[1], b64) {
		t.Errorf("base64 payload still present after eviction")
	}
	var line1 map[string]any
	if err := json.Unmarshal([]byte(out[1]), &line1); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	body := line1["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["content"].(string)
	if !isEvictedStub(body) {
		t.Errorf("missing sentinel: %s", body)
	}
	// The size recorded in the stub must reflect the base64 bytes we
	// accounted for, not just the text length.
	if got := parseStubOriginalSize(body); got < 4000 {
		t.Errorf("stub size %d should include the image payload: %s", got, body)
	}
}

// Compacting a file that's already been compacted must be a no-op for
// the evicted blocks — no "stub inside stub". Counters reflect that
// nothing was re-evicted.
func TestCompact_IsIdempotentOnEvictedBlocks(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("A", 5000)
	fixture := []map[string]any{
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "Read", "input": map[string]any{"file_path": "/x"}},
		}}},
		{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": big},
		}}},
	}
	// Add a second pair so KeepRecentToolResults=1 has something to keep.
	fixture = append(fixture,
		map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t2", "name": "Read", "input": map[string]any{"file_path": "/y"}},
		}}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": "small"},
		}}},
	)
	path := writeFixture(t, dir, fixture)
	r1, err := Compact(path, Options{KeepRecentToolResults: 1, MaxStubBytes: 50, KeepArchives: 5}, nil)
	if err != nil {
		t.Fatalf("first compact: %v", err)
	}
	if r1.Stats.ToolResultsEvicted != 1 {
		t.Errorf("first pass should evict 1, got %d", r1.Stats.ToolResultsEvicted)
	}
	beforeSize, _ := os.Stat(path)

	r2, err := Compact(path, Options{KeepRecentToolResults: 1, MaxStubBytes: 50, KeepArchives: 5}, nil)
	if err != nil {
		t.Fatalf("second compact: %v", err)
	}
	if r2.Stats.ToolResultsEvicted != 0 {
		t.Errorf("second pass must not re-evict; got %d", r2.Stats.ToolResultsEvicted)
	}
	if r2.Stats.AlreadyEvictedSkipped == 0 {
		t.Errorf("second pass should report AlreadyEvictedSkipped > 0")
	}
	afterSize, _ := os.Stat(path)
	// File should not grow on a no-op compact (sentinel-on-sentinel
	// would have inflated it).
	if afterSize.Size() > beforeSize.Size() {
		t.Errorf("idempotent compact inflated file: %d to %d", beforeSize.Size(), afterSize.Size())
	}
}

// utf8SafeTail must never return a string with a broken multibyte
// prefix. Pick a Russian (Cyrillic) text where every char is 2 bytes,
// then request a tail whose natural cut would land inside a rune.
func TestUTF8SafeTail(t *testing.T) {
	// "Привет!" = П(2) р(2) и(2) в(2) е(2) т(2) !(1) = 13 bytes
	s := "Привет!"
	for n := 1; n <= len(s); n++ {
		got := utf8SafeTail(s, n)
		if !utf8.ValidString(got) {
			t.Errorf("utf8SafeTail(%q, %d) = %q (invalid UTF-8)", s, n, got)
		}
	}
}

// Concurrent Compact calls on the same path must serialise — otherwise
// they'd race on archive creation and rename(). Race detector run will
// catch any unsynchronised mutation.
func TestCompact_PathLockSerialises(t *testing.T) {
	dir := t.TempDir()
	fixture := []map[string]any{
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "Read", "input": map[string]any{"file_path": "/x"}},
		}}},
		{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": strings.Repeat("Q", 2000)},
		}}},
	}
	path := writeFixture(t, dir, fixture)

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Compact(path, Options{KeepRecentToolResults: 1, KeepArchives: 10}, nil)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent compact returned err: %v", err)
		}
	}
	// File must still be valid JSONL.
	out, err := readLines(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for i, line := range out {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Errorf("line %d corrupted by race: %v", i, err)
		}
	}
}

// Archive rotation keeps only the newest N archives. Older ones with
// earlier timestamps in their filename get deleted.
func TestCompact_PrunesOldArchives(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "s.jsonl")
	if err := os.WriteFile(source, []byte("{\"type\":\"x\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Plant five fake archive siblings with sortable timestamps.
	stamps := []string{"20260101T000001Z", "20260102T000001Z", "20260103T000001Z", "20260104T000001Z", "20260105T000001Z"}
	for _, ts := range stamps {
		fp := source + ".archive." + ts + ".jsonl"
		if err := os.WriteFile(fp, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	n := pruneArchives(source, 2)
	if n != 3 {
		t.Errorf("pruned %d, want 3", n)
	}
	matches, _ := filepath.Glob(source + ".archive.*.jsonl")
	if len(matches) != 2 {
		t.Errorf("after prune: %d archives left, want 2", len(matches))
	}
	// The TWO surviving must be the latest timestamps.
	sort.Strings(matches)
	if !strings.Contains(matches[0], "20260104") || !strings.Contains(matches[1], "20260105") {
		t.Errorf("wrong archives survived: %v", matches)
	}
}

// Ledger must include a Conversation turns section with user/assistant
// text — that's the highest-signal content for restoring context after
// a compact, and the original ledger only captured tool calls.
func TestCompact_LedgerIncludesConversationTurns(t *testing.T) {
	dir := t.TempDir()
	fixture := []map[string]any{
		{
			"type": "user", "timestamp": "2026-06-14T10:00:00Z",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "Please fix the off-by-one in handler.go"},
				},
			},
		},
		{
			"type": "assistant", "timestamp": "2026-06-14T10:00:05Z",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "Found it, applying the patch now."},
					map[string]any{"type": "tool_use", "id": "t1", "name": "Edit", "input": map[string]any{
						"file_path": "/handler.go", "old_string": "i <= n", "new_string": "i < n",
					}},
				},
			},
		},
	}
	path := writeFixture(t, dir, fixture)
	var ledger strings.Builder
	if _, err := Compact(path, Options{}, &ledger); err != nil {
		t.Fatal(err)
	}
	led := ledger.String()
	if !strings.Contains(led, "Conversation turns") {
		t.Errorf("ledger missing turns section: %s", led)
	}
	if !strings.Contains(led, "off-by-one") {
		t.Errorf("ledger missing user text: %s", led)
	}
	if !strings.Contains(led, "applying the patch") {
		t.Errorf("ledger missing assistant text: %s", led)
	}
}

func TestCompact_HandlesMalformedLineGracefully(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.jsonl")
	// Mix valid and invalid lines.
	content := `{"type":"ai-title","sessionId":"s1"}
not valid json at all
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/a"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + strings.Repeat("X", 1000) + `"}]}}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := Compact(path, Options{KeepRecentToolResults: 0}, nil)
	if err != nil {
		t.Fatalf("Compact should tolerate malformed lines: %v", err)
	}
	// Confirm the malformed line survived verbatim.
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read out: %v", err)
	}
	if !strings.Contains(string(out), "not valid json at all") {
		t.Errorf("malformed line was dropped")
	}
}

// ─── stub re-compression ───────────────────────────────────────────

// legacyStub reproduces the verbose stub format written by earlier
// versions of this package. Real transcripts are full of them: the
// header alone runs ~115 bytes and repeats tool_use_id, which is
// already present as a sibling field. On a 270-byte payload the stub
// ended up LARGER than the content it replaced.
func legacyStub(origSize int, toolUseID, tail string) string {
	return fmt.Sprintf("%s — original %d bytes, tool_use_id=%s. Tail follows.]\n%s",
		EvictedMarker, origSize, toolUseID, tail)
}

// legacyFieldStub reproduces the verbose tool_use input-field stub.
func legacyFieldStub(field string, origSize int, tail string) string {
	return fmt.Sprintf("%s — %s field, %d bytes evicted. Tail follows.]\n%s",
		EvictedMarker, field, origSize, tail)
}

func stubbedFixture(t *testing.T, dir string, n int, tailLen int) string {
	t.Helper()
	lines := []map[string]any{{"type": "ai-title", "aiTitle": "test", "sessionId": "s1"}}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("toolu_%030d", i)
		lines = append(lines, map[string]any{
			"type": "assistant", "uuid": fmt.Sprintf("a%d", i), "sessionId": "s1",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": id, "name": "Read",
					"input": map[string]any{"file_path": "/a.go"}},
			}},
		})
		lines = append(lines, map[string]any{
			"type": "user", "uuid": fmt.Sprintf("u%d", i), "sessionId": "s1",
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": id,
					"content": legacyStub(270, id, strings.Repeat("T", tailLen))},
			}},
		})
	}
	return writeFixture(t, dir, lines)
}

// firstToolResultContent returns the content string of the first
// tool_result block found in the transcript at path.
func firstToolResultContent(t *testing.T, path string) string {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(readFileString(t, path)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		msg, ok := m["message"].(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		for _, b := range blocks {
			blk, ok := b.(map[string]any)
			if !ok || blk["type"] != "tool_result" {
				continue
			}
			s, _ := blk["content"].(string)
			return s
		}
	}
	t.Fatalf("no tool_result found in %s", path)
	return ""
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// A transcript already fully evicted by an older compact must still be
// shrinkable: the verbose headers are pure overhead and the retained
// tail is tunable. Without this, repeated Compact runs report success
// while freeing nothing, which is exactly what a long-lived session
// hits once every tool_result is a stub.
func TestCompact_RecompressesLegacyStubs(t *testing.T) {
	dir := t.TempDir()
	path := stubbedFixture(t, dir, 20, 200)
	before := fileSize(t, path)

	res, err := Compact(path, Options{
		KeepRecentToolResults: 2,
		RecompressStubs:       true,
		RestubTailBytes:       40,
	}, nil)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}

	if res.Stats.StubsRecompressed == 0 {
		t.Fatalf("expected legacy stubs to be re-compressed, got 0")
	}
	if after := fileSize(t, path); after >= before {
		t.Errorf("file did not shrink: before=%d after=%d", before, after)
	}

	got := firstToolResultContent(t, path)
	if !isEvictedStub(got) {
		t.Errorf("re-compressed stub no longer detectable as evicted: %q", got)
	}
	if strings.Contains(got, "by grimoire compact") {
		t.Errorf("verbose legacy header survived: %q", got)
	}
	if len(got) > 100 {
		t.Errorf("re-compressed stub still bulky (%d bytes): %q", len(got), got)
	}
}

// The tail is the only lossy knob here, so a caller must be able to
// drop it entirely when the ledger already holds the detail.
func TestCompact_RecompressStubsCanDropTail(t *testing.T) {
	dir := t.TempDir()
	path := stubbedFixture(t, dir, 5, 200)

	if _, err := Compact(path, Options{
		KeepRecentToolResults: 0,
		RecompressStubs:       true,
		RestubTailBytes:       0,
	}, nil); err != nil {
		t.Fatalf("compact: %v", err)
	}

	got := firstToolResultContent(t, path)
	if strings.Contains(got, "\n") {
		t.Errorf("tail survived despite RestubTailBytes=0: %q", got)
	}
	if !isEvictedStub(got) {
		t.Errorf("stub lost its sentinel: %q", got)
	}
}

// Re-compression must be monotonic: running it against stubs that are
// already minimal has to be a no-op, otherwise repeated Compact clicks
// would rewrite (and re-archive) the transcript forever.
func TestCompact_RecompressStubsNeverGrows(t *testing.T) {
	dir := t.TempDir()
	path := stubbedFixture(t, dir, 5, 200)

	opts := Options{KeepRecentToolResults: 0, RecompressStubs: true, RestubTailBytes: 40}
	if _, err := Compact(path, opts, nil); err != nil {
		t.Fatalf("first compact: %v", err)
	}
	afterFirst := readFileString(t, path)

	res, err := Compact(path, opts, nil)
	if err != nil {
		t.Fatalf("second compact: %v", err)
	}
	if !res.Stats.NoChange {
		t.Errorf("second re-compression pass mutated an already-minimal transcript")
	}
	if got := readFileString(t, path); got != afterFirst {
		t.Errorf("transcript changed on the second pass")
	}
}

// Large input fields on tool_use carry the same verbose header.
func TestCompact_RecompressesLegacyToolUseInput(t *testing.T) {
	dir := t.TempDir()
	lines := []map[string]any{
		{"type": "ai-title", "sessionId": "s1"},
		{
			"type": "assistant", "uuid": "a1", "sessionId": "s1",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "t1", "name": "Write",
					"input": map[string]any{
						"file_path": "/a.go",
						"content":   legacyFieldStub("content", 4000, strings.Repeat("C", 200)),
					}},
			}},
		},
	}
	path := writeFixture(t, dir, lines)
	before := fileSize(t, path)

	res, err := Compact(path, Options{
		KeepRecentToolUses: 0,
		RecompressStubs:    true,
		RestubTailBytes:    40,
	}, nil)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if res.Stats.StubsRecompressed == 0 {
		t.Fatalf("tool_use input stub was not re-compressed")
	}
	if after := fileSize(t, path); after >= before {
		t.Errorf("file did not shrink: before=%d after=%d", before, after)
	}
	if strings.Contains(readFileString(t, path), "by grimoire compact") {
		t.Errorf("verbose legacy header survived in tool_use input")
	}
}

// A freshly evicted block must use the compact marker AND stay
// recognisable, so the next pass skips it instead of double-stubbing.
func TestCompact_FreshEvictionUsesCompactMarker(t *testing.T) {
	dir := t.TempDir()
	lines := []map[string]any{
		{"type": "ai-title", "sessionId": "s1"},
		{
			"type": "assistant", "uuid": "a1", "sessionId": "s1",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "t1", "name": "Read",
					"input": map[string]any{"file_path": "/a.go"}},
			}},
		},
		{
			"type": "user", "uuid": "u1", "sessionId": "s1",
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t1",
					"content": strings.Repeat("Z", 5000)},
			}},
		},
		{
			"type": "assistant", "uuid": "a2", "sessionId": "s1",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "t2", "name": "Read",
					"input": map[string]any{"file_path": "/b.go"}},
			}},
		},
		{
			"type": "user", "uuid": "u2", "sessionId": "s1",
			"message": map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "t2",
					"content": strings.Repeat("Y", 5000)},
			}},
		},
	}
	path := writeFixture(t, dir, lines)

	if _, err := Compact(path, Options{KeepRecentToolResults: 1}, nil); err != nil {
		t.Fatalf("compact: %v", err)
	}
	got := firstToolResultContent(t, path)
	if !isEvictedStub(got) {
		t.Fatalf("fresh stub not detectable: %q", got)
	}
	if strings.Contains(got, "by grimoire compact") {
		t.Errorf("fresh eviction still writes the verbose header: %q", got)
	}
	header := got
	if i := strings.Index(got, "\n"); i >= 0 {
		header = got[:i]
	}
	if len(header) > 32 {
		t.Errorf("stub header too long (%d bytes): %q", len(header), header)
	}

	// Second pass must treat it as already evicted.
	res, err := Compact(path, Options{KeepRecentToolResults: 1}, nil)
	if err != nil {
		t.Fatalf("second compact: %v", err)
	}
	if res.Stats.AlreadyEvictedSkipped == 0 {
		t.Errorf("compact marker not recognised on the second pass")
	}
}

// message.usage is per-response billing metadata. Claude never resends
// it as context, but it is the only record of how big the context grew,
// so it must survive unless the caller explicitly asks to drop it.
func TestCompact_KeepsUsageByDefault(t *testing.T) {
	dir := t.TempDir()
	path := usageFixture(t, dir)

	if _, err := Compact(path, Options{KeepRecentToolResults: 0}, nil); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if !strings.Contains(readFileString(t, path), "input_tokens") {
		t.Errorf("usage was dropped without being asked")
	}
}

func TestCompact_DropsUsageOnRequest(t *testing.T) {
	dir := t.TempDir()
	path := usageFixture(t, dir)
	before := fileSize(t, path)

	res, err := Compact(path, Options{KeepRecentToolResults: 0, DropUsage: true}, nil)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if res.Stats.UsageBlocksDropped == 0 {
		t.Fatalf("no usage blocks reported dropped")
	}
	if strings.Contains(readFileString(t, path), "input_tokens") {
		t.Errorf("usage survived DropUsage")
	}
	if after := fileSize(t, path); after >= before {
		t.Errorf("file did not shrink: before=%d after=%d", before, after)
	}
}

func usageFixture(t *testing.T, dir string) string {
	t.Helper()
	lines := []map[string]any{{"type": "ai-title", "sessionId": "s1"}}
	for i := 0; i < 5; i++ {
		lines = append(lines, map[string]any{
			"type": "assistant", "uuid": fmt.Sprintf("a%d", i), "sessionId": "s1",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "hello"},
				},
				"usage": map[string]any{
					"input_tokens":                12345,
					"cache_read_input_tokens":     999888,
					"cache_creation_input_tokens": 4321,
					"output_tokens":               222,
					"service_tier":                "standard",
				},
			},
		})
	}
	return writeFixture(t, dir, lines)
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return fi.Size()
}

// The Compact action is reachable from the HTTP endpoint and from the
// compact_my_session MCP tool. They drifted apart once already (the
// MCP path skipped the drop-* family entirely, so Claude compacting
// its own session freed far less than the button did), so the shared
// defaults live here and both callers start from them.
func TestDefaultOptions(t *testing.T) {
	o := DefaultOptions()

	for name, v := range map[string]bool{
		"DropToolUseResultMirror":  o.DropToolUseResultMirror,
		"DropFileHistorySnapshots": o.DropFileHistorySnapshots,
		"DropMetaSidecar":          o.DropMetaSidecar,
		"DropThinking":             o.DropThinking,
		"RecompressStubs":          o.RecompressStubs,
	} {
		if !v {
			t.Errorf("%s must be on by default", name)
		}
	}
	if o.DropUsage {
		t.Errorf("DropUsage must stay opt-in")
	}
	if o.RestubTailBytes != DefaultRestubTailBytes {
		t.Errorf("RestubTailBytes = %d, want %d", o.RestubTailBytes, DefaultRestubTailBytes)
	}
}

// Defaults must survive a full run end to end: the shared option set is
// only useful if it actually shrinks a legacy-stubbed transcript.
func TestDefaultOptions_ShrinkLegacyStubs(t *testing.T) {
	dir := t.TempDir()
	path := stubbedFixture(t, dir, 10, 200)
	before := fileSize(t, path)

	res, err := Compact(path, DefaultOptions(), nil)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if res.Stats.StubsRecompressed == 0 {
		t.Errorf("default options left legacy stubs untouched")
	}
	if after := fileSize(t, path); after >= before {
		t.Errorf("default options did not shrink the transcript: %d to %d", before, after)
	}
}
