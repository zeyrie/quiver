package doctor

import (
	"crypto/rand"
	"math/big"
	"strings"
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
