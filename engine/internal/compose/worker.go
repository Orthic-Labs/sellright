package compose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment"
	"github.com/Orthic-Labs/sellright/engine/internal/jobs"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/maintenance"
	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// storeCacheChannel is where a process says that a store's settings changed.
const storeCacheChannel = "store_cache_invalidate"

// testReceivers is a loopback address. Under NODE_ENV=test every message this process sends goes there, whatever the
// address it was meant for, after the usual checks of that address.
const testReceivers = "HARNESS_RECEIVERS"

// publicTestAddress stands for every receiver's name in the sandbox.
const publicTestAddress = "93.184.216.34"

func (b *build) hooks() (delivery.Hooks, outbound.Options) {
	o := outbound.Options{Env: b.cfg.Env, SelfIPs: b.cfg.OutboundSelfIPs}
	to := b.text(testReceivers)
	if b.cfg.Env != "test" || to == "" {
		return delivery.Hooks{}, o
	}
	if ip, _, err := net.SplitHostPort(to); err != nil || !net.ParseIP(ip).IsLoopback() {
		to = "127.0.0.1:1" // nothing may leave the sandbox
	}
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(publicTestAddress)}, nil
	}
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, to)
	}
	o.TestLookup, o.TestDial, o.TestPlain = lookup, dial, true
	return delivery.Hooks{Lookup: lookup, Dial: dial}, o
}

// lease is the one a catalogue publication holds, in whichever process.
func (b *build) lease() manifest.Lease {
	return func(ctx context.Context, slug string, fn func(context.Context) error) (bool, error) {
		key, err := jobs.Key("catalog-manifest", slug)
		if err != nil {
			return false, err
		}
		return b.db.WithLease(ctx, key, fn)
	}
}

// StoreChanged forgets a store's cached settings here and tells the other processes. A lost message costs a minute at most.
func (b *build) storeChanged(slug string) {
	b.stores.Invalidate(slug, "")
	raw, err := json.Marshal(map[string]string{"slug": slug})
	if err == nil {
		err = b.notify(context.Background(), storeCacheChannel, string(raw))
	}
	if err != nil {
		b.log.Error("store cache invalidation broadcast failed (60s TTL is the fallback)", "err", err)
	}
}

func (b *build) notify(ctx context.Context, channel, payload string) error {
	return b.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "SELECT pg_notify($1, $2)", channel, payload)
		return err
	})
}

// Worker is an engine that also does the background work.
type Worker struct {
	*App
	Scheduler *jobs.Scheduler
	waker     *jobs.Waker
}

