package main

import "testing"

// The import summary counts read "1 skill link", "1 MCP server" (QVR-34).
func TestPlural(t *testing.T) {
	for _, c := range []struct {
		n          int
		noun, want string
	}{
		{1, "skill link", "1 skill link"},
		{2, "skill link", "2 skill links"},
		{1, "MCP server", "1 MCP server"},
		{0, "MCP server", "0 MCP servers"},
		{3, "copy", "3 copies"},
	} {
		if got := plural(c.n, c.noun); got != c.want {
			t.Errorf("plural(%d, %q) = %q, want %q", c.n, c.noun, got, c.want)
		}
	}
}
