# SellRight Admin — iOS

Run your SellRight store from your phone: dashboard KPIs, orders (search,
filter, detail, fulfill with tracking, refund), products, multi-store switching.
Shopify-mobile-style companion to the web admin, speaking the same
`/v1/admin/*` REST API with a bearer token (CSRF-exempt API-client path).

## Layout

```
ios/
  project.yml                XcodeGen spec (app + unit tests, RightKitSwift pinned)
  SellRightAdmin/
    App/                     entry point, session/auth state, theme tokens
    Core/                    API client, Codable models, order actions, refund flow, push, Keychain, diagnostics
    Features/
      Auth/                  server URL + email/password/2FA login, second-factor setup
      Dashboard/             KPI grid + recent orders
      Orders/                list (search/filter/paginate), detail, fulfill and refund sheets
      Products/              list with stock + min price, variant price and stock editor
      Customers/             list and detail
      Settings/              store switcher, accounts, theme, sign out
  SellRightWidgets/          the order Live Activity
  Shared/                    money format and input, used by the app and the widget
  Tests/                     unit tests; Fixtures/ holds JSON the engine's tests read too
  UITests/                   rendered and live-demo journeys
```

## Build

```sh
brew install xcodegen   # once
cd ios
xcodegen                # generates SellRightAdmin.xcodeproj from project.yml
xcodebuild -project SellRightAdmin.xcodeproj -scheme SellRightAdmin \
  -destination 'generic/platform=iOS Simulator' -scmProvider system build
```

Or open the generated `SellRightAdmin.xcodeproj` (gitignored) in Xcode and run. The
`RightKitSwift` package (`github.com/bogusyogi/rightkit`, pinned exactly in
`project.yml`, now `0.9.7`) is public; `-scmProvider system` makes xcodebuild use
system git instead of Xcode's own SCM store. The app needs iOS 18 and is written
in Swift 6 mode.

Unit tests, which need no server and no signing, also run on every pull request
that touches this folder (`.github/workflows/ios.yml`):

```sh
xcodebuild test -project SellRightAdmin.xcodeproj -scheme SellRightAdmin -scmProvider system \
  -destination 'platform=iOS Simulator,name=iPhone 17' -only-testing:SellRightAdminTests CODE_SIGNING_ALLOWED=NO
```

`Tests/Fixtures/refund-exchanges.json` is the contract with the engine: the app's
tests encode exactly these bodies, and `engine/internal/refunds/ios_contract_test.go`
sends them to a running engine with a synthetic payment provider.

Deterministic presentation checks without a server: launch a Debug build with
`-SellRightDemo` (synthetic Example Store, no network, compiled out of Release).
These checks cover the sample UI only; they do not validate live store data or
server-backed workflows.

## Live visual journey

The opt-in UI journey uses the public demo service at `demo.sellright.cc` and
keeps XCTest screenshots as result attachments. It is skipped unless
`SELLRIGHT_LIVE_VISUAL=1` reaches the test runner. Forward it with
`TEST_RUNNER_SELLRIGHT_LIVE_VISUAL=1` when invoking xcodebuild. Run it on an
installed iPad Simulator; replace the destination placeholder with that
simulator's UDID:

```sh
cd ios
TEST_RUNNER_SELLRIGHT_LIVE_VISUAL=1 xcodebuild -project SellRightAdmin.xcodeproj \
  -scheme SellRightAdmin \
  -destination 'platform=iOS Simulator,id=<simulator-udid>' \
  -only-testing:SellRightAdminUITests/LiveDemoVisualJourney test
```

The journey covers address validation, sign-in, and live dashboard, order,
product, customer, and account screens in light and dark appearance. An iPad
landscape run also checks accessibility-sized text. It depends on the public
demo being reachable and is separate from the synthetic `-SellRightDemo`
presentation checks.

## TestFlight

RightKit's `right-testflight`, with the settings in `right-testflight.json`.
Archive and export run from the logged-in desktop session on the Mac (an SSH
session is refused); the upload uses the shared App Store Connect key in the Mac
Keychain and adds the build to the `Internal` group.

```sh
V=3d254714dec9f3710fdc3a72bffc50d3fc969de2
go run github.com/bogusyogi/rightkit/right-testflight@$V --commit <sha> --out <folder> ios/right-testflight.json
go run github.com/bogusyogi/rightkit/right-testflight@$V --apply <folder>
```

## Server contract

- `POST /v1/admin/login` `{email, password, returnToken: true}` → `{token, admin, stores}`,
  or for an account with a second factor `{twoFactorRequired, challengeToken, methods}`;
  then `POST /v1/admin/login/2fa` `{challengeToken, code, returnToken: true}` → `{token, admin, stores}`.
  The token goes in `Authorization: Bearer` and is stored in the Keychain (RightKit `SecretsStore`).
