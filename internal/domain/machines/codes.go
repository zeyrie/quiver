package machines

import (
	"encoding/base64"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"

	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/vault"
)

// userCodeAlphabet has 20 consonants: no vowels (no words), nothing that looks like a digit, as RFC 8628 §6.1
// suggests. Eight characters give 20^8 ≈ 2^34.6 codes; with the claim rate limits and a 10-minute lifetime,
// guessing one is out of reach.
const userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

// UserCodeLength is the number of characters in a user code (shown as XXXX-XXXX).
const UserCodeLength = 8

// newUserCode draws a user code uniformly from the alphabet, by rejection sampling.
func newUserCode(r io.Reader) (string, error) {
	const limit = 256 - 256%len(userCodeAlphabet) // 240: bytes at or above it would bias the draw
	out := make([]byte, 0, UserCodeLength)
	buf := make([]byte, 16)
	for len(out) < UserCodeLength {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", fmt.Errorf("machines: make user code: %w", err)
		}
		for _, b := range buf {
			if int(b) < limit && len(out) < UserCodeLength {
				out = append(out, userCodeAlphabet[int(b)%len(userCodeAlphabet)])
			}
		}
	}
	return string(out), nil
}

// FormatUserCode shows a normalized user code as XXXX-XXXX.
func FormatUserCode(code string) string {
	if len(code) != UserCodeLength {
		return code
	}
	return code[:4] + "-" + code[4:]
}

// normalizeUserCode accepts what people type: any case, with spaces or dashes. It returns false for anything
// that can't be a user code.
func normalizeUserCode(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ' || r == '-' || r == '\t':
			continue
		case b.Len() >= UserCodeLength:
			return "", false
		}
		r = unicode.ToUpper(r)
		if r > unicode.MaxASCII || !strings.ContainsRune(userCodeAlphabet, r) {
			return "", false
		}
		b.WriteRune(r)
	}
	if b.Len() != UserCodeLength {
		return "", false
	}
	return b.String(), true
}

func hashUserCode(normalized string) []byte { return secret.Hash("user-code:" + normalized) }

// tokenPattern is the exact shape of a machine token: the prefix and 32 random bytes in base32 (gokit/secret).
var tokenPattern = regexp.MustCompile(`^` + TokenPrefix + `[A-Z2-7]{52}$`)

// LooksLikeMachineToken reports whether s has the shape of a machine token. It says nothing about validity.
func LooksLikeMachineToken(s string) bool { return tokenPattern.MatchString(s) }

// devicePattern is the shape of a device code (gokit/secret's base32).
var devicePattern = regexp.MustCompile(`^[A-Z2-7]{52}$`)

// Input limits for enrollment.
const (
	maxHostname = 253
	maxLabel    = 64
	maxPlatform = 64
)

var (
	platformPattern = regexp.MustCompile(`^[a-z0-9_]{1,24}[-/][a-z0-9_]{1,24}$`)
	slugPattern     = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// parsePublicKey decodes the CLI's X25519 public key (standard base64 of the 32 raw bytes).
func parsePublicKey(s string) ([]byte, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(s))
	if err != nil || len(key) != vault.PublicKeySize {
		return nil, apperr.Invalid("public_key", "public_key must be the base64 of a 32-byte X25519 public key")
	}
	zero := true
	for _, b := range key {
		zero = zero && b == 0
	}
	if zero {
		return nil, apperr.Invalid("public_key", "public_key can't be all zeros")
	}
	return key, nil
}

// validText checks a short human-readable value: valid UTF-8, no control or format characters, at most n bytes.
func validText(field, s string, n int, required bool) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "" && required:
		return "", apperr.Invalid(field, field+" is required")
	case len(s) > n:
		return "", apperr.Invalid(field, fmt.Sprintf("%s may be at most %d bytes", field, n))
	}
	for _, r := range s {
		if r == unicode.ReplacementChar || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", apperr.Invalid(field, field+" may only contain printable characters")
		}
	}
	return s, nil
}

// normalizePlatform accepts darwin/arm64 (what the CLI sends) or darwin-arm64 and stores the latter.
func normalizePlatform(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) > maxPlatform || !platformPattern.MatchString(s) {
		return "", apperr.Invalid("platform", "platform must look like darwin-arm64 or linux/amd64")
	}
	return strings.Replace(s, "/", "-", 1), nil
}

func validateProfileSlug(field, slug string, required bool) error {
	if slug == "" && !required {
		return nil
	}
	if len(slug) == 0 || len(slug) > 64 || !slugPattern.MatchString(slug) {
		return apperr.Invalid(field, field+" must be a profile slug: lowercase letters, digits and single hyphens")
	}
	return nil
}
