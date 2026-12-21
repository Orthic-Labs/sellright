package gateway

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// TerminalProviderStatuses returns the provider statuses after which an attempt cannot change, keyed by
// "method/operation". Stripe stores its raw PaymentIntent status; NMI and Sezzle store normalised labels, where
// "unresolved:<reason>" is never terminal.
func TerminalProviderStatuses(kind string) []string {
	switch kind {
	case "stripe/intent":
		return []string{"succeeded", "canceled"}
	case "nmi/charge":
		return []string{"settled", "failed"}
	case "sezzle/session":
		return []string{"captured", "declined"}
	default:
		return nil
	}
}

func IsTerminalProviderStatus(kind, status string) bool {
	return slices.Contains(TerminalProviderStatuses(kind), status)
}

// Observation is the provider's own status for an attempt. It may be written only from a successful retrieval bound
// to that attempt: never from a webhook payload, a failed fetch or a response for another transaction. The previous
// observation has to stay, and age, for the health gate to see it as stale.
type Observation struct {
	Status string
	At     time.Time // when the retrieval returned; zero = now
}

// AttemptKey is either an attempt id, or a provider reference with its method and operation.
type AttemptKey struct {
	AttemptID                      string
	Method, Operation, ProviderRef string
}

// RecordObservation advances the observation and reports whether a row moved. It is monotonic: a slow retrieval that
// finishes late never replaces a newer one.
func RecordObservation(ctx context.Context, tx *tenancy.Tx, key AttemptKey, o Observation) (bool, error) {
	at := o.At
	if at.IsZero() {
		at = time.Now()
	}
	at = at.Truncate(time.Millisecond)
	const set = `UPDATE payment_attempt SET provider_status = $1, provider_observed_at = $2
		WHERE (provider_observed_at IS NULL OR provider_observed_at <= $2) AND `
	var n int64
	var err error
	if key.AttemptID != "" {
		n, err = tx.Exec(ctx, set+`id = $3`, o.Status, at, key.AttemptID)
	} else {
		n, err = tx.Exec(ctx, set+`store_id = $3 AND method = $4 AND operation = $5 AND provider_ref = $6`,
			o.Status, at, tx.StoreID(), key.Method, key.Operation, key.ProviderRef)
	}
	return n > 0, err
}

// RecordObservationDetached runs in its own transaction. Instrumentation never changes a payment outcome, so a failure
// is logged and dropped.
func RecordObservationDetached(ctx context.Context, db StoreDB, log *slog.Logger, storeID string, key AttemptKey, o Observation) (moved bool) {
	err := db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		moved, err = RecordObservation(ctx, tx, key, o)
		return err
	})
	if err != nil {
		log.ErrorContext(ctx, "provider observation write failed", "err", err, "status", o.Status)
		return false
	}
	return moved
}

// RecordObservationSafe runs in a savepoint of a customer-affecting transaction, so its failure cannot undo that work.
func RecordObservationSafe(ctx context.Context, tx *tenancy.Tx, log *slog.Logger, key AttemptKey, o Observation) {
	err := tx.Savepoint(ctx, func(sp *tenancy.Tx) error {
		_, err := RecordObservation(ctx, sp, key, o)
		return err
	})
	if err != nil {
		log.ErrorContext(ctx, "provider observation write failed (savepoint rolled back)", "err", err, "status", o.Status)
	}
}
