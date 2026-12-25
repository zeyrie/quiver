package jsonc_test

import (
	"crypto/rand"
	"math/big"
	"strings"
	"testing"

	"github.com/zeyrie/quiver/internal/client/jsonc"
)

// randText returns n random base62 characters (a generated fake secret).
func randText(t *testing.T, n int) string {
	t.Helper()
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	maxN := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, maxN)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// TestParseErrorIsPositionOnly: a syntax error in a user's config reports its line and column only, never
// hujson's text, which quotes the offending input (here an unquoted secret value).
func TestParseErrorIsPositionOnly(t *testing.T) {
	random := randText(t, 40)
	secret := "sk-proj-" + random
	doc := "{\n  \"apiKey\": " + secret + "\n}\n"
	_, err := jsonc.Editor{}.Set([]byte(doc), "theme", []byte(`"dark"`))
	if err == nil {
		t.Fatal("Set on an invalid document succeeded")
	}
	if want := "the file isn't valid JSON or JSONC (line 2, column 13)"; err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), random[:8]) || strings.Contains(err.Error(), random[len(random)-8:]) {
		t.Errorf("the error holds the value: %q", err.Error())
	}
	_, _, err = jsonc.Editor{}.Get([]byte(doc), "apiKey")
	if err == nil || err.Error() != "the file isn't valid JSON or JSONC (line 2, column 13)" {
		t.Errorf("Get error = %v", err)
	}

	// The safety net for edits: position only, with the key path and the fixed message, and the no-position
	// fallback for an error that isn't hujson's.
	_, err = jsonc.Checked("mcp.hub", []byte("{\n  \"apiKey\": "+secret+"\n}\n"))
	if err == nil {
		t.Fatal("Checked accepted an invalid document")
	}
	want := "mcp.hub: editing the file would make it invalid (line 2, column 13); nothing was written. This is a bug in quiver: please report it"
	if err.Error() != want {
		t.Errorf("Checked error = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), random[:8]) {
		t.Errorf("the Checked error holds the value: %q", err.Error())
	}
	_, err = jsonc.Checked("x", []byte(`[1, 2]`))
	want = "x: editing the file would make it invalid: the top-level value isn't an object; nothing was written. This is a bug in quiver: please report it"
	if err == nil || err.Error() != want {
		t.Errorf("Checked fallback error = %v, want %q", err, want)
	}

	// A value's parse error (quiver's own value) is position only too.
	_, err = jsonc.Editor{}.Set([]byte("{}\n"), "theme", []byte(secret))
	if err == nil || !strings.HasPrefix(err.Error(), "theme: the value isn't JSON (line 1, column 1)") || strings.Contains(err.Error(), random[:8]) {
		t.Errorf("value parse error = %v", err)
	}
}

// TestDeepJSONIsRefused: a million-deep JSON document is refused with a position-only error (hujson stops at
// its own maximum depth) instead of recursing or crashing the editor.
func TestDeepJSONIsRefused(t *testing.T) {
	deep := strings.Repeat("[", 1_000_000)
	_, err := jsonc.Editor{}.Set([]byte(deep), "theme", []byte(`"dark"`))
	if err == nil {
		t.Fatal("Set accepted a million-deep document")
	}
	if !strings.HasPrefix(err.Error(), "the file isn't valid JSON or JSONC (line 1, column 1001)") {
		t.Errorf("error = %q, want the position-only message", err.Error())
	}
	_, err = jsonc.Checked("x", []byte("{\"a\": "+deep+"}"))
	if err == nil || !strings.HasPrefix(err.Error(), "x: editing the file would make it invalid") {
		t.Errorf("checked error = %v", err)
	}
}
