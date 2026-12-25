package fsx

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
)

var (
	// ErrNotRegular means the path isn't a regular file (a FIFO, a directory, a device): nothing was read.
	ErrNotRegular = errors.New("isn't a regular file")
	// ErrTooLarge means the file holds more than the limit.
	ErrTooLarge = errors.New("is larger than the limit")
)

// ReadRegular reads a user-writable file (an agent tool's config, quiver's own) of at most limit bytes, like
// os.ReadFile but safe on anything that isn't a regular file: it opens with O_NONBLOCK, so a FIFO or device
// where a config file should be doesn't hang the reader, and checks Stat before reading (ErrNotRegular when it
// isn't a regular file; ErrTooLarge, with the first limit bytes, when the file is over the limit). Symlinks are followed on purpose: dotfile
// managers link these files.
func ReadRegular(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- the caller chose this config path
	if err != nil {
		return nil, err // includes fs.ErrNotExist
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		// The first limit bytes come back with ErrTooLarge, for a caller that still wants to look at them (to
		// say why a file is unusable, say); others just check the error.
		return data[:limit], ErrTooLarge
	}
	return data, nil
}

// ErrNotExist is fs.ErrNotExist, for callers that test for a missing file.
var ErrNotExist = fs.ErrNotExist
