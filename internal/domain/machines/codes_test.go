package machines

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zeyrie/quiver/internal/apperr"
)

// newUserCode draws from the alphabet by rejection sampling: every letter must appear, each about as often as the
// others, and running out of randomness is an error.
func TestNewUserCode(t *testing.T) {
	const draws = 20_000
	counts := make(map[rune]int, len(userCodeAlphabet))
	randSource := rand.Reader
	for range draws {
		code, err := newUserCode(randSource)
		if err != nil {
			t.Fatalf("newUserCode: %v", err)
		}
		if len(code) != UserCodeLength {
			t.Fatalf("code %q has length %d, want %d", code, len(code), UserCodeLength)
		}
		for _, r := range code {
			if !strings.ContainsRune(userCodeAlphabet, r) {
				t.Fatalf("code %q has %q, outside the alphabet", code, r)
			}
			counts[r]++
		}
	}
	want := float64(draws*UserCodeLength) / float64(len(userCodeAlphabet))
	for _, r := range userCodeAlphabet {
		n := float64(counts[r])
		if n == 0 {
			t.Errorf("letter %c never appeared in %d draws", r, draws)
		}
		if diff := abs(n - want); diff > want*0.1 {
			t.Errorf("letter %c drawn %d times, want %.0f ±10%%", r, counts[r], want)
		}
	}

	// A reader that runs out is an error, not a short code.
	if _, err := newUserCode(&bytes.Reader{}); err == nil {
		t.Error("newUserCode with an empty reader succeeded")
	}
	if _, err := newUserCode(bytes.NewReader(make([]byte, 15))); err == nil {
		t.Error("newUserCode with 15 bytes succeeded")
	}
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// normalizeUserCode accepts what people type (case, spaces, dashes) and nothing else.
func TestNormalizeUserCode(t *testing.T) {
	valid := map[string]string{
		"KXQM-BTRD":     "KXQMBTRD",
		"kxqm-btrd":     "KXQMBTRD",
		"kxqm btrd":     "KXQMBTRD",
		" KxQm-BtRd ":   "KXQMBTRD",
		"KXQM\tBTRD":    "KXQMBTRD",
		"kxqmbtrd":      "KXQMBTRD",
		"KX-QM-BT-RD":   "KXQMBTRD",
		"k x q m b trd": "KXQMBTRD",
	}
	for in, want := range valid {
		got, ok := normalizeUserCode(in)
		if !ok || got != want {
			t.Errorf("normalizeUserCode(%q) = %q, %v; want %q, true", in, got, ok, want)
		}
	}

	invalid := []string{
		"",               // empty
		"KXQM-BTR",       // too short
		"KXQM-BTRDX",     // too long
		"KXQMBTRDXX",     // 10 characters
		"KXQM-BTAD",      // vowel A
		"KXQM-BTED",      // vowel E
		"KXQM-BTID",      // vowel I
		"KXQM-BTOD",      // vowel O
		"KXQM-BTUD",      // vowel U
		"KXQM-BT2D",      // digit
		"KXQM-BT0D",      // digit
		"KXQM-BT_D",      // other punctuation
		"KXQM_BTRD",      // underscore isn't a separator
		"ＫXQM-BTRD",      // fullwidth letter
		"KXQM-BTRD\x00",  // NUL
		"KXQM\u00a0BTRD", // non-breaking space isn't skipped
		"KXQM\u200bBTRD", // zero-width space isn't skipped
	}
	for _, in := range invalid {
		if got, ok := normalizeUserCode(in); ok {
			t.Errorf("normalizeUserCode(%q) = %q, true; want false", in, got)
		}
	}
}

func TestFormatUserCode(t *testing.T) {
	if got := FormatUserCode("KXQMBTRD"); got != "KXQM-BTRD" {
		t.Errorf("FormatUserCode = %q, want KXQM-BTRD", got)
	}
	// Anything else is returned as is.
	for _, in := range []string{"", "KXQM", "KXQMBTRDX"} {
		if got := FormatUserCode(in); got != in {
			t.Errorf("FormatUserCode(%q) = %q, want unchanged", in, got)
		}
	}
}

func TestLooksLikeMachineToken(t *testing.T) {
	body := strings.Repeat("A", 52) // A is in A-Z2-7
	valid := []string{
		TokenPrefix + body,
		TokenPrefix + "234567" + strings.Repeat("Z", 46),
	}
	for _, s := range valid {
		if !LooksLikeMachineToken(s) {
			t.Errorf("LooksLikeMachineToken(%q) = false, want true", s)
		}
	}
	invalid := []string{
		"",
		"qv_dev_",
		TokenPrefix + strings.Repeat("A", 51), // too short
		TokenPrefix + strings.Repeat("A", 53), // too long
		TokenPrefix + strings.Repeat("a", 52), // lower case
		TokenPrefix + strings.Repeat("A", 51) + "1", // 1 isn't base32
		TokenPrefix + strings.Repeat("A", 51) + "8", // 8 isn't base32
		TokenPrefix + strings.Repeat("A", 51) + "=", // padding
		"qv_pat_" + strings.Repeat("A", 52),         // wrong prefix
		"qv_mcp_" + strings.Repeat("A", 52),         // wrong prefix
		"qv_dev_" + strings.Repeat("A", 52) + "\n",  // trailing newline
		" " + TokenPrefix + strings.Repeat("A", 52), // leading space
		"QV_DEV_" + strings.Repeat("A", 52),         // upper-case prefix
	}
	for _, s := range invalid {
		if LooksLikeMachineToken(s) {
			t.Errorf("LooksLikeMachineToken(%q) = true, want false", s)
		}
	}
}

func TestParsePublicKey(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(key)
	got, err := parsePublicKey(encoded)
	if err != nil || !bytes.Equal(got, key) {
		t.Errorf("parsePublicKey(random) = %x, %v", got, err)
	}
	// Surrounding whitespace is trimmed.
	if got, err := parsePublicKey("  " + encoded + "\n"); err != nil || !bytes.Equal(got, key) {
		t.Errorf("parsePublicKey(trimmed) = %x, %v", got, err)
	}
	// Every non-zero byte value is accepted, and the key is returned verbatim.
	if got, err := parsePublicKey(base64.StdEncoding.EncodeToString(append([]byte{1}, make([]byte, 31)...))); err != nil || len(got) != 32 || got[0] != 1 {
		t.Errorf("parsePublicKey(minimal key) = %x, %v", got, err)
	}

	invalid := map[string]string{
		"empty":         "",
		"not b64":       "not base64!",
		"31 bytes":      base64.StdEncoding.EncodeToString(make([]byte, 31)),
		"33 bytes":      base64.StdEncoding.EncodeToString(append(make([]byte, 32), 7)),
		"all zeros":     base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"bad char":      "!" + encoded[1:],
		"trailing data": encoded + "AAAA",
	}
	for name, s := range invalid {
		if _, err := parsePublicKey(s); !apperr.IsKind(err, apperr.KindInvalid) {
			t.Errorf("parsePublicKey(%s) = %v, want invalid", name, err)
		}
	}
}

// paddedPlatform is padded with spaces to check that normalizePlatform trims.
var paddedPlatform = " linux/amd64 "

func TestNormalizePlatform(t *testing.T) {
	for in, want := range map[string]string{
		"darwin/arm64":  "darwin-arm64",
		"darwin-arm64":  "darwin-arm64",
		paddedPlatform:  "linux-amd64",
		"windows/amd64": "windows-amd64",
		"freebsd_14/ar": "freebsd_14-ar",
	} {
		got, err := normalizePlatform(in)
		if err != nil || got != want {
			t.Errorf("normalizePlatform(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"",
		"Darwin arm64",
		"Darwin/arm64",
		"../x",
		"darwin/../arm64",
		"darwin",
		"darwin/",
		"/arm64",
		"darwin/arm64/extra",
		"darwin--arm64",
		"darwin /arm64",
		strings.Repeat("a", 25) + "/arm64",
		strings.Repeat("a", 65),
	} {
		if _, err := normalizePlatform(in); !apperr.IsKind(err, apperr.KindInvalid) {
			t.Errorf("normalizePlatform(%q) = %v, want invalid", in, err)
		}
	}
}

func TestCleanText(t *testing.T) {
	// ANSI escapes lose the ESC byte; the parameters stay as plain text.
	if got, want := cleanText("\x1b[31mred\x1b[0m", 100), "[31mred[0m"; got != want {
		t.Errorf("cleanText(ANSI) = %q, want %q", got, want)
	}
	// Bidi overrides, zero-width and other format characters, and C0/C1 controls go.
	for name, in := range map[string]string{
		"right-to-left override": "a\u202eb",
		"zero-width space":       "a\u200bb",
		"byte order mark":        "a\ufeffb",
		"NUL":                    "a\x00b",
		"DEL":                    "a\x7fb",
		"C1 control":             "a\u0085b",
		"BEL":                    "a\x07b",
	} {
		if got := cleanText(in, 100); got != "ab" {
			t.Errorf("cleanText(%s) = %q, want %q", name, got, "ab")
		}
	}
	// Line breaks, tabs and ordinary Unicode stay.
	kept := "one\ntwo\tthree é 日本"
	if got := cleanText(kept, 100); got != kept {
		t.Errorf("cleanText(kept) = %q, want %q", got, kept)
	}
	// The cut is in bytes, and a rune cut in half is dropped.
	if got := cleanText("hello", 3); got != "hel" {
		t.Errorf("cleanText(hello, 3) = %q, want %q", got, "hel")
	}
	if got := cleanText("a😀b", 3); got != "a" {
		t.Errorf("cleanText(a😀b, 3) = %q, want %q", got, "a")
	}
	if got := cleanText("é", 1); got != "" {
		t.Errorf("cleanText(é, 1) = %q, want empty", got)
	}
	// Whatever comes out is valid UTF-8 no longer than n bytes.
	for _, s := range []string{"héllo 日本😀", strings.Repeat("é", 10), "\xff\xfea"} {
		for n := range 20 {
			got := cleanText(s, n)
			if len(got) > n {
				t.Errorf("cleanText(%q, %d) has %d bytes, longer than n", s, n, len(got))
			}
			if !utf8.ValidString(got) {
				t.Errorf("cleanText(%q, %d) = %q is not valid UTF-8", s, n, got)
			}
		}
	}
}
