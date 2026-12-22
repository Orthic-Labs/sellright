// Package restore is the file half of `sellright restore` inside a disposable API container: it receives the backup parts,
// checks and unpacks them beside the live folders, keeps a copy of the live files, and swaps them. The host script
// deploy/sellright.sh drives it one step at a time. It holds the rules of the helper the script installs in the
// TypeScript image: no archive path reaches an external tool, and only plain files and folders below the expected root
// are written.
package restore

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Dirs are where a step works. Base holds the received parts, the unpacked next files and the previous files; Live holds
// the folders assets, downloads and state.
type Dirs struct{ Base, Live string }

// Default is the layout inside the appliance's container.
var Default = Dirs{Base: "/tmp/sellright-restore", Live: "/app/var"}

var (
	parts = []string{"database.dump", "assets.tar.gz", "downloads.tar.gz"}
	roots = []string{"assets", "downloads"}
	hash  = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

const manifest = "manifest.json"

// Main runs one step: [--base DIR] [--live DIR] receive PART | stage | assert-empty | snapshot | promote | rollback.
// It returns the exit code.
func Main(args []string, stdin io.Reader, stderr io.Writer) int {
	d := Default
	for len(args) >= 2 && (args[0] == "--base" || args[0] == "--live") {
		if args[0] == "--base" {
			d.Base = args[1]
		} else {
			d.Live = args[1]
		}
		args = args[2:]
	}
	op, part := "", ""
	if len(args) > 0 {
		op = args[0]
	}
	if len(args) > 1 {
		part = args[1]
	}
	if err := d.Step(op, part, stdin); err != nil {
		fmt.Fprintln(stderr, "Restore staging:", err)
		return 1
	}
	return 0
}

// Step runs one operation. part and stdin are read by receive alone.
func (d Dirs) Step(op, part string, stdin io.Reader) error {
	if err := os.MkdirAll(d.Base, 0o700); err != nil {
		return err
	}
	switch op {
	case "receive":
		if part != manifest && !slices.Contains(parts, part) {
			return errors.New("invalid part")
		}
		return writeNew(filepath.Join(d.Base, part), stdin)
	case "stage":
		if err := d.verify(); err != nil {
			return err
		}
		for _, root := range roots {
			if err := d.extract(root); err != nil {
				return err
			}
		}
		return nil
	case "assert-empty":
		return d.assertEmpty()
	case "snapshot":
		for _, root := range roots {
			if err := copyContents(filepath.Join(d.Live, root), filepath.Join(d.Base, "previous", root)); err != nil {
				return err
			}
		}
		return os.WriteFile(filepath.Join(d.Base, "snapshot-complete"), []byte("yes"), 0o666)
	case "promote":
		return d.swap("next")
	case "rollback":
		return d.swap("previous")
	}
	return errors.New("invalid operation")
}

// writeNew creates the file, which must not exist, readable by this user alone.
func writeNew(path string, from io.Reader) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, from)
	return errors.Join(err, f.Close())
}

