# StoreKit policy

Code: `engine/internal/storekit`. The engine owns routing, JWS verification, repeat protection, locks and HTTP mapping. A policy owns one app's purchase decisions.

## Policy

Add policies with `compose.Extensions.StoreKit`. Start from `storekit.Default` and replace what differs; `ID`, `Validate`, `Materialize`, `Issue`, `Cascade` and `Respond` are all required.

| Member | Purpose |
|---|---|
| `AppKeys` | apps it serves; empty means every app no other policy serves |
| `Validate` | checks a link before the transaction; writes nothing |
| `Materialize` | whether a notification about an unknown purchase creates its licence |
| `Issue` | creates the licence |
| `Cascade` | runs before a change; says whether a restore gives devices back |
| `Respond` | the HTTP answer |
| `Locks` | extra rows for the lock plan |

Two policies for one app, or two fallbacks, stop the start. The default allows one licence per purchase.

## Flow

`POST /v1/webhooks/apple/storekit`:

1. Find the store by bundle id, then verify the signature. A temporary verification failure answers 503.
2. A notification that is ignored or names no purchase is only claimed.
3. Otherwise the engine locks the purchase and claims `apple-storekit:<uuid>` in `processed_event`; a repeat does nothing. A notification signed before the last one applied is not applied. An error rolls the claim back, so Apple's retry runs again.

`POST /v1/shop/pro/link-storekit`:

1. Verify the transaction and resolve the signed-in customer.
2. Run `Validate`.
3. Lock the purchases and run `Issue`, then `Respond`.

A lock set that keeps changing answers 503 on both routes.
