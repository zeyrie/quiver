package doctor

import (
	"crypto/rand"
	"math/big"
	"strings"
	"testing"
)

// randText returns n random base62 characters, for tests' generated fake secrets. From 12 characters it's neutral
// filler (see neutral: no placeholder word, no tail that starts a known shape), and from 20 characters its
// entropy is at least 3.6 bits per character, a margin over the scanner's 3.5: so a table case's expected
// finding can't change by chance (a random "xxxx", a cloud key prefix, a low-entropy draw).
func randText(n int) string {
	for {
		s := randTextRaw(n)
		if n < 12 || (neutral(s) && (n < 20 || entropy(s) >= 3.6)) {
			return s
		}
	}
}

// randTextRaw returns n random base62 characters, with no filtering.
func randTextRaw(n int) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	maxN := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, maxN)
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// randBase32 returns n random base32 characters (A-Z, 2-7), as quiver's tokens are after the prefix.
func randBase32(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	var b strings.Builder
	maxN := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, maxN)
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// randBase64 returns n random characters of the standard base64 alphabet.
func randBase64(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var b strings.Builder
	maxN := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, maxN)
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// randHex returns n random lower-case hex characters (2n bytes of randomness).
func randHex(n int) string {
	const alphabet = "0123456789abcdef"
	var b strings.Builder
	maxN := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, maxN)
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// TestHasPlainTextSecret: HasPlainTextSecret, the rule `quiver import` counts MCP servers with, applies the
// same value rules as ScanSecrets to one parsed server table: a value that holds a plain-text secret counts;
// references (${VAR}, {env:VAR}), placeholders and empty values never count, whatever the key is called.
func TestHasPlainTextSecret(t *testing.T) {
	fake := "sk-" + randText(40)
	bearer := "Bearer " + randText(32)
	arg := "a" + randText(31)
	hi := randText(32)
	cases := []struct {
		name string
		v    any
		want bool
	}{
		{"env with a fake api key", map[string]any{"env": map[string]any{"NOTES_TOKEN": fake}}, true},
		{"headers with a bearer token", map[string]any{"headers": map[string]any{"Authorization": bearer}}, true},
		{"args with a --token value", map[string]any{"args": []any{"--token", arg}}, true},
		{"env reference is not a secret", map[string]any{"env": map[string]any{"API_KEY": "${API_KEY}"}}, false},
		{"{env:VAR} reference is not a secret", map[string]any{"env": map[string]any{"API_KEY": "{env:API_KEY}"}}, false},
		{"empty value is not a secret", map[string]any{"api_key": ""}, false},
		{"placeholder is not a secret", map[string]any{"api_key": "your-key-here"}, false},
		{"non-empty env of references only", map[string]any{"env": map[string]any{"TOKEN": "${TOKEN}", "KEY": "$KEY", "PASS": "{file:secret}"}}, false},
		{"nested TOML-shaped table", map[string]any{"env": map[string]any{"KEY": hi}}, true},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		if got := HasPlainTextSecret(tc.v); got != tc.want {
			t.Errorf("%s: HasPlainTextSecret = %v, want %v", tc.name, got, tc.want)
		}
	}
}
