// Package tomlguard keeps the TOML parser from recursing or hanging on hostile input. TOML config files here
// are user-editable (config.toml in dotfiles, ~/.codex/config.toml), so a file with a million nested brackets
// or a key with a million dotted segments must be refused cheaply before BurntSushi's decoder recurses per
// level (crashing the process) or walks the dotted key quadratically (hanging it).
package tomlguard

// Limits: more open brackets, or more dots in one key, than these are refused.
const (
	// MaxDepth is the most open brackets (brackets and braces, nesting included) a document may have.
	MaxDepth = 1000
	// MaxKeySegments is the most dots one key may have (a dotted key `a.b.…` has a dot per segment boundary,
	// in a bare key, an inline-table key or a table header).
	MaxKeySegments = 100
)

// TooDeep reports whether data has more than MaxDepth open `[` or `{` before their closers, or a key with more
// than MaxKeySegments dots. It scans TOML strings and comments as such: brackets and dots inside a basic
// ("…"), literal ('…'), multi-line ("""…""", ”'…”') string or a `#` comment neither count, close nor split
// anything. The dotted-key count resets at `=`, `,`, a newline, `[`, `{`, `]` and `}` (outside strings). An
// unterminated string ends the scan there (the parser then rejects the file).
func TooDeep(data []byte) bool {
	depth, dots := 0, 0
	for i := 0; i < len(data); {
		switch c := data[i]; c {
		case '#':
			for i < len(data) && data[i] != '\n' {
				i++
			}
		case '"':
			if i+2 < len(data) && data[i+1] == '"' && data[i+2] == '"' {
				i = skipMultiline(data, i+3, true, '"')
			} else {
				i = skipBasic(data, i+1)
			}
		case '\'':
			if i+2 < len(data) && data[i+1] == '\'' && data[i+2] == '\'' {
				i = skipMultiline(data, i+3, false, '\'')
			} else {
				i = skipLiteral(data, i+1)
			}
		case '[', '{':
			depth++
			if depth > MaxDepth {
				return true
			}
			dots = 0
			i++
		case ']', '}', '=', ',', '\n':
			if depth > 0 && (c == ']' || c == '}') {
				depth--
			}
			dots = 0
			i++
		case '.':
			dots++
			if dots > MaxKeySegments {
				return true
			}
			i++
		default:
			i++
		}
	}
	return false
}

// skipBasic advances past a basic string's content, starting after its opening quote: backslash escapes skip
// the next byte; an unescaped quote ends it. A newline ends an unterminated basic string (it can't hold one):
// the rest of the file is scanned outside a string.
func skipBasic(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case '\\':
			i += 2
		case '"':
			return i + 1
		case '\n':
			return i
		default:
			i++
		}
	}
	return len(data)
}

// skipLiteral advances past a literal string's content (no escapes).
func skipLiteral(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case '\'':
			return i + 1
		case '\n':
			return i
		default:
			i++
		}
	}
	return len(data)
}

// skipMultiline advances past a multi-line string's content (escapes when escapes is true). It ends at the
// closing three quotes, also consuming one or two extra quotes that belong to the closing delimiter (the TOML
// rule for a quote just before the end: up to two may appear).
func skipMultiline(data []byte, i int, escapes bool, quote byte) int {
	for i < len(data) {
		if escapes && data[i] == '\\' {
			i += 2
			continue
		}
		if data[i] == quote && i+2 < len(data) && data[i+1] == quote && data[i+2] == quote {
			i += 3
			for n := 0; n < 2 && i < len(data) && data[i] == quote; n++ {
				i++
			}
			return i
		}
		i++
	}
	return len(data)
}
