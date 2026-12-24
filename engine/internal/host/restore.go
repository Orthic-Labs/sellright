package host

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/restore"
)

// restore replaces the database, the pictures and the downloads with those of a backup set. Everything is checked and loaded
// beside the live data first. What is live is backed up, and comes back when the restored data does not work. On a new server
// the old server's master key comes with the kit: without it the stored payment settings could not be opened.
func (h *Host) restore(args []string) error {
	kitPath, set, yes, older, settle := "", "", false, false, false
	if _, err := h.flags("restore", args, 0, func(f *flag.FlagSet) {
		f.StringVar(&kitPath, "kit", "", "the recovery kit of the server the backup was made on")
		f.StringVar(&set, "set", "", "the folder of the backup set")
		f.BoolVar(&yes, "yes", false, "do not ask")
		f.BoolVar(&older, "older-set", false, "accept a set of an older version, of which less can be proven")
		f.BoolVar(&settle, "recover", false, "settle a restore that stopped half way")
	}); err != nil {
		return err
	}
	if settle && kitPath == "" && set == "" {
		return h.recover()
	}
	if kitPath == "" || set == "" || settle {
		return errors.New("usage: sellright restore --kit FILE --set DIR [--yes] [--older-set], or: sellright restore --recover")
	}
	if err := isInstalled(); err != nil {
		return err
	}
	k, err := readKit(kitPath)
	if err != nil {
		return err
	}
	unlock, err := h.lock()
	if err != nil {
		return err
	}
	defer unlock()
	port, err := h.cluster()
	if err != nil {
		return err
	}
	have := installed()
	release := filepath.Join(releasesDir, have)

	work, err := os.MkdirTemp(backupsDir, ".restore-*")
	if err != nil {
		return err
	}
	id := dbroles.Secret(4)
	next, previous := "sellright_restore_"+id, "sellright_previous_"+id
	loaded := false
	defer func() {
		if exists(recordFile) {
			return // not settled: what is here is needed
		}
		if loaded {
			h.ctx = detached(h.ctx)
			if err := h.dropDatabase(port, next); err != nil { // after a restore that worked, nothing has this name
				h.say("Warning: the database %s could not be removed: %v", next, err)
			}
		}
		os.RemoveAll(work)
	}()
	h.say("Checking the backup set...")
	found, err := h.examine(work, set, dataDir, have, k)
	if err != nil {
		return err
	}
	if !yes {
		if err := h.confirm("This replaces the shop's database, pictures and downloads. Type yes to go on: "); err != nil {
			return err
		}
	}

	h.say("Loading the database...")
	if err := h.createDatabase(port, next); err != nil {
		return err
	}
	loaded = true
	if err := h.load(port, next, filepath.Join(work, dumpPart)); err != nil {
		return err
	}
	owner, err := ownerAddress()
	if err != nil {
		return err
	}
	// The set may come from an older version: this one's migrations bring it up to date while the shop still runs.
	staged := []string{"DATABASE_URL=" + strings.TrimSuffix(owner, database) + next, "SELLRIGHT_MASTER_KEY=" + k.MasterKey}
	if err := h.engine(programIn(release), "", nil, staged, "migrate"); err != nil {
		return err
	}
	var sealed bytes.Buffer
	if err := h.engine(programIn(release), "", &sealed, staged, "data-check", "sealed"); err != nil {
		return fmt.Errorf("the stored payment settings of this set do not open with this recovery kit; nothing was changed:\n%s%w", sealed.String(), err)
	}
	if err := h.accept(found, older, sealed.String()); err != nil {
		return err
	}

	// No order comes in from here on, so that the safety backup holds all of what is replaced.
	p := h.promotion(port, record{Version: have, Live: database, Next: next, Previous: previous, Work: work})
	unchanged := func(err error) error { // nothing was switched yet; an interrupted command still opens the shop again
		h.ctx = detached(h.ctx)
		if !p.WasClosed {
			err = errors.Join(err, p.reopen())
		}
		return err
	}
	if p.WasClosed, err = h.closeShop(release); err != nil {
		return unchanged(err)
	}
	if p.Safety, err = h.backup("before-restore"); err != nil {
		return unchanged(err)
	}
	if err := p.begin(time.Now()); err != nil {
		return unchanged(err)
	}
	settings, newKit, err := h.taken(p, k)
	if err != nil {
		return unchanged(err)
	}
	h.ctx = detached(h.ctx)
	h.say("Switching to the restored data...")
	if err := p.run(settings, newKit); err != nil {
		return err
	}
	h.say("The backup set is restored. The data it replaced is in %s.", p.Safety)
	return nil
}

