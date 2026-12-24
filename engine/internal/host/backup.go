package host

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

const (
	dumpPart = "database.dump"
	manifest = "manifest.json"
)

// parts are the files of a set, which the manifest describes.
var parts = []string{dumpPart, "assets.tar.gz", "downloads.tar.gz"}

// kept says how many sets of a kind stay. Sets a person asked for stay until a person removes them.
var kept = map[string]int{"nightly": 14, "before-update": 5, "before-restore": 5}

type manifestFile struct {
	CreatedAt  string            `json:"createdAt"`
	AppVersion string            `json:"appVersion"`
	Parts      map[string]string `json:"parts"`
}

func (h *Host) backupCommand(args []string) error {
	offsite, nightly := false, false
	if _, err := h.flags("backup", args, 0, func(f *flag.FlagSet) {
		f.BoolVar(&offsite, "offsite", false, "also send an encrypted copy to SELLRIGHT_OFFSITE_REMOTE")
		f.BoolVar(&nightly, "nightly", false, "what the timer runs: off-site too when it is set up, and old sets are removed")
	}); err != nil {
		return err
	}
	if err := isInstalled(); err != nil {
		return err
	}
	unlock, err := h.lock()
	if err != nil {
		return err
	}
	defer unlock()
	settings, err := read(settingsFile)
	if err != nil {
		return err
	}
	remote, kind := settings["SELLRIGHT_OFFSITE_REMOTE"], "manual"
	if nightly {
		kind, offsite = "nightly", remote != ""
	}
	if offsite && remote == "" {
		return errors.New("set SELLRIGHT_OFFSITE_REMOTE in " + settingsFile + " first, for example offsite:sellright (an rclone remote and folder)")
	}
	set, err := h.backup(kind)
	if err != nil {
		return err
	}
	fmt.Fprintln(h.out, set)
	if offsite {
		return h.sendOffsite(set, remote, kit{ID: settings["RECOVERY_KIT_ID"], MasterKey: settings["SELLRIGHT_MASTER_KEY"]})
	}
	return nil
}

// backup writes a set while the shop runs. The database comes first: a picture that is added meanwhile is then in the files
// at most, never missing from them.
func (h *Host) backup(kind string) (string, error) {
	port, err := h.cluster()
	if err != nil {
		return "", err
	}
	h.say("Backing up...")
	work, err := os.MkdirTemp(backupsDir, ".unfinished-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	now := time.Now().UTC()
	m := manifestFile{CreatedAt: now.Format(time.RFC3339), AppVersion: version.Engine, Parts: map[string]string{}}
	if v := installed(); v != "" {
		m.AppVersion = v
	}
	if err := h.dump(port, filepath.Join(work, dumpPart)); err != nil {
		return "", err
	}
	for _, name := range []string{"assets", "downloads"} {
		if err := pack(filepath.Join(dataDir, name), name, filepath.Join(work, name+".tar.gz")); err != nil {
			return "", err
		}
	}
	for _, part := range parts {
		sum, err := sumOf(filepath.Join(work, part))
		if err != nil {
			return "", err
		}
		m.Parts[part] = "sha256:" + sum
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(work, manifest), append(raw, '\n'), 0o600); err != nil {
		return "", err
	}
	// A set has its name only once it is complete.
	set := filepath.Join(backupsDir, now.Format("20060102T150405Z")+"-"+kind)
	if err := os.Rename(work, set); err != nil {
		return "", err
	}
	if n := kept[kind]; n > 0 {
		if err := thin(backupsDir, kind, n); err != nil {
			h.say("Warning: old backups could not be removed: %v", err)
		}
	}
	return set, nil
}

// thin removes the oldest sets of a kind beyond n. Their names sort by time.
func thin(dir, kind string, n int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var sets []string
	for _, e := range entries {
		if e.IsDir() && strings.HasSuffix(e.Name(), "Z-"+kind) {
			sets = append(sets, e.Name())
		}
	}
	slices.Sort(sets)
	var errs []error
	for _, name := range sets[:max(0, len(sets)-n)] {
		errs = append(errs, os.RemoveAll(filepath.Join(dir, name)))
	}
	return errors.Join(errs...)
}

// pack writes dir as <name>/... into a new archive. Files that disappear meanwhile are left out: the service replaces and
// removes pictures while it runs.
func pack(dir, name, path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	zipped := gzip.NewWriter(f)
	archive := tar.NewWriter(zipped)
	err = filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path != dir {
			return nil
		}
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		return addTo(archive, path, filepath.ToSlash(filepath.Join(name, relative)), e)
	})
	return errors.Join(err, archive.Close(), zipped.Close(), f.Sync(), f.Close())
}

func addTo(archive *tar.Writer, path, name string, e fs.DirEntry) error {
	if !e.IsDir() && !e.Type().IsRegular() {
		return fmt.Errorf("%s is neither a file nor a folder", path)
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	header := &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: info.Size(), Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}
	if e.IsDir() {
		header.Typeflag, header.Name, header.Size = tar.TypeDir, name+"/", 0
	}
	if err := archive.WriteHeader(header); err != nil || e.IsDir() {
		return err
	}
	_, err = io.CopyN(archive, f, info.Size())
	return err
}

// sendOffsite encrypts every part and copies the results with rclone.
func (h *Host) sendOffsite(set, remote string, k kit) error {
	work, err := os.MkdirTemp(backupsDir, ".offsite-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	for _, part := range append(slices.Clone(parts), manifest) {
		if err := seal(filepath.Join(set, part), filepath.Join(work, part+".enc"), k); err != nil {
			return fmt.Errorf("encrypting %s: %w", part, err)
		}
	}
	to := strings.TrimRight(remote, "/") + "/" + filepath.Base(set)
	if err := h.run(step{name: "rclone", args: []string{"copy", "--", work, to}}); err != nil {
		return fmt.Errorf("the off-site copy failed (the backup on this server is complete): %w", err)
	}
	h.say("Off-site copy: %s", to)
	return nil
}
