package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/restore"
)

// restore replaces the database, the pictures and the downloads with those of a backup set. Everything is checked and loaded
// beside the live data first. What is live is backed up, and comes back when the restored data does not work. On a new server
// the old server's master key comes with the kit: without it the stored payment settings could not be opened.
func (h *Host) restore(args []string) error {
	kitPath, set, yes := "", "", false
	if _, err := h.flags("restore", args, 0, func(f *flag.FlagSet) {
		f.StringVar(&kitPath, "kit", "", "the recovery kit of the server the backup was made on")
		f.StringVar(&set, "set", "", "the folder of the backup set")
		f.BoolVar(&yes, "yes", false, "do not ask")
	}); err != nil {
		return err
	}
	if kitPath == "" || set == "" {
		return errors.New("usage: sellright restore --kit FILE --set DIR [--yes]")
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
	defer os.RemoveAll(work)
	files := restore.Dirs{Base: work, Live: dataDir}
	h.say("Checking the backup set...")
	if err := receive(files, set, k); err != nil {
		return err
	}
	if err := madeBy(filepath.Join(work, manifest), have); err != nil {
		return err
	}
	if err := files.Step("stage", "", nil); err != nil {
		return err
	}
	if !yes {
		if err := h.confirm("This replaces the shop's database, pictures and downloads. Type yes to go on: "); err != nil {
			return err
		}
	}

	id := dbroles.Secret(4)
	next, previous := "sellright_restore_"+id, "sellright_previous_"+id
	h.say("Loading the database...")
	if err := h.createDatabase(port, next); err != nil {
		return err
	}
	swapped := false
	defer func() {
		if !swapped {
			h.ctx = detached(h.ctx)
			if err := h.dropDatabase(port, next); err != nil {
				h.say("Warning: the database %s could not be removed: %v", next, err)
			}
		}
	}()
	if err := h.load(port, next, filepath.Join(work, dumpPart)); err != nil {
		return err
	}
	owner, err := ownerAddress()
	if err != nil {
		return err
	}
	// The set may come from an older version: this one's migrations bring it up to date while the shop still runs.
	if err := h.engine(programIn(release), "", nil, []string{"DATABASE_URL=" + strings.TrimSuffix(owner, database) + next}, "migrate"); err != nil {
		return err
	}
	safety, err := h.backup("before-restore")
	if err != nil {
		return err
	}
	settings, err := os.ReadFile(settingsFile)
	if err != nil {
		return err
	}
	oldKit, err := os.ReadFile(kitFile)
	if err != nil {
		return err
	}

	// From here on the shop is down, and whatever fails puts the old data back.
	h.ctx = detached(h.ctx)
	h.say("Switching to the restored data...")
	promoted := false
	err = func() error {
		if err := h.systemctl(append([]string{"stop"}, services()...)...); err != nil {
			return err
		}
		if err := files.Step("snapshot", "", nil); err != nil {
			return err
		}
		if err := h.swapDatabase(port, next, previous); err != nil {
			return err
		}
		swapped, promoted = true, true
		if err := errors.Join(files.Step("promote", "", nil), giveData()); err != nil {
			return err
		}
		if err := h.takeKey(string(settings), k); err != nil {
			return err
		}
		if err := h.start(have); err != nil {
			return err
		}
		return h.check(have)
	}()
	if err != nil {
		h.say("The restored data does not work. Putting the old data back...")
		back := h.systemctl(append([]string{"stop"}, services()...)...)
		if promoted {
			back = errors.Join(back, h.swapDatabase(port, previous, next), files.Step("rollback", "", nil), giveData(),
				write(settingsFile, settings, 0o640, serviceUser), write(kitFile, oldKit, 0o600, ""))
			swapped = back != nil // the restored copy has its first name again, and is dropped above
		}
		if back = errors.Join(back, h.start(have)); back != nil {
			return errors.Join(err, fmt.Errorf("putting the old data back failed too; it is in %s: %w", safety, back))
		}
		return errors.Join(err, errors.New("the old data is back, and the shop works"))
	}
	if err := h.dropDatabase(port, previous); err != nil {
		h.say("Warning: the replaced database %s could not be removed: %v", previous, err)
	}
	h.say("The backup set is restored. The data it replaced is in %s.", safety)
	return nil
}

// receive copies a set into the work folder, decrypting an off-site one, so that every later step sees the same bytes.
func receive(files restore.Dirs, set string, k kit) error {
	encrypted := exists(filepath.Join(set, dumpPart+".enc"))
	for _, part := range append(slices.Clone(parts), manifest) {
		from := filepath.Join(set, part)
		if encrypted {
			from += ".enc"
		}
		if info, err := os.Lstat(from); err != nil {
			return fmt.Errorf("the backup set is incomplete: %w", err)
		} else if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a plain file", from)
		}
		if encrypted {
			if err := unseal(from, filepath.Join(files.Base, part), k); err != nil {
				return fmt.Errorf("%s: %w", from, err)
			}
			continue
		}
		f, err := os.Open(from)
		if err != nil {
			return err
		}
		err = files.Step("receive", part, f)
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// madeBy refuses a set of a newer version: this one would not know its schema.
func madeBy(path, have string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m manifestFile
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("the backup set's manifest cannot be read: %w", err)
	}
	if compareVersions(m.AppVersion, have) > 0 {
		return fmt.Errorf("the backup set was made by SellRight %s, and %s is installed; run sudo sellright update first", m.AppVersion, have)
	}
	return nil
}

// takeKey puts the kit's master key into the settings, and the kit in this server's place, when it is another server's.
func (h *Host) takeKey(settings string, k kit) error {
	text := replaceSetting(replaceSetting(settings, "SELLRIGHT_MASTER_KEY", k.MasterKey), "RECOVERY_KIT_ID", k.ID)
	if text == settings {
		return nil
	}
	h.say("Taking over the master key of the server the backup was made on; its recovery kit is now this server's too.")
	raw, err := newKit(map[string]string{"RECOVERY_KIT_ID": k.ID, "SELLRIGHT_MASTER_KEY": k.MasterKey}, time.Now())
	if err != nil {
		return err
	}
	return errors.Join(write(settingsFile, []byte(text), 0o640, serviceUser), write(kitFile, raw, 0o600, ""))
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
