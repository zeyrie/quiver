package manifest

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/zeyrie/quiver/internal/client/fsx"
)

// Cached is manifest.json in quiver's state directory (~/.local/state/quiver): the last fetched manifest exactly
// as the server sent it, with its ETag, so a sync can send If-None-Match and fall back to it when the server is
// unreachable.
type Cached struct {
	ETag      string          `json:"etag"`
	FetchedAt time.Time       `json:"fetched_at"`
	Manifest  json.RawMessage `json:"manifest"`
}

// LoadCache reads the cached manifest. It returns ErrNoManifest if there is none.
func LoadCache(path string) (*Cached, *Manifest, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- quiver's own file
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, ErrNoManifest
	}
	if err != nil {
		return nil, nil, err
	}
	var c Cached
	if err := json.Unmarshal(data, &c); err != nil {
		// Quiver's own cache file: the message is fixed anyway.
		return nil, nil, errors.New("the cached manifest.json is damaged; run sync while online")
	}
	m, err := Parse(c.Manifest)
	if err != nil {
		return nil, nil, err
	}
	return &c, m, nil
}

// SaveCache writes the cached manifest atomically.
func SaveCache(path string, c Cached) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(data, '\n'), 0o644, true)
}
