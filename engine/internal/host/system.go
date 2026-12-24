package host

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// step is one program to run.
type step struct {
	name   string
	args   []string
	as     string   // the user; "" is root
	env    []string // added to a minimal environment
	stdin  io.Reader
	stdout io.Writer // nil keeps the output, and shows it only when the program fails
	show   bool      // stderr goes to the terminal
}

const safePath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func (h *Host) run(s step) error {
	c := exec.CommandContext(h.ctx, s.name, s.args...)
	c.Dir = "/"
	c.Env = append([]string{safePath, "LANG=C.UTF-8", "HOME=/root"}, s.env...)
	c.Stdin = s.stdin
	var kept bytes.Buffer
	c.Stdout, c.Stderr = s.stdout, &kept
	if s.stdout == nil {
		c.Stdout = &kept
	}
	if s.show {
		c.Stderr = h.err
	}
	// Out of the terminal's group: Ctrl-C reaches this process, which decides what may stop.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if s.as != "" {
		uid, gid, err := account(s.as)
		if err != nil {
			return err
		}
		c.SysProcAttr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	}
	// A stopped command gets the time to undo its own work.
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = 20 * time.Second
	if err := c.Run(); err != nil {
		if h.ctx.Err() != nil {
			return errors.New("interrupted")
		}
		if text := tail(kept.String(), 15); text != "" {
			return fmt.Errorf("%s: %w\n%s", filepath.Base(s.name), err, text)
		}
		return fmt.Errorf("%s: %w", filepath.Base(s.name), err)
	}
	return nil
}

// ask runs a program and returns what it printed.
func (h *Host) ask(s step) (string, error) {
	var out bytes.Buffer
	s.stdout = &out
	err := h.run(s)
	return strings.TrimSpace(out.String()), err
}

func tail(text string, lines int) string {
	all := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(all[max(0, len(all)-lines):], "\n")
}

func account(name string) (uid, gid int, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return uid, gid, nil
}

// write replaces a file in one move, with its owner and permissions right from the start.
func write(path string, body []byte, mode fs.FileMode, group string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	gid := 0
	if group != "" {
		if _, gid, err = account(group); err != nil {
			f.Close()
			return err
		}
	}
	_, err = f.Write(body)
	if err = errors.Join(err, f.Chown(0, gid), f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// give hands a folder and everything in it to the service.
func give(root string) error {
	uid, gid, err := account(serviceUser)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	})
}

func (h *Host) systemctl(args ...string) error {
	return h.run(step{name: "systemctl", args: args})
}

func (h *Host) active(unit string) string {
	state, _ := h.ask(step{name: "systemctl", args: []string{"is-active", unit}})
	return cmp.Or(state, "unknown")
}

// engine runs an operator command of a release. Settings come from the service's file; extra replaces some of them.
func (h *Host) engine(bin, as string, out io.Writer, extra []string, args ...string) error {
	return h.run(step{name: bin, args: args, as: as, env: append([]string{"DOTENV_CONFIG_PATH=" + settingsFile}, extra...), stdout: out})
}

func programIn(release string) string { return filepath.Join(release, program) }

// ready waits until the service answers as version and its database does too.
func (h *Host) ready(version string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(h.ctx, wait)
	defer cancel()
	last := errors.New("no answer")
	for {
		if last = answers(ctx, version); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the service did not become ready: %w (see: sellright logs)", last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func answers(ctx context.Context, version string) error {
	var health struct {
		Version string `json:"version"`
	}
	if err := getJSON(ctx, "/v1/health", &health); err != nil {
		return err
	}
	if health.Version != version {
		return fmt.Errorf("version %s answers, not %s", health.Version, version)
	}
	return getJSON(ctx, "/v1/readyz", &struct{}{})
}

func getJSON(ctx context.Context, path string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+apiAddress+path, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", path, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(into)
}

// storefrontReady waits until the storefront process answers at all: a shop that is not published yet may well say 404.
func (h *Host) storefrontReady(domain string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(h.ctx, wait)
	defer cancel()
	last := errors.New("no answer")
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+storefrontAddress+"/", nil)
		if err != nil {
			return err
		}
		req.Header.Set("X-Forwarded-Host", domain)
		req.Header.Set("X-Forwarded-Proto", "https")
		res, err := http.DefaultTransport.RoundTrip(req)
		if err == nil {
			res.Body.Close()
			if storefrontWorks(res) {
				return nil
			}
			err = errors.New(res.Status)
		}
		last = err
		select {
		case <-ctx.Done():
			return fmt.Errorf("the storefront did not become ready: %w (see: journalctl -u sellright-storefront)", last)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// storefrontWorks tells a page from a failure. During an update the shop is closed, and its maintenance page is a 503 that
// names a time to come back; the storefront only shows it after asking the engine.
func storefrontWorks(res *http.Response) bool {
	return res.StatusCode < 500 || res.StatusCode == http.StatusServiceUnavailable && res.Header.Get("Retry-After") != ""
}
