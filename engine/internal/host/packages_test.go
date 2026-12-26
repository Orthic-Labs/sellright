package host

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// said collects what the installer says; the reporter writes from its own goroutine.
type said struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *said) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *said) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// TestAwaitPackageManager: the installer waits for the program that holds a package lock, and names it.
func TestAwaitPackageManager(t *testing.T) {
	proc := t.TempDir()
	lock := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(proc, "812"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "812", "comm"), []byte("unattended-upgr\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	table := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(proc, "locks"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	table(fmt.Sprintf("1: FLOCK  ADVISORY  WRITE 5 08:01:7 0 EOF\n2: POSIX  ADVISORY  WRITE 812 08:01:%d 0 EOF\n2: -> POSIX  ADVISORY  WRITE 900 08:01:%d 0 EOF\n", inode, inode))

	var out said
	ctx, cancel := context.WithCancel(t.Context())
	h := &Host{ctx: ctx, err: &out}
	freed := make(chan error, 1)
	go func() {
		freed <- h.awaitPackageManager(proc, []string{filepath.Join(proc, "missing"), lock}, time.Millisecond)
	}()
	select {
	case err := <-freed:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	table("")
	if err := <-freed; err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "Waiting for unattended-upgr (process 812), which is installing packages on this machine...\n" {
		t.Errorf("said %q", got)
	}

	table(fmt.Sprintf("1: POSIX  ADVISORY  WRITE 812 08:01:%d 0 EOF\n", inode))
	cancel()
	if err := h.awaitPackageManager(proc, []string{lock}, time.Minute); err != context.Canceled {
		t.Errorf("stopped by the user: %v", err)
	}
}

// TestWhileBusy: a long step says how long it has taken and what is running.
func TestWhileBusy(t *testing.T) {
	var out said
	h := &Host{ctx: t.Context(), err: &out}
	c := exec.CommandContext(t.Context(), "sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	done := h.whileBusy(10 * time.Millisecond)
	for limit := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "sleep") && time.Now().Before(limit); {
		time.Sleep(5 * time.Millisecond)
	}
	done()
	if got := out.String(); !strings.Contains(got, "still working after") || !strings.Contains(got, "(sleep)") {
		t.Errorf("said %q", got)
	}
	before := out.String()
	time.Sleep(30 * time.Millisecond)
	if out.String() != before {
		t.Error("still talking after the work was done")
	}
}