// NewWorker builds the engine with its jobs. It fails when a job is asked for that this engine does not have: work that
// silently does not happen is worse than a worker that does not start.
func NewWorker(ctx context.Context, cfg config.Config, db *tenancy.DB, log *slog.Logger, ext Extensions) (*Worker, error) {
	if !cfg.JobsEnabled {
		return nil, errors.New("JOBS_ENABLED: worker mode needs it set to 1")
	}
	w := &Worker{}
	app, err := assemble(ctx, cfg, db, log, ext, func(b *build) error {
		list, err := b.jobs(ctx, w)
		if err != nil {
			return err
		}
		n := func(name string) int { v, _ := jsnum.Number(b.text(name)); return int(v) }
		ms := func(name string) time.Duration { return time.Duration(n(name)) * time.Millisecond }
		w.Scheduler, err = jobs.New(ctx, db, log, jobs.Options{Concurrency: n("JOBS_CONCURRENCY"), CriticalConcurrency: n("JOBS_CRITICAL_CONCURRENCY"), Deadline: ms("JOBS_PASS_DEADLINE_MS"),
			Fast: ms("JOBS_FAST_INTERVAL_MS"), Paused: func() bool { return maintenance.Read(cfg.MaintenanceFlagFile).Maintenance }}, list)
		if err == nil {
			b.scheduled = w.Scheduler.Names
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	w.App, app.worker = app, w
	return w, nil
}

// Stop ends the jobs. ctx bounds the wait for those that run; it reports whether all of them ended.
func (w *Worker) Stop(ctx context.Context) bool { return w.Scheduler.Stop(ctx) }

func every(d time.Duration, name string, run func(context.Context) error) jobs.Job {
	return jobs.Job{Name: name, Every: d, Run: run}
}

// jobs lists what this deployment's worker does, in the order and at the pace of the TypeScript engine.
func (b *build) jobs(ctx context.Context, w *Worker) ([]jobs.Job, error) {
	number := b.number
	on := func(name string) bool { return b.text(name) == "1" }
	notOff := func(name string) bool { return b.text(name) != "0" }
	hooks, out := b.hooks()
	outside, err := outbound.New(out)
	if err != nil {
		return nil, err
	}
	emails := &delivery.Emails{DB: b.db, Mailer: b.mailer, Log: b.log}
	pushes, err := delivery.NewPushes(b.db, delivery.PushConfigFromLookup(b.cfg.Lookup, b.cfg.AdminIdleHours), b.log, hooks)
	if err != nil {
		return nil, err
	}
	ads, err := delivery.NewAds(b.db, delivery.AdsConfigFromLookup(b.cfg.Lookup, b.cfg.StorefrontURL), b.log, hooks)
	if err != nil {
		return nil, err
	}
	webhooks := &delivery.Webhooks{DB: b.db, Send: outside, Log: b.log}
	lists := &delivery.Subscribers{DB: b.db, Key: b.key, Send: outside, Log: b.log}
	sweep := &jobs.Sweeper{DB: b.db, Log: b.log, Locker: b.locker, Cart: b.carts, Payments: b.pay, Reservations: b.holds, Lifecycle: b.lifecycle(), StockChanged: b.stocked}
	reap := &jobs.Reaper{DB: b.db, Log: b.log}
	var purge jobs.Purge // nil only counts
	if on("JOBS_PURGE_CANCELLED_APPLY") {
		purge = b.ships.PurgeExpired
	}
	w.waker = jobs.NewWaker(func() error {
		return w.Scheduler.Admit("emails", func(ctx context.Context) error { _, _, err := emails.Drain(ctx); return err })
	}, func(err error) { b.log.Error("email wake drain failed; 60 s poll will retry", "err", err) })

	const minute, hour = time.Minute, time.Hour
	age := time.Duration(number("JOBS_GATEWAY_RECOVERY_AGE_MIN", 15) * float64(minute))
	recovery := payments.RecoverOptions{MinAge: age, MaxAttempts: int(number("JOBS_GATEWAY_RECOVERY_MAX_ATTEMPTS", 10)), Backoff: 5 * minute, DryRun: !notOff("JOBS_GATEWAY_RECOVERY_APPLY")}
	recovery.Session = b.hosted.Recovery(sezzle.RecoverOptions{Expiry: time.Duration(number("SEZZLE_SESSION_EXPIRY_MIN", 180) * float64(minute)), DryRun: recovery.DryRun})
	list := []jobs.Job{
		every(minute, "gateway-events", func(ctx context.Context) error {
			return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error { _, err := b.hosted.ReconcileEvents(ctx, id); return err })
		}),
		every(10*minute, "passkey-prune", reap.SignInSteps),
		every(5*minute, "gateway-recovery", func(ctx context.Context) error {
			return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error {
				_, _, _, err := b.pay.RecoverCharges(ctx, id, recovery)
				_, e := b.pay.SettlePaidIntents(ctx, id, recovery)
				return errors.Join(err, e)
			})
		})}
	if !recovery.DryRun {
		returned := every(minute, "gateway-return-verify", func(ctx context.Context) error {
			return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error {
				_, _, err := b.hosted.VerifyReturned(ctx, id, age)
				return err
			})
		})
		returned.Lease, returned.Scope = "gateway-recovery", "returns" // of its own scope: it may run beside the recovery
		list = append(list, returned)
	}
	if b.cfg.ManifestEnabled && strings.TrimSpace(b.cfg.CatalogDir) != "" && strings.TrimSpace(b.cfg.StoreSlug) != "" {
		var first sync.Once
		list = append(list, every(2*minute, "catalog-manifest-drain", func(ctx context.Context) error {
			// The files must exist before the first change of stock. The publication itself never waits for a job: every
			// change publishes at once, and this is the net below it.
			first.Do(func() { b.stocked(b.cfg.StoreSlug) })
			return b.trigger.Drain(ctx, manifest.DrainAge)
		}))
	}
	list = append(list,
		every(hour, "auto-deliver", func(ctx context.Context) error {
			return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error {
				_, err := b.ships.Deliver(ctx, id, fulfilment.Delivery{Apply: notOff("JOBS_AUTO_DELIVER_APPLY"), Days: number("JOBS_AUTO_DELIVER_DAYS", reviewedAfter)})
				return err
			})
		}),
		every(15*minute, "release-stale", func(ctx context.Context) error {
			_, _, err := sweep.ReleaseStale(ctx, on("JOBS_RELEASE_STALE_APPLY"), time.Duration(number("JOBS_RELEASE_STALE_TTL_MIN", 60)*float64(minute)))
			return err
		}),
		every(15*minute, "purge-cancelled", func(ctx context.Context) error {
			_, _, err := sweep.PurgeCancelled(ctx, purge, number("JOBS_PURGE_CANCELLED_HOURS", 24))
			return err
		}),
		every(15*minute, "trash-abandoned", func(ctx context.Context) error {
			_, _, err := sweep.TrashAbandoned(ctx, on("JOBS_TRASH_ABANDONED_APPLY"), number("JOBS_TRASH_ABANDONED_MINUTES", 60))
			return err
		}))
	if delivery.AdsConfigFromLookup(b.cfg.Lookup, b.cfg.StorefrontURL).Configured() {
		list = append(list, every(5*minute, "openai-capi", func(ctx context.Context) error { _, _, _, err := ads.Pass(ctx); return err }))
	}
	if b.depotLink != nil {
		list = append(list,
			every(5*minute, "veracore-orders", func(ctx context.Context) error { _, err := b.depot.SendOrders(ctx, time.Now()); return err }),
			every(15*minute, "veracore-tracking", func(ctx context.Context) error {
				if _, err := b.depot.PullTracking(ctx, time.Now()); err != nil { // before the counts: the warehouse's own shipments must be known here
					return err
				}
				_, err := b.depot.SyncStock(ctx, time.Now())
				return err
			}))
	}
	list = append(list,
		every(15*minute, "reservation-release-sweep", func(ctx context.Context) error { _, err := sweep.ReleaseReservations(ctx); return err }),
		every(15*minute, "cart-maintenance", func(ctx context.Context) error {
			if _, err := sweep.AbandonCarts(ctx); err != nil {
				return err
			}
			_, err := sweep.DeleteCarts(ctx)
			return err
		}),
		every(minute, "webhooks", func(ctx context.Context) error { _, _, err := webhooks.Pass(ctx); return err }),
		every(15*time.Second, "pending-effects", func(ctx context.Context) error {
			done, err := b.settle.RunPass(ctx, 50)
			if len(done) > 0 { // a settled order's confirmation is waiting now
				w.waker.Wake()
			}
			return err
		}),
		every(minute, "emails", func(ctx context.Context) error { _, _, err := emails.Drain(ctx); return err }))
	if on("JOBS_PUSH_ENABLED") {
		list = append(list, every(minute, "push", func(ctx context.Context) error { _, _, _, err := pushes.Pass(ctx); return err }))
	}
	list = append(list,
		every(5*minute, "listmonk-sync", func(ctx context.Context) error { _, _, _, err := lists.Pass(ctx); return err }),
		every(hour, "sheerid-expiry", func(ctx context.Context) error {
			return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error {
				_, err := b.contact.SweepVerifications(ctx, id)
				return err
			})
		}),
		every(hour, "birthday-bonus", b.birthdays),
		every(minute, "restock-notify", func(ctx context.Context) error {
			return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error {
				_, _, err := b.contact.SweepRestock(ctx, id, 200)
				return err
			})
		}),
		every(5*minute, "webhook-reaper", func(ctx context.Context) error {
			_, err := reap.StuckWebhooks(ctx, on("JOBS_WEBHOOK_REAPER_APPLY"), number("JOBS_WEBHOOK_REAPER_GRACE_MIN", 10))
			return err
		}),
		every(hour, "processed-event-reaper", func(ctx context.Context) error {
			_, err := reap.ProcessedEvents(ctx, on("JOBS_PROCESSED_EVENT_REAPER_APPLY"), number("JOBS_PROCESSED_EVENT_REAPER_RETENTION_DAYS", 30))
			return err
		}),
		every(45*time.Second, "cache-purge-drain", func(ctx context.Context) error { _, err := b.edge.Drain(ctx); return err }),
		every(hour, "session-reaper", func(ctx context.Context) error {
			_, err := reap.Sessions(ctx, notOff("JOBS_SESSION_REAPER_APPLY"))
			return err
		}),
		every(hour, "original-sweep", func(ctx context.Context) error {
			return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error { // one store's storage must not stop the others
				if _, err := b.originals(ctx, id); err != nil {
					b.log.Error("originals of unfinished uploads and deleted pictures were not all removed", "store", id, "err", err)
				}
				return nil
			})
		}),
		every(hour, "outbox-retention", func(ctx context.Context) error {
			_, err := reap.Outboxes(ctx, notOff("JOBS_OUTBOX_RETENTION_APPLY"))
			return err
		}),
		every(hour, "rate-limit-reaper", func(ctx context.Context) error {
			if b.text("RATE_LIMIT_BACKEND") == "memory" {
				return nil
			}
			_, _, err := ratelimit.Reap(ctx, b.db, 24, 5000, 20)
			return err
		}))
	return append(list, b.plugged.Jobs...), nil
}

