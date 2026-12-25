// Package vault holds the end-to-end formats that clients (the CLI and the console) and the server agree on
// (docs/08-security.md#secrets-vault, ADR-015). It is a pure library: no I/O, no server or client state.
package vault

import (
	"crypto/sha256"
	"encoding/base32"
	"strings"
)

// PublicKeySize is the size of a machine's raw X25519 public key.
const PublicKeySize = 32

// fingerprintEncoding is Crockford's base32 alphabet (no I, L, O or U), so a fingerprint reads aloud and compares
// by eye without look-alike characters.
var fingerprintEncoding = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// Fingerprint is how people compare a machine's key on two screens (docs/08-security.md#a-new-machine-gets-the-vault-key):
// the first 80 bits of SHA-256 of the raw X25519 public key, in Crockford base32, as four groups of four
// characters joined by dashes, e.g. KQ7M-D2XR-9TBF-4WNA.
func Fingerprint(publicKey []byte) string {
	sum := sha256.Sum256(publicKey)
	s := fingerprintEncoding.EncodeToString(sum[:10]) // 80 bits = 16 characters
	groups := make([]string, 0, 4)
	for i := 0; i < len(s); i += 4 {
		groups = append(groups, s[i:i+4])
	}
	return strings.Join(groups, "-")
}
