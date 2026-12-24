package host

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/restore"
)

// recordFile says that a restore is changing what is live, and how far it has come. While it is there, no other command
// changes or opens the shop. It holds no secret.
const recordFile = backupsDir + "/restore-unfinished.json"

var errUnfinished = errors.New("a restore stopped half way, and the shop stays closed until it is settled; run: sudo sellright restore --recover")

// phase is how far a restore has come. Each is written down before its step begins: whatever stops the restore, the next
// command knows what may have changed.
type phase string

const (
	phasePrepared  phase = "prepared"  // the service is being stopped and the live files are being copied; nothing has changed
	phaseDatabase  phase = "database"  // the databases are changing names
	phaseFiles     phase = "files"     // the pictures and downloads are being replaced
	phaseKey       phase = "key"       // the settings take over the kit's key
	phaseStarting  phase = "starting"  // everything is in place, and the shop is being started and checked
	phaseValidated phase = "validated" // the restored shop works; only what it replaced is left to remove
	phaseReturned  phase = "returned"  // the old data is back and proven; only the restored copy is left to remove
)

var phases = []phase{phasePrepared, phaseDatabase, phaseFiles, phaseKey, phaseStarting, phaseValidated, phaseReturned}

// record is the recordFile. A database keeps its number (oid) when its name changes, so the numbers tell which is live.
type record struct {
	Phase     phase  `json:"phase"`
	Started   string `json:"started"`
	Version   string `json:"version"`
	Live      string `json:"live"` // the three names
	Next      string `json:"next"`
	Previous  string `json:"previous"`
	OldID     string `json:"oldId"` // the numbers of the database that was live, and of the restored one
	NewID     string `json:"newId"`
	Work      string `json:"work"`      // the folder with the old files, settings and kit
	Safety    string `json:"safety"`    // the backup set of what was live
	WasClosed bool   `json:"wasClosed"` // the owner had the maintenance page on already
}

// promotion puts restored data in the place of the live data, or the live data back. The functions are the installation's
// services; tests put others there.
type promotion struct {
	record
	at       string // the record's own path
	data     string // the folder with the live assets and downloads
	settings string
	kit      string

	sql    func(script string) (string, error)
	stop   func() error                         // stops the service, also across a restart of the machine
	open   func() error                         // starts it, waits until it answers, and checks that it works
	keep   func() error                         // lets it start with the machine again
	reopen func() error                         // takes the maintenance page away
	write  func(path string, body []byte) error // replaces the settings or the kit
	give   func() error                         // hands the files to the service
	flush  func()                               // gets everything written so far onto the disk
	say    func(format string, a ...any)
}

func (p *promotion) dirs() restore.Dirs { return restore.Dirs{Base: p.Work, Live: p.data} }

// reached says whether the step of that phase may have begun.
func (p *promotion) reached(at phase) bool {
	return slices.Index(phases, p.Phase) >= slices.Index(phases, at)
}

// enter writes the phase down, durably, before its step begins.
func (p *promotion) enter(next phase) error {
	p.Phase = next
	raw, err := json.MarshalIndent(p.record, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p.at), ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(raw, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return errors.Join(os.Rename(f.Name(), p.at), syncDir(filepath.Dir(p.at)))
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

var databaseName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

func readRecord(path string) (r record, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, fmt.Errorf("%s cannot be read: %w", path, err)
	}
	for _, name := range []string{r.Live, r.Next, r.Previous} {
		if !databaseName.MatchString(name) {
			return r, fmt.Errorf("%s cannot be read: %q is not a database of ours", path, name)
		}
	}
	if !slices.Contains(phases, r.Phase) || r.OldID == "" || r.NewID == "" || r.Work == "" {
		return r, errors.New(path + " is incomplete")
	}
	return r, nil
}

// databases returns the number of each of our three names that exists.
func (p *promotion) databases() (map[string]string, error) {
	out, err := p.sql(fmt.Sprintf("SELECT datname || ' ' || oid FROM pg_database WHERE datname IN ('%s', '%s', '%s');", p.Live, p.Next, p.Previous))
	if err != nil {
		return nil, err
	}
	at := map[string]string{}
	for line := range strings.Lines(out) {
		if name, id, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			at[name] = id
		}
	}
	return at, nil
}

type side int

const (
	oldLive side = iota // not promoted: the database that was live has the live name
	newLive             // promoted: the restored one has it, and the old one is kept beside it
)

// where asks the server which database is live. Any answer but the two that a restore can leave is an error, and so is none.
func (p *promotion) where() (side, error) {
	at, err := p.databases()
	if err != nil {
		return 0, fmt.Errorf("the database server does not say which database is live: %w", err)
	}
	switch {
	case at[p.Live] == p.OldID:
		return oldLive, nil
	case at[p.Live] == p.NewID && at[p.Previous] == p.OldID:
		return newLive, nil
	}
	return 0, fmt.Errorf("it is uncertain which database is live: the old one is number %s and the restored one %s, and the server has %v", p.OldID, p.NewID, at)
}

