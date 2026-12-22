package settlement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// An effect's changes commit in the same transaction as its done status, so a crash can neither repeat it nor lose it.
//
// A worker claims a row under a fresh token. A claim older than staleClaim is taken over under a new token, and every
// write checks the token, so a slow former owner changes nothing. A live owner holds the row lock and is never taken
// over. A failure retries with backoff; after maxAttempts, or when it can never succeed, the row is terminal, is
// announced, and leaves an admin_review task. Terminal rows are never retried without a person.
const (
	staleClaim  = 5 * time.Minute
	maxAttempts = 8
	// extendHorizon is how long a renewal waits for its subscription's licence: Stripe's live webhook retry horizon.
	extendHorizon = 72 * time.Hour
)

// Status is the closed set of effect states.
type Status string

const (
	Pending    Status = "pending"
	Processing Status = "processing"
	Done       Status = "done"
	Terminal   Status = "terminal"
)

func parseStatus(s string) (Status, error) {
	switch st := Status(s); st {
	case Pending, Processing, Done, Terminal:
		return st, nil
	default:
		return "", fmt.Errorf("unknown effect status %q", s)
	}
}

// Effect is one order_pending_effect row.
type Effect struct {
	ID, OperationKind, OperationID string
	Kind                           EffectKind
	PayloadVersion                 int
	Payload                        json.RawMessage
	Status                         Status
	ClaimToken                     *string
	Attempts                       int
	FirstFailedAt                  *time.Time
	LastError                      *string
	NextAttemptAt, UpdatedAt       time.Time
}

const effectColumns = `id::text, operation_kind, operation_id, effect_kind, payload_version, payload, status, claim_token::text, attempts, first_failed_at,
	last_error, next_attempt_at, updated_at`

