package jobs

import (
	"context"
	"errors"
	"sync"
	"time"
)

// WakeChannel is where a process without a worker says that mail is waiting.
const WakeChannel = "email_wake"

// wakeDelay gathers the wakes of one moment into one drain.
const wakeDelay = 250 * time.Millisecond

// Waker runs a drain soon after it is asked to, so that a sign-in link does not wait for the next minute. At most one
// drain runs, and a wake that comes during one leads to another. The scheduled pass finds whatever a wake missed.
type Waker struct {
	drain  func() error
	failed func(error)

	mu                sync.Mutex
	waiting, draining bool
	again             bool
	work              sync.WaitGroup
}

func NewWaker(drain func() error, failed func(error)) *Waker {
	return &Waker{drain: drain, failed: failed}
}

// Wake returns at once. It is safe in an after-commit hook.
func (w *Waker) Wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waiting {
		return
	}
	w.waiting = true
	w.work.Go(func() {
		time.Sleep(wakeDelay)
		w.mu.Lock()
		w.waiting = false
		if w.draining {
			w.again = true
			w.mu.Unlock()
			return
		}
		w.draining = true
		w.mu.Unlock()
		for {
			if err := w.drain(); err != nil && !errors.Is(err, context.Canceled) {
				w.failed(err)
			}
			w.mu.Lock()
			if !w.again {
				w.draining = false
				w.mu.Unlock()
				return
			}
			w.again = false
			w.mu.Unlock()
		}
	})
}

// Wait blocks until every wake so far is dealt with.
func (w *Waker) Wait() { w.work.Wait() }