- Store selection is the `x-store-slug` header (same as the web admin).
- All money values are integer cents; `Money.format` divides only at display. `Money.parse` reads
  typed amounts by the device's number format, refuses anything that is not one whole amount, and
  never rounds. The server's limit is 21,474,836.47.
- Errors are `{"error": {code, message, param, requestId}}`. The app acts on `code` and shows
  `message`; a plain `{"error": "text"}` from an older server is shown too.
- Point the login screen at any SellRight store (`yourstore.com`; https is
  added). Plain http is accepted only for a dev server: `localhost`, `*.local` and private IPv4
  addresses, with the Info.plist ATS exception for local networking.

The app connects to any merchant's SellRight server. It has no built-in store
domains or associated-domain entitlements. Choose saved credentials through your
password manager; no AASA setup is required for this flow.

## Refunds

A refund is chosen, then confirmed on a screen that states the amount and
currency, where the money goes and what happens to the stock. Confirming makes one
`idempotencyKey` and saves it with the refund before anything is sent. A timeout,
a lost answer or a restart of the app sends that same refund again, which the
server answers without moving money twice. Until the outcome is known the order
shows "Check refund", and no different refund can be started from the app: an order
that does not show the refund yet does not prove that it failed. A refund on an
order with more than one payment is made in the web admin.

## Prices and stock

A variant's price and availability are one save, its on-hand stock is another, and
each says for itself whether it worked. A stock save names the count it replaces
(`expectedOnHand`). When somebody else changed the count, the server refuses, the
typed number stays and the current count is shown.

## Two-factor setup

A store can require a second factor. An account without one is led to the web admin
to set it up: the app opens the store's address in the browser and passes no token,
so the browser asks for the password itself. Use an authenticator app; this app
cannot sign in with a passkey. Finishing the setup ends the account's other
sessions, so the app asks for a new sign-in.

## Saved accounts

Enter a store address, continue to email/password, then complete 2FA if enabled.
Settings → Accounts → Add account saves another server/account without signing
out of the current one. Use Accounts in Settings or Saved accounts on sign-in
to switch. Each profile retains its own selected store & Keychain token; passwords
are never saved by the app. Signing out removes only that profile's session.

Upgrading from the original single-account app imports account details & asks
for one fresh sign-in. Its old session is retired to clear push registrations
that predate profile tracking; cleanup retries after reconnecting if needed.

Push registration follows the active account & store. Switching accounts clears
previous account screens, notifications & Live Activities. Existing unscoped
order notifications open the app without jumping into an order, because their
payload does not identify its originating server/account.

## Push + Live Activity

Order lands → banner + sound when the app is not in front → the Dynamic Island
tracks it Paid → Shipped → Delivered. While the app is open no banner is shown, and
a tap opens the app but not the order, because the payload does not say which server
and account it is from. The server side is a transactional outbox
(`engine/internal/delivery/push.go`) enqueued in the same txn as the paid transition, so a
rolled-back order never dings anyone.

**Requires an APNs key from the Apple Developer account** — see
[docs/IOS-PUSH-SETUP.md](../docs/IOS-PUSH-SETUP.md). Without it everything runs;
it just never dings (the outbox fills and drains once the key lands).

Two token families register separately: `apns` (alert) and `live_activity`
(push-to-start, iOS 17.2+). A Debug build's token is **sandbox**; a TestFlight
build's is **production** — mixing them up is the classic silent failure, so the
app reports its own environment at registration.

## Themes

Four themes (Vermillion default, Graphite, Porcelain, Carbon) × light/dark/system,
switchable in Settings and persisted. Values are transcribed verbatim from
`packages/admin/src/theme-tokens.css` so web and mobile can't drift; `ThemeTests`
re-verifies WCAG AA contrast on all 8 palettes independently of the web checker.
Don't hand-tune colors here — fix the web generator and re-transcribe.

## Status / next steps

Wired: auth + session restore (Keychain), standard username/password fields
for manual password-manager selection, dashboard KPIs, orders (search,
state filter, pagination, detail, fulfill with tracking, refunds, restock,
cancel of unpaid orders, shipping address), products (list, detail, variant price/sale-price/enabled editing,
on-hand stock for physical variants), customers (list, detail with lifetime
stats/addresses/orders), saved account profiles & multi-store switching.

Sign-in uses the approved green vertical mark and an accessible system rounded
wordmark. Four operational themes (Vermillion, Graphite, Porcelain, Carbon)
remain selectable in Settings.

Not yet built: draft orders, returns approve/reject, marketing/promotions,
reports, blog CMS, licenses/subscriptions admin, and asset upload.
