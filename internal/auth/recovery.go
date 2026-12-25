package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2Params are the argon2id costs of recovery code hashes.
type Argon2Params struct {
	Memory  uint32 // KiB
	Time    uint32
	Threads uint8
}

// DefaultArgon2 follows OWASP's minimum for argon2id (19 MiB, 2 passes, 1 thread).
var DefaultArgon2 = Argon2Params{Memory: 19 * 1024, Time: 2, Threads: 1}

const (
	argonSaltLen = 16
	argonKeyLen  = 32
	// recoveryAlphabet leaves out characters that are easy to confuse (0/o, 1/l/i).
	recoveryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	recoveryLen      = 10 // about 49 bits; shown as xxxxx-xxxxx
)

// newRecoveryCode returns a random code such as "k7m2p-x9qrt". rand.Int never wraps around, so every character is
// equally likely.
func newRecoveryCode(random io.Reader) (string, error) {
	var b strings.Builder
	n := big.NewInt(int64(len(recoveryAlphabet)))
	for i := range recoveryLen {
		if i == recoveryLen/2 {
			b.WriteByte('-')
		}
		c, err := rand.Int(random, n)
		if err != nil {
			return "", fmt.Errorf("auth: make recovery code: %w", err)
		}
		b.WriteByte(recoveryAlphabet[c.Int64()])
	}
	return b.String(), nil
}

// normalizeRecoveryCode makes "K7M2P X9QRT" and "k7m2p-x9qrt" the same.
func normalizeRecoveryCode(code string) string { return strings.ToLower(cleanCode(code)) }

// hashRecoveryCode returns the argon2id hash of a code in PHC string format.
func hashRecoveryCode(random io.Reader, p Argon2Params, code string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := io.ReadFull(random, salt); err != nil {
		return "", fmt.Errorf("auth: make salt: %w", err)
	}
	key := argon2.IDKey([]byte(normalizeRecoveryCode(code)), salt, p.Time, p.Memory, p.Threads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.Memory, p.Time, p.Threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

var errBadHash = errors.New("auth: malformed recovery code hash")

// recoveryCodeMatches reports whether code hashes to encoded, using the parameters stored with it.
func recoveryCodeMatches(encoded, code string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errBadHash
	}
	var version int
	var p Argon2Params
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errBadHash
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Time, &p.Threads); err != nil {
		return false, errBadHash
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false, errBadHash
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false, errBadHash
	}
	got := argon2.IDKey([]byte(normalizeRecoveryCode(code)), salt, p.Time, p.Memory, p.Threads, uint32(len(want))) //nolint:gosec // G115: len of a decoded hash
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