// verify compares the parts with the manifest's digests, when the set has a manifest.
func (d Dirs) verify() error {
	raw, err := os.ReadFile(filepath.Join(d.Base, manifest))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc struct {
		Parts map[string]any `json:"parts"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("invalid manifest: %w", err)
	}
	for _, part := range parts {
		expected, _ := doc.Parts[part].(string)
		if !hash.MatchString(expected) {
			return errors.New("missing/invalid manifest hash: " + part)
		}
		f, err := os.Open(filepath.Join(d.Base, part))
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return err
		}
		if "sha256:"+hex.EncodeToString(h.Sum(nil)) != expected {
			return errors.New("manifest hash mismatch: " + part)
		}
	}
	return nil
}

// safeName returns the entry's path below root.
func safeName(name, root string) (string, error) {
	if strings.HasPrefix(name, "/") || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return "", errors.New("unsafe archive path")
	}
	bits := strings.Split(strings.TrimSuffix(name, "/"), "/")
	if bits[0] != root || slices.ContainsFunc(bits, func(s string) bool { return s == "" || s == "." || s == ".." }) {
		return "", errors.New("archive path outside expected root")
	}
	return strings.Join(bits[1:], "/"), nil
}

// extract unpacks <root>.tar.gz into next/<root>.
func (d Dirs) extract(root string) error {
	dest := filepath.Join(d.Base, "next", root)
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(d.Base, root+".tar.gz"))
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		return err
	}
	archive := tar.NewReader(gz)
	seen := map[string]bool{}
	type folder struct {
		path string
		mode fs.FileMode
	}
	var folders []folder
	for {
		h, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return errors.New("archive links/special files forbidden")
		}
		relative, err := safeName(h.Name, root)
		if err != nil {
			return err
		}
		if seen[relative] || relative == "" && h.Typeflag != tar.TypeDir {
			return errors.New("duplicate/invalid archive entry")
		}
		seen[relative] = true
		target := filepath.Join(dest, relative)
		if h.Typeflag == tar.TypeDir {
			if h.Size != 0 {
				return errors.New("directory payload forbidden")
			}
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			folders = append(folders, folder{target, fs.FileMode(h.Mode&0o777) | 0o700})
			continue
		}
		// No ownership, set-id bit or special object of the archive is restored.
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := writeNew(target, archive); err != nil {
			return err
		}
		if err := os.Chmod(target, fs.FileMode(h.Mode&0o777)|0o600); err != nil {
			return err
		}
	}
	// What follows the end marker is padding. Anything else would be left out of the restore without a word, and reading to
	// the end is what makes gzip check its length and checksum.
	rest := make([]byte, 32<<10)
	for {
		n, err := gz.Read(rest)
		if slices.ContainsFunc(rest[:n], func(b byte) bool { return b != 0 }) {
			return errors.New("data after the end of the archive")
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if len(seen) == 0 {
		return errors.New("empty archive")
	}
	for _, dir := range folders {
		if err := os.Chmod(dir.path, dir.mode); err != nil {
			return err
		}
	}
	return nil
}

// assertEmpty: a restore without a safety backup needs every mounted folder to be a real, empty folder.
func (d Dirs) assertEmpty() error {
	for _, root := range []string{"assets", "downloads", "state"} {
		live := filepath.Join(d.Live, root)
		stat, err := os.Lstat(live)
		if err != nil {
			return err
		}
		if stat.IsDir() {
			entries, err := os.ReadDir(live)
			if err != nil {
				return err
			}
			if len(entries) == 0 {
				continue
			}
		}
		return errors.New("restore target storage is not empty: " + root)
	}
	return nil
}

// swap replaces what the live folders hold with the next or the previous files. It needs the snapshot, so that whatever
// it leaves half done can be rolled back.
func (d Dirs) swap(from string) error {
	if _, err := os.Stat(filepath.Join(d.Base, "snapshot-complete")); err != nil {
		return errors.New("missing rollback snapshot")
	}
	for _, root := range roots {
		live, source := filepath.Join(d.Live, root), filepath.Join(d.Base, from, root)
		// Read the source first: a missing one must not cost the live files.
		if _, err := os.ReadDir(source); err != nil {
			return err
		}
		entries, err := os.ReadDir(live)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(live, e.Name())); err != nil {
				return err
			}
		}
		if err := copyContents(source, live); err != nil {
			return err
		}
	}
	return nil
}

// copyContents copies what from holds into to: folders and files with their permissions, links as they are. It does not
// overwrite, and it refuses sockets, pipes and devices.
func copyContents(from, to string) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyEntry(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func copyEntry(from, to string) error {
	stat, err := os.Lstat(from)
	if err != nil {
		return err
	}
	mode := stat.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	switch {
	case stat.IsDir():
		if err := copyContents(from, to); err != nil {
			return err
		}
		return os.Chmod(to, mode)
	case stat.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(from)
		if err != nil {
			return err
		}
		return os.Symlink(target, to)
	case stat.Mode().IsRegular():
		f, err := os.Open(from)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := writeNew(to, f); err != nil {
			return err
		}
		return os.Chmod(to, mode)
	}
	return fmt.Errorf("cannot copy a special file: %s", from)
}
