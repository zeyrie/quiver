// Package content is the pure content library behind the content-addressed store
// (docs/02-architecture.md#content-store, ADR-004): SHA-256 hashes, canonical skill trees, tarball import and
// export, and SKILL.md frontmatter parsing. It never touches the database or the network.
//
// Skill content is kept byte-for-byte. Parsing SKILL.md's frontmatter only reads values for listing and
// warnings; it never rewrites the file.
package content

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Hash is a SHA-256 digest. Its text form is lowercase hex; in a manifest a content pointer is prefixed with
// "sha256:".
type Hash [sha256.Size]byte

// HashBytes returns the SHA-256 of b.
func HashBytes(b []byte) Hash { return sha256.Sum256(b) }

// ParseHash parses 64 hex characters into a Hash. Upper- or lowercase is accepted; String always returns
// lowercase.
func ParseHash(s string) (Hash, error) {
	var h Hash
	if len(s) != hex.EncodedLen(len(h)) {
		return h, invalid(CodeInvalidHash, "sha256", "a sha256 hash is 64 hex characters")
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return h, invalid(CodeInvalidHash, "sha256", "a sha256 hash is 64 hex characters")
	}
	copy(h[:], b)
	return h, nil
}

// HashFromBytes parses the raw 32 bytes of a digest.
func HashFromBytes(b []byte) (Hash, error) {
	var h Hash
	if len(b) != len(h) {
		return h, invalid(CodeInvalidHash, "sha256", "a sha256 hash is 32 bytes")
	}
	copy(h[:], b)
	return h, nil
}

// String returns the hash as 64 lowercase hex characters.
func (h Hash) String() string { return hex.EncodeToString(h[:]) }

// Prefixed returns "sha256:<hex>", the form the manifest uses.
func (h Hash) Prefixed() string { return "sha256:" + h.String() }

// IsZero reports whether h is the zero hash.
func (h Hash) IsZero() bool { return h == Hash{} }

// Bytes returns a copy of the hash's bytes.
func (h Hash) Bytes() []byte { return append([]byte(nil), h[:]...) }

// ParsePrefixed parses "sha256:<hex>".
func ParsePrefixed(s string) (Hash, error) {
	rest, ok := strings.CutPrefix(s, "sha256:")
	if !ok {
		return Hash{}, invalid(CodeInvalidHash, "sha256", "a content hash starts with sha256:")
	}
	return ParseHash(rest)
}
