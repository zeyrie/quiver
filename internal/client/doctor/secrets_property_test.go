package doctor

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
)

// TestClassifyProperty generates many random values of every kind the leak fixtures use (the same shapes, the
// same random parts with a shared distinctive suffix), drawn as the fixtures draw them (no placeholder word by chance) and checks each is found with the right kind. The e2e
// leak test uses fixed values so it can't flake; the randomness lives here. On a failure only the value's shape
// is printed (length and character classes per part), never the value, so the failure can be reproduced by
// shape without putting a random secret-looking string in a log.
func TestClassifyProperty(t *testing.T) {
	const rounds = 2000
	for round := range rounds {
		suffix := leakSuffix()
		randPart := func(n int) string {
			if n <= len(suffix) {
				return suffix[len(suffix)-n:]
			}
			return nonPlaceholder(func() string { return randText(n-len(suffix)) + suffix })
		}
		jwt := "eyJ" + randPart(16) + ".eyJ" + randPart(16) + "." + randPart(24)
		cases := []struct {
			name, key, prefix, random, after, want string
		}{
			{"quiver token", "TOKEN", "qv_dev_", nonPlaceholder(func() string { return randBase32(28) + suffix }), "", KindQuiverToken},
			{"project api key", "NOTES_TOKEN", "sk-proj-", randPart(40), "", KindAPIKey},
			{"provider api key", "k", "AIza", randPart(35), "", KindAPIKey},
			{"access token", "Y", "ghp_", randPart(36), "", KindAccessToken},
			{"fine-grained token", "u", "github_pat_", randPart(40), "", KindAccessToken},
			{"repository token", "v", "glpat-", randPart(30), "", KindAccessToken},
			{"chat token", "w", "xoxb-", randPart(30), "", KindAccessToken},
			{"cloud key", "cloud", "AKIA", strings.ToUpper(randPart(16)), "", KindCloudKey},
			{"private key", "k", "-----BEGIN RSA PRIVATE KEY-----\n", randPart(64), "\n-----END RSA PRIVATE KEY-----\n", KindPrivateKey},
			{"bearer header", "Authorization", "Bearer ", randPart(32), "", KindBearerHeader},
			{"basic auth", "H", "Basic ", randPart(24), "", KindBasicAuth},
			{"url credential", "dsn", "https://user:", randPart(20), "@host.example/x", KindURLCredential},
			{"high entropy", "Authorization", "h", nonPlaceholder(func() string { return "h" + randPart(31) })[1:], "", KindHighEntropy},
			{"url query", "u", "https://example.com/cb?token=", randPart(24), "", KindURLQuery},
			{"signed web token", "jwt", "", jwt, "", KindJWT},
			{"hex api key", "api_key", "", randHex(32), "", KindHighEntropy},
			{"uuid api key", "X_API_KEY", "", uuidOf(randHex(32)), "", KindHighEntropy},
		}
		for _, tc := range cases {
			value := tc.prefix + tc.random + tc.after
			if kind, ok := classify(tc.key, strings.TrimSpace(value)); !ok || kind != tc.want {
				t.Fatalf("round %d, %s under %q: classify = %q, %v; want %q\nvalue shape: prefix %q + random %s + %q",
					round, tc.name, tc.key, kind, ok, tc.want, tc.prefix, shapeOf(tc.random), tc.after)
			}
		}
		// The argument rule: the value after --api-key, and the value of --token=VALUE.
		arg1 := nonPlaceholder(func() string { return "a" + randText(15) + suffix })
		arg2 := nonPlaceholder(func() string { return "b" + randText(15) + suffix })
		var out []finding
		walk([]string{"command"}, []any{"npx", "-y", "srv", "--api-key", arg1, "--token=" + arg2}, &out)
		if len(out) != 2 || out[0].kind != KindArgument || out[0].keyPath != "command.#4" ||
			out[1].kind != KindArgument || out[1].keyPath != "command.#5" {
			t.Fatalf("round %d, arguments: %d findings %v; want two %q at command.#4 and command.#5\narg1 shape %s, arg2 shape %s",
				round, len(out), kindsOf(out), KindArgument, shapeOf(arg1), shapeOf(arg2))
		}
	}
}

// shapeOf describes s by length and character classes only, e.g. "len 32 (lower 5, upper 20, digit 7)", plus
// the class of its first character: enough to see why a rule passed or failed, nothing of the value itself.
func shapeOf(s string) string {
	var lower, upper, digit, other int
	for _, r := range s {
		switch {
		case unicode.IsLower(r):
			lower++
		case unicode.IsUpper(r):
			upper++
		case unicode.IsDigit(r):
			digit++
		default:
			other++
		}
	}
	first := "none"
	if s != "" {
		switch r := rune(s[0]); {
		case unicode.IsLower(r):
			first = "lower"
		case unicode.IsUpper(r):
			first = "upper"
		case unicode.IsDigit(r):
			first = "digit"
		default:
			first = "other"
		}
	}
	return fmt.Sprintf("len %d (lower %d, upper %d, digit %d, other %d; first %s; %d distinct)", len(s), lower, upper, digit, other, first, distinct(s))
}

// kindsOf lists the findings' key paths and kinds (no values: findings never hold one).
func kindsOf(fs []finding) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.keyPath+": "+f.kind)
	}
	return out
}

// uuidOf formats 32 hex characters as a UUID.
func uuidOf(h string) string { return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32] }
