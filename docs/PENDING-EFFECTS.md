# Pending effects and the settlement writer

`engine/internal/settlement` is the only writer of payments, orderless invoice money, settlement operations and an order's move to Paid. `engine/internal/staticrules` fails the tests when another package writes them.

## Tables (migration 0090)

| Table | Purpose |
|---|---|
| `settlement_operation` | one row per settlement fact, unique on `(store_id, operation_kind, operation_id)` |
| `order_pending_effect` | the effects an operation causes, unique per operation and effect kind |
| `applied_operation_receipt` | reserved for external effects |
| `subscription_invoice_payment` | invoice money that has no order |

## Recording

`Service.Record(ctx, tx, op)` runs in the caller's transaction. An operation is identified by the provider's or business's fact (invoice, payment, order, edit), so seeing it again changes nothing. `PolicyOf` in `ops.go` lists the allowed kinds, mutations and effects. Money a provider has already moved is always recorded; policies are asked only about entitlements.

Effects run in order: `license_issue`, `license_extend`, `edit_reconcile`, `loyalty_earn`, `notification`, `entitlement_reversal`, `admin_review`. Inline effects run inside the settlement. An effect that fails there is undone alone and left for the worker, so the payment stays recorded.

## Worker

The `pending-effects` job runs every 15 seconds.

- A claim older than 5 minutes is taken over under a new token.
- Retries back off from 1 minute to at most 1 hour. After 8 attempts, or when it can never succeed, an effect is `terminal`, is announced (audit row, `effect.terminal` webhook) and leaves an `admin_review` task.
- A renewal waiting for its subscription's licence is bounded by 72 hours instead.
- A person can retry (`POST /v1/admin/payment-reconciliation/effects/{id}/retry`) or approve held issuance (`.../approve-issuance`).

## Invoices

Stripe's `billing_reason` gives the classification (`invoice.go`): first cycle, renewal, adjustment or unresolved. When it does not settle it, `InvoiceHistory` answers. The default uses only local rows and treats no evidence as the first invoice. A private build replaces it with `compose.Extensions.Invoices`.
