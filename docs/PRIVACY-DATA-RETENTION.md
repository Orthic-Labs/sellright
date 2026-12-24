# Data retention & GDPR erasure notes

## Account deletion (`DELETE /v1/shop/account`)

The handler is `engine/internal/account/erase.go`. It needs a verified email and no running subscription.

- Deletes: addresses and address drafts, sessions, customer tokens, payment methods, loyalty ledger rows, SheerID verifications, product reviews, `subscriber`, `restock_request` and `contact_submission` rows for the email, and the customer row.
- Anonymizes: the customer's own orders (customer link, addresses and contact metadata removed; financial records stay), order edit and imported modification addresses, gift cards, promotion usage, subscriptions, licences, StoreKit purchases and carts.
- Orders linked only by an old, unproven address lose just the customer link.
- Revokes active device activations on the person's licences.
- Scrubs `email_outbox` rows addressed to, or replying to, the customer (row kept).

## `audit_log`: retained, with addresses removed

Erasure does not delete `audit_log` rows. It replaces the customer's email as `actor` with `customer:<id>`, removes the email fields of the email-change entries, and removes `before`, `after` and `reason` from address edits.

- The subject of an entry is usually the staff actor, not the shopper.
- Retention rests on **legitimate interest** (GDPR Art. 6(1)(f)): fraud investigation, dispute defense, financial audit and abuse of admin privileges.
- If a data protection authority requires more redaction, redact the affected `data` fields in a logged way. Never delete the trail.

## Retention periods by table (2026-11-09 audit, DB-M1 / DB-M2 / DB-M6)

Deleted by a scheduled job (batched, hourly; each job can be switched to a dry run with its `*_APPLY=0`):

| Table | What is kept | Deleted after | Job |
|---|---|---|---|
| `session` | Hashed session tokens (shopper and admin) | 7 days after `expires_at`; imported legacy sessions as soon as `legacy_expires_at` has passed | `session-reaper` (`JOBS_SESSION_REAPER_APPLY`) |
| `email_outbox` | Full email payload and recipient address | `sent` after 30 days; `dead` (gave up) after 90 days; pending and processing never | `outbox-retention` (`JOBS_OUTBOX_RETENTION_APPLY`) |
| `push_outbox` | Device token and push payload | `sent` after 30 days; `dead` after 90 days | `outbox-retention` |
| `webhook_delivery` | Event payload sent to a merchant endpoint | `delivered` after 30 days; `failed` (dead) after 90 days | `outbox-retention` |
| `edge_purge_pending` | URLs queued for a Cloudflare purge | Deleted when the purge succeeds; `dead` rows after 30 days | `cache-purge-drain` |

Account erasure still scrubs `email_outbox` rows addressed to the customer immediately (see above), independent of the
30/90-day windows.

Kept indefinitely **on purpose** (no delete job, and none should be added without a separate decision):

| Table | Why it is kept |
|---|---|
| `audit_log` | Admin action trail for fraud, dispute and financial audit (see the section above) |
| `payment_attempt` | Gateway attempt ledger behind every payment, refund and dispute: financial record |
| `gateway_event` | Verified provider webhook events, the evidence for payment state changes and disputes |
| `stock_movement` | Append-only inventory ledger; stock counts are reconcilable only with the full history |
| `storekit_event` | Licensing/entitlement event log; the evidence for entitlement grants and reversals |

Financial records (orders, payments, refunds) follow the merchant's accounting retention duty and are anonymised, not
deleted, on erasure. Revisit an archive job for any of the five tables above only when its size warrants it; an archive must move rows to cold storage, never drop them.
