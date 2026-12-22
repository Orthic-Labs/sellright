package paytest

import (
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

const sezzleOn = `{"payments":{"stripe":true,"nmi":true,"sezzle":true},"paymentAccounts":{"nmi":"acct","sezzle":"szacct"}}`

func sezzleSeed(metadata string) seed { return seed{config: sezzleOn, metadata: metadata} }

const (
	capture = "/capture"
	release = "/release"
	getSz   = "sezzle GET"
)

// PaidBySezzle seeds an order that Sezzle paid, and Sezzle's side of it.
func (r *R) PaidBySezzle() string {
	r.Seed(sezzleSeed(""))
	id := r.Sezzle("k1")
	r.TakesMoney(id)
	r.SezzleVerify()
	r.State("Paid")
	return id
}

// firstSezzle is the number of the first Sezzle story. They have a range of their own, so that a story added elsewhere does
// not rename the rows of these.
const firstSezzle = 401

func sezzleStories() []Scenario {
	return slicesOf(sessionStories(), editedSezzle(false), editedSezzle(true), lateStories())
}

// lateStories come last: a story's number names its rows, so new ones go here.
func lateStories() []Scenario {
	return []Scenario{
		{Name: "sezzle/event answered only when it is stored", Case: "journal before the answer", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			r.SQL("BEGIN")
			r.SQL("LOCK TABLE gateway_event IN ACCESS EXCLUSIVE MODE")
			if got := r.SezzleEvent("e1", "order.captured", id); got.Status < 500 {
				r.fail("answered %d for an event that is not stored", got.Status)
			}
			r.SQL("ROLLBACK")
			r.Count("stored", 0, "gateway_event WHERE store_id = "+q(r.Store))
			r.SezzleEvent("e1", "order.captured", id)
			r.Count("stored", 1, "gateway_event WHERE store_id = "+q(r.Store))
			r.Job("events", 0)
			r.State("Paid")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/engine dies after the answer", Case: "journal before the answer", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			e := r.engine()
			r.SezzleEvent("e1", "order.captured", id)
			e.Kill()
			r.settleSessions()
			r.restart(e)
			r.Job("events", 0)
			r.State("Paid")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/release not visible yet", Case: "no capture after a release", Run: func(r *R) {
			// The order was not payable, so its authorisation was released; the answer was lost, Sezzle does not show the
			// release yet, and the order is payable again. The stored decision stands (#520): the release is asked for once
			// more under the same request id, and never a capture.
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Order("grand_total = grand_total + 100")
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Stale = true })
			r.Fake().Fail(release, DropAfter, 1)
			r.Job("recover", 0)
			r.Order("grand_total = grand_total - 100")
			r.Job("recover", later)
			r.AttemptIs("failed")
			r.Asked(r.Attempt("session")+":release", 2)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Stale = false })
			r.Job("recover", 4*later)
			r.State("PendingPayment")
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/total changed while Sezzle answers", Case: "authorise, decide, release", Run: func(r *R) {
			// What the recovery read before it asked was still payable. The decision under the order's locks sees the new total.
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Fake().Fail(getSz, "", 1)
			r.Fake().Fail(getSz, HoldAfter, 1)
			r.whileHeld(func() { r.Job("recover", 0) }, func() { r.Order("grand_total = grand_total + 100") })
			r.AttemptIs("failed")
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/one event is held while another worker wants it", Case: "two workers of different engines", Run: func(r *R) {
			// The second worker waits for the event and then finds it done: it does not ask Sezzle again.
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			r.SezzleEvent("e1", "order.captured", id)
			r.Fake().Fail(getSz, HoldAfter, 1)
			r.whileHeld(func() { r.JobOnAll("events", 0) }, func() { time.Sleep(1500 * time.Millisecond) })
			r.State("Paid")
			r.Asked(getSz, 1)
			r.Count("tries", 1, "gateway_event WHERE status = 'processed' AND attempts = 1 AND store_id = "+q(r.Store))
		}},
		{Name: "sezzle/release seen after its answer was lost", Case: "no capture after a release", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Order("grand_total = grand_total + 100")
			r.Job("recover-dry", 0)
			r.Count("decided by a dry run", 0, "payment_attempt WHERE context ? 'capture_decision' AND store_id = "+q(r.Store))
			r.Fake().Fail(release, DropAfter, 1)
			r.Job("recover", 0)
			r.AttemptIs("pending")
			r.Count("decided before it was asked", 1, "payment_attempt WHERE context->'capture_decision'->>'reason' = 'order_not_payable' AND store_id = "+q(r.Store))
			r.Order("grand_total = grand_total - 100")
			r.Job("recover-dry", later)
			r.Job("recover", later)
			r.AttemptIs("failed")
			r.Moved(0, 1, 0)
			r.Asked(release, 1)
			r.Asked(capture, 0)
			r.TakesMoney(r.Sezzle("k2")) // the shopper can pay again
			r.SezzleVerify()
			r.State("Paid")
		}},
		{Name: "sezzle/release decided by an older engine", Case: "no capture after a release", Run: func(r *R) {
			// Before #520 nothing was stored. Sezzle shows a release and the attempt has no decision: staff look at it, as before.
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Releases = []sezzleEvent{{"old", o.Amount}} })
			for i := range 5 {
				r.Job("recover", time.Duration(1<<i)*later)
			}
			r.Count("for staff", 1, "payment_attempt WHERE context->'recovery'->>'manual' = 'true' AND store_id = "+q(r.Store))
			r.Moved(0, 0, 0)
			r.Asked(release, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/expired, and the release never arrived", Case: "no capture after a release", Run: func(r *R) {
			r.Seed(sezzleSeed(hooks(`"capture":"throw"`))) // the policy is not asked about it
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Expiration = "2020-01-01T00:00:00Z" })
			r.Fake().Fail(release, DropBefore, 1)
			r.Job("recover", 0)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Expiration = "2090-01-01T00:00:00Z" })
			r.Job("recover", later)
			r.AttemptIs("failed")
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/capture decided, then the total changed", Case: "no release after a capture", Run: func(r *R) {
			// The capture may have happened: only its repeat can tell, so the stored decision stands.
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Stale = true })
			r.Fake().Fail(capture, DropAfter, 1)
			r.Job("recover", 0)
			r.Order("grand_total = grand_total + 100")
			r.Job("recover", later)
			r.AttemptIs("settled")
			r.Moved(1, 0, 0)
			r.Asked(release, 0)
		}},
		{Name: "sezzle/edit is gone before its balance is captured", Case: "balance after an edit", Run: func(r *R) {
			s := sezzleSeed("")
			s.columns = "shipping_method_code = 'std'"
			r.Seed(s)
			r.shipping()
			r.Priced(600)
			r.TakesMoney(r.Sezzle("placed"))
			r.SezzleVerify()
			r.edit("e", r.line(0), 3, unpaid)
			r.Approve(r.Sezzle("balance"))
			r.SQL(`UPDATE order_edit SET settlement = settlement || '{"phase":"cancelled"}' WHERE store_id = ` + q(r.Store))
			r.Job("recover", 0)
			r.AttemptIs("failed")
			r.quantity(r.line(0), 2)
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/another attempt pays the edit", Case: "balance after an edit", Run: func(r *R) {
			s := sezzleSeed("")
			s.columns = "shipping_method_code = 'std'"
			r.Seed(s)
			r.shipping()
			r.Priced(600)
			r.TakesMoney(r.Sezzle("placed"))
			r.SezzleVerify()
			r.edit("e", r.line(0), 3, unpaid)
			r.Approve(r.Sezzle("balance"))
			r.SQL(`UPDATE order_edit SET settlement = settlement || '{"paymentAttemptId":"00000000-0000-4000-8000-000000000001"}' WHERE store_id = ` + q(r.Store))
			r.Job("recover", 0)
			r.AttemptIs("failed")
			r.quantity(r.line(0), 2)
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/only a part of the decided release is shown", Case: "no capture after a release", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Order("grand_total = grand_total + 100")
			r.Fake().Fail(release, DropBefore, 1)
			r.Job("recover", 0)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Releases = []sezzleEvent{{"part", sezzleMoney{1000, "USD"}}} })
			r.Job("recover", later)
			r.AttemptIs("pending")
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Releases = append(o.Releases, sezzleEvent{"rest", sezzleMoney{5500, "USD"}}) })
			r.Job("recover", 4*later)
			r.AttemptIs("failed")
			r.Moved(0, 0, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/capture decided, then the authorisation expired", Case: "expired sessions", Run: func(r *R) {
			// The process died before Sezzle got the capture, and now it never can: the money is given back, not asked for again.
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Crash(capture, HoldBefore, func() { r.Job("recover", 0) })
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Expiration = "2020-01-01T00:00:00Z" })
			r.Job("recover", later)
			r.AttemptIs("failed")
			r.Moved(0, 1, 0)
			r.Asked(capture, 1)
			r.TakesMoney(r.Sezzle("k2")) // the shopper can pay again
			r.SezzleVerify()
			r.State("Paid")
		}},
		{Name: "sezzle/captured, not shown, then expired", Case: "expired sessions", Run: func(r *R) {
			// The capture happened and only its answer was lost. Sezzle does not show it yet and refuses the release; once it
			// shows the capture, that is what is recorded.
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Fake().Fail(capture, DropAfter, 1)
			r.Job("recover", 0)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Stale, o.Expiration = true, "2020-01-01T00:00:00Z" })
			r.Job("recover", later)
			r.AttemptIs("unknown")
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Stale = false })
			r.Job("recover", 4*later)
			r.State("Paid")
			r.AttemptIs("settled")
			r.Moved(1, 0, 0)
			r.Asked(capture, 1)
		}},
	}
}