func queryEffects(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]Effect, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Effect
	for rows.Next() {
		var e Effect
		var kind, status string
		if err := rows.Scan(&e.ID, &e.OperationKind, &e.OperationID, &kind, &e.PayloadVersion, &e.Payload, &status, &e.ClaimToken, &e.Attempts,
			&e.FirstFailedAt, &e.LastError, &e.NextAttemptAt, &e.UpdatedAt); err != nil {
			return nil, err
		}
		if e.Kind, err = parseEffectKind(kind); err != nil {
			return nil, err
		}
		if e.Status, err = parseStatus(status); err != nil {
			return nil, err
		}
		if _, err := PolicyOf(Kind(e.OperationKind)); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// outcome is what a handler decided. The zero value is no decision and fails the effect.
type outcome struct {
	verdict verdict
	result  map[string]any
	reason  string
	delay   time.Duration // 0: the usual backoff
	// horizon bounds a "not ready yet" retry by time since the first one instead of by attempts.
	horizon time.Duration
}

type verdict int

const (
	verdictDone verdict = iota + 1
	verdictRetry
	verdictTerminal
)

func done(result map[string]any) outcome { return outcome{verdict: verdictDone, result: result} }
func retry(reason string) outcome        { return outcome{verdict: verdictRetry, reason: reason} }
func terminal(reason string) outcome     { return outcome{verdict: verdictTerminal, reason: reason} }

// handler runs one claimed effect. It changes only the database, on tx. When it answers retry or terminal it must have
// changed nothing it does not want kept.
type handler func(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error)

var (
	errFenced    = errors.New("effect claim was lost")
	errLockOrder = errors.New("inline lock-taking effect without a covering lock set")
)

// enqueue adds the effect rows and returns only those it created: the row's identity is the operation and the kind.
func (s *Service) enqueue(ctx context.Context, tx *tenancy.Tx, kind Kind, id string, requests []EffectRequest) ([]Effect, error) {
	var out []Effect
	for _, r := range requests {
		payload, err := marshal(r.Payload)
		if err != nil {
			return nil, err
		}
		status, reason, resolution := Pending, (*string)(nil), (*string)(nil)
		var failed *time.Time
		if p, ok := r.Payload.(AdminReviewPayload); ok {
			now := effects.Now()
			status, reason, failed = Terminal, null(or(p.Reason, "held for review")), &now
		}
		if r.Resolution != nil {
			text, err := marshal(map[string]string{"action": "final", "actor": r.Resolution.Actor, "rule_id": r.Resolution.RuleID})
			if err != nil {
				return nil, err
			}
			resolution = &text
		}
		rows, err := queryEffects(ctx, tx, `INSERT INTO order_pending_effect (store_id, operation_kind, operation_id, effect_kind, payload_version, payload, status,
			last_error, first_failed_at, resolution)
			VALUES ($1, $2, $3, $4, 1, $5::text::jsonb, $6, $7, $8, $9::text::jsonb)
			ON CONFLICT (store_id, operation_kind, operation_id, effect_kind) DO NOTHING RETURNING `+effectColumns,
			tx.StoreID(), string(kind), id, string(r.Payload.Kind()), payload, string(status), reason, failed, resolution)
		if err != nil {
			return nil, err
		}
		for _, e := range rows {
			if e.Kind == AdminReview {
				if err := announce(ctx, tx, e); err != nil {
					return nil, err
				}
			}
			out = append(out, e)
		}
	}
	return out, nil
}

// inlineKey marks the context of an effect that runs inside the settlement that caused it.
type inlineKey struct{}

// RunNow runs effects on tx for a person who asked for them, in rank order. An error must roll tx back: the person sees
// it and nothing is half done.
func (s *Service) RunNow(ctx context.Context, tx *tenancy.Tx, ids []string) error {
	return s.runInline(ctx, tx, ids, func(ctx context.Context, tx *tenancy.Tx, e Effect) (Outcome, error) {
		return s.attempt(ctx, tx, e)
	})
}

// runSettled runs the effects of a settlement inside it. The provider has moved the money, so no failing effect may take
// the record of it down (#493): the effect alone is undone, its row records the attempt as a worker's would, and a
// worker finishes it. An error means the whole transaction has to start again.
func (s *Service) runSettled(ctx context.Context, tx *tenancy.Tx, ids []string) error {
	return s.runInline(ctx, tx, ids, func(ctx context.Context, tx *tenancy.Tx, e Effect) (out Outcome, err error) {
		err = locks.Savepoint(ctx, tx, func(ctx context.Context, tx *tenancy.Tx) error {
			out, err = s.attempt(ctx, tx, e)
			return err
		})
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil || restartsTransaction(err) {
			return "", err
		}
		s.Log.Error("settlement effect failed inline; the payment is recorded and the worker will retry the effect", "err", err,
			"storeId", tx.StoreID(), "effectId", e.ID, "effectKind", e.Kind, "operationKind", e.OperationKind, "operationId", e.OperationID)
		// On a lost connection this write fails too, and that error aborts.
		if out, err = s.finish(ctx, tx, e, retry(failureText(err))); err != nil {
			return "", err
		}
		return out, nil
	}, OutcomeRetry)
}

// runInline claims and runs effects on tx. An effect this build cannot run stays pending, and so do the later ones of
// its operation; so does everything behind an outcome listed in holds.
func (s *Service) runInline(ctx context.Context, tx *tenancy.Tx, ids []string, do func(context.Context, *tenancy.Tx, Effect) (Outcome, error), holds ...Outcome) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := queryEffects(ctx, tx, "SELECT "+effectColumns+" FROM order_pending_effect WHERE store_id = $1 AND id = ANY($2::text[]::uuid[]) AND status = 'pending'", tx.StoreID(), ids)
	if err != nil {
		return err
	}
	byRank(rows)
	ctx = context.WithValue(ctx, inlineKey{}, true)
	blocked := map[string]bool{}
	for _, e := range rows {
		operation := e.OperationKind + "\x00" + e.OperationID
		if s.handlers[e.Kind] == nil || blocked[operation] {
			blocked[operation] = true
			continue
		}
		claimed, err := queryEffects(ctx, tx, `UPDATE order_pending_effect SET status = 'processing', claim_token = gen_random_uuid(), claimed_at = $3, attempts = attempts + 1, updated_at = $3
			WHERE id = $1 AND store_id = $2 AND status = 'pending' RETURNING `+effectColumns, e.ID, tx.StoreID(), effects.Now())
		if err != nil {
			return err
		}
		if len(claimed) == 0 {
			continue
		}
		out, err := do(ctx, tx, claimed[0])
		if err != nil {
			return err
		}
		blocked[operation] = slices.Contains(holds, out)
	}
	return nil
}

