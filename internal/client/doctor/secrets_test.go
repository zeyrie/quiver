package doctor

import (
	"crypto/rand"
	"math/big"
	"strings"
)

// randText returns n random base62 characters, for tests and manual runs' generated fake secrets.
func randText(n int) string {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	max := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, max)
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
	max := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, max)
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
	max := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, max)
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
	max := big.NewInt(int64(len(alphabet)))
	for range n {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[v.Int64()])
	}
	return b.String()
}

// randBytes returns n random bytes (a key-shaped value).
func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}
