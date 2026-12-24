package host

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

const readyWait = 90 * time.Second

// systems are the releases the PostgreSQL project has packages for and the installer is tested on.
var systems = map[string][]string{"ubuntu": {"22.04", "24.04", "26.04"}, "debian": {"12", "13"}}

func (h *Host) install(args []string) error {
	var s site
	noTLS, noInput := false, false
	_, err := h.flags("install", args, 0, func(f *flag.FlagSet) {
		f.StringVar(&s.domain, "domain", "", "the admin's domain, for example admin.example.com")
		f.StringVar(&s.storefront, "storefront", "", "also install the storefront, on this domain")
		f.StringVar(&s.email, "email", "", "where the certificate authority may write to you (optional)")
		f.BoolVar(&noTLS, "no-tls", false, "a proxy in front does HTTPS and passes requests to 127.0.0.1:3300")
		f.BoolVar(&noInput, "no-input", false, "never ask; stop when something needed was not given")
		f.StringVar(&h.files, "files", "", "a folder with files already downloaded")
	})
	if err != nil {
		return err
	}
	s.tls, s.acme = !noTLS, os.Getenv("SELLRIGHT_ACME_DIRECTORY")
	unlock, err := h.lock()
	if err != nil {
		return err
	}
	defer unlock()

	codename, err := supported()
	if err != nil {
		return err
	}
	have := installed()
	if have != "" && have != version.Engine {
		return fmt.Errorf("SellRight %s is installed; to change the version run: sudo sellright update", have)
	}
	again := exists(settingsFile)
	if again {
		// A second run finishes or repairs the first: the settings that are there stay.
		h.say("Settings found in %s; keeping them.", settingsFile)
		if s, err = installedSite(); err != nil {
			return err
		}
	} else if err := h.askSite(&s, noInput); err != nil {
		return err
	}
	if have == "" {
		if err := roomFor(s); err != nil {
			return err
		}
	}

	if err := h.accountAndFolders(); err != nil {
		return err
	}
	release, err := h.fetch(version.Engine, s.storefront != "")
	if err != nil {
		return err
	}
	if err := h.installPostgres(codename); err != nil {
		return err
	}
	if s.storefront != "" { // the libraries of the storefront's Node that a small system lacks
		if err := h.packages("libatomic1", "libstdc++6"); err != nil {
			return err
		}
	}
	if s.port, err = h.cluster(); err != nil {
		return err
	}
	if err := h.prepareDatabase(s, again); err != nil {
		return err
	}
	bin := programIn(release)
	h.say("Preparing the database...")
	if err := h.ownerRuns(bin, "migrate"); err != nil {
		return err
	}
	// The first store, only while there is none: its short name may have been changed since.
	if stores, err := h.sql(s.port, database, "SELECT count(*) FROM store;"); err != nil {
		return err
	} else if stores == "0" {
		if err := h.ownerRuns(bin, "bootstrap"); err != nil {
			return err
		}
	}
	if err := h.run(step{name: bin, args: []string{"host", "units"}}); err != nil {
		return err
	}
	if err := use(version.Engine); err != nil {
		return err
	}
	h.say("Starting SellRight...")
	if err := h.start(version.Engine); err != nil {
		return err
	}
	if err := h.check(version.Engine); err != nil {
		return err
	}
	if s.tls {
		h.checkHTTPS(s)
	}

	h.say("\nSellRight %s is running.\n", version.Engine)
	if err := h.claimLink(); err != nil {
		// Claimed already: a second run on a shop in use.
		h.say("Sign in at https://%s/", s.domain)
	}
	h.say("\nYour recovery kit is in %s. Copy it to a safe place away from this server:\n  sudo sellright recovery-kit", kitFile)
	return nil
}

