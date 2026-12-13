package discovery

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// buildTranscript returns a valid JSONL transcript whose total size exceeds
// minBytes. The first line carries cwd + sessionId; the rest are assistant
// messages padded to a fixed width. Returns the body and the exact
// user+assistant message count so tests can assert it.
func buildTranscript(t *testing.T, cwd, sessionID string, minBytes int) (string, int) {
	t.Helper()
	var b strings.Builder
	b.WriteString(`{"type":"user","cwd":"` + cwd + `","sessionId":"` + sessionID + `","message":{"role":"user","content":"start"}}` + "\n")
	msgs := 1
	pad := strings.Repeat("x", 1000)
	for b.Len() < minBytes {
		b.WriteString(`{"type":"assistant","sessionId":"` + sessionID + `","message":{"role":"assistant","content":[{"type":"text","text":"` + pad + `"}]}}` + "\n")
		msgs++
	}
	return b.String(), msgs
}

func TestImportTranscript_PicksCwdFromContent(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	jsonl := strings.Join([]string{
		`{"type":"permission-mode","mode":"bypassPermissions"}`,
		`{"type":"user","cwd":"/Users/me/proj","message":{"role":"user","content":"hi"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}`,
	}, "\n") + "\n"

	res, err := ImportTranscript(strings.NewReader(jsonl), "from-friend.jsonl")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Cwd != "/Users/me/proj" {
		t.Errorf("expected cwd from JSONL, got %q", res.Cwd)
	}
	if res.Messages != 2 {
		t.Errorf("expected 2 messages, got %d", res.Messages)
	}
	expectedDir := filepath.Join(root, "-Users-me-proj")
	if _, err := os.Stat(expectedDir); err != nil {
		t.Errorf("expected dir %s to exist: %v", expectedDir, err)
	}
	if _, err := os.Stat(res.Path); err != nil {
		t.Errorf("expected file %s to exist: %v", res.Path, err)
	}
}

func TestImportTranscript_FallsBackToImportedBucket(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	// No cwd anywhere → "-imported" bucket.
	jsonl := `{"type":"user","message":{"role":"user","content":"orphan"}}` + "\n"

	res, err := ImportTranscript(strings.NewReader(jsonl), "orphan.jsonl")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Cwd != "" {
		t.Errorf("expected empty cwd, got %q", res.Cwd)
	}
	expectedDir := filepath.Join(root, "-imported")
	if _, err := os.Stat(expectedDir); err != nil {
		t.Errorf("expected %s to exist", expectedDir)
	}
}

func TestImportTranscript_AssignsFreshUUIDEvenForUUIDFilename(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	jsonl := `{"type":"user","cwd":"/x","message":{"role":"user","content":"x"}}` + "\n"
	uuid := "11111111-2222-3333-4444-555555555555"

	res, err := ImportTranscript(strings.NewReader(jsonl), uuid+".jsonl")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	// Imports MUST get a fresh UUID, never the source filename's UUID:
	// re-importing the same file (or importing a transcript that already
	// has a live native session with that UUID) used to overwrite live
	// state. Fresh UUID is the safety guarantee.
	if res.SessionID == uuid {
		t.Errorf("expected fresh UUID, got source filename's UUID %q", res.SessionID)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(res.SessionID) {
		t.Errorf("expected canonical UUID, got %q", res.SessionID)
	}
}

func TestImportTranscript_GeneratesUUIDForNonUUIDFilename(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	jsonl := `{"type":"user","cwd":"/x","message":{"role":"user","content":"x"}}` + "\n"

	res, err := ImportTranscript(strings.NewReader(jsonl), "my-chat-yesterday.jsonl")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(res.SessionID) {
		t.Errorf("expected generated UUID, got %q", res.SessionID)
	}
}

func TestImportTranscript_RejectsInvalidJSON(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	_, err := ImportTranscript(strings.NewReader("<html>not jsonl</html>\n"), "bad.jsonl")
	if err == nil {
		t.Fatal("expected error for invalid JSON, got nil")
	}
}

func TestImportTranscript_RejectsMetadataOnly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	// All metadata events, no user/assistant — useless to import.
	jsonl := strings.Join([]string{
		`{"type":"permission-mode"}`,
		`{"type":"ai-title","aiTitle":"foo"}`,
	}, "\n") + "\n"
	_, err := ImportTranscript(strings.NewReader(jsonl), "meta.jsonl")
	if err == nil {
		t.Fatal("expected error for metadata-only JSONL")
	}
}

