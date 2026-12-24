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
	// proof is the check code of the manifest, made with the recovery kit's key. The manifest holds the parts' digests, so it
	// ties the whole set to that kit.
	proof = manifest + ".hmac"
)

// parts are the files of a set, which the manifest describes.
var parts = []string{dumpPart, "assets.tar.gz", "downloads.tar.gz"}

// kept says how many sets of a kind stay. Sets a person asked for stay until a person removes them.
var kept = map[string]int{"nightly": 14, "before-update": 5, "before-restore": 5}

type manifestFile struct {
	CreatedAt  string            `json:"createdAt"`
	AppVersion string            `json:"appVersion"`
	Parts      map[string]string `json:"parts"`
	// KitID names the recovery kit of the set. Versions up to 0.1.2 did not write it.
	KitID string `json:"kitId,omitempty"`
	// Missing are files that the database names and the shop itself no longer had when the backup began.
	Missing []string `json:"missing,omitempty"`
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

// backup writes a set of this installation while the shop runs.
func (h *Host) backup(kind string) (string, error) {
	port, err := h.cluster()
	if err != nil {
		return "", err
	}
	settings, err := read(settingsFile)
	if err != nil {
		return "", err
	}
	h.say("Backing up...")
	set, err := h.makeSet(backupsDir, kind, port, database, dataDir, kit{ID: settings["RECOVERY_KIT_ID"], MasterKey: settings["SELLRIGHT_MASTER_KEY"]})
	if err != nil {
		return "", err
	}
	if n := kept[kind]; n > 0 {
		if err := thin(backupsDir, kind, n); err != nil {
			h.say("Warning: old backups could not be removed: %v", err)
		}
	}
	return set, nil
}

// makeSet writes a set into dir. It has its name only once it is complete and checked.
func (h *Host) makeSet(dir, kind, port, db, data string, k kit) (string, error) {
	if k.ID == "" || k.MasterKey == "" {
		return "", errors.New(settingsFile + " has no RECOVERY_KIT_ID or SELLRIGHT_MASTER_KEY, so nothing could tell which recovery kit the backup belongs to")
	}
	work, err := os.MkdirTemp(dir, ".unfinished-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	now := time.Now().UTC()
	m := manifestFile{CreatedAt: now.Format(time.RFC3339), AppVersion: version.Engine, Parts: map[string]string{}, KitID: k.ID}
	if v := installed(); v != "" {
		m.AppVersion = v
	}
	if m.Missing, err = h.capture(work, port, db, data); err != nil {
		return "", err
	}
	if len(m.Missing) > 0 {
		h.say("Warning: the shop's database names %d file(s) that were already gone before this backup: %s", len(m.Missing), some(m.Missing))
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
	raw = append(raw, '\n')
	if err := errors.Join(os.WriteFile(filepath.Join(work, manifest), raw, 0o600), os.WriteFile(filepath.Join(work, proof), []byte(k.prove(raw)+"\n"), 0o600)); err != nil {
		return "", err
	}
	set := filepath.Join(dir, now.Format("20060102T150405Z")+"-"+kind)
	return set, os.Rename(work, set)
}

// capture writes the three parts so that they belong together while the shop runs. The files are archived first, and again
// after the dump for those that came meanwhile: a picture deleted during the backup is in the archive already, and one added
// before the dump is found by the second look. Then every file that the dump itself names must be in the archive. Files that
// the shop did not have before the backup began are returned; anything else that is missing fails the backup.
func (h *Host) capture(work, port, db, data string) (missing []string, err error) {
	before, err := h.liveRows(port, db)
	if err != nil {
		return nil, err
	}
	gone := without(before.files(data), func(name string) bool { return isFile(filepath.Join(data, name)) })
	var packs []*packer
	defer func() {
		for _, p := range packs {
			err = errors.Join(err, p.close())
		}
	}()
	for _, name := range []string{"assets", "downloads"} {
		p, err := newPacker(filepath.Join(data, name), name, filepath.Join(work, name+".tar.gz"))
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
		if err := p.add(); err != nil {
			return nil, err
		}
	}
	if err := h.dump(port, db, filepath.Join(work, dumpPart)); err != nil {
		return nil, err
	}
	packed := map[string]bool{}
	for _, p := range packs {
		if err := errors.Join(p.add(), p.close()); err != nil {
			return nil, err
		}
		for name := range p.files {
			packed[name] = true
		}
	}
	rows, err := h.dumpedRows(filepath.Join(work, dumpPart))
	if err != nil {
		return nil, err
	}
	missing = without(rows.files(data), func(name string) bool { return packed[name] })
	if lost := without(missing, func(name string) bool { return slices.Contains(gone, name) }); len(lost) > 0 {
		return nil, fmt.Errorf("the backup does not hold %d file(s) that its database names (%s), so it was not kept; try again when nobody changes pictures or downloads", len(lost), some(lost))
	}
	return missing, nil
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

// packer writes a folder as <name>/... into a new archive, in as many looks as wanted.
type packer struct {
	dir, name string
	file      *os.File
	zipped    *gzip.Writer
	archive   *tar.Writer
	seen      map[string]bool // every path that is in the archive
	files     map[string]bool // the plain files among them
}

func newPacker(dir, name, path string) (*packer, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	zipped := gzip.NewWriter(f)
	return &packer{dir: dir, name: name, file: f, zipped: zipped, archive: tar.NewWriter(zipped), seen: map[string]bool{}, files: map[string]bool{}}, nil
}

// add archives what is not in yet. Files that disappear meanwhile are left out: the service replaces and removes pictures
// while it runs, and capture checks what that means for the set.
func (p *packer) add() error {
	return filepath.WalkDir(p.dir, func(path string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path != p.dir {
			return nil
		}
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(p.dir, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(filepath.Join(p.name, relative))
		if p.seen[name] {
			return nil
		}
		added, err := addTo(p.archive, path, name, e)
		if added {
			p.seen[name] = true
			if !e.IsDir() {
				p.files[name] = true
			}
		}
		return err
	})
}

// close finishes the archive. A second call does nothing.
func (p *packer) close() error {
	if p.file == nil {
		return nil
	}
	f := p.file
	p.file = nil
	return errors.Join(p.archive.Close(), p.zipped.Close(), f.Sync(), f.Close())
}

// addTo says whether the entry is in the archive.
func addTo(archive *tar.Writer, path, name string, e fs.DirEntry) (added bool, err error) {
	if !e.IsDir() && !e.Type().IsRegular() {
		return false, fmt.Errorf("%s is neither a file nor a folder", path)
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	header := &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: info.Size(), Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}
	if e.IsDir() {
		header.Typeflag, header.Name, header.Size = tar.TypeDir, name+"/", 0
	}
	if err := archive.WriteHeader(header); err != nil || e.IsDir() {
		return err == nil, err
	}
	_, err = io.CopyN(archive, f, info.Size())
	return err == nil, err
}

// sendOffsite encrypts every part and copies the results with rclone.
func (h *Host) sendOffsite(set, remote string, k kit) error {
	work, err := os.MkdirTemp(backupsDir, ".offsite-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	for _, part := range append(slices.Clone(parts), manifest, proof) {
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
