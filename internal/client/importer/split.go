package importer

import (
	"bytes"
	"regexp"
	"strings"
)

// Segment is one fragment's worth of an instructions file.
type Segment struct {
	Title string
	Body  []byte
}

var (
	atxHeading = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]|$)`)
	fenceOpen  = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
)

type heading struct {
	offset int // first byte of the heading line
	level  int
	text   string
}

// headings returns the ATX headings outside fenced code blocks (a "# comment" in a shell example isn't one).
func headings(doc []byte) []heading {
	var out []heading
	fence := ""
	for off := 0; off < len(doc); {
		next := len(doc)
		if nl := bytes.IndexByte(doc[off:], '\n'); nl >= 0 {
			next = off + nl + 1
		}
		line := strings.TrimRight(string(doc[off:next]), "\r\n")
		switch {
		case fence != "":
			trimmed := strings.TrimLeft(line, " ")
			if len(line)-len(trimmed) <= 3 && strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
		case fenceOpen.MatchString(line):
			fence = fenceOpen.FindStringSubmatch(line)[1]
		default:
			if m := atxHeading.FindStringSubmatch(line); m != nil {
				out = append(out, heading{offset: off, level: len(m[1]), text: headingText(line)})
			}
		}
		off = next
	}
	return out
}

// headingText is a heading line without its #s (leading and closing) and surrounding space.
func headingText(line string) string {
	t := strings.TrimSpace(line)
	t = strings.TrimSpace(strings.TrimLeft(t, "#"))
	if i := strings.LastIndex(t, " #"); i >= 0 && strings.Trim(t[i+1:], "#") == "" {
		t = strings.TrimSpace(t[:i])
	}
	if t == "#" || strings.Trim(t, "#") == "" {
		return ""
	}
	return t
}

// SplitLevel is the heading level a document is split at: the shallowest level that occurs at least twice
// outside code blocks (so a file with one "# Title" and several "## Sections" splits at the sections). 0 means
// the document isn't split.
func SplitLevel(doc []byte) int {
	count := map[int]int{}
	for _, h := range headings(doc) {
		count[h.level]++
	}
	for l := 1; l <= 6; l++ {
		if count[l] >= 2 {
			return l
		}
	}
	return 0
}

// Split cuts an instructions file into fragments at its top-level headings (SplitLevel), so that rendering the
// fragments the way quiver does (each body ending with a newline, separated by one blank line; see
// targetkit.RenderInstructions) gives back the file byte for byte, apart from a final newline the file lacks.
//
// Content before the first such heading is its own fragment. A split is made only where the renderer can
// reproduce the file exactly: the text before the heading must end with a blank line ("\n\n"), which becomes
// the separator. Where it doesn't (no blank line before the heading, CRLF line endings), the two pieces stay
// one fragment. Whitespace-only pieces are never fragments of their own.
func Split(doc []byte) []Segment {
	level := SplitLevel(doc)
	var cuts []heading
	if level > 0 {
		for _, h := range headings(doc) {
			if h.level == level && h.offset > 0 {
				cuts = append(cuts, h)
			}
		}
	}
	var out []Segment
	start := 0
	for _, h := range cuts {
		piece := doc[start:h.offset]
		if !bytes.HasSuffix(piece, []byte("\n\n")) || len(bytes.TrimSpace(piece)) == 0 {
			continue // can't be separated exactly here: it stays with the next piece
		}
		out = append(out, Segment{Title: titleOf(piece), Body: append([]byte(nil), piece[:len(piece)-1]...)})
		start = h.offset
	}
	// The renderer ends the document with a newline anyway; adding it here lets a last section that lacks one
	// match the same section in another tool's file.
	last := append([]byte(nil), doc[start:]...)
	if !bytes.HasSuffix(last, []byte("\n")) {
		last = append(last, '\n')
	}
	out = append(out, Segment{Title: titleOf(last), Body: last})
	return out
}

// titleOf is the text of the heading a piece starts with, or of its first heading, or "Preamble".
func titleOf(piece []byte) string {
	for _, h := range headings(piece) {
		if h.text != "" {
			return h.text
		}
	}
	return "Preamble"
}

// RenderBodies is how quiver joins fragment bodies under the header (docs/06; targetkit.RenderInstructions): each
// body ends with a newline and bodies are separated by one blank line. Import uses it only to check a split
// before uploading; the tests compare against the real renderer.
func RenderBodies(bodies [][]byte) []byte {
	var out bytes.Buffer
	for i, b := range bodies {
		out.Write(b)
		if !bytes.HasSuffix(b, []byte("\n")) {
			out.WriteByte('\n')
		}
		if i < len(bodies)-1 {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

// Rendered is what a tool reads after the switch-over, below quiver's header line and the blank line after it:
// the file itself, plus a final newline if it had none (the renderer always ends with one).
func Rendered(doc []byte) []byte {
	if len(doc) > 0 && !bytes.HasSuffix(doc, []byte("\n")) {
		return append(append([]byte(nil), doc...), '\n')
	}
	return doc
}
