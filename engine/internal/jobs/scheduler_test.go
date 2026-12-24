package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// The places on the clock are those of scheduler.ts jobOffsetMs: a TypeScript and a Go worker wake for one job together,
// and the lease decides between them.
func TestPlacesOnTheClock(t *testing.T) {
	for _, c := range []struct {
		name       string
		every      time.Duration
		offset     int64
		now, delay int64
		random     float64
	}{
		{"emails", time.Minute, 0, 1_700_000_000_000, 40000, 0}, {"webhooks", time.Minute, 43000, 1_700_000_000_000, 23000, 0}, {"auto-deliver", time.Hour, 2954000, 1_700_000_000_000, 2154000, 0},
		{"pending-effects", 15 * time.Second, 8695, 1_700_000_000_000, 3695, 0}, {"emails", time.Minute, 0, 1_700_000_000_000, 43000, 0.5}, {"emails", time.Minute, 0, 1_700_000_035_000, 65000, 0},
	} {
		if got := offset(c.name, c.every.Milliseconds()); got != c.offset {
			t.Errorf("%s: offset %d, want %d", c.name, got, c.offset)
		}
		if got := nextDelay(c.name, c.every, time.UnixMilli(c.now), c.random).Milliseconds(); got != c.delay {
			t.Errorf("%s: delay %d, want %d", c.name, got, c.delay)
		}
	}
}

func TestLeaseNames(t *testing.T) {
	k, err := Key("catalog-manifest", "shop")
	if err != nil || k != (tenancy.LeaseKey{Name: "catalog-manifest:shop", Legacy: "6003952856300781581:shop", Hashed: true}) {
		t.Errorf("%+v, %v", k, err)
	}
	if k, _ = Key("emails", ""); k != (tenancy.LeaseKey{Name: "emails", Legacy: "6003952856300781574"}) {
		t.Errorf("%+v", k)
	}
	if _, err := Key("nonsense", ""); err == nil {
		t.Error("an unknown job has a lease")
	}
}

func newScheduler(t *testing.T, o Options, list ...Job) *Scheduler {
	t.Helper()
	if o.Paused == nil {
		o.Paused = func() bool { return false }
	}
	s, err := New(t.Context(), testdb.Open(t, "4"), quiet, o, list)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func stop(t *testing.T, s *Scheduler, d time.Duration) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return s.Stop(ctx)
}

func TestSchedulerLimits(t *testing.T) {
	gate := make(chan struct{})
	var now, most, urgent atomic.Int64
	slow := func(ctx context.Context) error {
		n := now.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() { // two passes start at once
		}
		defer now.Add(-1)
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return nil
	}
	list := []Job{{Name: "auto-deliver", Every: time.Hour, Run: slow}, {Name: "release-stale", Every: time.Hour, Run: slow}, {Name: "session-reaper", Every: time.Hour, Run: slow},
		{Name: "emails", Every: time.Hour, Run: func(context.Context) error { urgent.Add(1); return nil }}, {Name: "webhook-reaper", Every: time.Hour, Run: func(context.Context) error { panic("broken") }}}
	s := newScheduler(t, Options{Concurrency: 2, CriticalConcurrency: 1, Deadline: 50 * time.Millisecond}, list...)
	for _, j := range list[:3] {
		s.Trigger(j)
		s.Trigger(j) // still running: nothing
	}
	s.Trigger(list[3])
	time.Sleep(400 * time.Millisecond)
	if active, overdue := s.Gauges(); most.Load() != 2 || urgent.Load() != 1 || active != 2 || overdue != 2 {
		t.Errorf("at once %d, urgent %d, active %d, overdue %d", most.Load(), urgent.Load(), active, overdue)
	}
	close(gate)
	s.Trigger(list[4])
	time.Sleep(300 * time.Millisecond)
	if active, overdue := s.Gauges(); active != 0 || overdue != 0 {
		t.Errorf("afterwards active %d, overdue %d", active, overdue)
	}
	if !stop(t, s, 5*time.Second) {
		t.Error("the passes did not end")
	}
	s.Trigger(list[3])
	if urgent.Load() != 1 || s.Admit("emails", func(context.Context) error { return nil }) != context.Canceled {
		t.Error("work started after the stop")
	}
}

func TestStopTellsTheRunningPass(t *testing.T) {
	started := make(chan struct{})
	var finished atomic.Bool
	s := newScheduler(t, Options{}, Job{Name: "emails", Every: time.Hour, Run: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // the item in hand
		finished.Store(true)
		return ctx.Err()
	}})
	s.Start()
	<-started
	if !stop(t, s, 5*time.Second) || !finished.Load() {
		t.Error("the pass was not waited for")
	}
	stuck, begun := make(chan struct{}), make(chan struct{})
	defer close(stuck)
	s = newScheduler(t, Options{}, Job{Name: "push", Every: time.Hour, Run: func(context.Context) error { close(begun); <-stuck; return nil }})
	s.Trigger(s.jobs[0])
	<-begun
	if stop(t, s, 200*time.Millisecond) {
		t.Error("a pass that does not end was reported as ended")
	}
}

func TestPausedAndTwoWorkers(t *testing.T) {
	var ran atomic.Int64
	var both atomic.Bool
	paused := atomic.Bool{}
	paused.Store(true)
	var mu sync.Mutex
	job := Job{Name: "outbox-retention", Every: time.Hour, Run: func(context.Context) error {
		if !mu.TryLock() {
			both.Store(true)
			return errors.New("two at once")
		}
		defer mu.Unlock()
		ran.Add(1)
		time.Sleep(20 * time.Millisecond)
		return nil
	}}
	o := Options{Paused: paused.Load}
	a, b := newScheduler(t, o, job), newScheduler(t, o, job)
	a.Trigger(job)
	time.Sleep(100 * time.Millisecond)
	if ran.Load() != 0 {
		t.Error("a pass ran during maintenance")
	}
	paused.Store(false)
	for range 40 {
		a.Trigger(job)
		b.Trigger(job)
		time.Sleep(10 * time.Millisecond)
	}
	if !stop(t, a, 5*time.Second) || !stop(t, b, 5*time.Second) || both.Load() || ran.Load() < 5 {
		t.Errorf("%d passes, two at once: %t", ran.Load(), both.Load())
	}
}

func TestWaker(t *testing.T) {
	var drains, at, most atomic.Int64
	w := NewWaker(func() error {
		if n := at.Add(1); n > most.Load() {
			most.Store(n)
		}
		defer at.Add(-1)
		drains.Add(1)
		time.Sleep(400 * time.Millisecond)
		return nil
	}, func(error) {})
	for range 100 {
		w.Wake()
	}
	time.Sleep(350 * time.Millisecond) // the first drain runs
	w.Wake()
	w.Wait()
	if drains.Load() != 2 || most.Load() != 1 {
		t.Errorf("%d drains, %d at once", drains.Load(), most.Load())
	}
}
