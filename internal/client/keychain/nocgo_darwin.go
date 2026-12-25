//go:build darwin && !cgo

package keychain

const (
	macOSAvailable   = false
	darwinWithoutCgo = true
)

func newMacOS() Store { return nil }

func newMacOSService(string) Store { return nil }
