// Package host puts SellRight on a server of its own and looks after it there: `sellright install`, `update`, `backup`,
// `restore` and the commands around them. The machine runs Ubuntu or Debian with systemd. PostgreSQL comes from the
// PostgreSQL project's own packages, and the engine is one signed file; there is no container and no web server.
//
//	/opt/sellright/releases/<version>/  the program, and the storefront when it is installed
//	/opt/sellright/current              the release in use
//	/etc/sellright/                     settings; secrets are readable by root, and by the service only where it needs them
//	/var/lib/sellright/                 pictures, downloads, certificates
//	/var/backups/sellright/             backup sets
package host

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

const (
	homeDir     = "/opt/sellright"
	releasesDir = homeDir + "/releases"
	currentLink = homeDir + "/current"
	etcDir      = "/etc/sellright"
	dataDir     = "/var/lib/sellright"
	backupsDir  = "/var/backups/sellright"
	launcher    = "/usr/local/bin/sellright"
	lockFile    = "/run/sellright.lock"

	settingsFile   = etcDir + "/sellright.env"  // the service's settings
	ownerFile      = etcDir + "/database.env"   // the database owner's address, for migrations; root alone
	storefrontFile = etcDir + "/storefront.env" // the storefront's settings
	kitFile        = etcDir + "/recovery-kit.json"

	serviceUser = "sellright"
	program     = "sellright-engine"
)

const usage = `usage: sellright <command>

  status [--json]             what runs, and whether it is well
  preflight [--json]          what an installation needs from this machine, its ports, DNS and certificates; changes nothing
  setup-link                  a new link to claim this installation in the browser
  update [VERSION] [--check [--json]]
                              back up, install the newest release, and go back by itself if it does not work
  backup [--offsite]          write a backup set to /var/backups/sellright
  restore --kit FILE --set DIR [--yes]
                              replace this installation's data with a backup set
  recovery-kit                print the kit that opens off-site backups; keep it away from this server
  reset-admin EMAIL           give an administrator a new password, shown once
  maintenance on|off|status   close the shop for a while
  restart                     apply changes made in /etc/sellright
  logs                        follow the log
  version                     the installed version
`

// Host is one command's surroundings.
type Host struct {
	ctx      context.Context
	out, err io.Writer
	in       *os.File
	// files is a folder looked in before anything is downloaded.
	files string
}

// Main runs `sellright <args>` and returns the exit code.
func Main(ctx context.Context, args []string) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	h := &Host{ctx: ctx, out: os.Stdout, err: os.Stderr, in: os.Stdin}
	if len(args) == 0 {
		fmt.Fprint(h.err, usage)
		return 2
	}
	name, rest := args[0], args[1:]
	switch name {
	case "help", "-h", "--help":
		fmt.Fprint(h.out, usage)
		return 0
	}
	run, known := map[string]func([]string) error{
		"install": h.install, "status": h.status, "preflight": h.preflight, "setup-link": h.setupLink, "update": h.update, "backup": h.backupCommand,
		"restore": h.restore, "recovery-kit": h.recoveryKit, "reset-admin": h.resetAdmin, "maintenance": h.maintenance,
		"restart": h.restart, "logs": h.logs, "version": h.version, "units": h.units,
	}[name]
	if !known {
		fmt.Fprintf(h.err, "sellright: unknown command %q\n\n%s", name, usage)
		return 2
	}
	if os.Geteuid() != 0 {
		problem := "this needs root. Try: sudo sellright " + name
		if h.answersJSON(name, rest) {
			return h.exit(name, rest, errors.New(problem))
		}
		fmt.Fprintln(h.err, "sellright: "+problem)
		return 1
	}
	// Secrets pass through here: whatever this process creates is root's alone unless a line says otherwise.
	syscall.Umask(0o077)
	return h.exit(name, rest, run(rest))
}

// exit tells how a command ended and returns its exit code. A command that was asked for JSON always leaves one document on
// standard output, whatever stopped it; only a wrong option is told in words, with exit code 2.
func (h *Host) exit(name string, args []string, err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 2
	case errors.Is(err, errReported):
		return 1
	case h.answersJSON(name, args):
		if h.printJSON(failed(name, err)) == nil {
			return 1
		}
	}
	fmt.Fprintln(h.err, "sellright:", err)
	return 1
}

// answersJSON reports whether a command line asked for a JSON answer, reading it as flags does: the last value wins. update
// has one only together with --check.
func (h *Host) answersJSON(name string, args []string) bool {
	if failed(name, errReported) == nil {
		return false
	}
	on := map[string]bool{}
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			i++ // what follows is a word, whatever it looks like
			continue
		}
		option, is := strings.CutPrefix(args[i], "-")
		if !is {
			continue
		}
		key, value, given := strings.Cut(strings.TrimPrefix(option, "-"), "=")
		switch key {
		case "json", "check":
			set, err := strconv.ParseBool(value)
			on[key] = !given || err == nil && set
		case "domain", "storefront", "files":
			if !given {
				i++ // its value
			}
		}
	}
	return on["json"] && (name != "update" || on["check"])
}

// failed is a command's answer when it could not look at all: its usual form with the problem in words and nothing else known.
// The words are this program's or the system's about a file, never what a file holds.
func failed(name string, err error) any {
	switch name {
	case "status":
		have := installed()
		return statusReport{Schema: answerSchema, Installed: have != "", Version: have, Problem: err.Error()}
	case "preflight":
		return preflightReport{Schema: answerSchema, Probes: []probe{}, Problem: err.Error()}
	case "update":
		return updateReport{Schema: answerSchema, Installed: installed(), Problem: err.Error()}
	}
	return nil
}

// errReported is a failure that the command's own output has told already.
var errReported = errors.New("reported")

// answerSchema is the number of the form of the JSON answers. Adding a field keeps it; changing or removing one raises it.
const answerSchema = 1

// printJSON writes one document for a program to read. What goes in is made of fields chosen for it, never of the settings.
func (h *Host) printJSON(v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = h.out.Write(append(raw, '\n'))
	return err
}

func (h *Host) say(format string, a ...any) { fmt.Fprintf(h.err, format+"\n", a...) }

// flags parses a command's arguments; what is left over must be at most max words.
func (h *Host) flags(name string, args []string, max int, define func(*flag.FlagSet)) ([]string, error) {
	f := flag.NewFlagSet("sellright "+name, flag.ContinueOnError)
	f.SetOutput(h.err)
	define(f)
	var words []string
	for {
		if err := f.Parse(args); err != nil {
			return nil, flag.ErrHelp // Parse has printed the reason and the options
		}
		if f.NArg() == 0 {
			break
		}
		// An option may follow a word: `update 1.2.3 --check`.
		words, args = append(words, f.Arg(0)), f.Args()[1:]
	}
	if len(words) > max {
		return nil, fmt.Errorf("%s: unexpected %q", name, words[max])
	}
	return words, nil
}

// lock keeps two commands that change the installation from running at once.
func (h *Host) lock() (release func(), err error) {
	f, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another sellright command is changing this installation; wait for it to finish")
	}
	return func() { f.Close() }, nil
}
