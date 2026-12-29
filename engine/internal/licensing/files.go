package licensing

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Orthic-Labs/sellright/engine/internal/releases"
)

// errShared is a file beside the stores' folders while the engine has several stores: nobody can tell whose it is.
var errShared = errors.New("the file is not in the store's download folder")

// openFile opens a store's file, which lies in dir/<store id>. A path that leads out of that folder, also through a link, has
// none: the row that names it was written by the store and proves nothing about the file. An engine with one store may
// keep its files directly in dir, as every engine did before stores had folders. nil means that there is no such file.
func openFile(dir, storeID, stored string, onlyStore func() (bool, error)) (*os.File, error) {
	base, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if filepath.IsAbs(stored) { // written before a release had to name a place in the folder
		if stored, err = filepath.Rel(base, stored); err != nil {
			return nil, nil
		}
	}
	name, ok := releases.LocalPath(storeID, stored)
	if !ok {
		return nil, nil
	}
	if f, err := openIn(filepath.Join(base, storeID), name); f != nil || err != nil {
		return f, err
	}
	f, err := openIn(base, name)
	if f == nil || err != nil {
		return nil, err
	}
	switch only, err := onlyStore(); {
	case err != nil:
		_ = f.Close()
		return nil, err
	case !only:
		_ = f.Close()
		return nil, errShared
	}
	return f, nil
}

// openIn opens a regular file below dir. os.Root keeps .. and links inside.
func openIn(dir, name string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if info, err := root.Stat(name); err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, nil
	}
	return f, nil
}
