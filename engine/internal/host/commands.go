package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

// detached is ctx without its cancellation: what puts things back must not stop half way.
func detached(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

func (h *Host) current() string { return programIn(currentLink) }

func (h *Host) status([]string) error {
	if err := isInstalled(); err != nil {
		return err
	}
	settings, err := read(settingsFile)
	if err != nil {
		return err
	}
	have := installed()
	fmt.Fprintf(h.out, "SellRight %s\nAdmin       https://%s/\n", have, settings["SELLRIGHT_DOMAIN"])
	if shop := firstName(settings["SELLRIGHT_STOREFRONT_DOMAINS"]); shop != "" {
		fmt.Fprintf(h.out, "Shop        https://%s/\n", shop)
	}
	for _, unit := range services() {
		fmt.Fprintf(h.out, "%-11s %s\n", strings.TrimPrefix(strings.TrimSuffix(unit, ".service"), "sellright-"), h.active(unit))
	}
	if exists(flagFile) {
		fmt.Fprintln(h.out, "Maintenance on: shoppers see a maintenance page (sudo sellright maintenance off)")
	}
	fmt.Fprintf(h.out, "Last backup %s\n", lastBackup())
	if err := answers(h.ctx, have); err != nil {
		return fmt.Errorf("the service is not well: %w (see: sudo sellright logs)", err)
	}
	fmt.Fprintln(h.out, "Health      ok")
	return nil
}

func lastBackup() string {
	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		return "unknown"
	}
	last := "none"
	for _, e := range entries { // in the order of their names, which is that of time
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			last = e.Name()
		}
	}
	return last
}

func (h *Host) setupLink([]string) error {
	if err := isInstalled(); err != nil {
		return err
	}
	return h.claimLink()
}

// claimLink prints a link that makes its first visitor the owner of this installation. It works once, for seven days, and only
// while there is no owner.
func (h *Host) claimLink() error {
	settings, err := read(settingsFile)
	if err != nil {
		return err
	}
	var token bytes.Buffer
	if err := h.engine(h.current(), serviceUser, &token, nil, "setup-link"); err != nil {
		return fmt.Errorf("%w\nIf this installation has an owner already, use: sudo sellright reset-admin EMAIL", err)
	}
	fmt.Fprintf(h.out, "Open this link to make the shop yours (it works once, for 7 days):\n  https://%s/setup?token=%s\n", settings["SELLRIGHT_DOMAIN"], strings.TrimSpace(token.String()))
	return nil
}

func (h *Host) recoveryKit([]string) error {
	raw, err := os.ReadFile(kitFile)
	if err != nil {
		return err
	}
	_, err = h.out.Write(raw)
	return err
}

func (h *Host) resetAdmin(args []string) error {
	if len(args) != 1 || !strings.Contains(args[0], "@") {
		return errors.New("usage: sellright reset-admin EMAIL")
	}
	if err := isInstalled(); err != nil {
		return err
	}
	fresh := dbroles.Secret(12)
	if err := h.engine(h.current(), serviceUser, nil, []string{"ADMIN_PASSWORD=" + fresh}, "seed-admin", args[0]); err != nil {
		return err
	}
	fmt.Fprintf(h.out, "New password for %s, shown only now:\n  %s\n", args[0], fresh)
	return nil
}

func (h *Host) maintenance(args []string) error {
	if err := isInstalled(); err != nil {
		return err
	}
	return h.engine(h.current(), serviceUser, h.out, nil, append([]string{"maintenance"}, args...)...)
}

func (h *Host) restart([]string) error {
	if err := isInstalled(); err != nil {
		return err
	}
	unlock, err := h.lock()
	if err != nil {
		return err
	}
	defer unlock()
	// Settings that do not pass are refused while the old process still runs.
	if err := h.engine(h.current(), serviceUser, nil, nil, "verify"); err != nil {
		return fmt.Errorf("the settings do not work; the running service was left alone: %w", err)
	}
	if err := h.start(installed()); err != nil {
		return err
	}
	h.say("SellRight runs with the settings of %s.", settingsFile)
	return nil
}

// logs becomes journalctl.
func (h *Host) logs(args []string) error {
	path, err := exec.LookPath("journalctl")
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"-f", "-n", "200"}
	}
	return syscall.Exec(path, append([]string{"journalctl", "-o", "cat", "-u", "sellright.service", "-u", "sellright-storefront.service"}, args...), os.Environ())
}

func (h *Host) version([]string) error {
	fmt.Fprintln(h.out, version.Engine)
	return nil
}
