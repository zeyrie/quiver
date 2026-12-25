package keychain

import (
	"errors"
	"os"
)

// ErrNoMacOSKeychain is returned on a macOS build without cgo, which can't reach the Security framework.
var ErrNoMacOSKeychain = errors.New("this quiver binary was built without cgo, so it can't use the macOS Keychain; " +
	"install an official build, or set QUIVER_KEYCHAIN=file to keep tokens in a file readable only by you in quiver's state directory (~/.local/state/quiver/keyring)")

// Default returns the platform keychain: the macOS login keychain when this build has it, otherwise the
// file fallback in fallbackDir. QUIVER_KEYCHAIN=file forces the fallback (for headless boxes and CI). A macOS
// build without cgo refuses to fall back silently: the user has to ask for the file explicitly.
func Default(fallbackDir string) (Store, error) {
	return defaultFor(os.Getenv("QUIVER_KEYCHAIN"), fallbackDir, macOSAvailable, darwinWithoutCgo)
}

func defaultFor(setting, fallbackDir string, macOS, darwinNoCgo bool) (Store, error) {
	switch {
	case setting == "file":
		return NewFile(fallbackDir), nil
	case setting != "":
		return nil, errors.New(`QUIVER_KEYCHAIN must be "file" or unset`)
	case macOS:
		return newMacOS(), nil
	case darwinNoCgo:
		return nil, ErrNoMacOSKeychain
	default:
		return NewFile(fallbackDir), nil
	}
}
