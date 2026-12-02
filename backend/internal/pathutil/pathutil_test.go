package pathutil

import (
	"path/filepath"
	"testing"
)

func TestSafeJoin(t *testing.T) {
	root := filepath.FromSlash("/data/uploads")

	ok := []struct{ rel, want string }{
		{"2024/04/image.png", filepath.FromSlash("/data/uploads/2024/04/image.png")},
		{"file.png", filepath.FromSlash("/data/uploads/file.png")},
		{".config/x", filepath.FromSlash("/data/uploads/.config/x")},
	}
	for _, c := range ok {
		got, err := SafeJoin(root, c.rel)
		if err != nil {
			t.Errorf("SafeJoin(%q) unexpected error: %v", c.rel, err)
			continue
		}
		if got != c.want {
			t.Errorf("SafeJoin(%q) = %q, want %q", c.rel, got, c.want)
		}
	}

	// An absolute rel is reinterpreted under root by filepath.Join
	// ("/etc/passwd" -> "/data/uploads/etc/passwd"), so it stays contained.
	if got, err := SafeJoin(root, filepath.FromSlash("/etc/passwd")); err != nil {
		t.Errorf("SafeJoin(/etc/passwd) unexpected error: %v", err)
	} else if got != filepath.FromSlash("/data/uploads/etc/passwd") {
		t.Errorf("SafeJoin(/etc/passwd) = %q, want it contained under root", got)
	}

	// Traversal out and the sibling that only shares root's string prefix
	// (the original zip-slip hole) must be rejected.
	bad := []string{"../../etc/passwd", "../uploads-evil/x", ".."}
	for _, rel := range bad {
		if got, err := SafeJoin(root, rel); err == nil {
			t.Errorf("SafeJoin(%q) = %q, want error", rel, got)
		}
	}
}