// attempt runs a claimed effect and writes its outcome. A panic is a failure of the effect like any other.
func (s *Service) attempt(ctx context.Context, tx *tenancy.Tx, e Effect) (out Outcome, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = "", fmt.Errorf("panic: %v", r)
		}
	}()
	run := s.handlers[e.Kind]
	if run == nil {
		return "", fmt.Errorf("no handler registered for effect kind %q", e.Kind)
	}
	o, err := run(ctx, tx, e)
	if err != nil {
		return "", err
	}
	return s.finish(ctx, tx, e, o)
}

// restartsTransaction is true for errors that say nothing about the effect: the caller's transaction has to be run
// again, or is no longer usable.
func restartsTransaction(err error) bool {
	var grew *locks.GrewError
	var notHeld *locks.NotHeldError
	if errors.As(err, &grew) || errors.As(err, &notHeld) || errors.Is(err, locks.ErrUnstable) || errors.Is(err, errFenced) || errors.Is(err, errLockOrder) ||
		errors.Is(err, tenancy.ErrPoolBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch code := tenancy.SQLState(err); code {
	case "40P01", "40001", "55P03", "57014", "57P01", "57P02", "57P03", "25P02":
		return true
	default:
		return strings.HasPrefix(code, "08")
	}
}

// failureText is what a failed attempt leaves on its row.
func failureText(err error) string {
	u := utf16.Encode([]rune(err.Error()))
	return string(utf16.Decode(u[:min(len(u), 2000)]))
}

func byRank(rows []Effect) {
	slices.SortStableFunc(rows, func(a, b Effect) int { return a.Kind.rank() - b.Kind.rank() })
}

// Outcome is what became of one attempt.
type Outcome string

const (
	OutcomeDone     Outcome = "done"
	OutcomeRetry    Outcome = "retry"
	OutcomeTerminal Outcome = "terminal"
	OutcomeStale    Outcome = "stale" // another worker owns the effect now
)

func (s *Service) finish(ctx context.Context, tx *tenancy.Tx, e Effect, o outcome) (Outcome, error) {
	switch o.verdict {
	case verdictDone:
		if o.result == nil {
			o.result = map[string]any{}
		}
		result, err := marshal(o.result)
		if err != nil {
			return "", err
		}
		return OutcomeDone, fenced(ctx, tx, e, "status = 'done', last_error = NULL, result = $4::text::jsonb, updated_at = $5", result, effects.Now())
	case verdictRetry:
		now := effects.Now()
		failed := now
		if e.FirstFailedAt != nil {
			failed = *e.FirstFailedAt
		}
		if o.horizon > 0 && now.Sub(failed) > o.horizon || o.horizon == 0 && e.Attempts >= maxAttempts {
			return OutcomeTerminal, s.giveUp(ctx, tx, e, o.reason)
		}
		if o.delay == 0 {
			o.delay = backoff(e.Attempts)
		}
		return OutcomeRetry, fenced(ctx, tx, e, "status = 'pending', claim_token = NULL, claimed_at = NULL, next_attempt_at = $4, last_error = $5, first_failed_at = $6, updated_at = $7",
			now.Add(o.delay), o.reason, failed, now)
	case verdictTerminal:
		return OutcomeTerminal, s.giveUp(ctx, tx, e, o.reason)
	default:
		return "", fmt.Errorf("effect %s ended without an outcome", e.Kind)
	}
}

// fenced writes to the row only while e's claim still owns it.
func fenced(ctx context.Context, tx *tenancy.Tx, e Effect, set string, args ...any) error {
	n, err := tx.Exec(ctx, "UPDATE order_pending_effect SET "+set+" WHERE id = $1 AND store_id = $2 AND claim_token = $3::text::uuid AND status = 'processing'",
		append([]any{e.ID, tx.StoreID(), e.ClaimToken}, args...)...)
	if err == nil && n == 0 {
		err = errFenced
	}
	return err
}

// backoff is the wait after so many failures: 1, 2, 4 ... minutes, at most an hour.
func backoff(attempts int) time.Duration {
	return min(time.Duration(1<<min(max(attempts, 1), 10))*30*time.Second, time.Hour)
}

// giveUp makes the effect terminal, tells people, and leaves a review task on the operation.
func (s *Service) giveUp(ctx context.Context, tx *tenancy.Tx, e Effect, reason string) error {
	now := effects.Now()
	if err := fenced(ctx, tx, e, "status = 'terminal', claim_token = NULL, claimed_at = NULL, last_error = $4, first_failed_at = coalesce(first_failed_at, $5), updated_at = $5", reason, now); err != nil {
		return err
	}
	e.LastError = &reason
	if err := announce(ctx, tx, e); err != nil || e.Kind == AdminReview {
		return err
	}
	_, err := s.enqueue(ctx, tx, Kind(e.OperationKind), e.OperationID, []EffectRequest{{Payload: AdminReviewPayload{Reason: reason, FailedEffectKind: e.Kind, FailedEffectID: e.ID}}})
	return err
}

func announce(ctx context.Context, tx *tenancy.Tx, e Effect) error {
	if err := effects.Audit(ctx, tx, "system:pending-effects", "order_pending_effect", e.ID, "effect_terminal", map[string]any{
		"needsReconciliation": true, "operationKind": e.OperationKind, "operationId": e.OperationID, "effectKind": e.Kind, "attempts": e.Attempts, "reason": e.LastError}); err != nil {
		return err
	}
	return events.Emit(ctx, tx, "effect.terminal", map[string]any{
		"id": e.ID, "operationKind": e.OperationKind, "operationId": e.OperationID, "effectKind": e.Kind, "reason": e.LastError})
}

// linkLicence stores the licence an operation issued or linked, on the operation row.
func linkLicence(ctx context.Context, tx *tenancy.Tx, kind, id, licenceID string) error {
	_, err := tx.Exec(ctx, "UPDATE settlement_operation SET license_id = $4 WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3", tx.StoreID(), kind, id, licenceID)
	return err
}

// Claim takes due effects of one store for this worker, and those whose worker went quiet, and commits at once. It
// skips an effect while an earlier one of its operation is open, and kinds this build cannot run.
func (s *Service) Claim(ctx context.Context, storeID string, limit int) (claimed []Effect, err error) {
	var ranks, runnable []string
	for _, k := range EffectKinds() {
		ranks = append(ranks, string(k))
		if s.handlers[k] != nil {
			runnable = append(runnable, string(k))
		}
	}
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		claimed, err = queryEffects(ctx, tx, `UPDATE order_pending_effect
			SET status = 'processing', claim_token = gen_random_uuid(), claimed_at = now(), attempts = attempts + 1, updated_at = now()
			WHERE id = ANY(ARRAY( -- built once: as a plain IN the limited subquery can run again and claim too many (#519)
			  SELECT c.id FROM order_pending_effect c
			  WHERE c.store_id = $1 AND c.effect_kind = ANY($3::text[])
			    AND (c.status = 'pending' AND c.next_attempt_at <= now() OR c.status = 'processing' AND c.claimed_at < now() - make_interval(secs => $4))
			    AND NOT EXISTS (
			      SELECT 1 FROM order_pending_effect p
			      WHERE p.store_id = c.store_id AND p.operation_kind = c.operation_kind AND p.operation_id = c.operation_id AND p.id <> c.id
			        AND p.status IN ('pending', 'processing') AND array_position($2::text[], p.effect_kind) < array_position($2::text[], c.effect_kind))
			  ORDER BY c.next_attempt_at, c.created_at LIMIT $5 FOR UPDATE SKIP LOCKED))
			RETURNING `+effectColumns, storeID, ranks, runnable, staleClaim.Seconds(), limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	byRank(claimed)
	return claimed, nil
}

// Process runs one claimed effect in its own transaction. A failing effect is an outcome, not an error: an error means
// the failure itself could not be recorded, and the claim will go stale and be taken over.
func (s *Service) Process(ctx context.Context, storeID string, e Effect) (out Outcome, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		current, err := queryEffects(ctx, tx, "SELECT "+effectColumns+` FROM order_pending_effect
			WHERE id = $1 AND store_id = $2 AND claim_token = $3::text::uuid AND status = 'processing' LIMIT 1 FOR UPDATE`, e.ID, storeID, e.ClaimToken)
		if err != nil {
			return err
		}
		if len(current) == 0 {
			return errFenced
		}
		out, err = s.attempt(ctx, tx, current[0])
		return err
	})
	if err == nil {
		return out, nil
	}
	if !errors.Is(err, errFenced) {
		reason := failureText(err)
		err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			out, err = s.finish(ctx, tx, e, retry(reason))
			return err
		})
	}
	if errors.Is(err, errFenced) {
		return OutcomeStale, nil
	}
	return out, err
}

