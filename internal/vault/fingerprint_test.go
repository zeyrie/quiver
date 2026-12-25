package vault

import (
	"regexp"
	"testing"
)

func TestFingerprint(t *testing.T) {
	key := make([]byte, PublicKeySize)
	for i := range key {
		key[i] = byte(i)
	}
	got := Fingerprint(key)
	// SHA-256(00 01 … 1f) starts 630dcd2966c4336691125448bbb25b4f…; its first 10 bytes in Crockford base32 (checked independently).
	if want := "CC6W-TAB6-RGSP-D48J"; got != want {
		t.Errorf("Fingerprint = %s, want %s", got, want)
	}
	if !regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){3}$`).MatchString(got) {
		t.Errorf("Fingerprint %s isn't four groups of Crockford base32", got)
	}
	key[0] ^= 1
	if Fingerprint(key) == got {
		t.Error("a different key gave the same fingerprint")
	}
}
