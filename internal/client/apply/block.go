package apply

import (
	"bytes"
	"fmt"
	"strings"
)

// block is the location of a managed block in a document.
type block struct {
	start     int // first byte of the begin marker line
	bodyStart int // first byte after the begin marker line
	bodyEnd   int // first byte of the end marker line
	stop      int // first byte after the end marker line
}

// findBlock finds the managed block between the begin and end marker lines. Marker lines match when they
// equal the marker after trimming surrounding whitespace.
func findBlock(doc []byte, begin, end string) (block, bool, error) {
	var b block
	state := 0
	for off := 0; off < len(doc); {
		nl := bytes.IndexByte(doc[off:], '\n')
		next := len(doc)
		if nl >= 0 {
			next = off + nl + 1
		}
		line := string(bytes.TrimSpace(doc[off:next]))
		switch {
		case state == 0 && line == begin:
			b.start, b.bodyStart, state = off, next, 1
		case state == 1 && line == end:
			b.bodyEnd, b.stop = off, next
			return b, true, nil
		case state == 1 && line == begin:
			return b, false, fmt.Errorf("the managed block has two begin markers (%s); fix the file by hand", begin)
		}
		off = next
	}
	if state == 1 {
		return b, false, fmt.Errorf("the managed block's begin marker has no end marker (%s); fix the file by hand", end)
	}
	return b, false, nil
}

// normalizeBody makes a non-empty block body end with a newline, so the end marker sits on its own line.
func normalizeBody(body []byte) []byte {
	if len(body) > 0 && body[len(body)-1] != '\n' {
		return append(append([]byte(nil), body...), '\n')
	}
	return body
}

// blockBody returns the body of the block in doc, if there is one.
func blockBody(doc []byte, begin, end string) ([]byte, bool, error) {
	b, ok, err := findBlock(doc, begin, end)
	if err != nil || !ok {
		return nil, false, err
	}
	return doc[b.bodyStart:b.bodyEnd], true, nil
}

// SetBlock returns doc with the block's body replaced, or the block appended at the end if it isn't there.
// Nothing outside the block changes (except a newline added to a last line that had none, before appending).
// It's what the engine writes for a managed block, exported so adapters can check limits on the real result
// (Codex's size cap). Marker lines match after trimming whitespace, like everywhere else in the engine.
func SetBlock(doc []byte, begin, end string, body []byte) ([]byte, error) {
	body = normalizeBody(body)
	b, ok, err := findBlock(doc, begin, end)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if ok {
		out.Write(doc[:b.bodyStart])
		out.Write(body)
		out.Write(doc[b.bodyEnd:])
		return out.Bytes(), nil
	}
	out.Write(doc)
	if len(doc) > 0 {
		if doc[len(doc)-1] != '\n' {
			out.WriteByte('\n')
		}
		if !bytes.HasSuffix(out.Bytes(), []byte("\n\n")) {
			out.WriteByte('\n')
		}
	}
	out.WriteString(begin + "\n")
	out.Write(body)
	out.WriteString(end + "\n")
	return out.Bytes(), nil
}

// removeBlock returns doc without the block (markers included). If the block was preceded by a blank line
// that SetBlock added, that goes too.
func removeBlock(doc []byte, begin, end string) ([]byte, error) {
	b, ok, err := findBlock(doc, begin, end)
	if err != nil || !ok {
		return doc, err
	}
	start := b.start
	if b.stop == len(doc) && start >= 2 && doc[start-1] == '\n' && doc[start-2] == '\n' {
		start--
	}
	out := append([]byte(nil), doc[:start]...)
	return append(out, doc[b.stop:]...), nil
}

// checkBlockBody rejects a block whose markers are missing or equal, or whose body contains a marker line:
// such a body would end the block early on the next read and leak content outside it.
func checkBlockBody(it Item) error {
	if it.Begin == "" || it.End == "" || it.Begin == it.End {
		return fmt.Errorf("%s: a managed block needs distinct begin and end markers", it.Path)
	}
	for _, line := range strings.Split(string(it.Content), "\n") {
		if t := strings.TrimSpace(line); t == strings.TrimSpace(it.Begin) || t == strings.TrimSpace(it.End) {
			return fmt.Errorf("%s: the managed block's content contains its own marker line %q", it.Path, t)
		}
	}
	return nil
}
