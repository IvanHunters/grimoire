package cmd

import "github.com/mark3labs/mcp-go/mcp"

// boolArg reads a tool parameter declared with mcp.WithBoolean.
//
// A JSON MCP client sends such a parameter as a real boolean, so the shortcut
// request.GetString(key, "") == "true" reads it as "" and silently drops the
// flag: it never takes effect. GetBool handles a real bool, the string forms
// "true"/"false" and numeric 0/1 alike, so every boolean parameter goes
// through here to keep that footgun from coming back.
func boolArg(r mcp.CallToolRequest, key string, def bool) bool {
	return r.GetBool(key, def)
}

// intArg reads a tool parameter declared with mcp.WithNumber as an int. A JSON
// number arrives as float64, so GetString + strconv.Atoi fails on it; GetInt
// converts float64, int and numeric strings correctly.
func intArg(r mcp.CallToolRequest, key string, def int) int {
	return r.GetInt(key, def)
}