// RunPass runs due effects of every store. Each round can release the next rank, hence as many rounds as ranks.
func (s *Service) RunPass(ctx context.Context, limit int) (map[Outcome]int, error) {
	totals := map[Outcome]int{}
	stores, err := s.DB.Stores(ctx)
	if err != nil {
		return nil, err
	}
	for _, st := range stores {
		for range EffectKinds() {
			claimed, err := s.Claim(ctx, st.ID, limit)
			if err != nil {
				return totals, err
			}
			if len(claimed) == 0 {
				break
			}
			for _, e := range claimed {
				out, err := s.Process(ctx, st.ID, e)
				if err != nil {
					return totals, err
				}
				totals[out]++
			}
		}
	}
	return totals, nil
}

// CountOpen counts effects that are neither done nor terminal, over every store.
func (s *Service) CountOpen(ctx context.Context) (open int, err error) {
	stores, err := s.DB.Stores(ctx)
	if err != nil {
		return 0, err
	}
	for _, st := range stores {
		if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			var n int
			err := tx.QueryRow(ctx, "SELECT count(*) FROM order_pending_effect WHERE store_id = $1 AND status NOT IN ('done', 'terminal')", st.ID).Scan(&n)
			open += n
			return err
		}); err != nil {
			return 0, err
		}
	}
	return open, nil
}

