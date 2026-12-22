package restore

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type world struct {
	t *testing.T
	d Dirs
}

func newWorld(t *testing.T) world {
	dir := t.TempDir()
	w := world{t, Dirs{Base: filepath.Join(dir, "stage"), Live: filepath.Join(dir, "live")}}
	for _, root := range []string{"assets", "downloads", "state"} {
		must(t, os.MkdirAll(filepath.Join(w.d.Live, root), 0o755))
	}
	for _, root := range roots {
		must(t, os.WriteFile(filepath.Join(w.d.Live, root, "sentinel"), []byte("original"), 0o640))
	}
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type entry struct {
	header tar.Header
	data   string
}

func pack(t *testing.T, entries ...entry) []byte {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	w := tar.NewWriter(gz)
	for _, e := range entries {
		h := e.header
		h.Size = int64(len(e.data))
		must(t, w.WriteHeader(&h))
		_, err := io.WriteString(w, e.data)
		must(t, err)
	}
	must(t, w.Close())
	must(t, gz.Close())
	return out.Bytes()
}

func folder(name string, mode int64) entry {
	return entry{header: tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: mode}}
}

func file(name, data string, mode int64) entry {
	return entry{tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode}, data}
}

func good(t *testing.T, root string) []byte {
	return pack(t, folder(root+"/", 0o755), file(root+"/sentinel", "restored", 0o4750), folder(root+"/kept/", 0o500), file(root+"/kept/"+strings.Repeat("n", 150), "long", 0o400))
}

// receive puts a backup set in place; replace changes parts of it.
func (w world) receive(replace map[string][]byte, manifested bool) {
	w.t.Helper()
	set := map[string][]byte{"database.dump": []byte("db"), "assets.tar.gz": good(w.t, "assets"), "downloads.tar.gz": good(w.t, "downloads")}
	for name, data := range replace {
		set[name] = data
	}
	sums := map[string]string{}
	for name, data := range set {
		sum := sha256.Sum256(data)
		sums[name] = "sha256:" + hex.EncodeToString(sum[:])
		must(w.t, w.d.Step("receive", name, bytes.NewReader(data)))
	}
	if manifested {
		raw, err := json.Marshal(map[string]any{"parts": sums})
		must(w.t, err)
		must(w.t, w.d.Step("receive", manifest, bytes.NewReader(raw)))
	}
}

func (w world) run(op string) error { return w.d.Step(op, "", nil) }

func (w world) holds(want string) {
	w.t.Helper()
	for _, root := range roots {
		got, err := os.ReadFile(filepath.Join(w.d.Live, root, "sentinel"))
		if err != nil || string(got) != want {
			w.t.Errorf("%s holds %q (%v), want %q", root, got, err, want)
		}
	}
}