// recover settles a restore that a crash, a power cut or an uncertain answer stopped half way.
func (h *Host) recover() error {
	unlock, err := h.hold()
	if err != nil {
		return err
	}
	defer unlock()
	if !exists(recordFile) {
		return errors.New("no restore is waiting to be settled")
	}
	r, err := readRecord(recordFile)
	if err != nil {
		return err
	}
	port, err := h.cluster()
	if err != nil {
		return err
	}
	h.ctx = detached(h.ctx)
	p := h.promotion(port, r)
	restored, err := p.recover()
	if err != nil {
		return err
	}
	if restored {
		h.say("The backup set is restored. The data it replaced is in %s.", r.Safety)
	} else {
		if err := h.dropDatabase(port, r.Next); err != nil {
			h.say("Warning: the database %s could not be removed: %v", r.Next, err)
		}
		h.say("The old data is back, and the shop works.")
	}
	return os.RemoveAll(r.Work)
}

// promotion is the one of this installation.
func (h *Host) promotion(port string, r record) *promotion {
	return &promotion{
		record: r, at: recordFile, data: dataDir, settings: settingsFile, kit: kitFile,
		sql:  func(script string) (string, error) { return h.sql(port, "postgres", script) },
		stop: func() error { return h.systemctl(append([]string{"disable", "--now"}, services()...)...) },
		open: func() error {
			if err := h.start(r.Version); err != nil {
				return err
			}
			return h.check(r.Version)
		},
		keep: func() error { return h.systemctl(append([]string{"enable"}, services()...)...) },
		reopen: func() error {
			return h.engine(programIn(filepath.Join(releasesDir, r.Version)), serviceUser, nil, nil, "maintenance", "off")
		},
		write: func(path string, body []byte) error {
			if path == settingsFile {
				return write(path, body, 0o640, serviceUser)
			}
			return write(path, body, 0o600, "")
		},
		give:  giveData,
		flush: syscall.Sync,
		say:   h.say,
	}
}

// finding is what the check of a set could not prove.
type finding struct {
	unbound bool     // nothing in the set says which recovery kit it belongs to
	missing []string // files that its database names and it does not hold
}

// examine receives a set into the work folder and proves what can be proven without the database server: that the set is
// complete and undamaged, belongs to the kit, comes from no newer version, and holds the files that its database names.
func (h *Host) examine(work, set, data, have string, k kit) (found finding, err error) {
	dirs := restore.Dirs{Base: work, Live: data}
	m, bound, err := receive(dirs, set, k)
	if err != nil {
		return found, err
	}
	if err := madeBy(m, have); err != nil {
		return found, err
	}
	if err := dirs.Step("stage", "", nil); err != nil {
		return found, err
	}
	rows, err := h.dumpedRows(filepath.Join(work, dumpPart))
	if err != nil {
		return found, err
	}
	found.unbound = !bound
	found.missing = without(rows.files(data), func(name string) bool { return isFile(filepath.Join(work, "next", name)) })
	if m.KitID == "" {
		return found, nil
	}
	if lost := without(found.missing, func(name string) bool { return slices.Contains(m.Missing, name) }); len(lost) > 0 {
		return found, fmt.Errorf("the set does not hold %d file(s) that its database names: %s", len(lost), some(lost))
	}
	if len(found.missing) > 0 {
		h.say("Note: %d file(s) were gone already when this backup was made: %s", len(found.missing), some(found.missing))
	}
	return finding{}, nil
}

// accept lets a set through of which something could not be proven only when the owner said so. sealed is what the check of
// the stored secrets printed.
func (h *Host) accept(found finding, older bool, sealed string) error {
	if !found.unbound && len(found.missing) == 0 {
		return nil
	}
	h.say("This set is of an older version, and not all of it can be proven:")
	if found.unbound {
		h.say("- It does not say which recovery kit it belongs to. What the kit given here opens:\n  %s", strings.ReplaceAll(strings.TrimSpace(sealed), "\n", "\n  "))
	}
	if len(found.missing) > 0 {
		h.say("- It lacks %d file(s) that its database names: %s", len(found.missing), some(found.missing))
	}
	if !older {
		return errors.New("nothing was changed; to restore this set all the same, add --older-set")
	}
	h.say("Going on, as --older-set says.")
	return nil
}

