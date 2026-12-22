// Package jobs is the background work of the engine: when each job runs, the lease that keeps two workers off one job, and
// the jobs that belong to no other package.
//
// Both engines may run workers on one database. The lease row, not this package, decides who works.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Job is one piece of recurring work. Run gets a context that ends when the worker stops or the lease is lost: it then
// finishes the item in hand and returns. Nothing it writes after the loss is kept.
type Job struct {
	Name  string
	Lease string // the lease it shares; "" is Name
	Scope string
	Every time.Duration
	Run   func(ctx context.Context) error
}

// critical jobs have places of their own: a long catalogue publication must never delay a payment or a confirmation.
func critical(name string) bool {
	switch name {
	case "pending-effects", "gateway-events", "emails", "webhooks":
		return true
	}
	return false
}

// stagger is the gap between the first runs of the jobs after the start.
const stagger = 750 * time.Millisecond

// Options are the limits of the worker.
type Options struct {
	Concurrency, CriticalConcurrency int           // JOBS_CONCURRENCY, JOBS_CRITICAL_CONCURRENCY
	Deadline                         time.Duration // JOBS_PASS_DEADLINE_MS: a longer pass is reported, not stopped
	Fast                             time.Duration // JOBS_FAST_INTERVAL_MS: replaces one minute; 0 for none
	Paused                           func() bool   // maintenance: no pass starts
}

// Scheduler runs jobs until it is stopped.
type Scheduler struct {
	db   *tenancy.DB
	log  *slog.Logger
	opts Options
	jobs []Job

	general, urgent chan struct{}
	active, overdue atomic.Int64

	work   context.Context // of every pass
	cancel context.CancelFunc
	passes sync.WaitGroup
	loops  sync.WaitGroup

	mu      sync.Mutex
	running map[string]bool
	stopped bool
}

// New checks the jobs. ctx bounds every pass; it should outlive Stop.
func New(ctx context.Context, db *tenancy.DB, log *slog.Logger, o Options, list []Job) (*Scheduler, error) {
	if db == nil || log == nil || o.Paused == nil {
		return nil, errors.New("jobs: a dependency is missing")
	}
	seen := map[string]bool{}
	for _, j := range list {
		if j.Name == "" || j.Every <= 0 || j.Run == nil || seen[j.Name] {
			return nil, fmt.Errorf("jobs: %q is incomplete or listed twice", j.Name)
		}
		seen[j.Name] = true
		if _, err := j.key(); err != nil {
			return nil, err
		}
	}
	if o.Deadline <= 0 {
		o.Deadline = 10 * time.Minute
	}
	s := &Scheduler{db: db, log: log, opts: o, jobs: list, running: map[string]bool{}, general: make(chan struct{}, places(o.Concurrency)), urgent: make(chan struct{}, places(o.CriticalConcurrency))}
	s.work, s.cancel = context.WithCancel(tenancy.JobScope(ctx))
	return s, nil
}

func places(n int) int {
	if n <= 0 {
		return 2
	}
	return n
}

func (j Job) key() (tenancy.LeaseKey, error) {
	lease := j.Lease
	if lease == "" {
		lease = j.Name
	}
	return Key(lease, j.Scope)
}

// Start runs every job once, one after the other, and then on its own schedule.
func (s *Scheduler) Start() {
	for i, j := range s.jobs {
		every := j.Every
		if every == time.Minute && s.opts.Fast > 0 {
			every = s.opts.Fast
		}
		s.loops.Go(func() {
			first := time.NewTimer(time.Duration(i) * stagger)
			defer first.Stop()
			next := time.NewTimer(nextDelay(j.Name, every, time.Now(), rand.Float64()))
			defer next.Stop()
			for {
				select {
				case <-s.work.Done():
					return
				case <-first.C:
				case <-next.C:
					next.Reset(nextDelay(j.Name, every, time.Now(), rand.Float64()))
				}
				s.Trigger(j)
			}
		})
	}
}

