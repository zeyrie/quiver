//go:build !darwin

package keychain

const (
	macOSAvailable = false
	// darwinWithoutCgo is true only for macOS builds without cgo (no Security framework).
	darwinWithoutCgo = false
)

func newMacOS() Store { return nil }

func newMacOSService(string) Store { return nil }
