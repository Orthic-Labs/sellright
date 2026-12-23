// Package adminui carries the built admin (packages/admin/dist) in the binary. The release build and `pnpm engine:build:full` copy it
// into files/ before the engine is compiled; a plain `go build` has none, and Files is then nil.
package adminui

import (
	"embed"
	"io/fs"
)

//go:embed all:files
var files embed.FS

// Files is the built admin, or nil when this binary was built without it.
func Files() fs.FS {
	dist, err := fs.Sub(files, "files")
	if err != nil {
		panic(err) // the name above is a constant
	}
	if _, err := fs.Stat(dist, "index.html"); err != nil {
		return nil
	}
	return dist
}
