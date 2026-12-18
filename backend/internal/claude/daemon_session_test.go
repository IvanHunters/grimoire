package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// setForkDiscover shrinks the fork-discovery poll window for a single test so
// the timeout path does not block for the production 45s. Restored on cleanup.
func setForkDiscover(t *testing.T, window, interval time.Duration) {
	t.Helper()
	ow, oi := forkDiscoverWindow, forkDiscoverPollInterval
	forkDiscoverWindow, forkDiscoverPollInterval = window, interval
	t.Cleanup(func() {
		forkDiscoverWindow, forkDiscoverPollInterval = ow, oi
	})
}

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
	setForkDiscover(t, 500*time.Millisecond, 20*time.Millisecond)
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

	// Snapshot BEFORE the fork transcript appears: the directory is empty, so
	// any file that shows up afterwards is the fork.
	before := snapshotForkDir(cwd)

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

	got := discoverForkJSONL(cwd, before, nil)
	if got != forkUUID {
		t.Errorf("discoverForkJSONL = %q, want %q (must read claude dir %q, not buggy dir %q)",
			got, forkUUID, claudeDir, buggyDir)
	}
}

// TestDiscoverForkJSONL_IgnoresPreExistingFiles confirms the snapshot excludes
// transcripts already present at dispatch time, so a fork does not latch onto a
// pre-existing sibling session in the same project dir.
func TestDiscoverForkJSONL_IgnoresPreExistingFiles(t *testing.T) {
	setForkDiscover(t, 150*time.Millisecond, 20*time.Millisecond)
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

	// Snapshot now, with the stale file already present: it is in the baseline.
	before := snapshotForkDir(cwd)
	if got := discoverForkJSONL(cwd, before, nil); got != "" {
		t.Errorf("discoverForkJSONL = %q, want \"\" for a pre-existing file", got)
	}
}

// TestDiscoverForkJSONL_IgnoresConcurrentSiblingWrite is the race-fix test.
// A sibling session that was ALREADY on disk at snapshot time keeps writing
// after dispatch (its mtime becomes the newest in the directory). The old
// logic ("newest *.jsonl with mtime >= dispatch") would have returned that
// sibling's UUID. The snapshot-diff must still return the genuinely NEW fork
// file, even though the sibling's mtime is newer.
func TestDiscoverForkJSONL_IgnoresConcurrentSiblingWrite(t *testing.T) {
	setForkDiscover(t, 500*time.Millisecond, 20*time.Millisecond)
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	cwd := "/tmp/grimoire-fork-race"
	dir := filepath.Join(root, "-tmp-grimoire-fork-race")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Sibling session present BEFORE the fork is dispatched.
	sibUUID := "cccccccc-cccc-cccc-cccc-cccccccccccc"
	sibPath := filepath.Join(dir, sibUUID+".jsonl")
	if err := os.WriteFile(sibPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write sibling: %v", err)
	}

	before := snapshotForkDir(cwd)

	// The real fork appears after dispatch, with an OLDER mtime than the
	// sibling's next write.
	forkUUID := "ffffffff-ffff-ffff-ffff-ffffffffffff"
	forkPath := filepath.Join(dir, forkUUID+".jsonl")
	if err := os.WriteFile(forkPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write fork: %v", err)
	}
	forkTime := time.Now()
	if err := os.Chtimes(forkPath, forkTime, forkTime); err != nil {
		t.Fatalf("chtimes fork: %v", err)
	}
	// Sibling keeps streaming: its mtime jumps ahead of the fork's.
	sibTime := forkTime.Add(2 * time.Second)
	if err := os.Chtimes(sibPath, sibTime, sibTime); err != nil {
		t.Fatalf("chtimes sibling: %v", err)
	}

	got := discoverForkJSONL(cwd, before, nil)
	if got != forkUUID {
		t.Errorf("discoverForkJSONL = %q, want %q (must ignore the newer-mtime pre-existing sibling %q)",
			got, forkUUID, sibUUID)
	}
}