func (b *build) birthdays(ctx context.Context) error {
	now := time.Now() // one day for the whole pass
	return jobs.EachStore(ctx, b.db, func(ctx context.Context, id string) error {
		for after := ""; ctx.Err() == nil; {
			var next string
			if err := b.db.WithStore(ctx, id, func(ctx context.Context, tx *tenancy.Tx) (err error) {
				_, next, err = b.points.GrantBirthdays(ctx, tx, now, after, birthdayBatch)
				return err
			}); err != nil {
				return err
			}
			if after = next; next == "" {
				break
			}
		}
		return nil
	})
}

const birthdayBatch = 100

// listen hears what the other processes say, until ctx ends.
func (b *build) listen(ctx context.Context, w *jobs.Waker) {
	b.db.Listen(ctx, []string{storeCacheChannel, jobs.WakeChannel}, func(channel, payload string) {
		if channel == jobs.WakeChannel {
			if w != nil {
				w.Wake()
			}
			return
		}
		var what struct{ Slug, Host string }
		if json.Unmarshal([]byte(payload), &what) != nil {
			b.log.Error("store cache invalidation payload parse failed")
			return
		}
		b.stores.Invalidate(what.Slug, what.Host)
	})
}

// startup does what the engine does once, before it serves.
func (b *build) startup(ctx context.Context) error {
	limit := 0
	if v, ok := jsnum.Number(b.text("PG_CONNECTION_BUDGET")); ok && b.text("PG_CONNECTION_BUDGET") != "" {
		limit = int(v)
	}
	enforced := b.text("PG_CONNECTION_BUDGET_ENFORCE") == "1"
	total, parts := b.db.Budget()
	if enforced && limit == 0 {
		return errors.New("PG_CONNECTION_BUDGET_ENFORCE=1 needs PG_CONNECTION_BUDGET (this process's share of the cluster's connections)")
	}
	switch err := b.db.CheckBudget(ctx, limit); {
	case errors.Is(err, tenancy.ErrOverBudget) && enforced && total > limit:
		return fmt.Errorf("PG_CONNECTION_BUDGET: %w", err)
	case err != nil:
		b.log.Warn("db connection budget exceeded or not readable", "err", err, "maxConnections", total, "parts", parts)
	default:
		b.log.Info("db connection budget", "maxConnections", total, "parts", parts)
	}
	if b.text("ADMIN_TOTP_SEAL_EXISTING") == "1" && strings.TrimSpace(b.cfg.MasterKey) != "" {
		n, err := b.sealSecrets(ctx)
		if err != nil {
			b.log.Error("sealing legacy admin TOTP secrets failed", "err", err)
		} else if n > 0 {
			b.log.Info("sealed legacy admin TOTP secrets", "count", n)
		}
	}
	return nil
}