// whileHeld runs a step, and something else while Sezzle holds the answer the step waits for.
func (r *R) whileHeld(step, meanwhile func()) {
	done := make(chan struct{})
	go func() { defer close(done); step() }()
	if !r.Fake().WaitHeld(30 * time.Second) {
		r.fail("nothing was held")
	}
	meanwhile()
	r.Fake().Release()
	<-done
}

func sessionStories() []Scenario {
	return []Scenario{
		{Name: "sezzle/paid in one go", Case: "duplicate and out-of-order events", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.StartSezzle("k1") // a double click gets the same page
			r.StartSezzle("k2") // another key does not get another one
			r.SezzleVerify()    // the shopper came back without paying
			r.TakesMoney(id)
			r.SezzleVerify()
			r.State("Paid")
			r.SezzleEvent("e2", "order.captured", id)
			r.SezzleEvent("e1", "order.authorized", id)
			r.SezzleEvent("e2", "order.captured", id)
			r.Job("events", 0)
			r.Job("events", 0)
			r.SezzleVerify()
			r.StartSezzle("k1")
			r.Job("recover", later)
			r.Count("payments", 1, "payment WHERE store_id = "+q(r.Store))
			r.Count("events", 2, "gateway_event WHERE status = 'processed' AND store_id = "+q(r.Store))
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/events before the shopper", Case: "duplicate and out-of-order events", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.SezzleEvent("e2", "order.captured", id) // before Sezzle shows the capture
			r.Job("events", 0)
			r.Approve(id)
			r.SezzleEvent("e1", "order.authorized", id)
			r.Job("events", 0)
			r.State("PendingPayment")
			r.TakesMoney(id)
			r.Job("events", 0)
			r.State("Paid")
			r.SezzleVerify()
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/shopper back before the capture", Case: "return verification", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Job("returns", 0) // nobody came back yet
			r.Approve(id)
			r.SezzleVerify()
			r.State("PendingPayment")
			r.Job("returns", 0)
			r.TakesMoney(id)
			r.Job("returns", 0)
			r.State("Paid")
			r.Job("returns", 0)
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/recovery captures", Case: "authorise, decide, capture", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Job("recover-dry", 0) // open
			r.Approve(id)
			r.SezzleEvent("e1", "order.authorized", id)
			r.Job("events", 0)
			r.Job("recover-dry", 0)
			r.Moved(0, 0, 0)
			r.Job("recover", 0)
			r.State("Paid")
			r.Job("recover", later)
			r.SezzleVerify()
			r.SezzleEvent("e2", "order.captured", id)
			r.Job("events", 0)
			r.Moved(1, 0, 0)
			r.Asked(capture, 1)
		}},
		{Name: "sezzle/capture answer lost", Case: "no second capture", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Fake().Fail(capture, DropAfter, 1)
			r.Job("recover", 0)
			r.State("PendingPayment")
			r.Job("recover", 0) // too soon to try again
			r.Job("recover", later)
			r.State("Paid")
			r.Moved(1, 0, 0)
			r.Asked(capture, 1)
		}},
		{Name: "sezzle/capture unanswered", Case: "no second capture", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Fake().Fail(capture, StallAfter, 1)
			r.Job("recover", 0)
			r.Job("recover", later)
			r.State("Paid")
			r.Moved(1, 0, 0)
			r.Asked(capture, 1)
		}},
		{Name: "sezzle/capture never arrived", Case: "no second capture", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Fake().Fail(capture, DropBefore, 1)
			r.Job("recover", 0)
			r.Moved(0, 0, 0)
			r.Fake().Fail(capture, Status500, 1)
			r.Job("recover", later)
			r.Job("recover", 2*later)
			r.State("Paid")
			r.Moved(1, 0, 0)
			r.Asked(r.Attempt("session")+":capture", 3)
		}},
		{Name: "sezzle/capture not visible yet", Case: "no second capture", Run: func(r *R) {
			// The capture happened, its answer was lost, and Sezzle still shows the order as it was: the request id is what
			// keeps the second request from taking the money again.
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Fake().Fail(capture, DropAfter, 1)
			r.Job("recover", 0)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Captures = nil })
			r.Job("recover", later)
			r.State("Paid")
			r.Moved(1, 0, 0)
			r.Asked(r.Attempt("session")+":capture", 2)
		}},
		{Name: "sezzle/crash while capturing", Case: "no second capture", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Crash(capture, HoldAfter, func() { r.Job("recover", 0) })
			r.State("PendingPayment")
			r.Job("recover", 0)
			r.State("Paid")
			r.Moved(1, 0, 0)
			r.Asked(capture, 1)
		}},
		{Name: "sezzle/crash before capturing", Case: "no second capture", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Crash(capture, HoldBefore, func() { r.Job("recover", 0) })
			r.Order("metadata = '" + hooks(`"capture":"cancel"`) + "'") // the decision was made: the policy is not asked again
			r.Job("recover", 0)
			r.State("Paid")
			r.Moved(1, 0, 0)
		}},
		{Name: "sezzle/database lost while recording a capture", Case: "no second capture", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.CutDatabase("recover", capture, r.lockOrder, r.unlockOrder, func() { r.Job("recover", 0) })
			r.State("PendingPayment")
			r.chance = true // the note about the failed try has the driver's words for a lost connection
			r.Job("recover", later)
			r.State("Paid")
			r.Moved(1, 0, 0)
			r.Asked(capture, 1)
		}},
		{Name: "sezzle/policy says no", Case: "authorise, decide, release", Run: func(r *R) {
			r.Seed(sezzleSeed(hooks(`"capture":"cancel"`)))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Job("recover", 0)
			r.AttemptIs("failed")
			r.State("PendingPayment")
			r.Order("metadata = '" + hooks(`"capture":"capture"`) + "'")
			r.Job("recover", later)
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
			r.TakesMoney(r.Sezzle("k2")) // the shopper can pay again
			r.SezzleVerify()
			r.State("Paid")
		}},
		{Name: "sezzle/policy says no and the answer is lost", Case: "no capture after a release", Run: func(r *R) {
			r.Seed(sezzleSeed(hooks(`"capture":"cancel"`)))
			r.Approve(r.Sezzle("k1"))
			r.Fake().Fail(release, DropAfter, 1)
			r.Job("recover", 0)
			r.Order("metadata = '" + hooks(`"capture":"capture"`) + "'")
			r.Job("recover", later)
			r.AttemptIs("failed") // Sezzle shows the release that was decided
			r.Job("recover", 2*later)
			r.State("PendingPayment")
			r.Moved(0, 1, 0)
			r.Asked(release, 1)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/policy says no and the release never arrived", Case: "no capture after a release", Run: func(r *R) {
			r.Seed(sezzleSeed(hooks(`"capture":"cancel"`)))
			r.Approve(r.Sezzle("k1"))
			r.Fake().Fail(release, DropBefore, 1)
			r.Job("recover", 0)
			r.Order("metadata = '" + hooks(`"capture":"capture"`) + "'") // the decision stands
			r.Job("recover", later)
			r.AttemptIs("failed")
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/crash while releasing", Case: "no capture after a release", Run: func(r *R) {
			r.Seed(sezzleSeed(hooks(`"capture":"cancel"`)))
			r.Approve(r.Sezzle("k1"))
			r.Crash(release, HoldAfter, func() { r.Job("recover", 0) })
			r.Job("recover", 0)
			r.AttemptIs("failed")
			r.Job("recover", later)
			r.Moved(0, 1, 0)
			r.Asked(release, 1)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/policy is broken", Case: "authorise, decide, wait", Run: func(r *R) {
			r.Seed(sezzleSeed(hooks(`"capture":"throw"`)))
			r.Approve(r.Sezzle("k1"))
			r.Job("recover", 0)
			r.Order("metadata = '" + hooks(`"capture":"sql"`) + "'")
			r.Job("recover", later)
			r.Moved(0, 0, 0)
			r.Asked(capture, 0)
			r.Asked(release, 0)
			r.Order("metadata = '" + hooks(`"capture":"capture"`) + "'")
			r.Job("recover", 2*later)
			r.State("Paid")
			r.Moved(1, 0, 0)
		}},
		{Name: "sezzle/order was cancelled", Case: "authorise, decide, release", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Order("state = 'Cancelled'")
			r.Job("recover-dry", 0)
			r.Job("recover", 0)
			r.State("Cancelled")
			r.AttemptIs("failed")
			r.SezzleEvent("e1", "order.authorized", id) // long after
			r.Job("events", 0)
			r.Job("recover", later)
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/paid after the order was cancelled", Case: "authorise, decide, release", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Order("state = 'Cancelled'")
			r.TakesMoney(id)
			r.SezzleEvent("e1", "order.captured", id)
			r.Job("events", 0)
			r.Job("recover", later)
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/total changed meanwhile", Case: "authorise, decide, release", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Order("grand_total = grand_total + 100")
			r.Job("recover", 0)
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/authorisation expired", Case: "expired sessions", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.SezzleVerify()
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Expiration = "2020-01-01T00:00:00Z" })
			r.SezzleVerify()
			r.AttemptIs("unknown")
			r.Job("recover", 0)
			r.AttemptIs("failed")
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
		}},
		{Name: "sezzle/session expired", Case: "expired sessions", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Job("recover", 0)
			r.AttemptIs("pending")
			r.Job("recover", later)
			r.AttemptIs("failed")
			r.Moved(0, 0, 0)
			r.Asked(release, 0)
			r.TakesMoney(id) // the shopper finishes after all
			r.SezzleEvent("e1", "order.captured", id)
			r.Job("events", 0)
			r.State("Paid")
		}},
		{Name: "sezzle/checkout was refused", Case: "expired sessions", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Status = "denied" })
			r.SezzleEvent("e1", "order.captured", id) // not what the order says
			r.Job("events", 0)
			r.AttemptIs("failed")
			id = r.Sezzle("k2")
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Status = "deleted" })
			r.Job("recover", 0)
			r.AttemptIs("failed")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/session answer lost", Case: "lost answer", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Fake().Fail("/session", DropAfter, 1)
			r.StartSezzle("k1")
			r.StartSezzle("k1")
			r.StartSezzle("k2")
			r.SezzleVerify()
			r.Job("recover", 0)
			id := r.Fake().Sezzle(0)
			r.TakesMoney(id)
			r.SezzleEvent("e1", "order.captured", id) // names the order; its reference names the attempt
			r.Job("events", 0)
			r.State("Paid")
			r.SezzleEvent("e2", "order.authorized", id)
			r.Job("events", 0)
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/session never opened", Case: "lost answer", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			for _, f := range []Fault{DropBefore, Status500, Garbage, EmptyObject} {
				r.Fake().Fail("/session", f, 1)
				r.StartSezzle("k-" + string(f))
				r.Job("recover", later)
				r.SQL("UPDATE payment_attempt SET status = 'failed' WHERE store_id = " + q(r.Store))
			}
			r.Fake().Fail("/authentication", Status500, 1)
			r.StartSezzle("k5")
			r.Job("recover", later)
			r.Job("recover", 2*later)
			r.Job("recover", 4*later) // now a person has to look
			r.Job("recover", 8*later)
			r.Fake().AddSezzle(SezzleOrder{ID: "sz-found", Reference: r.Attempt("session"), Amount: sezzleMoney{6500, "USD"}, Approved: true, Expiration: "2090-01-01T00:00:00Z", Captures: []sezzleEvent{{"c", sezzleMoney{6500, "USD"}}}})
			r.Admin("bind", "POST", "/payment-reconciliation/"+r.Attempt("session")+"/verify", `{"providerRef":"sz-found"}`)
			r.State("Paid")
			r.Admin("bind another", "POST", "/payment-reconciliation/"+r.Attempt("session")+"/verify", `{"providerRef":"sz-other"}`)
		}},
		{Name: "sezzle/process dies while opening", Case: "lost answer", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Crash("/session", HoldAfter, func() { r.StartSezzle("k1") })
			r.StartSezzle("k1")
			r.StartSezzle("k2")
			id := r.Fake().Sezzle(0)
			r.Approve(id)
			r.SezzleEvent("e1", "order.authorized", id)
			r.Job("events", 0)
			r.Job("recover", 0)
			r.State("Paid")
			r.Moved(1, 0, 0)
		}},
		{Name: "sezzle/shopper hangs up", Case: "lost answer", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.HangUp("sezzle", "/session", "/v1/shop/orders/"+r.Code+"/gateway-payment", `{"method":"sezzle"}`, Header{"Idempotency-Key": "k1"},
				`SELECT (status = 'pending')::text FROM payment_attempt WHERE store_id = `+q(r.Store))
			r.StartSezzle("k1")
			r.TakesMoney(r.Fake().Sezzle(0))
			r.SezzleVerify()
			r.State("Paid")
		}},
		{Name: "sezzle/not the order it should be", Case: "identity", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Amount.Cents = 6400 })
			r.TakesMoney(id)
			r.SezzleVerify()
			r.Job("recover", 0)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Amount.Cents, o.Reference = 6500, "somebody else" })
			r.SezzleVerify()
			r.Job("recover", later)
			r.Fake().Fail(getSz, Garbage, 1)
			r.SezzleVerify()
			r.Fake().Fail(getSz, EmptyObject, 1)
			r.SezzleVerify()
			r.State("PendingPayment")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/two orders under one reference", Case: "identity", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			first := r.Sezzle("k1")
			r.Fake().AddSezzle(SezzleOrder{ID: "sz-twin", Reference: r.Attempt("session"), Amount: sezzleMoney{6500, "USD"}, Approved: true, Expiration: "2090-01-01T00:00:00Z"})
			r.SezzleEvent("e1", "order.captured", "sz-twin")
			r.SezzleEvent("e2", "order.captured", "sz-nobody")
			r.Fake().AddSezzle(SezzleOrder{ID: "sz-stranger", Reference: "OLD-1", Amount: sezzleMoney{6500, "USD"}})
			r.SezzleEvent("e3", "order.captured", "sz-stranger")
			r.Job("events", 0)
			r.State("PendingPayment")
			r.TakesMoney(first)
			r.SezzleVerify()
			r.State("Paid")
			// The last of thirty tries. Playing them all takes long enough on a busy machine to change the times compared.
			r.SQL("UPDATE gateway_event SET attempts = 28 WHERE status = 'pending' AND store_id = " + q(r.Store))
			r.Job("events", 0)
			r.Job("events", 0)
			r.Job("events", 0)
			r.Count("events for staff", 3, "gateway_event WHERE status = 'manual' AND store_id = "+q(r.Store))
		}},
		{Name: "sezzle/partial capture", Case: "partial capture and refund", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Fake().WithSezzle(id, func(o *SezzleOrder) {
				o.Approved, o.Captures = true, []sezzleEvent{{"c1", sezzleMoney{2000, "USD"}}}
			})
			r.SezzleVerify()
			r.AttemptIs("unknown")
			r.Job("recover", 0) // the rest is not taken by itself
			r.SezzleEvent("e1", "order.captured", id)
			r.Job("events", 0)
			r.Asked(capture, 0)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Captures = append(o.Captures, sezzleEvent{"c2", sezzleMoney{4500, "USD"}}) })
			r.Job("events", 0)
			r.State("Paid")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/refunds by staff", Case: "partial capture and refund", Run: func(r *R) {
			id := r.PaidBySezzle()
			r.Refund("r1", r.lines(1, ""))
			r.Refund("r1", r.lines(1, ""))
			r.State("PartiallyRefunded")
			r.Moved(0, 0, 1)
			r.SezzleEvent("e1", "order.refunded", id)
			r.Job("events", 0)
			r.Count("refunds", 1, "refund WHERE store_id = "+q(r.Store))
			r.Refund("r2", "")
			r.State("Refunded")
			r.SezzleEvent("e2", "order.refunded", id)
			r.Job("events", 0)
			r.SezzleEvent("e3", "order.captured", id) // an old event does not make it paid again
			r.Job("events", 0)
			r.State("Refunded")
			r.Moved(0, 0, 2)
		}},
		{Name: "sezzle/refund answer lost", Case: "partial capture and refund", Run: func(r *R) {
			r.PaidBySezzle()
			r.Fake().Fail("/refund", DropAfter, 1)
			r.Refund("r1", r.lines(1, ""))
			r.State("Paid")
			r.Refund("r1", r.lines(1, ""))
			r.AdminVerify("refund")
			r.State("PartiallyRefunded")
			r.AdminVerify("refund")
			r.Moved(0, 0, 1)
		}},
		{Name: "sezzle/refund answer lost, Sezzle tells", Case: "partial capture and refund", Run: func(r *R) {
			id := r.PaidBySezzle()
			r.Fake().Fail("/refund", DropAfter, 1)
			r.Refund("r1", r.lines(1, ""))
			r.SezzleEvent("e1", "order.refunded", id)
			r.Job("events", 0)
			r.State("PartiallyRefunded")
			r.AdminVerify("refund")
			r.Moved(0, 0, 1)
		}},
		{Name: "sezzle/refund never made", Case: "partial capture and refund", Run: func(r *R) {
			id := r.PaidBySezzle()
			r.Fake().Fail("/refund", DropBefore, 1)
			r.Refund("r1", r.lines(1, ""))
			r.AdminVerify("refund")
			r.Fake().Fail(getSz, Status500, 1)
			r.AdminVerify("refund")
			r.Dashboard(id, "d1", 2500)
			r.Dashboard(id, "d2", 2500)
			r.AdminVerify("refund") // either could be the one
			r.State("Paid")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/refund at the dashboard", Case: "partial capture and refund", Run: func(r *R) {
			id := r.PaidBySezzle()
			r.Dashboard(id, "d1", 1000)
			r.SezzleEvent("e1", "order.refunded", id)
			r.Job("events", 0)
			r.State("PartiallyRefunded")
			r.SezzleEvent("e2", "order.refunded", id)
			r.Job("events", 0)
			r.Dashboard(id, "d2", 5500)
			r.Dashboard(id, "", 5)
			r.SezzleEvent("e3", "order.refunded", id)
			r.Job("events", 0)
			r.State("Refunded")
			r.Job("events", 0)
			r.Count("refunds", 2, "refund WHERE store_id = "+q(r.Store))
			r.Count("reversals", 1, "settlement_operation WHERE operation_kind = 'order_refunded' AND store_id = "+q(r.Store))
		}},
		{Name: "sezzle/two reservations, one refund", Case: "partial capture and refund", Run: func(r *R) {
			id := r.PaidBySezzle()
			r.Fake().Fail("/refund", DropBefore, 1)
			r.Refund("r1", r.lines(1, ""))
			r.SQL(fmt.Sprintf(`WITH a AS (INSERT INTO payment_attempt (id, store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status) VALUES (%s, %s, %s, 'refund', 'sezzle', 'szacct', 'test', 2500, 'USD', 'x', 'x', 'unknown'))
				INSERT INTO refund (store_id, payment_id, order_id, amount, state, attempt_id) SELECT store_id, id, order_id, 2500, 'Pending', %s FROM payment WHERE store_id = %s`, q(ID(60, r.N)), q(r.Store), q(ID(6, r.N)), q(ID(60, r.N)), q(r.Store)))
			r.Dashboard(id, "d1", 2500)
			r.Dashboard(id, "d2", 700)
			r.SezzleEvent("e1", "order.refunded", id)
			r.Job("events", 0)
			r.State("PartiallyRefunded") // the clear one counts
			r.Job("events", 0)
		}},
		{Name: "sezzle/refund before the payment is known", Case: "duplicate and out-of-order events", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			r.Dashboard(id, "d1", 1000)
			r.SezzleEvent("e2", "order.refunded", id)
			r.Job("events", 0)
			r.SezzleEvent("e1", "order.captured", id)
			r.Job("events", 0)
			r.SezzleVerify()
			r.AttemptIs("unknown")
			r.Job("recover", 0)
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/disputes", Case: "disputes with stage and due date", Run: func(r *R) {
			id := r.PaidBySezzle()
			dispute := func(event, kind, more string) {
				r.SezzleBody("dispute "+event, "szacct", sezzleKey, `{"uuid":"`+event+`","event":"dispute.`+kind+`","data_type":"dispute","data":{`+more+`}}`)
			}
			full := `"dispute_id":"d-1","order_uuid":"` + id + `","order_reference_id":"ref","dispute_type":"item_not_received","dispute_status":"needs_response","dispute_amount_in_cents":6500,"dispute_currency":"USD","dispute_due_date":"2026-02-01"`
			dispute("e1", "merchant_input_requested", full)
			dispute("e1", "merchant_input_requested", full)
			dispute("e2", "closed", strings.Replace(full, "needs_response", "lost", 1)) // the same dispute, a later stage
			dispute("e3", "opened", `"dispute_id":42,"order_uuid":"sz-nobody","due_date":"2026-03-01"`)
			dispute("e4", "opened", `"uuid":"not an order"`)
			dispute("e5", "opened", `"dispute_id":"d-1","order_uuid":""`)
			r.SezzleBody("dispute without a name", "szacct", sezzleKey, `{"event":"","uuid":"e6","data":{"order_uuid":"`+id+`"}}`)
			r.SezzleBody("dispute without data", "szacct", sezzleKey, `{"event":"dispute.opened","data":"x"}`)
			r.Admin("disputes", "GET", "/disputes", "")
			r.Job("events", 0)
			r.State("Paid")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/dispute shown on the order", Case: "disputes with stage and due date", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			r.Fake().WithSezzle(id, func(o *SezzleOrder) { o.Dispute = []byte(`{"id":7,"status":"open"}`) })
			r.SezzleVerify()
			r.AttemptIs("unknown")
			r.Job("recover", 0)
			r.State("PendingPayment")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/signatures", Case: "signature rules", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			path := "/v1/webhooks/sezzle/" + r.Store + "/szacct"
			body := `{"uuid":"e1","event":"order.captured","data":{"uuid":"sz-x"}}`
			good := hexMAC(sezzleKey, body)
			for i, h := range []string{"-", "", "x", strings.ToUpper(good), good[:62], good + "00", "sha256=" + good, hexMAC("other", body), hexMAC(sezzleKey, body+" "), good} {
				r.Do(fmt.Sprintf("signature %d", i), "POST", path, body, Header{"Sezzle-Signature": h, "X-Store-Slug": "-"})
			}
			r.Count("stored", 1, "gateway_event WHERE store_id = "+q(r.Store))
			r.SezzleBody("unknown account", "nobody", sezzleKey, body)
			r.SezzleBody("no database account", "db", sezzleKey, body)
			r.Do("no store", "POST", "/v1/webhooks/sezzle/nope/szacct", body, Header{"Sezzle-Signature": good})
			r.Do("another store", "POST", "/v1/webhooks/sezzle/"+ID(1, r.N+1)+"/szacct", `{"uuid":"e1","event":"x"}`, Header{"Sezzle-Signature": good})
			for i, b := range []string{"", "nope", "null", "[]", `"x"`, "{}", `{"uuid":" ","event":5}`, `{"uuid":"e1"}`, `{"event":"custom"}`, `{"event":"custom"}`, `{"event":"custom","data":[]}`, "{\"event\":\"\xff\"}", `{"uuid":"e9","event":"order.captured","data":{"uuid":"` + strings.Repeat("é", 300) + `"}}`} {
				r.SezzleBody(fmt.Sprintf("body %d", i), "szacct", sezzleKey, b)
			}
			big := strings.Repeat("x", 300<<10)
			r.Do("too large", "POST", path, big, Header{"Sezzle-Signature": hexMAC(sezzleKey, big)})
			r.Job("events", 0)
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/account in the database", Case: "signature rules", Run: func(r *R) {
			r.Seed(seed{config: `{"payments":{"sezzle":{"enabled":true,"mode":"live"}}}`})
			r.StartSezzle("k0") // no keys yet
			for _, s := range [][3]string{{"sandbox", sezzleKey, "sz-public"}, {"production", sezzleLiveKey, "sz-public-live"}} {
				r.storeSecret("sezzle", s[0], "privateKey", s[1])
				r.storeSecret("sezzle", s[0], "publicKey", s[2])
			}
			body := func(id string) string { return `{"uuid":"` + id + `","event":"order.captured","data":{"uuid":"sz-x"}}` }
			r.SezzleBody("live", "db", sezzleLiveKey, body("e1"))
			r.SezzleBody("test", "db", sezzleKey, body("e1")) // the same id in the other mode is another event
			r.SezzleBody("neither", "db", "wrong", body("e2"))
			r.Count("modes", 2, "(SELECT DISTINCT mode FROM gateway_event WHERE store_id = "+q(r.Store)+") m")
			r.StartSezzle("k1") // the fake has no live page: its address is refused
		}},
		{Name: "sezzle/keys unreadable", Case: "outage 503 (#489)", Run: func(r *R) {
			r.Mask(`"error:[^"]*(?:cannot be decrypted|unable to authenticate data)"`, `"error:<unreadable key>"`)
			r.Seed(seed{config: `{"payments":{"sezzle":{"enabled":true,"mode":"test"}}}`})
			for _, m := range []string{"sandbox", "production"} {
				r.storeSecret("sezzle", m, "publicKey", "sz-public")
			}
			r.storeSecret("sezzle", "sandbox", "privateKey", sezzleKey)
			r.storeSecret("sezzle", "production", "privateKey", sezzleLiveKey)
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			body := `{"uuid":"e1","event":"order.captured","data":{"uuid":"` + id + `"}}`
			broken := func(modes string, how string) {
				r.SQL("UPDATE store_secret SET ciphertext = " + how + " WHERE field = 'privateKey' AND mode IN (" + modes + ") AND store_id = " + q(r.Store))
			}
			broken("'sandbox','production'", "'AAAA' || ciphertext")
			r.SezzleBody("both unreadable", "db", sezzleKey, body)
			broken("'production'", "substr(ciphertext, 5)")
			r.SezzleBody("the signer's is unreadable", "db", sezzleKey, body)
			r.SezzleEvent("e0", "order.captured", id) // through another account
			r.Job("events", 0)
			r.SezzleVerify()
			r.Job("recover", 0)
			r.AttemptIs("pending")
			broken("'sandbox'", "substr(ciphertext, 5)")
			broken("'production'", "'AAAA' || ciphertext")
			r.SezzleBody("the other one is unreadable", "db", sezzleKey, body)
			r.Job("events", 0)
			r.State("Paid")
		}},
		{Name: "sezzle/provider is down", Case: "outage 503 (#489)", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			r.SezzleEvent("e1", "order.captured", id)
			r.Fake().Fail("/authentication", Status500, 2)
			r.Job("events", 0)
			r.SezzleVerify()
			r.Fake().Fail(getSz, DropBefore, 1)
			r.Job("recover", 0)
			r.State("PendingPayment")
			r.Job("events", 0)
			r.State("Paid")
			r.Moved(0, 0, 0)
		}},
		{Name: "sezzle/other events", Case: "duplicate and out-of-order events", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.SezzleEvent("e1", "order.released", id)
			r.SezzleEvent("e2", "checkout.completed", "sz-nobody")
			r.SQL("INSERT INTO gateway_event (store_id, method, account_id, mode, event_id, event_type, provider_ref) VALUES (" + q(r.Store) + ",'nmi','acct','test','n1','order.captured','x')")
			r.Job("events", 0)
			r.SQL("UPDATE gateway_event SET attempts = 29 WHERE store_id = " + q(r.Store))
			r.Job("events", 0)
			r.Job("events", 0)
			event := r.Value("SELECT id::text FROM gateway_event WHERE event_id = 'n1' AND store_id = " + q(r.Store))
			r.Admin("retry", "POST", "/payment-reconciliation/events/"+event+"/retry", "")
			r.Job("events", 0)
		}},
		{Name: "sezzle/switched off", Case: "input", Run: refusedStart(`{"payments":{"sezzle":false},"paymentAccounts":{"sezzle":"szacct"}}`)},
		{Name: "sezzle/account unknown", Case: "input", Run: refusedStart(`{"payments":{"sezzle":true},"paymentAccounts":{"sezzle":"nobody"}}`)},
		{Name: "sezzle/shop address unsafe", Case: "input", Run: refusedStart(`{"payments":{"sezzle":true},"paymentAccounts":{"sezzle":"szacct"},"storefrontUrl":"http://shop.example.com"}`)},
		{Name: "sezzle/shop address missing", Case: "input", Run: refusedStart(`{"payments":{"sezzle":true},"paymentAccounts":{"sezzle":"szacct"},"storefrontUrl":null}`)},
		{Name: "sezzle/starts that are refused", Case: "input", Run: func(r *R) {
			r.Seed(sezzleSeed("{}"))
			r.StartSezzle("k4")
			r.Order(`metadata = '{"contact":{"email":"buyer@example.com"}}', subtotal = 1`)
			r.StartSezzle("k5")
			r.Order("subtotal = 6000, currency = 'EUR'")
			r.StartSezzle("k6")
			r.Order("currency = 'USD'")
			r.shop("nobody's", "/gateway-payment", `{"method":"sezzle"}`, Header{"Idempotency-Key": "k7", "X-Receipt-Token": "wrong"})
			r.Order("metadata = '" + hooks(`"attempt":"veto"`) + "'")
			r.StartSezzle("k8")
			r.Order(`metadata = '{"contact":{"email":"buyer@example.com"}}'`)
			r.Charge("shared")
			r.StartSezzle("shared")
			r.Count("sessions", 0, "payment_attempt WHERE method = 'sezzle' AND store_id = "+q(r.Store))
			r.Asked("/session", 0)
		}},
		{Name: "sezzle/what the page shows", Case: "session", Run: func(r *R) {
			s := sezzleSeed("")
			s.customer = true
			r.Seed(s)
			r.SQL("UPDATE customer SET first_name = 'Ann', last_name = NULL WHERE store_id = " + q(r.Store))
			// Two units ordered, one taken off by an edit; a charge and a credit from edits; a discount; tax on top.
			r.SQL("UPDATE order_line SET quantity = 3, cancelled_qty = 1, edit_removed_qty = 1 WHERE id = " + q(r.line(0)))
			r.SQL("UPDATE order_line SET cancelled_qty = 1, edit_removed_qty = 1 WHERE id = " + q(r.line(1)))
			for i, a := range []int{300, -450} {
				r.SQL(fmt.Sprintf("INSERT INTO order_adjustment (id, store_id, order_id, label, amount) VALUES (%s, %s, %s, 'Change %d', %d)", q(ID(61+i, r.N)), q(r.Store), q(ID(6, r.N)), i, a))
			}
			r.Order("subtotal = 5000, discount_total = 200, tax_total = 400, grand_total = 5550, metadata = '{}', billing_address = '{\"fullName\":\"B\",\"streetLine1\":\"2 Way\"}'")
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			r.SezzleVerify()
			r.State("Paid")
		}},
		{Name: "sezzle/balance after an edit", Case: "session", Run: func(r *R) {
			r.PaidBySezzle()
			r.StartSezzle("k1") // nothing is owed: the old answer
			r.Order("subtotal = 7000, grand_total = 7500")
			r.SQL("UPDATE order_line SET quantity = 2 WHERE id = " + q(r.line(1)))
			r.StartSezzle("k1") // still the old answer
			id := r.Sezzle("k2")
			r.Approve(id)
			r.Job("recover", 0)
			r.Moved(1, 0, 0)
			r.State("Paid")
			r.Count("payments", 2, "payment WHERE state = 'Settled' AND store_id = "+q(r.Store))
			r.StartSezzle("k2")
		}},
		{Name: "sezzle/imported order", Case: "imported history", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			key := "old-shop"
			order, payment := money.MigrationID(r.Store, key, "order", "17"), money.MigrationID(r.Store, key, "payment", "9")
			r.SQL(`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, shipping_total, grand_total, receipt_token, metadata) VALUES (` + q(order) + "," + q(r.Store) + `,'OLD-17','PartiallyRefunded','USD',900,0,900,'t','{"vendure":{"sourceKey":"old-shop","id":17}}')`)
			r.SQL("INSERT INTO payment (id, store_id, order_id, amount, currency, method, provider_ref, state, gateway_account, gateway_mode, metadata) VALUES (" + q(payment) + "," + q(r.Store) + "," + q(order) +
				`,900,'USD','sezzle','sz-old','Settled','szacct','test','{"vendure":{"vendureMethod":"Sezzle-Payment","sourceKey":"old-shop","sourcePaymentId":"9","txnMode":"test"}}')`)
			r.SezzleEvent("e1", "order.captured", "sz-old") // Sezzle does not know it
			r.Job("events", 0)
			r.Fake().AddSezzle(SezzleOrder{ID: "sz-old", Reference: "OLD-17", Amount: sezzleMoney{900, "USD"}, Approved: true, Refunds: []sezzleEvent{{"r", sezzleMoney{900, "USD"}}}})
			r.Job("events", 0)
			for i, bad := range []string{`{"sourceKey":"other"}`, `{"sourcePaymentId":10}`, `{"vendureMethod":"nmi-payment"}`, `{"modeQuarantined":true}`, `{"txnMode":"live"}`, `{"sourcePaymentId":9,"txnMode":null}`} {
				r.SQL(`UPDATE payment SET metadata = jsonb_set('{"vendure":{"vendureMethod":"sezzle","sourceKey":"old-shop","sourcePaymentId":"9"}}', '{vendure}', '{"vendureMethod":"sezzle","sourceKey":"old-shop","sourcePaymentId":"9"}'::jsonb || ` + q(bad) + "::jsonb) WHERE id = " + q(payment))
				r.SezzleEvent(fmt.Sprintf("m%d", i), "order.authorized", "sz-old")
				r.Job("events", 0)
			}
			r.Count("not paid again", 1, `"order" WHERE state = 'PartiallyRefunded' AND id = `+q(order))
		}},
		{Name: "sezzle/money of an import is unchecked", Case: "imported history", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.Order(`metadata = '{"contact":{"email":"buyer@example.com"},"vendure":{"id":"9","financialReconciliationV1":{}}}'`)
			r.Job("recover", 0)
			r.StartSezzle("k2")
			r.Moved(0, 0, 0)
			r.Asked(capture, 0)
			r.Asked(release, 0)
		}},
		{Name: "sezzle/two workers on one event", Case: "two workers of different engines", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.TakesMoney(id)
			r.SezzleEvent("e1", "order.captured", id)
			r.JobOnAll("events", 0)
			r.State("Paid")
			r.Dashboard(id, "d1", 6500)
			r.SezzleEvent("e2", "order.refunded", id)
			r.JobOnAll("events", 0)
			r.State("Refunded")
			r.chance = true
			r.Count("payments", 1, "payment WHERE store_id = "+q(r.Store))
			r.Count("refunds", 1, "refund WHERE store_id = "+q(r.Store))
			r.Count("tries", 2, "gateway_event WHERE status = 'processed' AND attempts = 1 AND store_id = "+q(r.Store))
			r.Count("reversals", 1, "settlement_operation WHERE operation_kind = 'order_refunded' AND store_id = "+q(r.Store))
			r.Count("refund mails", 1, "email_outbox WHERE kind LIKE '%refund%' AND store_id = "+q(r.Store))
		}},
		{Name: "sezzle/two workers capture", Case: "two workers of different engines", Run: func(r *R) {
			r.Seed(sezzleSeed(""))
			r.Approve(r.Sezzle("k1"))
			r.JobOnAll("recover", 0)
			r.quietJob("recover", later)
			r.State("Paid")
			r.chance = true
			r.Moved(1, 0, 0)
			r.Count("payments", 1, "payment WHERE store_id = "+q(r.Store))
		}},
		{Name: "sezzle/two workers release", Case: "two workers of different engines", Run: func(r *R) {
			r.Seed(sezzleSeed(hooks(`"capture":"cancel"`)))
			r.Approve(r.Sezzle("k1"))
			r.JobOnAll("recover", 0)
			r.quietJob("recover", later)
			r.chance = true
			r.Moved(0, 1, 0)
			r.Asked(capture, 0)
			r.State("PendingPayment")
		}},
		{Name: "sezzle/paid while the recovery waits", Case: "no release after a capture", Run: func(r *R) {
			// The recovery read an order that is held and not captured. Before it gets the payment lock Sezzle takes the money
			// and a webhook records it: the order is owed nothing now, and that must not read as "give the money back".
			r.Seed(sezzleSeed(""))
			id := r.Sezzle("k1")
			r.Approve(id)
			r.Fake().Fail(getSz, "", 1)
			r.Fake().Fail(getSz, HoldAfter, 1)
			done := make(chan struct{})
			go func() { defer close(done); r.Job("recover", 0) }()
			if !r.Fake().WaitHeld(30 * time.Second) {
				r.fail("nothing was held")
			}
			r.TakesMoney(id)
			r.quietVerify()
			r.Fake().Release()
			<-done
			r.State("Paid")
			r.Moved(0, 0, 0)
			r.Asked(release, 0)
			r.Count("false reports", 0, "audit_log WHERE action LIKE 'sezzle_%' AND store_id = "+q(r.Store))
		}},
	}
}

