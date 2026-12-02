package cmd

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/skills"
	"github.com/mark3labs/mcp-go/mcp"
)

func resultText(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}

// A traversal skill name must be rejected before the path is built, so
// read_skill_file cannot read a file that lives outside the skills root.
func TestReadSkillFile_RejectsTraversalName(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(filepath.Dir(root), "secret-"+filepath.Base(root)+".txt")
	if err := os.WriteFile(secret, []byte("TOPSECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(secret)

	ctx := &MCPContext{skills: skills.NewSyncer(root, nil, nil, slog.Default())}
	res := readSkillFile(ctx, "..", filepath.Base(secret))

	txt := resultText(res)
	if !strings.Contains(txt, "invalid skill name") {
		t.Fatalf("expected an invalid-name error, got %q", txt)
	}
	if strings.Contains(txt, "TOPSECRET") {
		t.Fatal("leaked a file outside the skills root")
	}
}