// sealedSecret starts what auth.SealTOTPSecret writes.
const sealedSecret = "enc1:"

// sealSecrets encrypts authenticator secrets that were stored in the clear. A row that changes meanwhile is left alone.
func (b *build) sealSecrets(ctx context.Context) (sealed int64, err error) {
	err = b.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "SELECT id::text, totp_secret FROM admin_user WHERE totp_secret IS NOT NULL AND totp_secret <> ''")
		if err != nil {
			return err
		}
		plain := map[string]string{}
		for rows.Next() {
			var id, secret string
			if err := rows.Scan(&id, &secret); err != nil {
				rows.Close()
				return err
			}
			if !strings.HasPrefix(secret, sealedSecret) {
				plain[id] = secret
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for id, secret := range plain {
			s, err := auth.SealTOTPSecret(b.cfg.MasterKey, id, secret)
			if err != nil {
				return err
			}
			n, err := tx.Exec(ctx, "UPDATE admin_user SET totp_secret = $2 WHERE id = $1 AND totp_secret = $3", id, s, secret)
			if err != nil {
				return err
			}
			sealed += n
		}
		return nil
	})
	return sealed, err
}

// EffectsPass runs the due pending effects of every store once, and OpenEffects counts those still to run: what a
// process that does only this work needs.
func (a *App) EffectsPass(ctx context.Context) error {
	_, err := a.build.settle.RunPass(ctx, 50)
	return err
}

func (a *App) OpenEffects(ctx context.Context) (int, error) { return a.build.settle.CountOpen(ctx) }