// swap gives the live name to the database in, and the name aside to the one that has it now. Both happen or neither does;
// an error does not tell which, only where does.
func (p *promotion) swap(aside, in string) error {
	_, err := p.sql(fmt.Sprintf(`
ALTER DATABASE %[1]s ALLOW_CONNECTIONS false;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname IN ('%[1]s', '%[3]s');
BEGIN;
ALTER DATABASE %[1]s RENAME TO %[2]s;
ALTER DATABASE %[3]s RENAME TO %[1]s;
COMMIT;
`, p.Live, aside, in))
	return err
}

// allow lets connections into the live database again, and reads that back.
func (p *promotion) allow() error {
	out, err := p.sql(fmt.Sprintf("ALTER DATABASE %[1]s ALLOW_CONNECTIONS true;\nSELECT datallowconn FROM pg_database WHERE datname = '%[1]s';", p.Live))
	if err == nil && out != "t" {
		err = errors.New("the database " + p.Live + " accepts no connections")
	}
	return err
}

// forward makes the restored data live and proves that the shop works with it. After an error the caller calls undo.
func (p *promotion) forward(settings, kit []byte) error {
	if err := p.enter(phasePrepared); err != nil {
		return err
	}
	if err := p.stop(); err != nil {
		return err
	}
	if err := p.dirs().Step("snapshot", "", nil); err != nil {
		return err
	}
	p.flush() // the copies are on the disk before anything they stand for changes

	if err := p.enter(phaseDatabase); err != nil {
		return err
	}
	failed := p.swap(p.Previous, p.Next)
	if at, err := p.where(); err != nil || at != newLive {
		return errors.Join(failed, err, errors.New("the restored database did not become the live one"))
	}
	if err := p.enter(phaseFiles); err != nil {
		return err
	}
	if err := errors.Join(p.dirs().Step("promote", "", nil), p.give()); err != nil {
		return err
	}
	if err := p.enter(phaseKey); err != nil {
		return err
	}
	if err := errors.Join(p.write(p.settings, settings), p.write(p.kit, kit)); err != nil {
		return err
	}
	if err := p.matches("next", settings, kit); err != nil {
		return err
	}
	if err := p.enter(phaseStarting); err != nil {
		return err
	}
	if err := p.open(); err != nil {
		return err
	}
	return p.enter(phaseValidated)
}

// undo puts the old data back and starts the shop with it. It starts nothing until the database, the files, the settings and
// the kit are all proven to be the old ones. It can be repeated.
func (p *promotion) undo() error {
	if p.Phase == phaseValidated { // it no longer is; the record must not say so if this stops half way
		if err := p.enter(phaseStarting); err != nil {
			return err
		}
	}
	at, err := p.where()
	if err != nil {
		return err
	}
	if p.reached(phaseDatabase) {
		if err := p.stop(); err != nil {
			return fmt.Errorf("the service does not stop: %w", err)
		}
		if at == newLive {
			failed := p.swap(p.Next, p.Previous)
			if at, err := p.where(); err != nil || at != oldLive {
				return errors.Join(failed, err, errors.New("the old database did not get its name back"))
			}
		}
	}
	if err := p.allow(); err != nil {
		return err
	}
	if p.reached(phaseFiles) {
		if err := errors.Join(p.dirs().Step("rollback", "", nil), p.give()); err != nil {
			return fmt.Errorf("the old pictures and downloads are not back: %w", err)
		}
	}
	if p.reached(phaseDatabase) {
		settings, err1 := os.ReadFile(p.saved(p.settings))
		kit, err2 := os.ReadFile(p.saved(p.kit))
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		if err := errors.Join(p.write(p.settings, settings), p.write(p.kit, kit)); err != nil {
			return fmt.Errorf("the old settings are not back: %w", err)
		}
		if err := p.matches("previous", settings, kit); err != nil {
			return err
		}
	}
	if err := p.open(); err != nil {
		return fmt.Errorf("the old data is back and proven, but the shop does not work with it: %w", err)
	}
	return nil
}

// matches proves that the live files, settings and kit are the ones given. side is the folder of the work folder that the
// files came from.
func (p *promotion) matches(side string, settings, kit []byte) error {
	for _, root := range []string{"assets", "downloads"} {
		want, err1 := treeOf(filepath.Join(p.Work, side, root))
		have, err2 := treeOf(filepath.Join(p.data, root))
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		if !maps.Equal(want, have) {
			return errors.New("the live folder " + root + " is not the copy it was made from")
		}
	}
	for path, want := range map[string][]byte{p.settings: settings, p.kit: kit} {
		if have, err := os.ReadFile(path); err != nil || !bytes.Equal(have, want) {
			return errors.Join(err, errors.New(path+" does not hold what was written to it"))
		}
	}
	return nil
}

// treeOf describes a folder: every path below it, with the digest of every file.
func treeOf(dir string) (map[string]string, error) {
	tree := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch {
		case e.IsDir():
			tree[relative] = "folder"
		case e.Type()&fs.ModeSymlink != 0:
			tree[relative], err = os.Readlink(path)
			tree[relative] = "link " + tree[relative]
		default:
			tree[relative], err = sumOf(path)
		}
		return err
	})
	return tree, err
}

