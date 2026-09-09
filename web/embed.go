// Package web embeds the built single-page UI into the binary.
//
// dist/ is committed deliberately. Embedding it means `go build` on a clean
// clone produces a binary that serves the whole product with no Node toolchain
// present — one artefact to run, and one fewer prerequisite in the
// clean-environment check. Rebuild it with `npm ci && npm run build` in web/.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built UI rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// Unreachable: the embed directive above guarantees the directory
		// exists at compile time.
		panic("web: dist not embedded: " + err.Error())
	}
	return sub
}
