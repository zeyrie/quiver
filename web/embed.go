// Package web embeds the built console (web/dist) into the server binary.
//
// dist/ holds only a committed .gitkeep until `task web:build` (part of `task build`) runs, so `go build` and
// `go test` work without Node. The server then answers with a page saying the console isn't built.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built console files rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the directory is embedded at compile time; this can't fail
	}
	return sub
}