func unlock(t *testing.T, w world) {
	t.Cleanup(func() {
		filepath.WalkDir(filepath.Dir(w.d.Base), func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
}

func TestRestoreAndRollback(t *testing.T) {
	for _, manifested := range []bool{false, true} {
		w := newWorld(t)
		unlock(t, w)
		w.receive(nil, manifested)
		must(t, w.run("stage"))
		w.holds("original")
		must(t, w.run("snapshot"))
		must(t, w.run("promote"))
		w.holds("restored")
		// Set-id bits are dropped, and the owner can always read what was unpacked.
		stat, err := os.Stat(filepath.Join(w.d.Live, "assets", "sentinel"))
		must(t, err)
		if stat.Mode() != 0o750 {
			t.Errorf("mode %v", stat.Mode())
		}
		if stat, err = os.Stat(filepath.Join(w.d.Live, "assets", "kept")); err != nil || stat.Mode().Perm() != 0o700 {
			t.Errorf("folder mode %v %v", stat.Mode(), err)
		}
		must(t, w.run("rollback"))
		w.holds("original")
	}
}

func TestRefusedArchives(t *testing.T) {
	link := func(name, to string, kind byte) entry {
		return entry{header: tar.Header{Name: name, Linkname: to, Typeflag: kind}}
	}
	for _, root := range roots {
		regular := file(root+"/file", "x", 0o644)
		full := good(t, root)
		var trailing bytes.Buffer
		trailing.Write(full)
		gz := gzip.NewWriter(&trailing)
		io.WriteString(gz, "left over")
		gz.Close()
		for name, data := range map[string][]byte{
			"not gzip": []byte("invalid gzip"), "truncated": full[:len(full)-8], "trailing data": trailing.Bytes(), "empty": pack(t),
			"traversal":   pack(t, file(root+"/../escape", "x", 0o644)),
			"absolute":    pack(t, file("/tmp/escape", "x", 0o644)),
			"backslash":   pack(t, file(root+`/a\b`, "x", 0o644)),
			"control":     pack(t, file(root+"/a\nb", "x", 0o644)),
			"symlink":     pack(t, link(root+"/link", "/tmp", tar.TypeSymlink)),
			"hardlink":    pack(t, regular, link(root+"/link", root+"/file", tar.TypeLink)),
			"fifo":        pack(t, link(root+"/fifo", "", tar.TypeFifo)),
			"device":      pack(t, link(root+"/device", "", tar.TypeChar)),
			"twice":       pack(t, regular, regular),
			"under file":  pack(t, regular, file(root+"/file/nested", "x", 0o644)),
			"wrong root":  pack(t, file("other/file", "x", 0o644)),
			"root a file": pack(t, file(root, "x", 0o644)),
		} {
			w := newWorld(t)
			w.receive(map[string][]byte{root + ".tar.gz": data}, false)
			if err := w.run("stage"); err == nil {
				t.Errorf("%s: accepted %s", root, name)
			}
			w.holds("original")
		}
	}
}

func TestManifest(t *testing.T) {
	for _, part := range parts {
		w := newWorld(t)
		w.receive(nil, true)
		f, err := os.OpenFile(filepath.Join(w.d.Base, part), os.O_APPEND|os.O_WRONLY, 0)
		must(t, err)
		f.WriteString("corrupt")
		f.Close()
		if err := w.run("stage"); err == nil || err.Error() != "manifest hash mismatch: "+part {
			t.Errorf("%s: %v", part, err)
		}
	}
	w := newWorld(t)
	w.receive(nil, false)
	must(t, w.d.Step("receive", manifest, strings.NewReader(`{"parts":{"database.dump":"md5:0"}}`)))
	if err := w.run("stage"); err == nil || err.Error() != "missing/invalid manifest hash: database.dump" {
		t.Errorf("bad digest: %v", err)
	}
}

func TestSteps(t *testing.T) {
	w := newWorld(t)
	for _, step := range [][2]string{{"receive", "../x"}, {"receive", ""}, {"nonsense", ""}, {"promote", ""}, {"rollback", ""}} {
		if err := w.d.Step(step[0], step[1], strings.NewReader("")); err == nil {
			t.Errorf("accepted %q", step)
		}
	}
	w.holds("original")
	must(t, w.d.Step("receive", "database.dump", strings.NewReader("first")))
	if w.d.Step("receive", "database.dump", strings.NewReader("second")) == nil {
		t.Error("a received part was replaced")
	}
	stat, err := os.Stat(filepath.Join(w.d.Base, "database.dump"))
	must(t, err)
	if stat.Mode() != 0o600 {
		t.Errorf("part mode %v", stat.Mode())
	}
}

func TestAssertEmpty(t *testing.T) {
	for _, root := range []string{"assets", "downloads", "state"} {
		w := newWorld(t)
		for _, r := range roots {
			must(t, os.Remove(filepath.Join(w.d.Live, r, "sentinel")))
		}
		must(t, w.run("assert-empty"))
		live := filepath.Join(w.d.Live, root)
		must(t, os.WriteFile(filepath.Join(live, "unexpected"), nil, 0o600))
		if w.run("assert-empty") == nil {
			t.Error("accepted files in " + root)
		}
		must(t, os.RemoveAll(live))
		if w.run("assert-empty") == nil {
			t.Error("accepted a missing " + root)
		}
		must(t, os.Symlink(t.TempDir(), live))
		if w.run("assert-empty") == nil {
			t.Error("accepted a link as " + root)
		}
	}
}

// A promotion that stops half way, after assets were replaced and downloads emptied, is undone by rollback.
func TestInterruptedPromotion(t *testing.T) {
	w := newWorld(t)
	unlock(t, w)
	w.receive(nil, false)
	must(t, w.run("stage"))
	must(t, w.run("snapshot"))
	must(t, syscall.Mkfifo(filepath.Join(w.d.Base, "next", "downloads", "pipe"), 0o600))
	if w.run("promote") == nil {
		t.Fatal("promoted a pipe")
	}
	must(t, w.run("rollback"))
	w.holds("original")
}

// A snapshot that stops half way leaves no mark, so nothing can be promoted over files that were not saved.
func TestInterruptedSnapshot(t *testing.T) {
	w := newWorld(t)
	w.receive(nil, false)
	must(t, w.run("stage"))
	must(t, syscall.Mkfifo(filepath.Join(w.d.Live, "downloads", "pipe"), 0o600))
	if w.run("snapshot") == nil {
		t.Fatal("copied a pipe")
	}
	if err := w.run("promote"); err == nil || err.Error() != "missing rollback snapshot" {
		t.Fatalf("promote: %v", err)
	}
	w.holds("original")
}