// finish follows a promotion that was validated: what was replaced goes. resumed says that the machine may have stopped since.
func (p *promotion) finish(resumed bool) error {
	at, err := p.databases()
	if err != nil {
		return p.closed(err)
	}
	if at[p.Live] != p.NewID {
		return p.closed(fmt.Errorf("the restored database is not the live one: it is number %s, and the server has %v", p.NewID, at))
	}
	if resumed {
		if err := p.open(); err != nil {
			return p.closed(err)
		}
	}
	if at[p.Previous] == p.OldID {
		if _, err := p.sql("DROP DATABASE " + p.Previous + " WITH (FORCE);"); err != nil {
			p.say("Warning: the replaced database %s could not be removed: %v", p.Previous, err)
		}
	}
	return p.settle()
}

// settle ends a restore whose outcome is proven, whichever it is. The shop runs; an error leaves the record for another try.
func (p *promotion) settle() error {
	const again = "the shop runs on data that is proven, but %s: %w\nOnce the cause is gone, run: sudo sellright restore --recover"
	if err := p.keep(); err != nil {
		return fmt.Errorf(again, "would not start with the machine", err)
	}
	if !p.WasClosed {
		if err := p.reopen(); err != nil {
			return fmt.Errorf(again, "still shows its maintenance page", err)
		}
	}
	if err := os.Remove(p.at); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf(again, "the restore could not be marked as done", err)
	}
	return syncDir(filepath.Dir(p.at))
}

// saved is where the work folder keeps the old settings and the old kit.
func (p *promotion) saved(path string) string {
	return filepath.Join(p.Work, "before", filepath.Base(path))
}

// save keeps the old settings and the old kit before anything changes.
func (p *promotion) save() error {
	err := os.MkdirAll(filepath.Join(p.Work, "before"), 0o700)
	for _, path := range []string{p.settings, p.kit} {
		raw, readErr := os.ReadFile(path)
		err = errors.Join(err, readErr)
		if err == nil {
			err = os.WriteFile(p.saved(path), raw, 0o600)
		}
	}
	return err
}

// begin fills in the record: it asks the server for the numbers of the two databases.
func (p *promotion) begin(now time.Time) error {
	at, err := p.databases()
	if err != nil {
		return err
	}
	p.Started, p.OldID, p.NewID = now.UTC().Format(time.RFC3339), at[p.Live], at[p.Next]
	if p.OldID == "" || p.NewID == "" || at[p.Previous] != "" {
		return fmt.Errorf("the databases are not as expected, so nothing was changed: %v", at)
	}
	return p.save()
}

// run switches to the restored data. When it returns nil the shop runs on the restored data; with errBack it runs on the old
// data, proven. With anything else the error says what state the shop is in, and everything needed to settle it is kept.
func (p *promotion) run(settings, kit []byte) error {
	err := p.forward(settings, kit)
	if err == nil {
		return p.finish(false)
	}
	p.say("The restored data does not work: %v\nPutting the old data back...", err)
	return errors.Join(err, p.putBack())
}

// putBack returns errBack when the old data is live and proven, and otherwise what stands in the way.
func (p *promotion) putBack() error {
	if p.Phase == phaseReturned { // proven before; the machine may have stopped since
		if at, err := p.where(); err != nil || at != oldLive {
			return p.closed(errors.Join(err, errors.New("the old database is not proven to be the live one")))
		}
		if err := p.open(); err != nil {
			return p.closed(err)
		}
	} else {
		if err := p.undo(); err != nil {
			return p.closed(err)
		}
		if err := p.enter(phaseReturned); err != nil {
			return p.closed(err)
		}
	}
	if err := p.settle(); err != nil {
		return err
	}
	return errBack
}

// recover settles a restore that something stopped, and says which data is live.
func (p *promotion) recover() (restored bool, err error) {
	if p.Phase == phaseValidated {
		return true, p.finish(true)
	}
	p.say("Putting the old data back...")
	if err := p.putBack(); !errors.Is(err, errBack) {
		return false, err
	}
	return false, nil
}

// errBack is said only once the database, the files, the settings and the kit are proven to be the old ones.
var errBack = errors.New("the old data is back, and the shop works")

// closed makes sure the shop is not open, and says what is kept and what to do.
func (p *promotion) closed(why error) error {
	state := "SellRight is stopped and stays stopped, because it is not proven that its data belongs together."
	if err := p.stop(); err != nil {
		state = fmt.Sprintf("SellRight must not serve now, and could not be stopped (%v): stop it by hand.", err)
	}
	return fmt.Errorf(`%w

%s
Nothing was removed. The step that was reached: %s.
  databases      %s (live), %s (restored), %s (old), as far as they exist
  old files      %s
  old settings   %s
  safety backup  %s
Once the cause is gone, run: sudo sellright restore --recover
See "When a restore stops half way" in docs/runbooks/recovery.md`,
		why, state, p.Phase, p.Live, p.Next, p.Previous, filepath.Join(p.Work, "previous"), filepath.Join(p.Work, "before"), p.Safety)
}
