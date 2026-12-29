package licensing

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// An engine with one store keeps serving files that lie directly in the download directory.
func TestFilesBesideTheFoldersBelongToAnOnlyStore(t *testing.T) {
	const own, gone = "11111111-0000-4000-8000-000000000001", "22222222-0000-4000-8000-000000000002"
	dir := t.TempDir()
	for _, name := range []string{"app.zip", gone + "/app.zip"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	only := func(yes bool) func() (bool, error) { return func() (bool, error) { return yes, nil } }
	for _, path := range []string{"app.zip", filepath.Join(dir, "app.zip")} {
		f, err := openFile(dir, own, path, only(true))
		if err != nil || f == nil {
			t.Fatalf("%s of an only store: %v %v", path, f, err)
		}
		text, _ := io.ReadAll(f)
		_ = f.Close()
		if string(text) != "app.zip" {
			t.Errorf("%s: %q", path, text)
		}
	}
	if f, err := openFile(dir, own, "app.zip", only(false)); f != nil || !errors.Is(err, errShared) {
		t.Errorf("with several stores: %v %v", f, err)
	}
	if f, err := openFile(dir, own, gone+"/app.zip", only(true)); f != nil || err != nil {
		t.Errorf("the folder of a store that is gone: %v %v", f, err)
	}
}
