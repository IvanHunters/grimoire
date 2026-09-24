package cmd

import (
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/models"
)

func TestNormalizeSessionFolderName(t *testing.T) {
	long := ""
	for i := 0; i < 41; i++ {
		long += "x"
	}
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"trims and flattens whitespace", "  code   review\n ", "code review", false},
		{"plain name kept", "Backlog", "Backlog", false},
		{"empty is rejected", "   ", "", true},
		{"whitespace-only newline rejected", "\n\t", "", true},
		{"over 40 runes rejected", long, "", true},
		{"exactly 40 runes accepted", long[:40], long[:40], false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeSessionFolderName(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("normalizeSessionFolderName(%q) = %q, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeSessionFolderName(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("normalizeSessionFolderName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestResolveSessionFolderByName(t *testing.T) {
	folders := []*models.SessionFolder{
		{ID: "f1", Name: "Code review"},
		{ID: "f2", Name: "Backlog"},
		{ID: "f3", Name: "Backlog"}, // duplicate name on purpose
	}

	t.Run("case-insensitive exact match", func(t *testing.T) {
		id, err := resolveSessionFolderByName(folders, "code review")
		if err != nil || id != "f1" {
			t.Fatalf("got (%q, %v), want (f1, nil)", id, err)
		}
	})
	t.Run("no match errors", func(t *testing.T) {
		if _, err := resolveSessionFolderByName(folders, "nope"); err == nil {
			t.Fatal("want error for unknown folder name")
		}
	})
	t.Run("ambiguous name errors and lists ids", func(t *testing.T) {
		_, err := resolveSessionFolderByName(folders, "Backlog")
		if err == nil {
			t.Fatal("want error for ambiguous folder name")
		}
	})
	t.Run("empty name errors", func(t *testing.T) {
		if _, err := resolveSessionFolderByName(folders, ""); err == nil {
			t.Fatal("want error for empty folder name")
		}
	})
}
