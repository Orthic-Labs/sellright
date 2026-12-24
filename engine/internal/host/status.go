package host

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

// statusReport is what `status --json` prints. Every field is named here, so that no setting gets in by itself.
type statusReport struct {
	Installed   bool              `json:"installed"`
	Version     string            `json:"version,omitempty"`
	AdminURL    string            `json:"adminUrl,omitempty"`
	ShopURL     string            `json:"shopUrl,omitempty"`
	Services    map[string]string `json:"services,omitempty"`
	Maintenance bool              `json:"maintenance"`
	LastBackup  string            `json:"lastBackup,omitempty"`
	// UnfinishedRestore is the step at which a restore stopped; the shop is closed until `restore --recover`.
	UnfinishedRestore string `json:"unfinishedRestore,omitempty"`
	Healthy           bool   `json:"healthy"`
	Problem           string `json:"problem,omitempty"`
}

func (h *Host) status(args []string) error {
	asJSON := false
	if _, err := h.flags("status", args, 0, func(f *flag.FlagSet) { f.BoolVar(&asJSON, "json", false, "answer in JSON") }); err != nil {
		return err
	}
	if err := isInstalled(); err != nil {
		if asJSON {
			return errors.Join(h.printJSON(statusReport{Problem: "SellRight is not installed on this machine"}), errReported)
		}
		return err
	}
	settings, err := read(settingsFile)
	if err != nil {
		return err
	}
	have := installed()
	r := describe(settings, have)
	for _, unit := range services() {
		r.Services[strings.TrimPrefix(strings.TrimSuffix(unit, ".service"), "sellright-")] = h.active(unit)
	}
	r.Maintenance, r.LastBackup = exists(flagFile), lastBackup()
	if exists(recordFile) {
		r.UnfinishedRestore = "unknown"
		if left, err := readRecord(recordFile); err == nil {
			r.UnfinishedRestore = string(left.Phase)
		}
	}
	r.judge(answers(h.ctx, have))
	if asJSON {
		if err := h.printJSON(r); err != nil || r.Healthy {
			return err
		}
		return errReported
	}
	h.printStatus(r)
	if !r.Healthy {
		return errors.New(r.Problem)
	}
	return nil
}

// describe takes the few settings that a report may show.
func describe(settings map[string]string, have string) statusReport {
	r := statusReport{Installed: true, Version: have, AdminURL: "https://" + settings["SELLRIGHT_DOMAIN"] + "/", Services: map[string]string{}}
	if shop := firstName(settings["SELLRIGHT_STOREFRONT_DOMAINS"]); shop != "" {
		r.ShopURL = "https://" + shop + "/"
	}
	return r
}

func (r *statusReport) judge(answer error) {
	switch {
	case r.UnfinishedRestore != "":
		r.Problem = errUnfinished.Error()
	case answer != nil:
		r.Problem = fmt.Sprintf("the service is not well: %v (see: sudo sellright logs)", answer)
	default:
		r.Healthy = true
	}
}

// printStatus is the same for people, who may have scripts that read it: its lines stay as they are.
func (h *Host) printStatus(r statusReport) {
	fmt.Fprintf(h.out, "SellRight %s\nAdmin       %s\n", r.Version, r.AdminURL)
	if r.ShopURL != "" {
		fmt.Fprintf(h.out, "Shop        %s\n", r.ShopURL)
	}
	for _, unit := range []string{"sellright", "storefront"} {
		if state, there := r.Services[unit]; there {
			fmt.Fprintf(h.out, "%-11s %s\n", unit, state)
		}
	}
	if r.Maintenance {
		fmt.Fprintln(h.out, "Maintenance on: shoppers see a maintenance page (sudo sellright maintenance off)")
	}
	fmt.Fprintf(h.out, "Last backup %s\n", r.LastBackup)
	if r.Healthy {
		fmt.Fprintln(h.out, "Health      ok")
	}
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
