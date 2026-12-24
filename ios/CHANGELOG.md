# Changelog — SellRight Admin iOS

Notable changes to the native iOS admin app only. The SellRight API, storefront,
and browser admin use the repository-root changelog.

Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
Every iOS feature, fix, or security change must update this file in the same
push.

## [Unreleased]

### Fixed

- Refunds work with current servers. Each is confirmed on its own screen, and repeating it after a timeout or restart never
  refunds twice. No other refund can start on the order from this device, by any account or window, until the store has answered (#550).
- Amounts follow the currency: a yen has no cents and a dinar three places. They were shown and read with two.
- Amounts such as `12..50` or `49.99abc` are refused, and `1,299.00` is read by the device's number format.
- Price and stock are saved separately and each reports its own result. A stock save no longer overwrites a count somebody
  else changed.
- Cancel is offered only for unpaid orders, and Refund only to accounts allowed to refund.
- Server errors are shown correctly, and an expired sign-in code returns to the password step whatever the server's wording.

### Changed

- Diagnostics record the kind of failure, not the server's message.

### Added

- The order page shows the shipping address with a copy button, the next step, and the refunds made.
- Guided two-factor setup in the browser when a store requires it and the account has none.
- Unit tests run on every pull request that touches the app or the engine's refund code.

- Saved server/account profiles with separate Keychain sessions & account switching (#352).
- Added an opt-in live visual UI journey against `demo.sellright.cc`, enabled
  by forwarding `SELLRIGHT_LIVE_VISUAL=1` to the test runner. XCTest captures
  are attached to the result bundle; this journey uses the public demo service.

- Debug-only demo store (`-SellRightDemo` launch argument) for rendered checks; compiled out of Release.
- Added screenshot journeys to existing UI-test target: generic demo dashboard, orders, catalog unavailable states & account settings (#351, #344).
- Pinned `@rightkit/release` 0.6.4 with `pnpm release:doctor`, explicit unrelated hosted-workflow declarations & Swift-only release switch inventory (#351, #344).

### Fixed

- Orders Search shows Done above results to dismiss search before opening an order on iPad.
- Routed customer-to-order navigation through a typed route so nested customer screens no longer collide on String destinations.
- Dashboard cards and order rows use single-column, vertical layouts at accessibility text sizes.

### Changed

- Updated sign-in presentation with the approved green vertical mark, accessible
  system rounded wordmark, and compact focused state.

- Store address comes before email/password; existing 2FA follows credential verification (#352).
- Profile switching resets account views, push registration & selected store independently.
  Expired sessions invalidate only their originating profile. Unscoped notification taps open
  the app without navigating into a potentially different account's order.

- Sign-in follows the two-step admin login (#333): email + password first, then the authenticator or recovery
  code only for an account with a second factor. The old single-form login could not sign in a 2FA account.
- The store address accepts a bare domain (`yourstore.com`) and always uses https; plain http only for local dev
  servers. No `localhost` default.
- Aligned with the other Orthic apps: Swift 6 language mode, iOS 18 floor, `MARKETING_VERSION`, RightKitSwift
  pinned exactly at 0.8.1 (`bogusyogi/rightkit`); the session token now lives in RightKit's shared `SecretsStore`.
- iOS 26/27 design: TabView `Tab` API with the sidebar-adaptable iPad layout, tab bar that minimizes on scroll,
  Liquid Glass sign-in button.
- Removed all built-in store domains & associated-domain entitlements (#352). Merchants
  enter their own server address & choose credentials through their password manager.
- iPad supports every orientation (App Store validation requires it for multitasking).
- `NSSupportsLiveActivities` is declared on the app, which the order Live Activity needs.

- The app icon catalog now ships the complete RGB iOS icon set generated from
  the selected SellRight mark.

## [0.2.0]

### Added

- TestFlight release through RightKit's shared iOS recipe (`targets.ios` in
  `right-release.config.mjs`), version 0.2.0.

## 2026-07-17

### Added

- The first native SellRight Admin app: mobile order operations backed by the
  production admin API (`2a7f53c`).
- Push notifications and Dynamic Island Live Activities for order events, plus
  the four-theme system (`bfac16a`).

### Fixed

- Per-line refund construction now receives the order-line identifiers exposed
  by the API (`7be6ad6`).
