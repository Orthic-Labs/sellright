package host

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/Orthic-Labs/sellright/engine/internal/maintenance"
)

// update moves to a newer release. Everything that can be proven is proven before the shop closes: the download, its
// signature, its checksums. Then: maintenance on, backup, migrate, switch, start, check, maintenance off. A failure after that
// goes back to the release before. The database is not taken back: a release accepts the schema of the next one, and orders
// that came in meanwhile stay.
func (h *Host) update(args []string) error {
	only, asJSON := false, false
	words, err := h.flags("update", args, 1, func(f *flag.FlagSet) {
		f.BoolVar(&only, "check", false, "only say whether there is a newer version")
		f.BoolVar(&asJSON, "json", false, "with --check: answer in JSON")
		f.StringVar(&h.files, "files", "", "a folder with files already downloaded")
	})
	if err != nil {
		return err
	}
	if asJSON && !only {
		h.say("sellright update: --json goes with --check")
		return flag.ErrHelp
	}
	if err := isInstalled(); err != nil {
		return err
	}
	have := installed()
	want, err := h.candidate(words)
	if asJSON {
		return h.tellUpdate(have, want, err)
	}
	if err != nil {
		return err
	}
	switch order := compareVersions(want, have); {
	case order == 0 && !only && interrupted():
		return h.finish(have)
	case order == 0:
		fmt.Fprintf(h.out, "SellRight %s is the newest version.\n", have)
		return nil
	case order < 0 && len(words) == 0:
		fmt.Fprintf(h.out, "SellRight %s is newer than the newest published version, %s.\n", have, want)
		return nil
	case order < 0:
		return fmt.Errorf("SellRight %s is older than the installed %s; an older version may not understand the database", want, have)
	}
	if only {
		fmt.Fprintf(h.out, "SellRight %s is available; %s is installed. Run \"sudo sellright update\" to install it.\n", want, have)
		return nil
	}
	unlock, err := h.lock()
	if err != nil {
		return err
	}
	defer unlock()

	next, err := h.fetch(want, exists(storefrontFile))
	if err != nil {
		return err
	}
	before := releasesDir + "/" + have
	h.say("Updating SellRight %s to %s. The shop shows a maintenance page meanwhile.", have, want)
	wasClosed, err := h.closeShop(before)
	if err != nil {
		return err
	}
	reopen := func(bin string) error {
		if wasClosed {
			return nil
		}
		h.ctx = detached(h.ctx) // an interrupted command still opens the shop again
		return h.engine(programIn(bin), serviceUser, nil, nil, "maintenance", "off")
	}
	if _, err := h.backup("before-update"); err != nil {
		return errors.Join(fmt.Errorf("the backup failed, so nothing was changed: %w", err), reopen(before))
	}
	// Nothing has been switched yet: the old release still runs, and accepts whatever migrations were applied.
	if err := h.ownerRuns(programIn(next), "migrate"); err != nil {
		return errors.Join(err, reopen(before), fmt.Errorf("still on SellRight %s", have))
	}
	if err := h.move(next, want); err != nil {
		h.say("SellRight %s does not work here. Going back to %s...", want, have)
		// An interrupted command still has to go back.
		h.ctx = detached(h.ctx)
		if back := h.move(before, have); back != nil {
			return errors.Join(err, fmt.Errorf("going back to %s failed too, and the shop stays closed: %w", have, back))
		}
		return errors.Join(err, reopen(before), fmt.Errorf("back on SellRight %s, and the shop works; the update was not installed", have))
	}
	if err := reopen(next); err != nil {
		return err
	}
	if err := prune(have, want); err != nil {
		h.say("Warning: old releases could not be removed: %v", err)
	}
	h.say("SellRight %s is running.", want)
	return nil
}

// candidate is the version named, or else the newest published one.
func (h *Host) candidate(words []string) (string, error) {
	if len(words) > 0 {
		return parseVersion(words[0])
	}
	return h.latest()
}

// updateReport is what `update --check --json` prints.
type updateReport struct {
	Schema          int    `json:"schema"`
	Installed       string `json:"installed"`
	Candidate       string `json:"candidate,omitempty"` // the newest published version, or the one that was named
	UpdateAvailable bool   `json:"updateAvailable"`
	Problem         string `json:"problem,omitempty"`
}

func (h *Host) tellUpdate(have, want string, problem error) error {
	r := updateReport{Schema: answerSchema, Installed: have, Candidate: want, UpdateAvailable: problem == nil && compareVersions(want, have) > 0}
	if problem != nil {
		r.Problem = problem.Error()
	}
	if err := h.printJSON(r); err != nil {
		return err
	}
	if problem != nil {
		return errReported
	}
	return nil
}

// updating is the reason an update gives when it closes the shop. A person who closes it by hand gives another.
const updating = "sellright update"

// interrupted reports whether the shop is closed by an update that never came to its end.
func interrupted() bool { return maintenance.Read(flagFile).Reason == updating }

// finish ends an update that was interrupted after its release had been put in place, and opens the shop again.
func (h *Host) finish(version string) error {
	unlock, err := h.lock()
	if err != nil {
		return err
	}
	defer unlock()
	h.say("The last update was interrupted. Finishing it...")
	release := releasesDir + "/" + version
	if err := h.move(release, version); err != nil {
		return err
	}
	if err := h.engine(programIn(release), serviceUser, nil, nil, "maintenance", "off"); err != nil {
		return err
	}
	h.say("SellRight %s is running.", version)
	return nil
}

// closeShop turns maintenance on, and says whether somebody else had closed the shop before.
func (h *Host) closeShop(release string) (was bool, err error) {
	if exists(flagFile) {
		return !interrupted(), nil
	}
	return false, h.engine(programIn(release), serviceUser, io.Discard, nil, "maintenance", "on", updating)
}

// move makes a release the running one: its service files, the link, a restart, and the proof that it works.
func (h *Host) move(release, version string) error {
	if err := h.run(step{name: programIn(release), args: []string{"host", "units"}}); err != nil {
		return err
	}
	if err := use(version); err != nil {
		return err
	}
	if err := h.start(version); err != nil {
		return err
	}
	return h.check(version)
}