// editedSezzle are the edits of an order that Sezzle paid, or whose raised total Sezzle pays. With store credit in the order
// the edit is only prepared until the money has moved.
func editedSezzle(credit bool) []Scenario {
	paid := func(r *R) string {
		s := sezzleSeed("")
		s.columns = "shipping_method_code = 'std'"
		r.Seed(s)
		r.shipping()
		cents := int64(0)
		if credit {
			cents = 600
		}
		r.Priced(cents)
		id := r.Sezzle("placed")
		r.TakesMoney(id)
		r.SezzleVerify()
		r.State("Paid")
		return id
	}
	return []Scenario{
		{Name: "sezzle/edit paid with Sezzle, " + timing(credit), Case: "balance after an edit", Run: func(r *R) {
			paid(r)
			r.edit("e", r.line(0), 3, unpaid)
			id := r.Sezzle("balance")
			r.StartSezzle("balance")
			r.Approve(id)
			r.Job("recover", 0)
			r.AttemptIs("settled") // while an edit is only prepared, what is due is its tender, not the order's old total (#520)
			r.quantity(r.line(0), 3)
			r.SezzleEvent("e1", "order.captured", id)
			r.Job("events", 0)
			r.quantity(r.line(0), 3)
			r.State("Paid")
			r.StartSezzle("balance")
			r.Moved(1, 0, 0)
		}},
		{Name: "sezzle/edit gives Sezzle money back, " + timing(credit), Case: "partial capture and refund", Run: func(r *R) {
			id := paid(r)
			r.Fake().Fail("/refund", DropAfter, 1)
			r.edit("e", r.line(0), 1, back)
			r.SezzleEvent("e1", "order.refunded", id)
			r.Job("events", 0)
			r.quantity(r.line(0), 1)
			r.commit("commit again")
			r.Moved(0, 0, 1)
		}},
	}
}

func refusedStart(config string) func(r *R) {
	return func(r *R) {
		r.Seed(seed{config: config})
		r.StartSezzle("k1")
		r.Count("sessions", 0, "payment_attempt WHERE store_id = "+q(r.Store))
		r.Asked("sezzle", 0)
	}
}
