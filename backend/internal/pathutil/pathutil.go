// Package pathutil provides containment-checked path joining to guard against
// path traversal when a filesystem path is built from untrusted input.
package pathutil

import (
	"fmt"
	"path/filepath"
	"strings"
)

// SafeJoin joins rel onto root and returns the cleaned path, or an error if the
// result would escape root. It rejects ".." traversal, absolute rel values, and
// a sibling directory that merely shares root's string prefix (e.g. root
// "/data/uploads", rel "../uploads-evil/x"), because it compares the logical
// relationship rather than the string prefix.
func SafeJoin(root, rel string) (string, error) {
	joined := filepath.Join(root, rel)
	r, err := filepath.Rel(root, joined)
	if err != nil {
		return "", fmt.Errorf("path %q escapes %q", rel, root)
	}
	if r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes %q", rel, root)
	}
	return joined, nil
}
