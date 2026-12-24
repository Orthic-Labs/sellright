# Instrumentation (migration 0088)

These columns are nullable or defaulted additions that health checks read.

## Claim columns (`webhook_delivery`, `email_outbox`, `push_outbox`)

| Column | Meaning | Written by |
|---|---|---|
| `claimed_at` | when the current worker claimed the row; NULL when not claimed | set in the claim `UPDATE` (every claim, including stale reclaim); nulled on sent/delivered, retry, dead, and by the webhook reaper |
| `first_failed_at` | first reported failure; never overwritten | set on every failure outcome (retry, dead, push `unregistered`) |
| `webhook_delivery.updated_at` | last touch (the table had none) | instrumented worker claim/finalize and the reaper (application-side) |

There is no trigger; the workers write these columns. The webhook reaper keys on `updated_at`.

## `payment_attempt.provider_status` / `provider_observed_at`

Advanced only by a successful provider retrieval bound to the attempt (`engine/internal/gateway/observation.go`, monotonic in `provider_observed_at`). Never from webhook payloads, failed/unavailable fetches, or identity-mismatched responses.

| Method | `provider_status` | Terminal |
|---|---|---|
| Stripe (intent) | PaymentIntent `status` verbatim | `succeeded`, `canceled` |
| NMI (charge) | `settled`, `failed`, or `unresolved:<reason>` | `settled`, `failed` |
| Sezzle (session) | `captured`, `declined`, `held`, `open`, or `unresolved:<reason>` | `captured`, `declined` |

`TerminalProviderStatuses` is the table in code. `unresolved:<reason>` is never terminal.

## `storekit_event`

Columns: `id, store_id, operation_id, stage{verify,apply,replay}, outcome{ok,failed}, error, resolved_by_event_id, created_at` (FORCE RLS; `created_at` is `clock_timestamp()`; CHECK: only `failed` rows may carry a resolver). Writer: `engine/internal/storekit/events.go`.

Resolution: successful `verify` resolves earlier `verify` failures of the same `(store_id, operation_id)` only; an `apply` success resolves earlier `apply` failures of the same operation, written in the apply transaction (so only a committed apply resolves); `replay` never resolves. Unresolved StoreKit = `stage='apply' AND outcome='failed' AND resolved_by_event_id IS NULL` (partial index `storekit_event_unresolved_idx`).

Operation ids: `payload:<sha256 of signedPayload>` for a notification's verify rows, `notification:<notificationUUID>` for apply and replay, and `link:<sha256(appKey + signed transaction)>` for the link route.

Unsigned input writes at most one verify failure per payload per hour, within a budget of 30 per hour per caller and app (`storekit-verify-failure`). Rows written inside a customer's transaction use a savepoint, so a failure to write them is logged and never rolls back the work.

## Webhook reaper

The `webhook-reaper` job is a dry run unless `JOBS_WEBHOOK_REAPER_APPLY=1`. It requeues `processing` deliveries older than `JOBS_WEBHOOK_REAPER_GRACE_MIN` (default 10) by `updated_at`. Without it a crashed claim stays `processing`.
