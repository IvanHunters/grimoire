package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDiscoverForkJSONL_FindsFileInClaudeDir is the regression test for the
// fork feature that silently never worked for grimoire sessions.
//
// claude --fork-session writes the forked transcript to
// ~/.claude/projects/<sanitized-cwd>/<real-uuid>.jsonl, where <sanitized-cwd>
// encodes EVERY non-alphanumeric char as '-'. grimoire sessions run under a
// cwd like /Users/x/.markdown-editor/sessions/default, which claude encodes
// with a DOUBLE dash ("--") where "/." appears. The old SanitizeCwd replaced
// only '/', so discoverForkJSONL polled a dot-preserving directory claude
// never writes to and always timed out, so the fork row kept the wrong UUID.
//
// The expected directory name is hardcoded (NOT derived from SanitizeCwd) so
// this test pins the real-world claude contract independently of our encoder.
// A decoy file sits in the old buggy directory to prove discovery reads the
// correct dir, not the one the bug produced.
func TestDiscoverForkJSONL_FindsFileInClaudeDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	cwd := "/Users/test/.markdown-editor/sessions/default"
	// What claude actually writes: "/." becomes "--".
	claudeDir := filepath.Join(root, "-Users-test--markdown-editor-sessions-default")
	// What the old '/'-only encoder produced: dot preserved, single dash.
	buggyDir := filepath.Join(root, "-Users-test-.markdown-editor-sessions-default")

	for _, d := range []string{claudeDir, buggyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	dispatchedAt := time.Now()

	// Decoy in the buggy dir, written LATER (newer mtime). If discovery looked
	// at the wrong dir it would prefer this newer file and return its UUID.
	decoyUUID := "dddddddd-dddd-dddd-dddd-dddddddddddd"
	decoyPath := filepath.Join(buggyDir, decoyUUID+".jsonl")
	if err := os.WriteFile(decoyPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write decoy: %v", err)
	}

	// The real fork transcript in the claude-correct dir.
	forkUUID := "ffffffff-ffff-ffff-ffff-ffffffffffff"
	forkPath := filepath.Join(claudeDir, forkUUID+".jsonl")
	if err := os.WriteFile(forkPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write fork: %v", err)
	}

	// Make the decoy strictly newer so a wrong-dir scan would be tempted by it.
	newer := time.Now().Add(1 * time.Second)
	if err := os.Chtimes(decoyPath, newer, newer); err != nil {
		t.Fatalf("chtimes decoy: %v", err)
	}

	got := discoverForkJSONL(cwd, dispatchedAt, nil)
	if got != forkUUID {
		t.Errorf("discoverForkJSONL = %q, want %q (must read claude dir %q, not buggy dir %q)",
			got, forkUUID, claudeDir, buggyDir)
	}
}

// TestDiscoverForkJSONL_IgnoresStaleFiles confirms the mtime cutoff still
// excludes transcripts written before dispatch, so a fork does not latch onto
// a pre-existing sibling session in the same project dir.
func TestDiscoverForkJSONL_IgnoresStaleFiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	cwd := "/tmp/grimoire-fork-stale"
	dir := filepath.Join(root, "-tmp-grimoire-fork-stale")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	stalePath := filepath.Join(dir, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa.jsonl")
	if err := os.WriteFile(stalePath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write stale: %v", err)
	}
	old := time.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(stalePath, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	// Dispatch happens now; the only file predates it by an hour.
	dispatchedAt := time.Now()
	if got := discoverForkJSONL(cwd, dispatchedAt, nil); got != "" {
		t.Errorf("discoverForkJSONL = %q, want \"\" for a stale pre-dispatch file", got)
	}
}
