// Package tomlguard keeps the TOML parser from recursing on deeply nested input. TOML config files here are
// user-editable (config.toml in dotfiles, ~/.codex/config.toml), so a file with a million brackets must be
// refused cheaply before BurntSushi's decoder recurses per level and crashes the process.
package tomlguard

// MaxDepth is the most open brackets (brackets and braces, nesting included) a document may have. A real
// config file is far shallower.
const MaxDepth = 1000

// TooDeep reports whether data has more than MaxDepth open `[` or `{` before their closers. It's a cheap byte
// scan: strings and comments count too, and over-counting is fine (the file simply isn't parsed).
func TooDeep(data []byte) bool {
	depth := 0
	for _, c := range data {
		switch c {
		case '[', '{':
			depth++
			if depth > MaxDepth {
				return true
			}
		case ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return false
}