// TestDiscoverForkJSONL_RefusesWhenMultipleNewFiles pins the safety guard:
// the cwd is shared by every grimoire session of a project, so more than one
// brand-new transcript can appear during the window. claude leaves no on-disk
// link from a fork to its parent, so the fork cannot be told apart from a
// sibling session that started concurrently. Adopting the newest would stamp a
// bogus ".fork" marker onto an unrelated real session, so discovery must
// refuse and return "" rather than guess.
func TestDiscoverForkJSONL_RefusesWhenMultipleNewFiles(t *testing.T) {
	setForkDiscover(t, 500*time.Millisecond, 20*time.Millisecond)
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	cwd := "/tmp/grimoire-fork-ambiguous"
	dir := filepath.Join(root, "-tmp-grimoire-fork-ambiguous")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Empty baseline: both files below are new.
	before := snapshotForkDir(cwd)

	forkUUID := "ffffffff-ffff-ffff-ffff-ffffffffffff"
	strangerUUID := "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee"
	for _, u := range []string{forkUUID, strangerUUID} {
		if err := os.WriteFile(filepath.Join(dir, u+".jsonl"), []byte("{}\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", u, err)
		}
	}
	// Make the stranger strictly newer so an "adopt newest" bug would pick it.
	newer := time.Now().Add(1 * time.Second)
	if err := os.Chtimes(filepath.Join(dir, strangerUUID+".jsonl"), newer, newer); err != nil {
		t.Fatalf("chtimes stranger: %v", err)
	}

	if got := discoverForkJSONL(cwd, before, nil); got != "" {
		t.Errorf("discoverForkJSONL = %q, want \"\" (must refuse to guess among multiple new transcripts)", got)
	}
}

// TestDiscoverForkJSONL_FindsLateFile pins the wait-and-early-exit behaviour:
// claude writes the forked transcript tens of seconds after dispatch, so the
// function must keep polling across the window and return as soon as the file
// appears (not only on the first read).
func TestDiscoverForkJSONL_FindsLateFile(t *testing.T) {
	setForkDiscover(t, 3*time.Second, 25*time.Millisecond)
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	cwd := "/tmp/grimoire-fork-late"
	dir := filepath.Join(root, "-tmp-grimoire-fork-late")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	before := snapshotForkDir(cwd)

	forkUUID := "ffffffff-ffff-ffff-ffff-ffffffffffff"
	forkPath := filepath.Join(dir, forkUUID+".jsonl")
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = os.WriteFile(forkPath, []byte("{}\n"), 0o644)
	}()

	start := time.Now()
	got := discoverForkJSONL(cwd, before, nil)
	if got != forkUUID {
		t.Fatalf("discoverForkJSONL = %q, want %q (late file must be found)", got, forkUUID)
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Errorf("returned in %v, expected to wait for the late file", elapsed)
	}
}

// TestSnapshotForkDir_CapturesOnlyJSONLBasenames pins the baseline helper:
// it records every .jsonl basename (without extension) and nothing else.
func TestSnapshotForkDir_CapturesOnlyJSONLBasenames(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_PROJECTS_DIR", root)

	cwd := "/tmp/grimoire-snap"
	dir := filepath.Join(root, "-tmp-grimoire-snap")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for _, name := range []string{"11111111-1111-1111-1111-111111111111.jsonl", "22222222-2222-2222-2222-222222222222.jsonl", "notes.txt", "22222222-2222-2222-2222-222222222222.fork"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	// A subdirectory whose name ends in .jsonl must NOT be captured.
	if err := os.MkdirAll(filepath.Join(dir, "33333333-3333-3333-3333-333333333333.jsonl"), 0o755); err != nil {
		t.Fatalf("mkdir decoy dir: %v", err)
	}

	snap := snapshotForkDir(cwd)
	if len(snap) != 2 {
		t.Fatalf("snapshot size = %d, want 2 (%v)", len(snap), snap)
	}
	for _, want := range []string{"11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"} {
		if _, ok := snap[want]; !ok {
			t.Errorf("snapshot missing %q", want)
		}
	}
}
