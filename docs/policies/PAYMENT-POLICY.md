# Payment policy

A private build can decide payment questions at fixed points inside the engine's own transactions (`engine/internal/policy`). The engine owns attempts, reservations, provider calls and money records. A hook sees rows already locked, never calls a provider and never writes a payment. The default policy, `sellright-default`, allows everything.

Add policies with `compose.Extensions.Payment` ([EXTENDING](../EXTENDING.md)). Each needs a unique `ID` and `BeforePaymentAttempt`; other hooks are optional.

## Hooks

| Hook | When |
|---|---|
| `ParseExtension`, `CheckoutEligibility`, `OnCheckoutOrder`, `CheckoutReplay`, `LegacyFingerprint` | checkout; without `ParseExtension` any extension block is refused |
| `BeforePaymentAttempt` | before the attempt row, replay lookup or provider call, and for zero-total, gift card and manual tenders |
| `BeforeCapture` | before a Sezzle authorization is captured; it can cancel instead |
| `AuthorizeInvoiceEffect`, `RevalidateForIssuance` | when an effect would change an entitlement, never in the transaction that records money |
| `OnReservationTransition` | mirrors a reservation change into the policy's own rows |
| `ShapeResponse` | after money is recorded; can replace the success body with a 409 |
| `OnEntitlementReversal` | when an entitlement is reversed |
| `LockPlan` | adds rows to lock; read only |

## Veto and failure

- Policies run in order. The first veto wins and the caller's transaction rolls back. A veto is asked again on the next request.
- A veto answers HTTP 409 with its `Code`, or `PAYMENT_POLICY_VETO` when it has none.
- Hooks run in a savepoint. An error, panic or malformed decision gives `PAYMENT_POLICY_UNAVAILABLE` (503) and nothing the hook wrote remains. A failing `ShapeResponse` means no override.

## Reservations (`order_reservation`)

States: `held`, then `consumed` or `released`. A policy asks for holds in its attempt decision; two policies cannot hold the same thing, and a hold has no expiry.

- A settlement consumes an order's held rows in the same transaction as the payment, once the order is Paid or PartiallyRefunded.
- A release takes effect only when the order is Cancelled or Refunded and no provider could still move money for it.
- A declined payment keeps the hold.

## Sweeps

`gateway-recovery` runs every 5 minutes and asks the provider about payments without a clear answer after `JOBS_GATEWAY_RECOVERY_AGE_MIN` (default 15). For Stripe it records an intent that was paid, is on its way or was cancelled there, as the webhook would: the page was closed before it could confirm, and no webhook came (#726). It leaves an open intent alone, asks up to `JOBS_GATEWAY_RECOVERY_MAX_ATTEMPTS` times (default 10) with growing pauses, and never cancels. It is on unless `JOBS_GATEWAY_RECOVERY_APPLY=0`.

`PAYMENT_INTENT_DEADLINE_MIN` (default 60) is the deadline for open intents. Unresolved Stripe intents are searched, settled or cancelled before an order is given up. Money still in flight is held. A lookup that fails backs off, and after five tries it is flagged for a person (`stripe_intent_unresolvable`). The `release-stale` job acts only with `JOBS_RELEASE_STALE_APPLY=1`; `reservation-release-sweep` runs every 15 minutes.