// supported checks the machine and returns the system's codename.
func supported() (codename string, err error) {
	raw, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "", err
	}
	os := config.ParseEnvFile(string(raw))
	id, release := os["ID"], os["VERSION_ID"]
	if !slices.Contains(systems[id], release) {
		return "", fmt.Errorf("%s %s is not supported; use Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13", id, release)
	}
	if cosignSum[runtime.GOARCH] == "" {
		return "", errors.New("this processor (" + runtime.GOARCH + ") is not supported; use x86-64 or ARM64")
	}
	if !exists("/run/systemd/system") {
		return "", errors.New("this machine does not run systemd; for containers use the Docker image instead")
	}
	return os["VERSION_CODENAME"], nil
}

var errNoDomain = errors.New("give the admin's domain: --domain admin.example.com")

// askSite completes and checks what the owner gave; the domain is asked for when a person is there.
func (h *Host) askSite(s *site, noInput bool) (err error) {
	if s.domain == "" && noInput {
		return errNoDomain
	}
	if s.domain == "" {
		terminal, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return errNoDomain
		}
		defer terminal.Close()
		answers := bufio.NewReader(terminal)
		question := func(text string) string {
			fmt.Fprint(terminal, text)
			line, _ := answers.ReadString('\n')
			return strings.TrimSpace(line)
		}
		s.domain = question("Domain for the admin (for example admin.example.com): ")
		if s.storefront == "" {
			s.storefront = question("Domain for the shop, or Enter to install no storefront: ")
		}
	}
	if s.domain, err = edge.Hostname(s.domain); err != nil {
		return err
	}
	if s.storefront != "" {
		if s.storefront, err = edge.Hostname(s.storefront); err != nil {
			return err
		}
	}
	// The engine's own reading of these settings has the last word, before anything is written.
	_, _, err = edge.ConfigFrom(func(name string) (string, bool) {
		v, set := config.ParseEnvFile(s.settings(""))[name]
		return v, set
	})
	return err
}

func installedSite() (site, error) {
	settings, err := read(settingsFile)
	if err != nil {
		return site{}, err
	}
	return site{domain: settings["SELLRIGHT_DOMAIN"], storefront: settings["SELLRIGHT_STOREFRONT_DOMAINS"], tls: settings["SELLRIGHT_TLS"] == "auto"}, nil
}

func firstName(list string) string {
	name, _, _ := strings.Cut(list, ",")
	return strings.TrimSpace(name)
}

// roomFor checks memory, disk and ports before anything changes.
func roomFor(s site) error {
	if err := errors.Join(memoryFor(s), diskFree()); err != nil {
		return err
	}
	for _, address := range s.ports() {
		if err := portFree(address); err != nil {
			return err
		}
	}
	return nil
}

func memoryFor(s site) error {
	memory, need := 0, 900
	if s.storefront != "" {
		need = 1800
	}
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "MemTotal:" {
			kb, _ := strconv.Atoi(f[1])
			memory = kb / 1024
		}
	}
	if memory < need {
		return fmt.Errorf("this machine has %d MB of memory; at least %d MB is needed", memory, need)
	}
	return nil
}

func diskFree() error {
	var disk syscall.Statfs_t
	if err := syscall.Statfs("/", &disk); err != nil {
		return err
	}
	if free := disk.Bavail * uint64(disk.Bsize) >> 30; free < 5 {
		return fmt.Errorf("only %d GB of disk space is free; at least 5 GB is needed", free)
	}
	return nil
}

// ports are the addresses that this machine's own services listen on.
func (s site) ports() []string {
	all := []string{apiAddress}
	if s.storefront != "" {
		all = append(all, storefrontAddress)
	}
	if s.tls {
		all = append(all, ":80", ":443")
	}
	return all
}

func portFree(address string) error {
	l, err := net.Listen("tcp", address)
	if err != nil {
		_, port, _ := net.SplitHostPort(address)
		return fmt.Errorf("port %s is in use by another program; stop it, or with a web server in front use --no-tls", port)
	}
	return l.Close()
}

