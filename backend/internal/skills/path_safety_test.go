package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	valid := []string{"a", "my-skill", "skill123", "cozy-review", strings.Repeat("a", 64)}
	for _, n := range valid {
		if !ValidName(n) {
			t.Errorf("ValidName(%q) = false, want true", n)
		}
	}
	// Every invalid case must be rejected; the path-bearing ones (.., a/b) are
	// why this gate exists: a legal name cannot contain a separator or dots, so
	// it is always safe to filepath.Join under the skills root.
	invalid := []string{"", "..", "../etc", "a/b", "./x", "UPPER", "has space", "with.dot", strings.Repeat("a", 65)}
	for _, n := range invalid {
		if ValidName(n) {
			t.Errorf("ValidName(%q) = true, want false", n)
		}
	}
}

// DeleteSkill must reject a traversal name before it touches the filesystem,
// so a sibling directory outside the skills root can never be removed.
func TestDeleteSkill_RejectsTraversal(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(filepath.Dir(root), "victim-"+filepath.Base(root))
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(victim)

	// nil store on purpose: validation must return before any store use.
	s := &Syncer{root: root}
	name := "../" + filepath.Base(victim)
	if err := s.DeleteSkill(context.Background(), name); err == nil {
		t.Fatal("expected error for traversal name, got nil")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("victim directory was touched: %v", err)
	}
}