func TestImportTranscript_LargeTranscriptExceedsOldCap(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	// Real grimoire sessions reach 70+ MB. The old implementation capped the
	// read at 32 MB with io.LimitReader, which truncated the stream mid-line
	// and then reported a MISLEADING "not a valid JSONL (line N not JSON)"
	// error — blaming the (perfectly valid) transcript. Build one just over
	// the old cap and require a clean import.
	const overOldCap = 33*1024*1024 + 4096
	body, wantMsgs := buildTranscript(t, "/Users/me/big", "11111111-2222-3333-4444-555555555555", overOldCap)
	if len(body) <= 32*1024*1024 {
		t.Fatalf("test fixture too small: %d bytes", len(body))
	}

	res, err := ImportTranscript(strings.NewReader(body), "big.jsonl")
	if err != nil {
		t.Fatalf("import of %d-byte transcript failed: %v", len(body), err)
	}
	if res.Messages != wantMsgs {
		t.Errorf("Messages = %d, want %d", res.Messages, wantMsgs)
	}
	info, err := os.Stat(res.Path)
	if err != nil {
		t.Fatalf("stat written file: %v", err)
	}
	if info.Size() < int64(len(body)) {
		t.Errorf("written file %d bytes, source %d bytes — content was truncated", info.Size(), len(body))
	}
}

func TestImportTranscript_HonestErrorWhenTooLarge(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	// Lower the safety ceiling so the test need not generate 512 MB. A valid
	// transcript that exceeds it must fail with an HONEST size error, never
	// the old misleading "not a valid JSONL" message.
	orig := maxImportBytes
	maxImportBytes = 4096
	t.Cleanup(func() { maxImportBytes = orig })

	body, _ := buildTranscript(t, "/Users/me/huge", "22222222-3333-4444-5555-666666666666", 64*1024)

	_, err := ImportTranscript(strings.NewReader(body), "huge.jsonl")
	if err == nil {
		t.Fatal("expected an error for an over-limit transcript, got nil")
	}
	msg := err.Error()
	if strings.Contains(msg, "not a valid JSONL") || strings.Contains(msg, "not JSON") {
		t.Errorf("over-limit error misleadingly blames JSON validity: %q", msg)
	}
	if !strings.Contains(msg, "exceed") && !strings.Contains(msg, "too large") && !strings.Contains(msg, "limit") {
		t.Errorf("over-limit error should name the size limit, got %q", msg)
	}
	// Nothing partial must be left behind in the destination dir.
	destDir := filepath.Join(root, "-Users-me-huge")
	entries, _ := os.ReadDir(destDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".jsonl") {
			t.Errorf("partial transcript left on disk after over-limit failure: %s", e.Name())
		}
	}
}

func TestImportTranscript_CwdAfterHeadWindowGoesToImported(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	// cwd and sessionId are captured only from the leading window. If they
	// first appear AFTER it, the import must stay internally consistent: land
	// in "-imported" AND report an empty cwd (never bucket to "-imported"
	// while claiming a real cwd). Real claude transcripts always carry both in
	// the first event, so this pins the edge-case contract, not normal use.
	var b strings.Builder
	// 55 non-empty metadata lines with neither cwd nor sessionId, none of them
	// user/assistant, to overrun the 50-line head window.
	for i := 0; i < 55; i++ {
		b.WriteString(`{"type":"system","seq":` + fmt.Sprint(i) + `}` + "\n")
	}
	// Only now do cwd and sessionId appear, on a real message.
	b.WriteString(`{"type":"user","cwd":"/Users/me/late","sessionId":"11111111-2222-3333-4444-555555555555","message":{"role":"user","content":"hi"}}` + "\n")

	res, err := ImportTranscript(strings.NewReader(b.String()), "late.jsonl")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if res.Cwd != "" {
		t.Errorf("Cwd = %q, want \"\" (cwd appeared after the head window)", res.Cwd)
	}
	if _, err := os.Stat(filepath.Join(root, "-imported")); err != nil {
		t.Errorf("expected transcript in -imported bucket: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "-Users-me-late")); !os.IsNotExist(err) {
		t.Errorf("must NOT create a project dir for a cwd found past the head window")
	}
	if res.Messages != 1 {
		t.Errorf("Messages = %d, want 1", res.Messages)
	}
}

func TestImportTranscript_ReimportProducesDistinctSessions(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	jsonl := `{"type":"user","cwd":"/x","message":{"role":"user","content":"x"}}` + "\n"
	uuid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"

	res1, err := ImportTranscript(strings.NewReader(jsonl), uuid+".jsonl")
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	res2, err := ImportTranscript(strings.NewReader(jsonl), uuid+".jsonl")
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	// Each import gets a fresh UUID, so paths must differ even when the
	// source filename is identical — re-importing must not clobber the
	// earlier copy.
	if res1.Path == res2.Path {
		t.Errorf("expected distinct paths for re-imports, both went to %s", res1.Path)
	}
	if res1.SessionID == res2.SessionID {
		t.Errorf("expected distinct session ids, both got %s", res1.SessionID)
	}
}
