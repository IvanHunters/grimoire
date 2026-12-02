package cmd

import (
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// toolReq builds a CallToolRequest whose arguments are typed exactly as a JSON
// MCP client sends them: a boolean parameter is a real bool, a numeric
// parameter is a float64. This is the shape that the GetString shortcut failed
// to read.
func toolReq(args map[string]any) mcp.CallToolRequest {
	var r mcp.CallToolRequest
	r.Params.Arguments = args
	return r
}

func TestBoolArg(t *testing.T) {
	// A real JSON boolean must be honoured. Before the fix the call sites read
	// GetString(key,"") == "true", which is "" for a JSON bool, so the flag was
	// silently dropped.
	if !boolArg(toolReq(map[string]any{"replace_all": true}), "replace_all", false) {
		t.Error("JSON bool true read as false")
	}
	if boolArg(toolReq(map[string]any{"replace_all": false}), "replace_all", true) {
		t.Error("JSON bool false read as true")
	}
	// String forms stay backward compatible.
	if !boolArg(toolReq(map[string]any{"x": "true"}), "x", false) {
		t.Error(`string "true" read as false`)
	}
	// Absent falls back to the default, in both directions.
	if !boolArg(toolReq(nil), "x", true) {
		t.Error("absent did not fall back to default true")
	}
	if boolArg(toolReq(nil), "x", false) {
		t.Error("absent did not fall back to default false")
	}
}

func TestIntArg(t *testing.T) {
	// A JSON number arrives as float64; GetString + Atoi failed on it, which
	// made insert_at_line reject every well-formed request.
	if got := intArg(toolReq(map[string]any{"line": float64(3)}), "line", 0); got != 3 {
		t.Errorf("JSON number 3 read as %d", got)
	}
	if got := intArg(toolReq(map[string]any{"line": "7"}), "line", 0); got != 7 {
		t.Errorf(`string "7" read as %d`, got)
	}
	if got := intArg(toolReq(nil), "line", 1); got != 1 {
		t.Errorf("absent did not fall back to default, got %d", got)
	}
}
