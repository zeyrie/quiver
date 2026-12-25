package jsonc

// Checked exposes the safety net every edit goes through.
func Checked(keyPath string, out []byte) ([]byte, error) { return checked(keyPath, out) }
