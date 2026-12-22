package storekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Every operation leaves a row per stage in storekit_event: was the signature good, was the change applied, was it a
// repeat. The health check counts failed applies that nothing resolved. A success resolves the earlier failures of the
// same stage and operation only, in the transaction of the change itself; a repeat resolves nothing.
type stage string

const (
	stageVerify stage = "verify"
	stageApply  stage = "apply"
	stageReplay stage = "replay"
)

type event struct {
	operation string
	stage     stage
	failure   string // "" is success
	note      string // why a success changed nothing
}

// ignoredOlder is the note on a notification that came after a newer one of the same purchase was applied.
const ignoredOlder = "ignored: older than the last notification applied to this purchase"

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

const maxFailure = 500

func cut(s string, units int) string {
	if jsnum.Len(s) <= units {
		return s
	}
	return string(utf16.Decode(utf16.Encode([]rune(s))[:units]))
}

func record(ctx context.Context, tx *tenancy.Tx, e event) error {
	outcome, failure := "ok", optional(e.note)
	if e.failure != "" {
		text := cut(e.failure, maxFailure)
		outcome, failure = "failed", &text
	}
	var id string
	err := tx.QueryRow(ctx, "INSERT INTO storekit_event (store_id, operation_id, stage, outcome, error) VALUES ($1, $2, $3, $4, $5) RETURNING id::text",
		tx.StoreID(), e.operation, string(e.stage), outcome, failure).Scan(&id)
	if err != nil || e.failure != "" || e.stage == stageReplay {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE storekit_event SET resolved_by_event_id = $2 WHERE store_id = $1 AND operation_id = $3 AND stage = $4 AND outcome = 'failed'
		AND resolved_by_event_id IS NULL AND id <> $2`, tx.StoreID(), id, e.operation, string(e.stage))
	return err
}

// record writes an event of its own. The log must never change an answer, so a failure to write is only logged.
func (s *Service) record(ctx context.Context, storeID string, e event) {
	if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error { return record(ctx, tx, e) }); err != nil {
		s.Log.Error("storekit_event write failed", "err", err, "stage", string(e.stage), "storeId", storeID)
	}
}

// recordIn writes an event with a change, so the row exists only if the change does. A failure to write it undoes the
// row alone.
func (s *Service) recordIn(ctx context.Context, tx *tenancy.Tx, e event) {
	if err := tx.Savepoint(ctx, func(tx *tenancy.Tx) error { return record(ctx, tx, e) }); err != nil {
		s.Log.Error("storekit_event write failed (savepoint rolled back)", "err", err, "stage", string(e.stage), "storeId", tx.StoreID())
	}
}

// Anybody can send an unsigned text, so its failures are written at most once per text and hour, and thirty times per
// caller, app and hour. The budget's rows are shared with the other engine.
const (
	failureBucket = "storekit-verify-failure"
	failureWindow = time.Hour
	failureLimit  = 30
)

func (s *Service) recordRefused(ctx context.Context, storeID, operation string, f Failure, ip, app string) {
	err := func() error {
		var seen bool
		if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM storekit_event WHERE store_id = $1 AND operation_id = $2 AND stage = 'verify' AND outcome = 'failed'
				AND created_at > now() - interval '1 hour')`, storeID, operation).Scan(&seen)
		}); err != nil || seen {
			return err
		}
		key := ip + "|" + jsnum.Lower(app)
		if wait, err := s.Limiter.Backend().Consume(ctx, failureBucket, key, failureWindow, failureLimit); err != nil || wait > 0 {
			return err
		}
		s.record(ctx, storeID, event{operation: operation, stage: stageVerify, failure: "verify:" + string(f)})
		return nil
	}()
	if err != nil {
		s.Log.Error("storekit verify-failure bound check failed", "err", err, "storeId", storeID)
	}
}

// failureText keeps a database error to the server's own words, without the values it was about.
func failureText(err error) string {
	if m := tenancy.PgMessage(err); m != "" {
		return m
	}
	return err.Error()
}
