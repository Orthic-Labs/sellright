# Entitlement policy and signed claims

Code: `engine/internal/licensing` (`rules.go`, `sign.go`). A private build passes `compose.Extensions.Licensing`, a `licensing.Rules` value. With none, every licence has a flat number of seats, every request is allowed and trials last 14 days.

## Rules

| Member | Purpose |
|---|---|
| `Devices` | device caps per pool, pooled seats and lease times, by app key |
| `Tiers` | plan aliases and features, by app key |
| `Policy` | decisions (below); a nil field keeps the default |
| `Provider` | adds fields to licence answers (for example a signed token) or refuses with a `Veto`, in the same transaction |

`Policy` members:

- `Extensions`: reads the policy's own request fields.
- `PreRoute`: answers before the rate limit and any activation lookup.
- `Authorize`: `Allow`, `DenyNotFound` or `RejectedPlatform`, in the grant's transaction under the licence's row lock.
- `Scope`: the `entitlement_scope` claim.
- `LeaseUnlimited`: lifts the pool cap.
- `Trial`: days and extra metadata.

`Authorize` paths: `activate`, `refresh`, `update_feed`, `lease_issue`, `lease_renew`, `storekit_link` and `windows_link` (a plugin's own route).

## Public routes

| Route | Refusal |
|---|---|
| `POST /api/licenses/activate`, `/v1/licenses/activate` | 404 `not_found`, 400 `rejected_platform`, 409 `seat_limit_reached` |
| `POST /v1/apps/{appKey}/licenses/activate` | 404 `LICENSE_NOT_FOUND`, 400 `REJECTED_PLATFORM` |
| `POST /api/licenses/refresh`, `/v1/licenses/refresh` | 200 with `ok:false`, `status:"invalid"` |
| `GET /releases/latest.json` | 401 invalid token, 403 updates expired, 404 no release |

`/api/licenses/deactivate` and `/api/licenses/trial` also have `/v1` forms. A trial key is mailed, never returned.

## Signed claims

A token is `base64url(payload).base64url(Ed25519 signature)`. Version 2 is frozen, in this order:

`v, id, app, tier, features, device_id, iat, exp, license_kind, entitlement_stage, license_issued_at, confirmation_due_at, entitlement_scope`

Absent optional claims are left out. A new claim may only be appended as optional; anything else is a new version. A client gets a higher version only when it lists it in `X-Entitlement-Versions`. Register more versions with `Extensions.Formats`. A lease's signature covers its fields, with `entitlementScope` last when present.
