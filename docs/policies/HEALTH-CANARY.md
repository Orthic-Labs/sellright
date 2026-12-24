# Health canary (`POST /v1/admin/system/canary`)

Proves delivery end to end on demand. Each channel goes through the same outbox as real traffic. Code: `engine/internal/adminsystem/canary.go`.

## Request

Installation administrator only. The store is chosen with the usual store header.

```json
{ "slot": 7, "channels": ["email", "webhook", "push"], "kinds": ["order_confirmation", "trial_license_key", "shipping_notification", "password_reset"] }
```

- `slot`: non-negative integer, echoed back.
- `channels`: unique subset of `email`, `webhook`, `push`.
- `kinds`: email only; default all four.

The answer is `{ slot, rows, skipped }`. Each row names its channel and outbox row id.

## Recipients

Only `store.config.health.canary`. A missing value is refused with 422 before anything is written.

| Field | Used by | Error |
|---|---|---|
| `email` | email | `canary_email_not_configured` |
| `webhookUrl` | a dedicated endpoint, created on first use | `canary_webhook_not_configured`, `canary_webhook_url_unsafe` |
| `pushToken`, `pushEnvironment` | push | `canary_push_not_configured` |

Without `JOBS_PUSH_ENABLED=1`, push is listed in `skipped` as `push_jobs_disabled`.

## Marker and limits

- Canary rows carry `canary: true` and `marker: "health.canary"`. Ordinary events cannot use that marker or topic, and merchants cannot subscribe to it (400 `reserved_topic`).
- One emit per channel per minute per store; then 429 `canary_rate_limited` with `retryAfterSeconds`.
- The fixture data is fixed. The password reset link holds no real token.

## Judging

A channel passes when its outbox row reaches `sent` (email, push) or `delivered` (webhook). The `worker` must be running. The trial key mail is normally sent at once, not through the outbox, so the canary does not test its trigger. The webhook receiver must have a public address.