// Trigger starts a pass unless the job's last one still runs here, or the worker is stopping or paused.
func (s *Scheduler) Trigger(j Job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.running[j.Name] || s.opts.Paused() {
		return
	}
	s.running[j.Name] = true
	s.passes.Go(func() {
		defer func() {
			s.mu.Lock()
			delete(s.running, j.Name)
			s.mu.Unlock()
		}()
		switch err := s.pass(j); {
		case err == nil, s.work.Err() != nil && errors.Is(err, context.Canceled):
		case errors.Is(err, tenancy.ErrPoolBusy):
			s.log.Warn("job skipped: pool busy", "job", j.Name)
		default:
			s.log.Error("job failed", "err", err, "job", j.Name)
		}
	})
}

// Admit runs background work that is not a job under the same limits. It returns context.Canceled once the worker stops.
func (s *Scheduler) Admit(name string, fn func(context.Context) error) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return context.Canceled
	}
	s.passes.Add(1)
	s.mu.Unlock()
	defer s.passes.Done()
	return s.admitted(name, fn)
}

func (s *Scheduler) pass(j Job) error {
	return s.admitted(j.Name, func(ctx context.Context) error {
		key, err := j.key()
		if err != nil {
			return err
		}
		_, err = s.db.WithLease(ctx, key, j.Run) // when another worker has it, that worker's pass is this one's
		return err
	})
}

// admitted waits for a place and holds it for the whole pass. A pass over its deadline keeps its place: giving it away
// would let more work run than the limit says.
func (s *Scheduler) admitted(name string, fn func(context.Context) error) (err error) {
	lane := s.general
	if critical(name) {
		lane = s.urgent
	}
	select {
	case lane <- struct{}{}:
	case <-s.work.Done():
		return context.Canceled
	}
	defer func() { <-lane }()
	if s.work.Err() != nil {
		return context.Canceled
	}
	s.active.Add(1)
	defer s.active.Add(-1)
	started, done := time.Now(), make(chan struct{})
	var watch sync.WaitGroup
	watch.Go(func() {
		t := time.NewTicker(s.opts.Deadline)
		defer t.Stop()
		late := false
		for {
			select {
			case <-done:
				if late {
					s.overdue.Add(-1)
				}
				return
			case <-t.C:
				if !late {
					late = true
					s.overdue.Add(1)
				}
				s.log.Error("job pass past its deadline; it keeps its slot until it settles", "job", name, "elapsedMs", time.Since(started).Milliseconds())
			}
		}
	})
	defer watch.Wait()
	defer close(done)
	defer func() { // one broken pass must not end the worker
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return fn(s.work)
}

// Gauges counts the passes that hold a place, and those of them past the deadline.
func (s *Scheduler) Gauges() (active, overdue int64) { return s.active.Load(), s.overdue.Load() }

// Names lists the jobs.
func (s *Scheduler) Names() []string {
	out := make([]string, len(s.jobs))
	for i, j := range s.jobs {
		out[i] = j.Name
	}
	return out
}

// Stop starts no further pass, tells the running ones to finish the item in hand, and waits for them until ctx ends. It
// reports whether all of them ended. What one that did not end leaves behind is taken up when its claims or lease expire.
func (s *Scheduler) Stop(ctx context.Context) bool {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.cancel()
	s.loops.Wait()
	ended := make(chan struct{})
	go func() { s.passes.Wait(); close(ended) }()
	select {
	case <-ended:
		return true
	case <-ctx.Done():
		return false
	}
}

// nextDelay is the time to the job's next place on the clock. Each job has its own offset within its interval, from its
// name, so that jobs with matching intervals do not all start in one second; random (0 to 1) adds up to a tenth. A place
// that comes sooner than a tenth of the interval is passed over, because the first run has just been.
func nextDelay(name string, every time.Duration, now time.Time, random float64) time.Duration {
	ms, at := every.Milliseconds(), now.UnixMilli()
	delay := ms - ((at-offset(name, ms))%ms+ms)%ms
	if delay*10 < ms {
		delay += ms
	}
	return time.Duration(delay+int64(random*float64(ms)*0.1)) * time.Millisecond
}

func offset(name string, ms int64) int64 {
	unit := int64(1)
	if ms >= 60_000 {
		unit = 1000
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return int64(h.Sum32()) % max(1, ms/unit) * unit
}