func (h *Host) accountAndFolders() error {
	if _, err := user.Lookup(serviceUser); err != nil {
		if err := h.run(step{name: "useradd", args: []string{"--system", "--user-group", "--home-dir", dataDir, "--no-create-home", "--shell", "/usr/sbin/nologin", serviceUser}}); err != nil {
			return err
		}
	}
	uid, gid, err := account(serviceUser)
	if err != nil {
		return err
	}
	folder := func(path string, mode fs.FileMode, uid, gid int) error {
		return errors.Join(os.MkdirAll(path, mode), os.Chown(path, uid, gid), os.Chmod(path, mode))
	}
	err = errors.Join(folder(homeDir, 0o755, 0, 0), folder(releasesDir, 0o755, 0, 0), folder(etcDir, 0o750, 0, gid), folder(backupsDir, 0o700, 0, 0), folder(dataDir, 0o750, uid, gid))
	for _, name := range dataDirs {
		err = errors.Join(err, folder(filepath.Join(dataDir, name), 0o700, uid, gid))
	}
	return err
}

// prepareDatabase makes the accounts, the settings and the empty database. Settings are written before the database, so a run
// that stops in between is finished by the next.
func (h *Host) prepareDatabase(s site, again bool) error {
	there, err := h.databaseExists(s.port, database)
	if err != nil {
		return err
	}
	if !again {
		if there {
			return fmt.Errorf("PostgreSQL already has a database named %s, but %s is missing; nothing was changed", database, settingsFile)
		}
		if err := write(ownerFile, []byte("# The database owner: migrations and restores use it. The service cannot read this file.\nOWNER_DATABASE_URL="+address("sellright", dbroles.Secret(32), s.port)+"\n"), 0o600, ""); err != nil {
			return err
		}
		if s.storefront != "" {
			if err := write(storefrontFile, []byte(s.storefrontSettings()), 0o600, ""); err != nil {
				return err
			}
		}
		if err := write(settingsFile, []byte(s.settings(dbroles.Secret(32))), 0o640, serviceUser); err != nil {
			return err
		}
	}
	settings, err := read(settingsFile)
	if err != nil {
		return err
	}
	if !exists(kitFile) {
		kit, err := newKit(settings, time.Now())
		if err != nil {
			return err
		}
		if err := write(kitFile, kit, 0o600, ""); err != nil {
			return err
		}
	}
	owner, err := ownerAddress()
	if err != nil {
		return err
	}
	ownerPassword, err1 := dbroles.Password(ownerFile, owner)
	appPassword, err2 := dbroles.Password(settingsFile, settings["DATABASE_URL"])
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if err := h.roles(s.port, ownerPassword, appPassword); err != nil {
		return err
	}
	if !there {
		if err := h.createDatabase(s.port, database); err != nil {
			return err
		}
	}
	return h.runtimeRights(s.port, database)
}

func ownerAddress() (string, error) {
	owner, err := read(ownerFile)
	if err != nil {
		return "", err
	}
	return owner["OWNER_DATABASE_URL"], nil
}

// ownerRuns runs an operator command on the live database as its owner.
func (h *Host) ownerRuns(bin, command string) error {
	owner, err := ownerAddress()
	if err != nil {
		return err
	}
	if err := h.engine(bin, "", nil, []string{"DATABASE_URL=" + owner}, command); err != nil {
		return fmt.Errorf("preparing the database failed: %w", err)
	}
	return nil
}

// checkHTTPS visits the public domains once, which makes the engine get their certificates now and not at the first
// visitor's request. A failure is a warning: the domain may not point here yet, and the engine tries again by itself.
func (h *Host) checkHTTPS(s site) {
	names := []string{s.domain}
	if s.storefront != "" {
		names = append(names, strings.Split(s.storefront, ",")...)
	}
	for _, name := range names {
		name = strings.TrimSpace(name)
		client := http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, "127.0.0.1:443")
			},
			TLSClientConfig: &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12},
		}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		req, err := http.NewRequestWithContext(h.ctx, http.MethodGet, "https://"+name+"/", nil)
		if err != nil {
			continue
		}
		res, err := client.Do(req)
		if err != nil {
			h.say("\nWarning: https://%s does not work yet (%v).\nPoint the domain's DNS at this server and open ports 80 and 443; the certificate then comes by itself.", name, plainTLS(err))
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		res.Body.Close()
		h.say("https://%s works.", name)
	}
}

func plainTLS(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}
