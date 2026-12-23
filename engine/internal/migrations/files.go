package migrations

import (
	"embed"
	"io/fs"
	"os"
)

//go:embed sql/*.sql sql/meta/_journal.json
var builtin embed.FS

// Files is the migration folder at dir, or the one this binary was built with when dir is empty: the binary and the
// schema it needs always belong together. A folder is for a plugin's own journal and for tests.
func Files(dir string) fs.FS {
	if dir != "" {
		return os.DirFS(dir)
	}
	files, err := fs.Sub(builtin, "sql")
	if err != nil {
		panic(err) // the name above is a constant
	}
	return files
}

// Source names dir in a message.
func Source(dir string) string {
	if dir != "" {
		return dir
	}
	return "this binary"
}