// NeedingAttention lists what a person should look at: unresolved terminal effects and those already failing.
func NeedingAttention(ctx context.Context, tx *tenancy.Tx, limit int) ([]Effect, error) {
	return queryEffects(ctx, tx, "SELECT "+effectColumns+` FROM order_pending_effect
		WHERE store_id = $1 AND (status = 'terminal' AND resolution IS NULL AND resolved_by IS NULL OR status = 'pending' AND first_failed_at IS NOT NULL)
		ORDER BY updated_at DESC, id LIMIT $2`, tx.StoreID(), limit)
}

// Requeue puts a terminal effect back in the queue on a person's request. A review task is not executable.
func Requeue(ctx context.Context, tx *tenancy.Tx, effectID string) (bool, error) {
	n, err := tx.Exec(ctx, `UPDATE order_pending_effect SET status = 'pending', attempts = 0, claim_token = NULL, claimed_at = NULL, last_error = NULL,
		first_failed_at = NULL, next_attempt_at = $3, updated_at = $3
		WHERE id = $1 AND store_id = $2 AND status = 'terminal' AND effect_kind <> 'admin_review'`, effectID, tx.StoreID(), effects.Now())
	return n > 0, err
}

// recordApproval merges a person's approval into the payload; what was recorded before stays.
func recordApproval(ctx context.Context, tx *tenancy.Tx, effectID string, a Approval) error {
	patch, err := marshal(map[string]any{"issuanceApprovedBy": a})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE order_pending_effect SET payload = payload || $3::text::jsonb WHERE id = $1 AND store_id = $2", effectID, tx.StoreID(), patch)
	return err
}

// resolveReviews closes the review tasks that announced e's failure.
func resolveReviews(ctx context.Context, tx *tenancy.Tx, e Effect, resolution map[string]any) error {
	text, err := marshal(resolution)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE order_pending_effect SET resolution = $5::text::jsonb, updated_at = $6
		WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3 AND effect_kind = 'admin_review' AND resolution IS NULL AND payload->>'failedEffectId' = $4`,
		tx.StoreID(), e.OperationKind, e.OperationID, e.ID, text, effects.Now())
	return err
}