// receive copies a set into the work folder, decrypting an off-site one, so that every later step sees the same bytes. The
// manifest comes first: a set of another recovery kit is refused before anything else is read. bound is false when the set
// is of a version that did not tie sets to their kit; an encrypted part opens with its own kit alone.
func receive(dirs restore.Dirs, set string, k kit) (m manifestFile, bound bool, err error) {
	encrypted := exists(filepath.Join(set, manifest+".enc"))
	for _, part := range append([]string{manifest}, parts...) {
		from := filepath.Join(set, part)
		if encrypted {
			from += ".enc"
		}
		if info, err := os.Lstat(from); err != nil {
			return m, false, fmt.Errorf("the backup set is incomplete: %w", err)
		} else if !info.Mode().IsRegular() {
			return m, false, fmt.Errorf("%s is not a plain file", from)
		}
		if encrypted {
			err = unseal(from, filepath.Join(dirs.Base, part), k)
		} else {
			err = receiveFile(dirs, part, from)
		}
		if err != nil {
			return m, false, fmt.Errorf("%s: %w", from, err)
		}
		if part == manifest {
			if m, err = belongs(filepath.Join(dirs.Base, manifest), filepath.Join(set, proof), encrypted, k); err != nil {
				return m, false, err
			}
		}
	}
	return m, encrypted || m.KitID != "", nil
}

func receiveFile(dirs restore.Dirs, part, from string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	return dirs.Step("receive", part, f)
}

// belongs reads a set's manifest and proves that the set is the kit's. proven says that the decryption showed that already.
func belongs(path, proofPath string, proven bool, k kit) (m manifestFile, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("the backup set's manifest cannot be read: %w", err)
	}
	if proven || m.KitID == "" && !exists(proofPath) {
		return m, nil
	}
	if m.KitID != k.ID {
		return m, fmt.Errorf("this is not the recovery kit of the backup set: the set needs kit %q, and this is kit %q; nothing was changed", m.KitID, k.ID)
	}
	tag, err := os.ReadFile(proofPath)
	if err != nil {
		return m, fmt.Errorf("the backup set is incomplete: %w", err)
	}
	if !hmac.Equal([]byte(strings.TrimSpace(string(tag))), []byte(k.prove(raw))) {
		return m, errors.New("the backup set's manifest was changed, or this is not its recovery kit; nothing was changed")
	}
	return m, nil
}

// madeBy refuses a set of a newer version: this one would not know its schema.
func madeBy(m manifestFile, have string) error {
	if compareVersions(m.AppVersion, have) > 0 {
		return fmt.Errorf("the backup set was made by SellRight %s, and %s is installed; run sudo sellright update first", m.AppVersion, have)
	}
	return nil
}

// taken returns the settings and the kit that belong to the restored data: this server's own, with the kit's master key and
// the kit in its place when they are another server's.
func (h *Host) taken(p *promotion, k kit) (settings, kit []byte, err error) {
	settings, err1 := os.ReadFile(p.saved(p.settings))
	kit, err2 := os.ReadFile(p.saved(p.kit))
	if err := errors.Join(err1, err2); err != nil {
		return nil, nil, err
	}
	text := replaceSetting(replaceSetting(string(settings), "SELLRIGHT_MASTER_KEY", k.MasterKey), "RECOVERY_KIT_ID", k.ID)
	if text == string(settings) {
		return settings, kit, nil
	}
	h.say("Taking over the master key of the server the backup was made on; its recovery kit will be this server's too.")
	kit, err = newKit(map[string]string{"RECOVERY_KIT_ID": k.ID, "SELLRIGHT_MASTER_KEY": k.MasterKey}, time.Now())
	return []byte(text), kit, err
}

func giveData() error {
	return errors.Join(give(filepath.Join(dataDir, "assets")), give(filepath.Join(dataDir, "downloads")))
}

func (h *Host) confirm(question string) error {
	if info, err := h.in.Stat(); err != nil || info.Mode()&fs.ModeCharDevice == 0 {
		return errors.New("nobody is here to confirm; add --yes")
	}
	fmt.Fprint(h.err, question)
	line, _ := bufio.NewReader(h.in).ReadString('\n')
	if strings.TrimSpace(line) != "yes" {
		return errors.New("nothing was changed")
	}
	return nil
}
