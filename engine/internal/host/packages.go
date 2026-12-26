package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Another package manager gets this long to finish. A new server often updates itself in its first minutes.
const packagesPatience = 15 * time.Minute

// packageLocks are the files a package manager locks while it works.
var packageLocks = []string{"/var/lib/dpkg/lock-frontend", "/var/lib/dpkg/lock", "/var/lib/apt/lists/lock"}

// packages installs packages of this system, from fresh lists. A stalled download is dropped and tried again.
func (h *Host) packages(names ...string) error {
	apt := func(args ...string) error {
		// `apt-get update` does not wait for the lists by itself.
		if err := h.awaitPackageManager("/proc", packageLocks, 5*time.Second); err != nil {
			return err
		}
		done := h.whileBusy(30 * time.Second)
		defer done()
		return h.run(step{name: "apt-get", args: append([]string{"-qq", "-o", "DPkg::Lock::Timeout=300", "-o", "Acquire::Retries=3", "-o", "Acquire::http::Timeout=20",
			"-o", "Acquire::https::Timeout=20"}, args...), env: []string{"DEBIAN_FRONTEND=noninteractive"}})
	}
	if err := apt("update"); err != nil {
		return err
	}
	return apt(append([]string{"install", "-y", "--no-install-recommends"}, names...)...)
}

// awaitPackageManager waits until no other program holds one of the locks, and says which one it waits for.
func (h *Host) awaitPackageManager(proc string, locks []string, every time.Duration) error {
	started, told := time.Now(), time.Time{}
	for {
		who := lockHolder(proc, locks)
		if who == "" {
			return nil
		}
		if time.Since(started) > packagesPatience {
			return fmt.Errorf("%s has been installing packages on this machine for more than %d minutes; run this again when it is done", who, int(packagesPatience.Minutes()))
		}
		if time.Since(told) > time.Minute {
			h.say("Waiting for %s, which is installing packages on this machine...", who)
			told = time.Now()
		}
		select {
		case <-h.ctx.Done():
			return h.ctx.Err()
		case <-time.After(every):
		}
	}
}

// lockHolder names the program that holds one of the files, as the kernel's table of locks has it; "" when none does.
func lockHolder(proc string, files []string) string {
	table, err := os.ReadFile(filepath.Join(proc, "locks"))
	if err != nil {
		return ""
	}
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil {
			continue
		}
		inode := ":" + strconv.FormatUint(info.Sys().(*syscall.Stat_t).Ino, 10)
		for line := range strings.Lines(string(table)) {
			// 1: POSIX  ADVISORY  WRITE 812 08:01:262159 0 EOF
			f := strings.Fields(line)
			if len(f) < 6 || f[1] == "->" || !strings.HasSuffix(f[5], inode) {
				continue
			}
			name, err := os.ReadFile(filepath.Join(proc, f[4], "comm"))
			if err != nil {
				continue // it has just ended
			}
			return strings.TrimSpace(string(name)) + " (process " + f[4] + ")"
		}
	}
	return ""
}

// whileBusy says at every interval how long the work has taken and which programs are at it, until the returned function is called.
func (h *Host) whileBusy(every time.Duration) (done func()) {
	stop, stopped := make(chan struct{}), make(chan struct{})
	started := time.Now()
	go func() {
		defer close(stopped)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				h.say("  still working after %s (%s)", time.Since(started).Round(time.Second), strings.Join(descendants("/proc", os.Getpid()), " > "))
			}
		}
	}()
	return func() { close(stop); <-stopped }
}

// descendants names the programs a process has started, from its child down to the newest one of each generation.
func descendants(proc string, of int) (names []string) {
	children := map[int][]int{}
	called := map[int]string{}
	stats, _ := filepath.Glob(filepath.Join(proc, "[0-9]*", "stat"))
	for _, path := range stats {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// 812 (apt-get) S 800 ...; a name may hold spaces and brackets.
		text := string(raw)
		open, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
		if open < 0 || end < open {
			continue
		}
		rest := strings.Fields(text[end+1:])
		if len(rest) < 2 || rest[0] == "Z" {
			continue
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(text[:open]))
		parent, _ := strconv.Atoi(rest[1])
		children[parent] = append(children[parent], pid)
		called[pid] = text[open+1 : end]
	}
	for len(children[of]) > 0 {
		newest := children[of][0]
		for _, c := range children[of] {
			newest = max(newest, c)
		}
		names, of = append(names, called[newest]), newest
	}
	return names
}
