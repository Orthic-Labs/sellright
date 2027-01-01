# Changelog — SellRight web, API, and admin

Notable changes to the SellRight commerce API, storefront, and desktop-browser
admin. The native iOS admin ships separately and is tracked in
[`ios/CHANGELOG.md`](ios/CHANGELOG.md).

Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
Every user-facing feature, fix, security change, or operational contract change
must update the matching changelog in the same push.

## [Unreleased]

## 0.4.47 - 2027-01-01

- Fixed: the checkout's form stays in its place with a points programme and for shoppers abroad. The line "Earn n points" has its place from the first
  paint, and the pay-later line keeps one only for shoppers in the currency's own country, where Stripe offers such methods (#836).

## 0.4.46 - 2027-01-01

- Fixed: a page shown from an early copy (a browser fetched it before the tap) reads stock and prices when it is shown. The shop page took the values
  the edge had put into the copy, up to minutes old (#832).
- Fixed: a page with shop tiles reads stock again when the browser's Back shows it as it was left (#834).
- Fixed: the checkout's order summary no longer grows by 12 px when it is filled.

## 0.4.45 - 2027-01-01

- Fixed: the checkout's form stays where it is drawn first. The page knows from the server whether the store takes cards with Stripe and keeps the right
  places free for the wallet buttons and the pay-later line; the email field jumped by 76 to 123 px while the page built up (#828).

## 0.4.44 - 2027-01-01

- Added: in Chrome a product's page is fetched as the finger touches a plain link to it; name and picture are there about 0.3 s sooner on a slow phone.
  Only product pages, whose HTML holds no stock (#824).

## 0.4.43 - 2027-01-01

- Changed: a product tile is a plain link. The product's picture is there about 1.3 s sooner on a slow phone (#820).

## 0.4.42 - 2026-12-31

- Changed: the wallet buttons in the bag come about a second sooner. The bag asks for them as soon as the server has it instead of after a fixed 1.2 s,
  the element is made with the quoted amount, and a click on an add button marked `data-warm="cart"` (or `data-live-sku`) asks for Stripe's script (#811).

## 0.4.41 - 2026-12-31

- Fixed: at the checkout of a guest the wallet buttons, the pay-later line and the card form have a Stripe object each again. Sharing one (0.4.40) made
  them later in Safari's engine; it stays for a shopper whose details are complete when the checkout opens (#803).
- Changed: pages that may be stored at the edge leave the store packed with brotli, a few KB smaller (#809).

## 0.4.40 - 2026-12-31

- Changed: the wallet buttons, the pay-later line and the card form share one Stripe object instead of loading one each. At the checkout of a shopper with
  a saved address they are there a little sooner (#803).
- Fixed: on phones the account bar shows every entry; "Sign out" was cut off at the edge (#804).

## 0.4.39 - 2026-12-31

- Security: a mail login is only sent over an encrypted connection. A relay with a user name that offers neither TLS nor STARTTLS gets no login and no
  mail, unless it runs on the same machine. A password saved in the email settings has to be entered again when the server, port, TLS setting or user
  name changes. The Listmonk password, and any other login of an outgoing request, only goes to an `https` address (#795, #797).
- Fixed: the sign-in pages have no dead ends. "Email me a sign-in link" and "Reset it" say what they need when no address is typed; after signing up the
  mail can be sent again, or another address used (#784). Signing in with an address that is not confirmed yet says so and offers the mail again; it
  said "Security check failed" (#801).
- Fixed: a store whose identity names no address uses its storefront URL in its pages (#786).
- Changed: "Sign out" instead of "Logout", an own icon for passkeys, and clearer words where a store's app signs in (#790).
- Added: `~/platform/build-wasm` compiles a brand's WebAssembly once for the page and its workers, and `start.ts` beside a preloaded app runs as soon as
  it is there. `VITE_ACCOUNT_PASSWORD_NOTE` says what the account password is for; with it, sign-up asks for no names (#788).
- Changed: WebAssembly files are compressed at build time like the scripts (#781).

## 0.4.38 - 2026-12-30

- Fixed: signing in at the checkout no longer replaces a typed address or name with the saved one. A half-typed address stays as it is and is never
  completed from the saved one; an empty form takes the saved address as before (#779).
- Changed: the sign-in window over a page (checkout, account menu) offers everything the sign-in page does: Google, Apple, passkey, mailed link, sign-up
  and reset, and the passkey offer afterwards. `/login` is a second address of the sign-in page (#772).
- Fixed: the sign-in form no longer moves while the security check and Google's button load, not by the last 7 pixels either (#774).
- Added: `VITE_NO_OUTSIDE_SCRIPTS=1` builds a site whose pages load and frame nothing from another host, under a fixed strict content policy. Google
  sign-in then goes to Google's page and back (register `<origin>/sign-in/google/`); Apple sign-in, card forms and Turnstile are off (#773).
- Added: `/sign-in/app/` signs a store's own desktop or phone app in through the browser, after the customer's own press. Off unless
  `VITE_APP_SIGN_IN_PATH` names the store's account service (#777). The server decides
  who is asked, so the page comes finished (#781).
- Added: a customer who signs in on the way to the store's app goes straight back to it; one who has nothing there yet is led to the set-up page
  (`VITE_APP_SIGN_IN_SETUP`) and back. `/sign-in/app/new` shows the form for a new account first, with Google (#781).
- Added: `routes.json` `content[].preload` announces a brand's own app, scripts and WebAssembly, in the head of its page (#781).
- Changed: the build's file list (`q-manifest.json`) is no longer served (#781).
- Added: a brand layer may carry vendored files, each with a sha256 that compose verifies, and one content page may have its own opener, referrer and
  form policy in a build without outside scripts (#775).
- Changed: a page to return to after signing in may have an address of up to 2,048 characters (was 512) (#777).
- Fixed: a page with a stricter referrer policy of its own, such as a private gallery, kept the general one, because the HTML repeated that one (#777).
- Guard: customer ids are random and never reissued; a test fails when that changes (#776).

## 0.4.37 - 2026-12-30

- Changed: the sign-in page has its Google and passkey buttons from the start, and its code comes in one go. Far from the server they appeared
  seconds after the form (#769).
- Added: after signing in with Google, Apple, a password or a mailed link, a customer without a passkey is offered one, with one press. "Not now" is
  remembered in that browser; a sign-in on the way to the checkout is not interrupted (#770).
- Added: a store setting for the page customers go to after signing in (Settings > Customer sign-in), for shops whose accounts belong to an app (#766).
- Added: `/sign-in/?view=signup` opens the sign-up form (#765).
- Added: `auth.hostCookie` in a store's configuration names its customer session cookie `__Host-sr_cust`, for a shop that shares its parent domain with
  other sites. Turning it on signs customers out once (#768).
- Changed: Google sign-ins are checked by SellRight itself with Google's published keys. Google and Apple sign-ins accept an optional `nonce`;
  `auth.requireNonce` makes it required, for a storefront of your own that sends one (#767).
- Fixed: the account of a site that sells nothing no longer lists orders, addresses and rewards (#764).
- Fixed: a signed-out customer who opens a page of the account comes back to it after signing in (#766).

## 0.4.36 - 2026-12-30

- Changed: for a shopper who comes from the bag the wallet buttons and the pay-later line come before the card form again. That form is locked until
  email and address are filled in, and loading it first made late what is seen at once. With the details filled in it still starts at once (#761).

## 0.4.35 - 2026-12-30

- Changed: once the wallet buttons in the bag are ready, the browser fetches the checkout's own code. In Safari, which did so only after the tap on
  Checkout, the card form comes sooner on a slow line. Nothing is fetched on a page that is only looked at, nor with Save-Data (#759).

## 0.4.34 - 2026-12-29

- Fixed: Stripe's form has a separate billing address with its last digit. A shopper who went on to the card at once found the ZIP there empty (#756).
- Fixed: a postcode, street or city typed in the half second after the country was changed stays what was typed. The checkout took the old values back
  without showing them, called the new postcode invalid and kept the payment locked (#754).
- Fixed: Stripe's form is told about the billing address when it changed, no longer on every keystroke in the checkout (#751).
- Fixed: on phones the text of the licence shop pages keeps its distance from the screen edge (#752).

## 0.4.33 - 2026-12-29

- Changed: at the checkout the card form comes about a second sooner for a shopper who comes from the bag. The browser holds Stripe's files then, so the
  form no longer waits for the wallet buttons, and the pay-later line comes after the form. A first visit loads as before (#749).

## 0.4.32 - 2026-12-29

- Changed: `GET /v1/admin/licenses` gives `licenseKeyEnd`, the last four characters of each key, instead of `licenseKey`. The new
  `POST /v1/admin/licenses/:id/key` gives the whole key to a person who may issue licences and records it in the audit log; agents cannot use it (#746).
- Changed: the social accounts in a store's identity have to be web addresses (`https://` or `http://`). Anything else is refused when saved, and what an
  older version stored is left out of the shop (#746).

## 0.4.31 - 2026-12-29

- Changed: every store has its own folder for download files, `DOWNLOAD_DIR/<store id>/`, and a release names a file in it or a web address. An installation
  with one store may keep its files directly in `DOWNLOAD_DIR`. One with several stores has to move each store's files into that store's folder; until
  then the engine refuses them and says so in its log (#744).
- Changed: what the preview of an unpublished store shows, sitemaps and robots.txt included, is always answered with `private, no-store` (#744).

## 0.4.30 - 2026-12-29

- Changed: the admin's standard look is neutral, light or dark after the computer's setting, with a sidebar that follows the page. Whoever picked one of
  the four earlier palettes keeps it (#741).
- Added: Appearance, by name in the top bar, in the account menu and in the quick search: light, dark or automatic, the site's own color or any other one,
  five backgrounds, and the sidebar. A chosen color stays readable: SellRight adapts the text on it and in it. The choice is saved for the person and is
  there in the next browser (#741).
- Fixed: the chosen look was painted only after the admin had started, because the security policy refused the script that sets it earlier (#741).

## 0.4.29 - 2026-12-28

- Added: a private Cloudflare R2 bucket with one key. The setup and Settings, Picture storage open Cloudflare's page for a new key with the permissions
  filled in; SellRight then makes the bucket, lets the admin send files to it, works out its access key and tests it. A bucket that the public can read, at
  an r2.dev address or a domain of its own, is refused. Amazon S3, other services and keys for one bucket keep their form (#738).
- Changed: the first setup shows the example site with real photographs instead of drawings, and says that publishing comes next. The checklist on the
  home page starts with "Your site is not public yet" (#739).

## 0.4.28 - 2026-12-28

- Faster: the admin's order list filtered by payment or shipping status. With 100,000 orders the shipping filter takes 0.4 to 0.6 seconds instead of 2 to
  2.5, the payment filter 0.2 to 0.3 instead of 0.7 to 1 (#736).
- Updated: vite 8.4.6, knip 6.58.0 and, in the admin, lucide-react 1.96.0.

## 0.4.27 - 2026-12-28

- Fixed: a page that is open while a shop is updated goes on working. Pages name their scripts by content and an update replaced them all, so what the
  page had not loaded yet, such as the bag, was dead. The page server now keeps the files of earlier versions for 8 days, in a folder of its own
  (`SELLRIGHT_KEPT_FILES`; the installer and the Docker setup set it). It starts to help with the update after this one (#734).

## 0.4.26 - 2026-12-28

- Faster: a tap made before a page's code has arrived no longer shares the line with pictures out of sight. They stop at the tap and load as soon as the
  code is there, after 3 seconds at most or at a scroll. On a slow phone the bag, tapped as soon as the shop page shows it, opens after 1.7 seconds instead
  of 2.1 (#730).
- Smaller: the first tap in a shop whose tiles add to the bag no longer downloads the code of the content pages or the shop page's own styles, about 7 of
  178 KB on one shop (#732).

## 0.4.25 - 2026-12-28

- Fixed: an order paid through Stripe is confirmed within about 20 minutes when the shopper closed the page before it could confirm and Stripe's webhook
  did not arrive. The recovery job asked only the other providers; a Stripe order waited for the clean-up of unpaid orders, which is off by default (#726).
- Faster: a tap on Add to bag as soon as a product page shows it no longer fetches one last small file on its own. On a slow phone the slowest of 18
  such taps opened the bag after 2.3 seconds instead of 2.55 (#728).

## 0.4.24 - 2026-12-28

- Fixed: a tap in the first seconds, before a page's complete stylesheet has arrived, no longer makes the browser fetch it ahead of the scripts that tap
  needs; it took up to 0.2 seconds longer in 0.4.23. If the tap changes the page in that time, the page keeps its styles (#724).

## 0.4.23 - 2026-12-28

- Faster: a page kept by the edge cache carries only the styles it can use, not those of every other page. It is about a fifth smaller, and a tap on a
  product or the bag no longer waits for the browser to apply the complete stylesheet, which now happens while the page loads (#427).
- Fixed: at the first tap or key press the complete stylesheet no longer overrides a page's own styles. Widths and line heights of such a page could
  change at that moment (#721).
- Changed: product pages state the price in their structured data for search engines without a setting. A shop that does not want that sets
  `pdp.priceInJsonLd` to `false`; `deploy/edge-conformance.mjs` then needs `--no-price-in-jsonld` (#720).
- Added: `prefetchShopWhenQuiet()` in `~/platform/views` for a shop whose links load whole pages: it loads the HTML of `/shop/` early, once, after the page has gone quiet.
  No scripts run and nothing changes for a shop that does not call it (#722).

## 0.4.22 - 2026-12-27

- Fixed: a tap on a plain product link, one that loads the whole page, no longer asks for answers only the router's own page changes use. They made
  such a tap about 50 ms slower on a slow phone (#716).

## 0.4.21 - 2026-12-27

- Faster: a tap on a product. The first touch asks for that page's own data together with the question which page it is, instead of one after the
  other (#714).
- Changed: after a tap a shop's tag manager container waits 1.5 seconds, so it does not share a phone's slow line with the page or the bag the tap
  asked for. A scroll or a key still starts it at once. A page left by a full page load within that time is not counted (#714).

## 0.4.20 - 2026-12-27

- Fixed: the card form is there at once after "Change details" on a shop that takes cards through Stripe. It said that it could not load, because it was made
  for the order that had just been cancelled (#712).
- Fixed: on a phone the checkout form no longer moves twice while the wallet buttons and the pay-later line load above the screen; they keep their
  place until they have their height (#711).

## 0.4.19 - 2026-12-27

- Fixed: a card payment the gateway gives no clear answer to is no longer called declined, which invited a second payment. A lost
  answer is asked for again with the same request, so the card is charged once; if the shop does not know the outcome yet, the page
  says that it is checking and confirms by itself. Meanwhile the engine starts no other payment for that order, Stripe included (#708).
- Fixed: once an order is placed its address and email are locked in the checkout. "Change details" takes the unpaid order back, keeps
  the bag and lets the shopper place it again. Changes used to be typed in and ignored (#708).
- Fixed: an order gets the address the form shows. One edited right before "Pay", or made incomplete, used to go out as it was before (#708).
- Fixed: the measurement tag no longer sees private addresses: not the receipt token of a confirmation page, and it does not load on
  password-reset, sign-in-link, order-lookup and order pages (#708).
- Fixed: order lookups count per visitor, "Back" after a bag link no longer replaces the bag, and the measurement endpoint's limit no
  longer trusts a header the browser sets (#708).
- Changed: the checkout asks for Stripe's script about a second sooner on a slow phone (3,047 instead of 4,144 ms on a copy of a real shop). The
  order summary no longer waits for the account pages' code (#684).
- Fixed: in the admin, an amount or exchange rate typed with a decimal comma is refused; it was saved as a hundred times the shipping rate, or as a
  rate without its decimals. A custom shipping amount that is no number no longer counts as no shipping (#707).
- Fixed: each browser tab of the admin keeps its own store. Switching stores in one tab no longer sends another tab's changes to that store (#707).
- Fixed: stock typed in the inventory list or on the bulk stock page is saved only over the number that was shown; if it moved meanwhile, the new
  number is loaded first. The API takes `expectedOnHand` for a bulk write and an adjustment, and `expectedBalance` for a gift card (#707).
- Fixed: loyalty points, a gift card, its balance, a stock adjustment and a manual order count once when they are sent again after a lost answer.
  The refund, shipping and cancel dialogs say so when the outcome is not known, and load the order again (#707).
- Fixed: bulk store credit refuses an amount with a comma; `1,500` was issued as 1 (#707).
- Fixed: the NMI chargeback secret is stored for the keys it is shown for; the link to an affiliate's dashboard leads to the shop, not to the
  admin; saving one card on the SEO page keeps what is typed in the other, and half-filled numbers there and for SheerID are named; choosing a
  mail provider fills in its server; the order export does not replace settings it could not read; Enter in the search opens no result of the
  text before (#707).
- Fixed: the blog editor keeps what is typed while a picture uploads or a save runs, asks before unsaved text is dropped, and shows the current text when a
  post is opened again. "Leave blank to publish now" sets the time, and a create sent again after a lost answer makes one post (#709).
- Fixed: receiving a delivery again after a lost answer counts it once, option values somebody else set meanwhile are not removed, and changing the
  prefix of the order numbers leaves the next number alone. The API takes `expectedIncoming` and `expectedOptionIds` (#709).
- Fixed: the license checkout takes buyers from every country and asks for a postal code only where there is one (#709).
- Fixed: a customer has one default shipping and one default billing address, and chooses them; every saved address used to become the default. Saving the
  profile no longer replaces its phone number with the address's, and a failed save says so (#709).
- Fixed: a checkbox that is not ticked is visible everywhere in the storefront; "Remember me" and "Use points" showed only their text (#709).
- Fixed: the shop search shows the latest search, also after the in-stock switch; another variant asks for the pre-order consent again; the affiliate page names
  the affiliate's own rate (#709).
- Changed: a new agent token, another role and signing somebody out everywhere ask first; a picture removed from a gallery can be put back (#707).
- Fixed: the container install with Caddy sends `Strict-Transport-Security` (#707).

## 0.4.18 - 2026-12-27

- Security: customer accounts. Proving an e-mail address for the first time ends what was set up on the account before, unless that is done in
  the browser that is signed in to it; a new password ends every open sign-in, reset and address-change link; a sign-in code stops working after
  eight wrong guesses (#701).
- Security: a cart is tied to an account only by that account's own session, not by its e-mail address (#701).
- Security: limits on repeated attempts count an IPv6 network as one address on every public route (#702).
- Security: invitations sent by a manager end when that manager is removed or loses the right to invite (#702).
- Security: a product that is not published cannot be put in a cart or bought through its SKU; the collections list and sitemap leave out a gallery
  inside one that is not published (#703).
- Fixed: a licence now ends when the order is refunded at the payment provider's own page or charged back, and an App Store refund counts when it
  arrives before the purchase is linked to an account (#704).
- Fixed: two refunds of the same amount on one payment, one made at Stripe's dashboard, are both recorded; repeating the commit of an order change
  no longer hides a later attempt at its refund (#704).
- Fixed: a subscription's first invoice in another currency than its order is held for review; a payment that belongs to another order is refused
  without keeping its reference (#704).
- Fixed: when a pre-order product goes into normal sale, the units still owed are reserved (#705).
- Fixed: deleting a cancelled order for good no longer counts its discount as used again (#705).
- Fixed: a tracking number typed with spaces is recognised as the one the warehouse sends; two tracking imports of the same orders no longer block
  each other (#705).
- Fixed: a webhook whose delivery was cut off is sent again after two minutes (#705).
- Fixed: `sellright update` after an interrupted update finishes it and opens the shop again (#705).
- Fixed: a tap on Add to bag right after the first scroll is as fast as in 0.4.16 again. On a page with its own add button, a scroll no longer
  loads the bag's code quietly ahead of the tap (#700).
- Changed: CI fails on a known vulnerability in code the engine calls.

## 0.4.17 - 2026-12-27

- Changed: from a product list to a product, and opening the bag, on a slow phone (#427). The router's question for the page goes out at the
  touch; the first scroll of a list loads the product page's code quietly; the page's styles are one file for both of its addresses, not two of
  which the wrong one was loaded ahead. The bag's code is loaded ahead for a shopper who has something in it or has begun to scroll. A page that is
  only looked at loads no more than before. On a copy of a real shop: product text 886 to 754 ms (after a scroll 873 to 624), its picture 1,403 to
  1,023 ms (1,170 to 851), a filled bag 553 to 246 ms, an empty one 499 to 489 ms (461 to 212).
- Fixed: a tap on a product loaded its picture twice, once as a 1600 px PNG nobody saw (#427).
- Added: private client galleries (#699). A gallery can have a private link, made on its page in the admin: a client opens it while the gallery
  stays off the site. A new link ends the old one. The page is kept out of caches, the sitemap and search engines, and its address goes to no
  analytics tag. Migration 0133 adds a column; the previous release does not mind it.
- Fixed: leaving the card form or the wallet buttons while Stripe was still loading them could end in an uncaught "This Element has already been
  destroyed" when that loading then failed (#687).
- Fixed: `deploy/edge-conformance.mjs --license` for a shop with the license flow, which sends no early-read header (#697).
- Fixed: links to the shop, contact, account and other pages, and the shop and collections in the breadcrumbs that search engines read, went
  through a redirect. They name the final address, and a test keeps it so (#694).
- Security: the storefront's lint refuses HTML written as text outside the few files that make or clean it (#695).

## 0.4.16 - 2026-12-27

- Fixed: with Klarna or Afterpay the checkout's payment form asked for the name, email address and phone again. It gets them from the checkout,
  and Link is no longer offered inside the form (it stays a button above it), so Klarna and Afterpay open without fields of their own (#691).
- Fixed: "Finish your order" opened the card form without the address, and a missing ZIP code was reported as "try a different card". The form
  is filled from the order, and what is wrong with a field is said as it is (#691).
- Added: `pdp.priceInJsonLd`, a setting per shop (off by default) that keeps the prices in the structured data of cached product and shop
  pages, for search engines. Stock is never in it, and a change of the price empties the pages from the cache (#692).
- Fixed: the pay-later line of the checkout comes into a place that is kept for it, instead of moving the form down (#687).
- Fixed: when something above the checkout's form appeared during a press, at the top of the page, the press could still be lost. What is being
  pressed is held in its place now, in every browser (#687).
- Fixed: every change of the country made the checkout's pay-later line again. It is told the new country instead (#687).
- Fixed: on a device without a wallet the room of the wallet buttons stayed empty in the checkout when the shipping price arrived late (#687).

## 0.4.15 - 2026-12-27

- Fixed: a payment by Klarna, Affirm, Cash App Pay or another Stripe method that leaves the shop, and that was refused or cancelled, came back
  to a page that said the order was confirmed. No order that is unpaid is shown as confirmed any more: the page says at once that the payment
  was not completed, or that it is still being processed, and then changes by itself (#689).
- Security: the keys of Listmonk and SheerID that are saved in the admin are sealed like the payment keys, no longer kept in the shop's
  settings. Keys that are still there, a shop's own Turnstile key among them, keep working; `sellright-engine store-keys` lists them, and
  `store-keys --apply` seals them and takes them out of the settings (#685).

## 0.4.14 - 2026-12-26

- Fixed: on an iPhone the checkout's form jumped by up to 60 px about a second after the address was complete, and a press at that moment was
  lost. The pay-later line above the form was taken away and made again after every change of the address or the total; it is made once now.
  Where the browser does not do so by itself (WebKit), the page also keeps the form in its place when something above it changes height (#682).
- Fixed: Stripe's card form began to load only once it was scrolled into view, and a press on PLACE ORDER before it was ready did nothing. It
  loads once the wallet buttons are there, at the latest when the address is complete, and the button says that the form is loading until it
  can be used (#682).

## 0.4.13 - 2026-12-26

- Changed: saved views of the order list belong to the person and follow them to every computer. Views saved in a browser before are taken
  along the first time the list is opened there (#646).
- Added: when requests wait a second or more for a database connection, the engine says so in its log, once a minute for each pool, and counts
  it in `sellright_db_pool_long_waits_total` (#647).
- Fixed: when a new connection to the database timed out, a request could be answered with "internal error". It is told that the service is busy
  and may be repeated, as in every other case of a slow database (#647).
- Changed: read-only staff and agents see the last four characters of a gift card's code, not all of it (#276).
- Fixed: the API description left out fields that sign-in, `/v1/admin/me`, coupons in the cart, order lines and payment attempts have always
  had. Every answer of the engine's tests is now compared with it (#647).
- Tests: every admin route is asked by nine kinds of caller, from the installation's administrator to the owner of another store, and
  `engine/internal/compose/testdata/access.txt` lists who gets in (#276).

## 0.4.12 - 2026-12-26

- Fixed: a press in the checkout could be lost, for example on "Use different billing address", because the page scrolled to the payment
  section by itself as soon as the address was complete. The page now stays still while the shopper is in a field or has just pressed
  something, and an automatic scroll stops at the first press, key or wheel (#679).

## 0.4.11 - 2026-12-26

- Added: a picture in a gallery can be sold. "Sell this picture" in its menu makes a draft product with the picture; once that product is on
  sale, visitors find it under the picture. A site that does not sell shows nothing of this (#584).
- Added: orders, products and customers can be sorted by their column headings. The whole list is put in order, not only the page on screen;
  API callers can send `sort` (#646).
- Fixed: Ctrl+K, or a click on the search box, right after a page opened did nothing. The quick search now opens as soon as it has loaded (#646).
- Changed: all dialogs of the admin have the same frame, title, place and button size (#646).
- Fixed: in the dark themes the busy sign on a button was white on a light button and could hardly be seen (#646).
- Fixed: ten kinds of "too many attempts" answers named the wait in their text only. All of them send `Retry-After` now (#647).
- Changed: SellRight is tested on PostgreSQL 19 as well as 17 with every change. New installs stay on 17 (#571).

## 0.4.10 - 2026-12-26

- Fixed: when two people edited the same settings, shipping method, tax rate, discount, collection, points or review settings, the second save
  silently replaced the first. The second person is now told, and nothing is overwritten. API callers can send `expected` with the values they
  read; a request without it works as before (#647).
- Fixed: the installer was silent while another program was installing packages or a download stood still. It now names what it waits for, says
  every half minute what is running, and drops a stalled download and tries again (#676).
- Fixed: an App Store renewal or a reversed refund made a license active again that staff had revoked. It stays revoked until staff restore it,
  with the time paid for in between (#510).
- Changed: all admin menus work with the arrow keys, Home, End and Escape (#646).
- Changed: the admin no longer offers staff pages that only owners and managers can use; Account credit appears once it is granted (#646).
- Fixed: on a tablet the stock page cut product names to one letter and hid the save button. It shows cards up to 1200 px now (#646).
- Changed: every admin page has the same name as its menu entry (#646).

## 0.4.9 - 2026-12-26

- Added: a customer whose return is declined gets an email. Staff can write the reason the customer reads, or decline without an email (#664).
- Fixed: moving to a product, article or content page inside a shop with pages of its own showed the base page until a reload (#669).
- Fixed: the license checkout sent an order without the state that US, Canadian and some other addresses need, and filling it in after the refusal
  did nothing. The page now names what is missing and goes on once it is there (#674).
- Changed: the browser tests of shops with their own pages, of the license checkout and of the stock settings run in CI (#669).

## 0.4.8 - 2026-12-26

- Fixed: on a phone the message after a failed add to cart was below the screen on the product page, so the tap seemed to do nothing. The page now
  brings it into view (#671).

## 0.4.7 - 2026-12-26

- Fixed: on a brand's own shop and product pages a failed add left the cart open on "Your cart is empty", over the message. The cart closes now, as
  on the base product page (#668).
- Fixed: a refused quantity change, removal, coupon removal or "Edit cart" jumped back without a word. The cart now says why, and after too many
  requests also when to try again (#668).
- Changed: the 60 cart requests a minute count per cart instead of per address, so shoppers behind one address (an office, a mobile carrier) no
  longer spend each other's. An address has a ceiling of 300 a minute over all its carts, and 60 for requests without a cart (#668).

## 0.4.6 - 2026-12-26

- Fixed: order tracking still listed a line by its variant alone. 0.4.4 taught the page to name the product, but the name was dropped before it got
  there (#657).

## 0.4.5 - 2026-12-26

- Added: a customer's return request mails the store's contact address, with the articles, the reason and a link to Returns, and sends the customer a
  receipt. Before, staff only found it when they opened the admin (#663).

## 0.4.4 - 2026-12-26

- Changed: a payment reads "Paid with Visa ending 4242" on a customer's order page, in order tracking and on the confirmation page, instead of the
  gateway's name and state; tracking writes the day as the rest of the site does (#661).
- Fixed: an address card shows the postal code and no empty phone line; a long email address wraps in the account overview; the mails of the contact form
  quote the subject as the form shows it. A brand's own contact form should send its labels too: the text it sends is what the mail says (#661).
- Fixed: in a customer's address book Edit could say "We couldn't find that address" and Delete could fail without a word, depending on which part of the
  page loaded last. A delete the shop refuses now says so (#659).
- Fixed: order tracking listed a line by its variant alone ("Medium - Cloud white"); it now names the product too (#657).

## 0.4.3 - 2026-12-26

- Fixed: product photos did not load in a signed-in customer's order list and on the order page, and the first lines of an order kept the grey bars of the
  loading state behind their text (#654).

## 0.4.2 - 2026-12-26

- Fixed: after a declined card a shopper could not pay with another one in a store that takes cards through Stripe. The second press sent nothing and
  the button stayed on "Processing" until the page was reloaded. It now pays the same order, and an error from Stripe always gives the button back
  (#652).
- Fixed: when an order page cannot be read, the shopper gets a plain sentence instead of the raw error, and a failed connection no longer reads as
  "Order not found". On the password page a refused link says so and offers a new one; a password that is too short is no longer headed as a
  problem with the account (#650).

## 0.4.1 - 2026-12-26

- Changed: the first setup is one screen of its own, without the admin's menu around it: kind of site, name and currency, with a drawing of the
  site that follows what is chosen. The preview link is on the dashboard now, next to Publish (#649).
- Added: the first setup can connect Cloudflare and, for a portfolio, the private bucket for original pictures. Both can be left for later (#645).
- Fixed: switching off a gift card, a webhook endpoint or a tax zone asks first; one click on the badge did it. The labels on those forms belong
  to their fields, a collection opens from the list with the keyboard, and Escape no longer closes a dialog whose save is still running (#646).
- Changed: the mail job goes on until its queue is empty, for up to 45 seconds a minute, a batch per store in turn. It sent at most 50 mails per
  store and minute after a large import (#563).
- Changed: importing tracking numbers finds an order by its code's index; it read every order of the store for each row (#563).
- Fixed: the reference sent to NMI keeps the part that tells two attempts apart, also for an order code of 56 characters or more. SellRight's own
  codes are shorter (#476).

## 0.4.0 - 2026-12-26

- Added: a portfolio can sell. The first setup and Settings ask whether the site is a shop or a portfolio, and a portfolio has a checkbox
  "I also sell prints, downloads or other products". It adds a shop, a cart and a checkout to the portfolio, which keeps its home page and its
  galleries; the admin shows the shop's pages again. Before, a portfolio that sold became an ordinary shop. The API calls such a site
  `portfolio: true`; sites that sell nothing are portfolios as they were (#635).
- Changed: the hosted demo has one address for every kind of site. A bar on the site and on its admin turns both into a shop, a portfolio or a
  portfolio that sells prints, and each keeps what the visitor changed. `demo.sellright.cc/?site=portfolio` opens it as a portfolio (#636).

## 0.3.10 - 2026-12-26

- Fixed: the checkout's card form is given the ZIP and the rest of the address the card is billed to, once that address is complete; it only ever
  got the country, so the shopper was asked for the ZIP again. "Use different billing address" decides which address that is (#633).

## 0.3.9 - 2026-12-26

- Fixed: the plain-text part of every mail showed `&`, `<` and `>` as `&amp;`, `&lt;` and `&gt;`, so a link such as "Pay the balance" opened
  without its last parameter in a mail program that shows that part. The formatted part, which nearly every program shows, was and is right (#539).
- Fixed: when Stripe's card form could not load, the checkout destroyed it before Stripe did, which raised an uncaught page error. The message and
  "Try again" are unchanged (#613).
- Changed: far pages of the admin's order list open quickly in a store with many orders. The database worked out every column for all the orders
  before the page as well. With 100,000 orders page 1,000 now takes 0.01 s instead of 1.8 s, and the first page 9 ms instead of 51 (#573).

## 0.3.8 - 2026-12-26

- Changed: a shop page whose tiles add to the cart themselves loads the code for that after the page has loaded, or at the first press on such a
  button; a listing without them loads nothing extra. A brand's own parts of the cart load together with the cart. On a slow phone the cart
  opens sooner after an add from such a tile (#617).

## 0.3.7 - 2026-12-25

- Fixed: the storefront's server sent scripts and stylesheets uncompressed although the build keeps a compressed copy of each; the build had put
  the two file handlers in the wrong order. It now sends that copy (brotli or gzip) (#624).
- Changed: built files (`/build`, `/assets`, `/fonts`) no longer carry the page's security policy and other headers that only a page needs, about
  1.6 KB on each of some fifty small files. They keep `X-Content-Type-Options: nosniff`; pages and every other answer are unchanged (#624).
- Changed: the first touch on a product page no longer loads the checkout's code with the cart's, and loads the page's own code with it. On a slow
  phone the cart opens about 0.8 s sooner after "Add to cart" (#617).

## 0.3.6 - 2026-12-25

- Fixed: an "Add to cart" tapped before a product page's scripts had loaded could be lost, most often when the shopper had a cart already. The add
  ran a moment before the page had taken in the options tapped with it. A tap now also keeps what it was for: another option tapped after it no
  longer changes which item is added (#621).
- Changed: the first such add of a shopper without a cart is sent at once by the page's small early script, which shows "Adding…" and then
  "Added". The page takes that same request over, so the item is in the cart once. The server and the page's live stock read decide as before;
  pre-orders, backorders and existing carts wait for the page. The cart itself still opens when the page's scripts have loaded (#617).
- Added: a brand's own view can use both: `data-early-add` on its add button, and `onAddToCart$(tappedSku(event))` (#617).
- Fixed: with the edge reads Worker, a page could take a live answer (price, stock, checkout summary) before the browser had received all of it.
  The answer was then unreadable, and the page showed it seconds later or reported a failed check. It now waits until the answer is whole (#622).

## 0.3.5 - 2026-12-25

- Changed: a brand's own product page shows its price before the page's scripts have loaded, like its shop page: the page marks the empty price with
  `data-price-pending` and `data-price-key`. Cached pages only; a sale or pre-order price is left to the page (#619).
- Fixed: `/galleries/` of a store that is not published yet shows the closed-shop page (404) like every other page. It answered 500 (#618).

## 0.3.4 - 2026-12-25

- Changed: on cached pages price and availability show as soon as the page's live answers are in, before its scripts have loaded: sold-out
  cards on the shop page; the price, the options and the Sold Out state of a product page. An option or "Add to cart" tapped that early shows
  at once, is kept, and is judged by the page's own live stock read. A brand's own view can use it with `data-live-sku`, on pages that are not
  cached too. Nothing is stored, and a failed read still says nothing (#615).
- Fixed: a long option name wraps. It made the product page wider than a phone, which pushed the menu button off the screen (#615).

## 0.3.3 - 2026-12-25

- Fixed: in the license flow the page for an unknown address shows the app of its own host. The framework's built-in page was drawn once and
  then served to every host (#609).
- Changed: a brand's own shop page can show its prices before the page's scripts have loaded, as the standard shop does since 0.3.1. The page
  marks an empty price with `data-price-pending` and `data-price-key` (`<product key>` or `<product key>|<option group>=<value>`). Prices only;
  a sale or pre-order price and availability are still left to the page (#611).
- Fixed: a Stripe payment form that failed to load is taken down once and not touched again. A second failure report (leaving the checkout) or a
  later change of country threw "This Element has already been destroyed" (#613).

## 0.3.2 - 2026-12-25

- Fixed: an agent seat made before the store has an owner no longer counts as one. The setup link works, and the claim hands over the prepared
  store instead of making a new, empty one (#607).

## 0.3.1 - 2026-12-25

- Changed: on a slow phone the shop page shows prices as soon as the live listing has been read, before the page's scripts have loaded (0.45 s instead of 3.6 s in a test at 150 ms, 1.6 Mbps and a CPU slowed four times). Cards with a sale or pre-order price, and availability, appear as before (#601).
- Fixed: the "page not found" and "forgot password" pages use the store's own page colour (#601).
- Fixed: the demo's pages use the store's own name, and the portfolio demo is a portfolio instead of an empty shop (#605).

## 0.3.0 - 2026-12-25

- Added: an owner can connect Cloudflare in the admin (Settings, Cloudflare). A link opens Cloudflare's page for a new key with the three
  permissions filled in: read the zone, read DNS, clear the cache. SellRight finds the zone of the store's address, tries the key and only
  then saves it, encrypted. From then on a change in the store clears the changed pages at Cloudflare. A zone in the server's
  configuration still wins, and nothing changes for stores that use one. `GET`, `PUT` and `DELETE /v1/admin/cloudflare/settings`;
  migration 0131 allows the new kind of key.
- Added: the demo serves a portfolio at a second address, `portfolio.sellright.cc`, with drawn landscapes. Visitors of both demos can
  rename, hide, nest and order collections and choose covers.
- Added: collections and galleries have an order of their own. The admin lists each one under its parent and can move it, or sort by name or by
  the date in the names, newest first. `PUT /v1/admin/collections/reorder` takes every collection of one parent. Until ordered, they are
  listed by name as before, and new ones come after the ordered ones. Migration 0130 adds `collection.position`.
- Added: the first setup asks whether the site is an online shop or a portfolio. A portfolio is not asked for a currency, and its admin shows
  Galleries instead of Collections and leaves out orders, products and other pages that only a shop needs. A site that sold before keeps
  its orders in the menu. `stores[].selling` is `false` in the admin's sign-in answers for such a site.
- Added: a store can keep the untouched file of every new picture in a private S3-compatible bucket of its own (Settings, Picture
  storage). The browser sends files of up to 100 MB straight there, and visitors get versions of up to 2048 pixels. Files of unfinished
  uploads are removed after a day, those of deleted pictures after 30 days. An owner can download the original from the gallery. New
  gallery pictures can get a watermark. Files that are in the bucket already can be imported, and a check lists missing originals. Without a
  bucket nothing changes. Guide: `docs/guides/picture-storage.md`. Migrations 0127 to 0129.
- Changed: the storefront loads the framework's script after the page's main image (or on the first interaction). Largest Contentful
  Paint on a phone is 0.1 to 0.4 s earlier, and live prices and stock on a slow phone appear at the same time or up to 0.5 s earlier.
- Changed: the home page of a site that does not sell opens with the first gallery's picture across the whole width; the other galleries
  follow as a wall, and it ends with a link to the contact page. The owner chooses the opening picture by the order of the galleries. Without a
  tagline of its own such a site says "Galleries and pictures." instead of "Quality products, delivered."
- Changed: the storefront is on Qwik 2.0.0-rc.6 (was rc.3).
- Fixed: a storefront form that is sent while no script runs no longer puts its fields in the page's address.
- Fixed: a store behind HTTPS refused forms sent without scripts and its own shopping events with 403, unless it ran with
  `SELLRIGHT_TRUST_FORWARDED_HOST=1`. It now accepts what the shop's configured address sends.
- Fixed: taps, typed text and form submits made before that script has run are kept and carried out once, in
  the order they were made. If the script never loads, the page says so and offers a reload.
- Fixed: in the admin, "Test connection", "Cancel" in the identity check and other secondary buttons looked like plain text, and the cards
  of the Email and Picture storage pages touched each other.

## 0.2.0 - 2026-12-25

- Added: a brand's own header (`shell.header`) is told whether the store shows galleries (`hasGalleries`) and whether it sells
  (`selling`), so its links can follow the store's settings.

- Added: a store can stop selling (Settings, "This site sells products", or at the first setup). Its home page then shows the
  galleries, there is no shop, cart, checkout or product page, and it can be published without a payment method. Orders taken
  before can still be read, paid and refunded.

- Added: photo galleries on the storefront. `/galleries/` lists them and `/galleries/<slug>/` shows the pictures, 60 to a page,
  with a viewer for keyboard, touch and mouse; without scripts a picture opens by itself. The menu links to them once a shop
  has one. They have a sitemap that names their pictures (`sitemap-galleries.xml`), and a change purges the pages it shows on.
- Changed: a collection that has pictures and no products is listed in the gallery sitemap instead of the collection sitemap.

- Changed: an uploaded picture also gets smaller versions, and the built-in web server sends the one a page asks for
  (`?preset=`). Pictures uploaded earlier are served as before.

- Added: the admin's collection page has the collection's pictures: upload several at once, order them, choose the cover, remove.
  A collection can be renamed, described, put inside another and hidden from the shop there.

- Added: collections can hold pictures that are not products, in an order (`/v1/admin/collections/:id/assets`), and the shop API
  answers with galleries (`/v1/shop/galleries`, `/v1/shop/galleries/:slug`): the pictures, the galleries inside and a cover. The
  admin and storefront pages follow.

- Changed: dependencies are at their latest releases: Go 1.27.5 (0.1.2 was built with 1.27.0), Node 26.15.1, pnpm 12.30.1
  and the packages. `pnpm audit` reports nothing.
- Changed: the shop, collection and search lists and the admin order list read less of the database for each page. On 1 vCPU and
  2 GiB with 100,000 orders under mixed load, their p95 fell by a third to four fifths (`docs/perf/`).
- Added: `productPage.preloadImage` in `routes.json`; `false` skips the preload of the catalog image for a product view that
  leads with its own photo.
- Fixed: order tracking shows "Order number" in the empty field, not one store's number format.

- Added: an optional Caddy profile in `compose.yaml` that does HTTPS, with certificates it obtains and renews itself.
- Added: a guide for building a storefront with a coding agent.
- Fixed: Sezzle is offered only by stores it can serve: with an https address, selling in US dollars.
- Changed: publishing is refused when the live keys or the mail settings changed after their last test.

- Changed: a store can be published only when shoppers can pay real money at checkout: at least one method is on, runs on live
  keys and has all of them. Test mode is for the preview. Stores that are open already stay open.

- Fixed: a mistyped password in "Confirm it's you" is said there instead of reloading the admin, and a stopped server behind a
  proxy reads as unavailable, not "HTTP 502".

- Fixed: the claim link no longer loses its token on first load; first-run forms keep what was typed and explain each error.
- Fixed: a server that does not answer is shown as unavailable, not as signed out.
- Changed: the setup checklist separates required, recommended, to check yourself and not needed, and tells tested from only
  set. A refused publish names what is missing.
- Fixed: payment keys can be tested before saving; Sezzle's two keys can be replaced together. Test and wallet results show
  only for the keys they belong to.
- Fixed: the onboarding preview never links to the admin or another store's shop.
- Changed: orders and inventory show as cards on phones; the menu drawer keeps keyboard focus.
- Changed: settings sections have their own addresses; the base tax rate is on the Taxes page.
- Fixed: failed reports no longer look empty.
- Added: `sellright status --json`, `sellright update --check --json`, `sellright preflight [--json]` and `install --no-input`, for
  scripts and agents. They change nothing and print no secret (`docs/runbooks/installer-answers.md`).

- VeraCore replies are read as XML. An answer that is cut off, too long or not XML stays unknown: an order is not marked
  accepted or refused from it, and stock is not counted from half a list. Stock levels and packages with namespace
  prefixes or attributes are read, and CDATA and character references are decoded.
- Install docs: the Docker images are private and need a login; a verify-before-running installer path, Compose HTTPS,
  backup, update and restore steps, and complete local development steps. The outdated `deploy/.env.example` is gone.
- A new installation's shop is closed to the public from its first start, not only once its owner has claimed it.

- The built-in web server answers the app licence routes, the update feed and the Apple associated-domains file on both the
  admin and storefront domains; before, it answered them with a web page.
- An unpublished store shows a "Not open yet" page on every address without server errors.
- Product image zoom works with the keyboard and screen readers.
- Fixed: licences created at the same moment keep one order in the admin list.

## 0.1.2 - 2026-12-24

- SellRight is open source under the Apache License 2.0. The `LICENSE` file, and so the 0.1.0 and 0.1.1 archives, still held
  an "all rights reserved" text; it is now the Apache License 2.0, and every package says so.
- The release archives carry the licence files of the software by others that they include, and the admin's fonts have theirs.
- A release is also checked by installing the one before it from GitHub and running `sellright update`.

## 0.1.1 - 2026-12-24

- The installer also works on a server that has another PostgreSQL and is set up not to make database clusters by itself. It
  stopped there with "it has no database cluster"; it now makes the cluster it needs.

## 0.1.0 - 2026-12-24

The first release. SellRight is a complete shop on a server of your own: catalog, cart, checkout with Stripe, NMI and Sezzle, orders, refunds and returns, customers, discounts, gift cards, points, e-mail, reports, an admin, a REST API with an OpenAPI contract, and a storefront. See [installation](https://github.com/Orthic-Labs/sellright/blob/main/docs/runbooks/installation.md).

### Added

- **Installer, updates and backups (#525).** One command installs SellRight on Ubuntu 22.04, 24.04, 26.04 or Debian 12, 13 (x86-64 and ARM64) without Docker: PostgreSQL 17, HTTPS certificates, a confined service, nightly backups, and the storefront when wanted. `sellright update` installs a signed release and goes back by itself when it does not work; `sellright backup`, `restore`, `status`, `restart`, `reset-admin`, `setup-link` and `recovery-kit` look after the rest. See `docs/runbooks/installation.md`.
- **Docker images (#525).** `ghcr.io/orthic-labs/sellright` and `sellright-storefront`, made of the same files, with an example Compose file that `container init` writes.
- **Releases (#525).** A version tag builds, signs, rehearses and publishes a release (`.github/workflows/release.yml`).
- `sellright-engine bootstrap` creates the store alone when neither `ADMIN_EMAIL` nor `ADMIN_PASSWORD` is set; its owner claims it with the setup link.

### Changed

- **The Go engine is the only engine (#486, #525).** `packages/api`, its plugin kit (`packages/sample-plugin`, `deploy/sdk`), the one-off Vendure importer and the Docker Compose appliance built on it are gone from the repository; git history up to `6c1d116f` has them. Migrations, the API contract and image handling are part of the `sellright-engine` binary.

## Before 0.1.0

### Changed

- **Order lines name the product (#346).** Order lines kept only the variant snapshot (`variant_name`, e.g. "Medium - Midnight black"), so confirmation e-mails, invoices, packing slips, the admin order view, fulfilment lists, returns, the order-updated e-mail, exports and the Sezzle checkout session didn't say which product was bought. New nullable snapshot `order_line.product_name` (migration `0111_order_line_product_name`), filled by a BEFORE INSERT / UPDATE OF `variant_id` trigger from the line's variant, so every writer records it, and a later product rename never rewrites history; existing lines are backfilled. Imported lines (product already inside `variant_name`) stay NULL. Every surface renders "Product · Variant" (`orders/line-label.ts`, e.g. "Short Sleeve Button-Up Shirt · Medium · Midnight black"). The shop order read, account order detail and guest tracking add `lines[].productName`; the confirmation page, receipt, account order page and checkout resume panel show it.
- **PDP express buttons in one row (#347).** Buy-now on the product page lays every express method side by side in ONE row (`layout.maxRows: 1`; extra methods go to the overflow menu), so Link is never a lone full-width bar under ADD TO CART. While visible, the express root carries `data-express-methods` (e.g. `link`), so a brand can put a lone Link button beside its ADD TO CART with CSS (`:has()`). Stripe offers no theme for the Link button. The phone sticky bar (`walletsOnly`) is unchanged.
- **Sequential, store-configurable order numbers (#309).** New orders get `prefix + zero-padded number + suffix` from a per-store counter (`order_number_sequence`, migration `0109_order_number_sequence`) taken in the order-insert transaction, instead of a random `SR…` code. Default: no prefix, starting at 1001 (existing stores continue after their highest digits-only code). Shop checkout (incl. express), admin-created orders and subscription sign-ups share `orders/order-number.ts`; existing and imported orders keep their codes, a taken code moves the counter past the highest matching one, and the order import moves it past the highest imported code of the store's format. `GET/PATCH /v1/admin/settings/order-numbering` (owner/manager; agents allowed) returns a preview of the next code and refuses a format/next number that would reuse an existing code (409 `ORDER_NUMBER_COLLISION`, naming the highest existing code). Admin Settings > Order numbers. Guest order tracking accepts a code with or without a leading `#`; storefront and admin links encode codes, so `#1001` and digits-only codes work in every route.
- Relicensed under Apache-2.0 (was BUSL-1.1): `LICENSE` is the canonical Apache-2.0 text, `NOTICE` added, and package metadata, README and CONTRIBUTING updated.

### Security

- **Admin sign-in journey (#333).** Standard two-step sign-in: `POST /v1/admin/login` takes email + password; for an account with a second factor (authenticator app or passkey) a correct password returns `{ twoFactorRequired, challengeToken, methods, expiresInSeconds }` and NO session — the token is a short-lived (5 min), single-use, server-side challenge (`admin_auth_challenge`, only its sha256 stored, bound to the security epoch and the verified password hash, 5 code attempts, then 401 `LOGIN_CHALLENGE_EXHAUSTED`) redeemed by the new `POST /v1/admin/login/2fa` (`{ challengeToken, code }`, TOTP or recovery code; claim, factor and session in one transaction under the owner lock). Both steps share the admin auth budgets; 429 now carries `Retry-After` and `retryAfterSeconds`. Unknown e-mail and wrong password answer the same 401 `INVALID_CREDENTIALS`. The single-request form (`totp` with the password) still works for API clients. A registered passkey is a second factor on its own: it satisfies the 2FA requirement, can be the first factor (the first one brings one-time recovery codes; a sign-in under 15 minutes old enrols without re-entry), and a passkey-only account can no longer sign in or step up with the password alone; recovery codes of a passkey-only account are replaced with the password plus a recovery code or a passkey step-up; TOTP can be added or removed while passkeys stay valid; the last factor of a 2FA-required account cannot be removed (409 `LAST_SECOND_FACTOR`). `PATCH /v1/admin/passkeys/{id}` renames a passkey; WebAuthn prompts show the store's name. Authenticator enrolment: `POST /v1/admin/2fa/setup` mints a new server-side pending secret for the calling session on every call (sealed at rest, rotates until confirmed; `setupId` names it) and returns a server-rendered QR (`qrSvg`, issuer = the store's name); `POST /v1/admin/2fa/enable` confirms with the code alone within 15 minutes of signing in (or a step-up), otherwise with the current password (401 `PASSWORD_REQUIRED`). New `POST /v1/admin/password/forgot` (always `{ ok: true }`, rate-limited per IP and per address, e-mails a single-use 30-minute link listing the account's passkeys), `POST /v1/admin/password/reset/check` and `POST /v1/admin/password/reset` (bumps the security epoch, signs out every session; 2FA unchanged; passkeys go under review: until `POST /v1/admin/passkeys/review` confirms with the NEW password which to keep, every session of the account can do nothing else — 403 `PASSKEY_REVIEW_REQUIRED`; migration adds `admin_user.passkey_review_required`). One 10-character minimum for every admin password a person chooses (invite accept, staff create, reset, change). New pre-session `GET /v1/admin/branding` serves the store's name, logo and validated theme tokens (`store.config.identity` colours, fonts incl. `fonts.logo`, and the new optional `identity.fontFaces` same-origin `.woff2` list) for the sign-in screens; `ops/admin-identity/apply.sh` sets them for Damned and Rotten Hand. Admin: rebuilt sign-in, code step (auto-submits at 6 digits), recovery code, passkey autofill + "Sign in with a passkey", forgot/reset password (a dead link shows only "Send a new link"), invite acceptance, mandatory enrolment (passkey first, authenticator with QR second, recovery codes with Copy and Download) and the post-reset passkey review on one store-themed, centred card; Settings > Security gets passkey rename and passkey-only recovery codes; the step-up dialog accepts a recovery code. Migration `0110_admin_auth_challenge`.
- **Admin 2FA (P1b, security audit 2026-10-15).** TOTP can be REQUIRED: `ADMIN_REQUIRE_TOTP=off|privileged|all` (install-wide; default `off`) and a per-store "Require 2FA for owners and managers" setting (`PATCH /v1/admin/settings/security`, owner + step-up). An admin who must use 2FA but has none gets a session that can only enrol (every other admin route answers 403 `TOTP_ENROLLMENT_REQUIRED`); the admin SPA shows the enrolment screen. `totp_secret` is encrypted at rest with `SELLRIGHT_MASTER_KEY` (`enc1:` values; legacy plaintext still accepted; sealed at API start only with `ADMIN_TOTP_SEAL_EXISTING=1` (set it after the rollback window — older engines read plaintext); `node dist/scripts/totp-secrets.js --decrypt` for rollback). TOTP replay protection is durable and atomic (`admin_totp_used_step`): a step is accepted once per admin, and never one at or before the last used. One-time recovery codes (10, hashed) at enrolment and via `POST /v1/admin/2fa/recovery-codes`; login, step-up and invite accept take a recovery code in the 2FA field. `POST /v1/admin/2fa/enable` and `/disable` now require the current `password` (BREAKING for API clients). New `POST /v1/admin/password` (current password + recent step-up; signs out other sessions); Settings > Security has the password form. Legacy admin password hashes (scrypt, e.g. RightSites) are upgraded to Argon2id on sign-in. Enrolling 2FA signs out the admin's other sessions; a sign-in racing a password change never yields a surviving session; recovery codes are accepted in the admin login and invite forms. Migration `0097_admin_mfa`.
- Admin push (plan rev 8 B2.16): a device / Live Activity registration now belongs to the admin session that made it (`admin_device_token.session_id`, migration `0099_device_session`, `ON DELETE CASCADE`): signing out, revoke-sessions, a password change or the idle timeout drop that session's alert AND Live Activity registrations, and a registration racing a logout is refused (401). Rows registered before the migration keep working until the app re-registers.
- **Admin API surface (P2, security audit 2026-10-15).** `/v1/admin` CORS allows only EXACT origins (the admin's own `ADMIN_PUBLIC_URL` origin plus `ADMIN_CORS_ORIGINS`), never by suffix, subdomain, scheme or port. App-wide request body cap `API_BODY_LIMIT_BYTES` (default 2 MiB; 413 `PAYLOAD_TOO_LARGE`), with a 10 MiB cap kept for the asset upload. A `/v1/admin` request with neither session cookie nor `Authorization` is refused (401) before any body parsing or validation (login, logout and invite accept excepted). Admin validation failures and ZodErrors thrown in handlers answer a generic 400 `VALIDATION_ERROR` envelope (the `/v1/licenses/*` 500s are now 400s; malformed JSON is 400 `INVALID_JSON`). `/v1/openapi.json` requires an admin credential in production. `POST /v1/admin/login` no longer returns the session token in the body unless the client sends `returnToken: true` (BREAKING for API clients that read it; browser clients use the httpOnly cookie). Admin sessions now have an idle timeout `ADMIN_SESSION_IDLE_HOURS` (default 12) besides the absolute `ADMIN_SESSION_TTL_DAYS` (default 14; also the cookie lifetime); migration `0098_session_idle`. The `__Host-` cookie prefix is NOT adopted: the isolated demo front door (`deploy/demo/interactive-server.mjs`, `server.mjs`) mints, rewrites and clears `sr_admin` / `sr_csrf` itself and the admin SPA reads `sr_csrf` by name, and `__Host-` would also require `Secure` on plain-http development; sub-path mounts (`/admin`) are unaffected either way because the cookies are already `Path=/`.
- **Agent seats vs plugins (P1c, security audit 2026-10-15).** Plugin admin mutations are denied to agent (API-token) identities by default; SDK `EnginePlugin`s and legacy `ApiPlugin`s declare `agentPolicy: { deny, allow }` to extend the deny map or allowlist reviewed mutations (a plugin cannot allowlist an engine-denied route; startup fails). `POST /v1/admin/webhooks` and `PATCH /v1/admin/webhooks/:id` join the credentials deny group. Agent tokens now expire by default after `ADMIN_AGENT_TOKEN_TTL_DAYS` (default 90; `0` = never), including on rotating a never-expiring token.
- **Admin login abuse (P1a, security audit 2026-10-15).** Every admin credential check (login, step-up, 2FA enable/disable, invite accept) shares one gate: 8 failures / 15 min per (IP, account), plus `ADMIN_AUTH_ACCOUNT_MAX_FAILURES` (default 20) per account per hour across all IPs and `ADMIN_AUTH_IP_MAX_FAILURES` (default 50) per IP per 15 min across all accounts. Unknown e-mails run a dummy Argon2id verification (no timing oracle). The client IP is the TCP peer; `X-Real-IP` (`TRUSTED_PROXY_HEADER`) and `CF-Connecting-IP` (`BEHIND_CLOUDFLARE=1`) are honoured only from a loopback/private peer (the local proxy) or in-process requests.
- **Admin login abuse (P1a, security audit 2026-10-15).** Every admin credential check (login, step-up, 2FA enable/disable, invite accept) shares one gate: 8 failures / 15 min per (IP, account), plus `ADMIN_AUTH_ACCOUNT_MAX_FAILURES` (default 20) per account per hour across all IPs and `ADMIN_AUTH_IP_MAX_FAILURES` (default 50) per IP per 15 min across all accounts. Unknown e-mails run a dummy Argon2id verification (no timing oracle). The client IP is the TCP peer; `X-Real-IP` (`TRUSTED_PROXY_HEADER`) and `CF-Connecting-IP` (`BEHIND_CLOUDFLARE=1`) are honoured only from a trusted peer — `TRUSTED_PROXY_CIDRS` when set, else a loopback/private peer (the local proxy) — or in-process requests; the shipped Caddyfile strips client-supplied `CF-Connecting-IP`. Attempts are reserved atomically before the credential is verified (concurrent bursts stay within budget), and TOTP-only operations never reset the password budgets.
- Security plan rev 8 (B2.16): a magic-link or password-reset request locks the customer row, so no link is minted for an address an in-flight e-mail change abandons; contact-form confirmations are serialized per address (one per cooldown even under concurrency); newsletter confirmations are capped per address across all kinds/topics (changing `topic` no longer bypasses the cooldown) and serialized; a receipt-token order read shows only the address captured at checkout, never the linked account's later e-mail. B2.12: erasure revokes guest-checkout licences before scrubbing the contact metadata their provenance depends on (regression test).
- Security audit hardening batch: customer password reset claims its token atomically in the same transaction as the password change (serialized per customer; sibling reset tokens burned; the customer's sessions revoked); `customers.csv` / `products.csv` neutralize spreadsheet formulas and quote CR; the access log records the matched route template (unmatched paths are percent-decoded and redacted), so path tokens never reach logs; account erasure also removes checkout contact PII from erased orders; re-admitting a removed/revoked device counts against the live flat and pool seat caps.
- **Staff-invite account takeover fixed (P0, security audit 2026-10-15).** `POST /v1/admin/staff/accept` never changes an existing admin's password or role on the strength of the token: an existing account accepts from its own session (cookie + CSRF, or bearer) or by proving its current password (+ 2FA), rate-limited with login; only a brand-new account sets its password with the token. `POST /v1/admin/staff/invites` delivers the link by e-mail only — the response is `{ id, delivered: true }` (BREAKING: no `token`/`acceptUrl`); without working e-mail it answers 503 `INVITE_EMAIL_UNAVAILABLE` and keeps nothing. Links use `ADMIN_PUBLIC_URL` (default `STOREFRONT_URL/admin`). Current members cannot be invited (409 `ALREADY_MEMBER`); role changes, removals and direct grants revoke the person's pending invites; accept never changes an existing member's role. `POST /v1/admin/staff` no longer enrols an existing account from outside the store (409 `EXISTING_ACCOUNT_USE_INVITE`) and applies owner + last-owner guards when the target is an owner. `revoke-sessions` needs an owner for an owner target and an installation administrator when the target works beyond the store. All membership changes run under a per-store lock and re-check the caller's current role. Changing the store's SMTP settings is owner-only, a store's SMTP account sends as its saved sender, and configuring SMTP takes effect without a restart.
- API cache policy keeps a route-set `Cache-Control` verbatim when a strict parse finds an exact `no-store` and only `no-cache`, `must-revalidate`, `proxy-revalidate`, `private` or zero `max-age`/`s-maxage` directives (anything else, including look-alikes, quoted values and empty segments, fails closed), on any route, method and status, instead of rewriting it to `private, no-store`; a plugin's frozen `no-cache, no-store, must-revalidate` now reaches clients unchanged. Anything that grants caching, or sets nothing, is still forced to `private, no-store`, and CDN headers and `Cache-Tag` are still stripped.
- API cache policy also strips `Cache-Tag` from every response, cacheable exceptions included (Cloudflare ties tags to cached content, so a no-store response carries none). E2E stock-parity now captures the real `q-loader-*.json` requests of client navigation before the first navigation, awaiting every check (and submits the probe form's `routeAction$` POST; `run-parity.sh` sets `E2E_PLATFORM_PROBE=1`) and asserts one `private, no-store` header with no CDN header and no `Cache-Tag`.

### Added

- **Order attribution.** The storefront records the landing URL's `utm_source`, `utm_medium`, `utm_campaign`, `utm_content`, `utm_term` and `oppref` (last touch per tab session, sessionStorage, behind the analytics consent gate; no cookie) and sends them with `POST /v1/shop/checkout` as `attribution`. The API stores them as `order.metadata.attribution` (no migration; the existing per-store FORCE RLS order row). Only those six keys are accepted, each at most 256 printable characters (400 otherwise); attribution is not part of the idempotency fingerprint. `GET /v1/admin/orders/{code}` returns `attribution` and the admin order page shows it. The cart-link seed keeps these parameters on its error redirects.
- **Minor-unit funnel events.** The dataLayer `view_item`, `add_to_cart` and `begin_checkout` pushes now carry `ecommerce.value_minor` (integer minor units) and items with `sku` and `price_minor`, like `purchase`; `begin_checkout` now lists its cart lines (at most 20). GA4 fields and the top-level unique `event_id` are unchanged.
- Storefront: the base product page's fixed mobile purchase bar steps aside while an option selector, the pre-order consent or the in-page add button is on screen (the in-page add button now also shows on mobile), so it never covers the purchase controls; the cart drawer has a visible close button.
- **Storefront: home spotlight** (`routes.json home.spotlight: { key, slug }`): the brand home view sells one product in place through the shared configurator. `HomeViewProps.spotlight` carries the product, selection and purchase state, and the configurator actions act on it; metadata from the catalog generation (else the live API), stock from the view's own live read on qidle, no SSR stock, fail closed. Without a declared spotlight nothing is read and the actions are `invalid`.
- Storefront: `routes.json shop.listingOrder` (merchandising order of the base shop listing, within the in-stock grouping) and `shop.priceDisplay: "range"` (listing cards show `min - max` from the catalog snapshot's price range when no sale or pre-order price applies); `head.json ogImage` (`alt: false` drops `og:image:alt`, `width`/`height` add the size tags).
- Storefront: `routes.json productPage` for the base product page: `related: true` adds a related row (catalog snapshot only, same category, by price; the cards carry no availability: each product page reads its own live stock), `content[slug]` adds plain-text design notes and Q&A (also emitted as FAQPage JSON-LD).
- Storefront: `og:image:alt` (the page title; it follows a brand-declared title). `routes.json cart.trustStrip: "wrap"` lets the cart drawer's trust strip wrap its items on narrow screens instead of truncating one line.
- Storefront: branded product pages carry Open Graph `product:price:amount`, `product:price:currency`, `product:brand` and `product:condition`; `product:availability` only from the request's live product JSON-LD (the API's per-request, no-store read), never from a catalog snapshot. ProductGroup variants list colour first in their name and URL.
- Storefront: `routes.json copy.cart.trust` (1-3 plain strings) replaces the cart drawer's trust strip, which otherwise shows the identity's shipping, returns and payment policies.
- **Storefront compose: a sanctioned path for brand deploy files** (`layers.json deploy`). A brand's declared deploy file (`brand.json deployFiles`) that sits in no layer and matches `deploy.operationalScripts` (`scripts/*.mjs`, `scripts/*.sh`, `ecosystem.config.cjs`: build and process files, never bundled) or `deploy.publicScripts` (`public/ios-privacy-sw.js`, `public/analytics.js`: fixed URLs a live brand must keep answering) is exempt from the overlay import, shape and executable-asset rules; storefront source never is. Compose writes `.compose-deploy-files.txt` so `check:imports`/`check:shape` in the composed tree apply the same rule.
- **Storefront: brand seams for a shared-base brand to match its own site** (Rotten parity). `head.json`: `imagePreloads` srcset entries may name a brand media import (`~/brand/media/hero.png?format=avif&w=768&url`), which the build turns into the same hashed URL the brand view renders; preload `paths` accept a `/prefix/*` form; `verification.pinterest`. `routes.json`: `copy.cart.emptyTitle`/`emptyBody` (cart drawer empty state), `cart.openAfterAddMs` (the configurator drawer opens after the brand's own "Added" confirmation), `shop.detailProducts[].facts.material`. The branded shop page renders one platform-built `ProductGroup` per configurator product (variants with options and price, no availability); the branded product page adds brand, condition, material, colour and size lists, plain-text description and absolute image URLs to the API's product JSON-LD (offers untouched).
- Storefront: the PDP reviews block reads on document ready and renders nothing until the read answers (no stuck "Loading reviews…"); a brand home view no longer preloads the base hero image.

- **API: product links follow the store's product path** (`seo.productUrlPattern`, already used by the sitemap and JSON-LD): the Cloudflare purge hook, the review-approved email and the restock emails now build the product URL with `productPath(seoConfigFromStore(store), slug)` instead of a hard-coded `/products/`, so a `/shop/{slug}/` store (Rotten Hand) gets `/shop/<slug>/` links. Default stores keep `/products/<slug>/` (now with the trailing slash the storefront serves).
- **Storefront: single-segment content paths** (for the Rotten brand layer's `/slow-fashion/` and `/shipping-returns/`): routes.json `content` now accepts one-segment paths. The `[key]` route renders a declared one as `route.content` with its declared head; `/<key>.txt` (IndexNow) and every undeclared single-segment path answer exactly as before (key file or a plain 404).
- **Storefront stock settings wired (plan A20/A21, owner decisions O1/O3)**: the three platform settings now reach the build and change stock-read timing only. compose validates brand.json `settings` and writes each one into `.env.production` as its build env name (`VITE_SR_PDP_STOCK_TRIGGER`, `VITE_SR_SHOP_STOCK_ON_LOAD`, `VITE_SR_PDP_BFCACHE_REFRESH`; brand.json `publicConfig` may not set them, a process-environment override fails `env-setting-overridden`); `src/platform/settings.ts` reads them and only `src/platform/stock-triggers.ts` (L1) consumes them: `pdp.stockRefreshTrigger` (`qidle` default, `qinit` for Damned) is the document event of the PDP's one automatic read (base PDP and the brand product view), `pdp.bfcacheRefresh` (off by default) re-reads live stock on a back/forward-cache restore, `shop.stockOnLoad` (`manifest` default, `live` for Rotten) makes one live, uncached, fail-closed listing read per shop view on load (base shop page and the brand shop view). No cache, TTL, debounce or sessionStorage; missing stock stays out of stock; defaults are today's behaviour. The `wired: false` flags are gone; `env-setting-unwired` stays for a future unwired setting.
- **Storefront brand views, PR2 (shop and product views on the gateway)** (plan `docs/plans/2026-10-11-brand-views-pr2.md`, review fold below): two new view slots, `route.shop` and `route.product` (found or missing), rendered only through gateway handles; with no view files the shop and product pages render as before.
  - **Configurator controller**: detail is metadata only (every variant starts `unchecked`); exactly one automatic live stock read per view (direct load on qidle, SPA navigation by a browser task, whichever first), covering every product the view can sell, under one `AbortController` and generation; a superseded or late response is dropped; per-product outcomes (one product failing leaves its siblings purchasable); 404 and a SKU the response omits are out of stock; retry only after an error. Selection, product selection and add never read stock: the add's own server response is the SKU's live check (`added`, `added-unavailable`, or `rejected` with `cart-changed`/`cart-error`/`not-eligible`), from the new `CartService.addLine` `applied`/`line` fields. Eligibility requires a live `inStock === true` (a pre-order flag only shows the label and asks consent); the quantity is normalised to the live cap on every selection or cart change and revalidated at add.
  - **Loaders**: `readCatalogGeneration` reads several catalog files from one pinned generation; the branded PDP reads the route product and its configurator siblings, and the branded shop the listing and every detail product, all from one generation or all live, never mixed. Missing products are a 404 with `ProductMissingView`, `Product Not Found` + noindex, and no controller or stock read.
  - **routes.json**: `productPath` (`/products/:slug/` default, or `/shop/:slug/` with a new `/shop/[slug]` route and a query-preserving 301 from `/products/<slug>/`; every storefront product link now comes from `platform/product-path.ts`), `shop.detailProducts` (key, slug, per-product head copy applied only while the product is found, breadcrumb name, allowlisted static schemas such as FAQPage), `shop.productQuery` (`?style=`), `operational.cartSeedPath` / `analyticsPath`. Static schemas also allow `CollectionPage` and nested `ItemList`.
  - **Operational adapters (plan v3.1 §3.5)**: `/checkout/cart-link/` (and the alias) replaces the cart from `products=SKU[:qty],...` with each add classified from its own response, then lands on checkout with `skipped`/error codes; `/api/analytics/events/` (and the alias) accepts view_item/add_to_cart/begin_checkout (413/429/400/204/202, purchase refused, GA4 Measurement Protocol copy only when the browser tag did not send it, no ad pixels); a consent-gated conversion subscriber (mounted only when head.json declares analytics) pushes the dataLayer and beacons; begin_checkout at checkout entry and purchase once per order on the confirmation page.
  - API-side product URLs (cache purge, review-approved and restock emails) keep `/products/<slug>/`, which the 301 forwards with its query; changing them needs the store's `seo.productUrlPattern` threaded through those callers (follow-up).
- **Storefront brand views, PR1 (boundary, shell/head/content seams)**: a brand can now replace whole views through typed slots (`shell.header`, `shell.footer`, `route.home`, `route.content`, `route.blog`, `route.blog-post`, `route.contact`; plan `docs/plans/2026-10-11-brand-views.md`, v3.1) and shape the document head through data (`src/brand/head.json`, `src/brand/routes.json`, validated at build, served as `virtual:sellright-brand-data`). With no view files or data the storefront renders exactly as before.
  - **Boundary**: header, menu, footer, head, auth, verification, reviews, cart totals and contents, the address and billing forms, customer info, loyalty, order tracking, `AddressCard`, `AccountNav`, `OrderReturns`, `LazyImage`, `src/theme/**` and the legacy `ProductPageView` seam are now L1 (not ejectable; brands style them with tokens and CSS). New import rules r1-r14 in both checker implementations (`scripts/` and the packaged copies in `tools/compose/checkers`): transitive L1 reach, framework symbol allowlist, Node built-ins, private platform modules, type-only L1 imports, HTML/script/element injection, QRL introspection, worker registration, executable overlay assets, brand stock flags, and `scripts/check-l2-boundary.mjs` (live state may not reach an L2 component; run by `pnpm build`, CI and compose). `scripts/check-public-surface.mjs` keeps `~/platform/views` and `~/platform/head` free of re-exported internals. Compose refuses a `layers.json` from before these rules instead of passing silently.
  - **Views**: `~/platform/views` (prop and result types, `Link`, `OptimizedImage`, `RichContent`, `TurnstileMount`, `formatMoney`), detached and frozen (dev/test) projections, awaited and serialised `on*$` actions with typed results and a synchronous busy guard, a sanitised-HTML-only renderer, forms (newsletter, contact) moved into the platform. `cart.free-shipping-progress` gains `countryCode` and `discountedSubtotalCents`; `checkout.loyalty-redemption` takes a projection (`balance`, `minRedeemPoints`, `offer`, `applied`) and `onRedeemToggle$`, with the redemption signal owned by the checkout route; `account.order-card` receives a detached order.
  - **Head and content**: `head.json` (title template, default description, canonical policy, favicon, font/image preloads, verification, GTM analytics with consent mode, service-worker mode, allowlisted static JSON-LD) with one precedence rule; declared content paths (two or more segments) served by the catch-all with their own title and no `noindex`; blog `pageSize`; GTM CSP origins only when analytics is declared.
  - **Tooling**: `env-setting-unwired` (compose) refuses a non-default value for a platform setting no code reads yet (`wired: false` in `brand-env.schema.json`; the three stock settings today). It is a migration gate: the setting stays in the brand's files and the brand stays on its current base pin until the wiring lands; `scripts/ssr-normalize.mjs` and `e2e/ssr-fallback-capture.spec.ts` for the before/after SSR comparison.

- **Storefront brand views: presentation gateway** (issue 206, plan `docs/plans/2026-10-11-brand-views-gateway.md`): L1 now reaches presentation code (base L2 components and brand slots) only through `~/platform/gateway` handles. A handle rebuilds every data prop from a fixed schema (new plain objects all the way down; accessors, functions, methods, signals, class instances and undeclared fields are rejected, never dropped; frozen in dev/test) and accepts only platform actions from a fixed list (`platformAction`), whose arguments and every result, asynchronous ones included, pass fixed schemas; `dispatch` rebuilds method results the same way. Children never cross (buttons take `icon`/`text` data; `components/modal` moves to L1). `scripts/check-gateway.mjs` (in `pnpm build`) rejects any other L1 import of L2/L3 modules or the slot lookup, including re-exports, dynamic imports and globs. `check-l2-boundary.mjs` call-site analysis becomes an advisory diagnostic (`--strict` to fail on it). Render tests (`vitest.render.config.ts`) cover SSR, resumption, later events, delayed results and default output; with no brand views each handle renders the same markup as before.
- Admin: **agent seats** — API-token login for automation (`kind=agent`), same roles and grants as staff, hard block on irreversible/identity/credential/system routes (`auth/agent-policy.ts`), token-bound browser sessions, `assert:agent-boundary` gate, `agent-token` owner script (docs/ADMIN-AGENTS.md).
- **Payment policy hooks (PAYMENT-TIMING §3.1)**: `PaymentPolicy` gains `authorizeInvoiceEffect` (subscription entitlement effects, effects worker), `revalidateForIssuance` (issuance effects, under the order lock set), `onReservationTransition` (projection in the transition's own transaction), `shapeSettlementResponse` (`/pay` response shaping only) and `lockPlan` (lock-set plan contributor). `beforePaymentAttempt` may return `reserve` requests; the engine creates the `order_reservation` rows in the same transaction. Placement tenders (zero total, gift card, admin manual `markPaid`, order-edit `record_payment`) run the placement check. Defaults allow, apply, ok and no-op, so SellRight standalone behaviour is unchanged. Exported from `@sellright/api/payments`.
- Admin order purge refuses while a held reservation has provider work that could still move money, and releases the order's reservations (projected as `order_purged`) before the order row is deleted.

- **Release registration policy host**: the engine owns `POST /v1/admin/apps/releases`; plugins supply `ApiPlugin.releaseRegistration` (app/channel claims, tenant-bound service credential, validation hook, optional `repointArtifacts`). Startup fails on conflicting claims or a re-registered host route. Admin-session republish of the same `(app, channel, platform, version)` is now an upsert (was a unique-violation error); `download_artifact` conflicts still keep the existing row unless the policy opts in. See `docs/policies/RELEASE-REGISTRATION.md`.
- Entitlement authorization policy: one plugin policy consulted by every activation, refresh, update-feed, lease, trial and StoreKit link path. The default policy changes nothing.
- `/v1/licenses/activate` alias for licence activation.
- Signed entitlement formats above v2 can be negotiated with `x-entitlement-versions`; unnegotiated clients always receive byte-identical v2 tokens.
- Admin essentials for running real stores:
  - **Refunds**: per-line quantity + independent per-line restock toggle
    (a single refund can restock one line and not another), a separate
    `shippingAmount` refunded on top of the item total (own `refund.shippingAmount`
    ledger column, not folded into the adjustment bucket), and a `reason`
    field — all surfaced end to end (API `POST /v1/admin/orders/{code}/refund`
    + the order-detail refund panel), plus per-refund history with the
    restock/reason breakdown.
  - **Partial fulfillment**: `POST /v1/admin/orders/{code}/fulfillments`
    creates a fulfillment scoped to selected lines/quantities (distinct from
    the existing all-or-nothing `POST /fulfill`, unchanged for its CSV/bulk
    callers), with an optional ship-from location, tracking/carrier, and a
    `notifyCustomer` toggle that gates the customer email without ever
    gating the outbound `order.shipped` webhook. Multiple partial
    fulfillments per order are supported (split shipments); the order-detail
    page gets a per-line quantity picker and a fulfillment history list.
  - **Stock adjustments**: `POST /v1/admin/variants/{id}/stock/adjust` applies
    a signed delta with a mandatory reason — never an absolute overwrite —
    recorded as a new `stock_movement` row (now carrying an `actor`) every
    time; `GET .../stock/history` and a per-location breakdown
    (`GET .../stock/locations`) are surfaced in a new Inventory "Adjust"
    modal. Terminology is "Committed" everywhere (already was; verified
    consistent). Stock reads remain live/uncached throughout.
  - **Discounts admin**: the existing `startsAt`/`endsAt`, minimum-order-amount
    and native item-scope conditions (whole order, collections, products,
    tags — `money/coupon.ts`'s condition vocabulary, at most one scope per
    discount) and usage limits are now editable in the admin UI, including
    an edit flow for existing discounts (the API already supported all of
    this; only the UI was missing it). Discounts saved with the retired
    `at_least_n_with_facets` condition hydrate with a warning and drop the
    condition on save.
  - **Order timeline internal notes**: `POST /v1/admin/orders/{code}/notes`
    appends a staff-only note into the same `audit_log`-backed timeline as
    every other order event (no second feed to keep in sync).
  - **Shared `ConfirmDialog`**: an accessible, focus-managed confirm modal
    (`useConfirmDialog()`) replaces every `window.confirm(...)` call site in
    the admin app (orders bulk-purge, order cancel/refund, product
    archive/variant delete, blog post delete, tax zone delete, staff
    removal, affiliate payout). Icon-only buttons without an accessible name
    (copy link, remove line item, delete variant, remove/add collection
    product) now carry `aria-label`.

- Order/payment/fulfillment status split (backend de-Vendure work). The order
  API surfaces (admin order list/detail, account order list/detail, the
  public receipt, and guest tracking) now expose three separate, lowercase
  snake_case, wire-facing fields alongside the existing combined `state`:
  - `status`: `open` | `completed` | `cancelled` | `archived` — a Postgres
    STORED GENERATED column (migration 0080) computed from `state` +
    `deleted_at`, backfilled automatically for every existing order.
  - `paymentStatus`: `pending` | `authorized` | `paid` | `partially_refunded`
    | `refunded` | `voided` | `failed` — computed at read time from the
    order's payment rows (`orders/status.ts`); NOT a persisted column (see
    migration 0080's header comment for why: it depends on another table
    that changes at many independent call sites, so persisting it would need
    either a trigger or manual dual-write at every one of those sites — read-
    time derivation from the same source of truth is correct by construction
    instead).
  - `fulfillmentStatus`: `unfulfilled` | `partially_fulfilled` | `fulfilled`
    | `partially_delivered` | `delivered` — same reasoning, derived from
    `order_line`/`fulfillment` rows.

  `GET /v1/admin/orders` gains `?status=`, `?paymentStatus=`, and
  `?fulfillmentStatus=` filters (the last two backed by SQL fragments in
  `orders/status-sql.ts` that a DB test proves agree with the TS derivation).
  The internal FSM (`money/fsm.ts`, the `order_state` enum, every transition
  guard) is completely unchanged — this is a read-side projection only.

- Native coupon/promotion conditions replace the Vendure-era
  `at_least_n_with_facets` (which read `productVariant.metafields
  .facetValueIds`). Three native item-targeting conditions are available:
  `at_least_n_in_collections`, `at_least_n_products`, `at_least_n_with_tags`
  — matching against a product's real `collection_product` membership,
  product id, or native `product.tags`. `money/coupon.ts` (the runtime
  evaluator used by cart/checkout/admin order-line edits) no longer has any
  Vendure-shaped concept in it. The Vendure importer (`import/catalog.ts`,
  which is explicitly allowed to know about Vendure) now resolves each
  `at_least_n_with_facets` condition's target facet values into synthetic,
  unpublished native collections at migration time and rewrites the
  condition to `at_least_n_in_collections` — the facet id never reaches a
  live store.
- **Customer return requests** (storefront + API): `GET`/`POST /v1/shop/account/orders/{code}/returns`
  let a signed-in customer ask to return units that have shipped (only paid orders, only shipped and
  not-yet-refunded units, never the same unit in two open requests) and read each request's status
  (requested / approved / received / refunded / rejected) on their account order page. Requests land in the
  admin Returns queue unchanged; the shopper never chooses restock. New error code `NOT_RETURNABLE`.
- **Sign-in links in the storefront**: the sign-in page offers "Email me a sign-in link" when the store has
  it on (`GET /v1/shop/config` now reports `auth.magicLink`), and `/account/magic-link` exchanges the emailed
  token for a session (the API already minted the link; the storefront had no page for it).

- **Order editing** (migration 0084): `GET /v1/admin/orders/{code}/edit/context`, `GET .../edit/variants`,
  `POST .../edit/preview` (stateless: totals, per-line diff, stock delta, balance) and `POST .../edit/commit`
  (guarded by `expectedGrandTotal`, idempotent) edit a paid order's lines, adjustments, coupon and shipping.
  Stock deltas are reserved live, never cached. Adjustments are labelled +/- amounts in `order_adjustment`; each
  committed edit writes an `order_edit` row (before/after snapshot, balance, settlement). `order.shipping_override`
  marks a hand-set shipping amount. `PUT /v1/admin/orders/{code}/address` edits an address on any non-cancelled
  order. A balance is settled by refunding the difference, recording a manual payment, or emailing a pay link.
- **Balance payments**: `/pay`, NMI and Sezzle accept a Paid order with a positive amount due and charge only the
  balance. Payment status gains `balance_due` (filterable on the admin order list and export); the receipt-scoped
  `/orders/{code}` page on the storefront takes the balance payment. Edit refunds are tagged by the server-set
  `refund.metadata.source`, never the free-text reason, so they neither re-open the amount due nor claw points back twice.
- **Persisted shipping method** (migration 0086): `order.shipping_method_code` / `shipping_method_name`, also set by
  the Vendure importer. Orders created before it keep the order-edit inference fallback.
- **Loyalty bonus rules and program dashboard**: `store.config.loyalty` gains review, sign-up, first-order and
  birthday bonus points and per-product earn multipliers (all 0 / empty = off; `signupBonusSince` stops imported
  accounts qualifying retroactively). Bonus ledger rows (new `bonus` kind, migration 0085) carry a deterministic
  `source_ref` so a trigger pays once; `POST /v1/admin/loyalty/ledger/{id}/reverse` reverses a bonus without
  re-enabling it. Customers get optional `birth_month` / `birth_day`. Admin: settings for every field plus
  `GET /v1/admin/loyalty/summary` (issued, redeemed, outstanding, liability).
- **Product reviews** (migration 0085, `product_review`): `GET`/`POST /v1/shop/catalog/products/{slug}/reviews`
  (approved reviews plus rating aggregate; submissions are moderated, one per product per email). Admin queue at
  `/v1/admin/reviews` with approve/reject, public reply (`PUT /v1/admin/reviews/{id}/reply`) and
  `/v1/admin/reviews-settings`. Approval grants the review bonus. Product detail returns `productId`.
- **Storefront**: `/account/rewards`, PDP reviews (AggregateRating JSON-LD only when the count is above 0),
  earn-points notes from the store's loyalty settings, receipt-scoped balance-pay page.
- **Owner gaps**: affiliate stats by date range with per-SKU sales (`GET /v1/admin/affiliates/{id}/stats`);
  TipTap blog editor (lazy chunk); waitlist demand report + CSV (`/v1/admin/waitlist/report[.csv]`); sitemap
  preview/refresh and an SEO settings card (`/v1/admin/seo/sitemaps[/refresh]`); clear a customer's SheerID
  verification (`POST /v1/admin/customers/{id}/verification/clear`, new `customer_verification` staff permission;
  the legacy revoke route now requires it). Admin also gains the customer list counts fix, an order export dialog
  (date range, statuses, method, country, coupon, per-line rows, column presets), a manual tracking grid, CSV
  tracking import with preview, a shipping rule editor, auto-deliver run-now, accept-invite page,
  invoice/packing-slip buttons, a Stripe mode-switch error toast, and force-purge of a trashed paid order with a
  required reason.
- **Browser e2e suites**: admin (`packages/admin/e2e`, 13 specs / 54 `test()` blocks) and storefront
  (`packages/storefront/e2e`, 10 specs / 51 blocks). Each starts a throwaway API over a freshly created
  `sellright_admin_e2e` / `sellright_storefront_e2e` database on a non-superuser role and refuses
  non-e2e targets; CI jobs `e2e-admin` and `e2e-storefront`. Storefront money specs run mock NMI/Sezzle/IndexNow
  receivers and an SMTP sink.
- **Demo**: new visitor tenants start with points on at the product defaults and reviews on (no review rows are
  seeded); the demo policy allows the new owner features inside the visitor's own store (see `deploy/demo/README.md`);
  the demo admin helper understands the `/admin` mount (login hint, sidebar links, Export).

### Changed — BREAKING (pre-1.0 API consumers)

- Admin discounts API: the canonical route is now `/v1/admin/discounts`
  (`GET`/`POST`/`GET :id`/`PATCH :id`/`DELETE :id`), matching what the admin
  dashboard has always called this feature. `/v1/admin/promotions*` remains
  mounted as a deprecated alias (flagged `deprecated: true` in the OpenAPI
  doc, identical handler) for one release, then will be removed.
- Payment record wire state: an individual payment's `state` field (order
  detail endpoints, the public receipt, guest tracking) now reads lowercase,
  and `Settled` reads as `captured` instead — `pending`, `authorized`,
  `captured`, `declined`, `failed`. This is distinct from the new order-level
  `paymentStatus` above. The underlying `payment_state` Postgres enum and
  every internal read/write of it are unchanged.
- Admin dashboard label: "Tax Zones" is now "Taxes" (nav item, page title,
  empty state, delete-confirmation copy). The route path, API path
  (`/tax-zones`), and `TaxZone` type name are unchanged.

- Points & rewards (loyalty). Per-store program in `store.config.loyalty`
  (off by default): points earned per $1, points needed per $1 off, minimum
  redemption, optional maximum discount (% of subtotal) and optional expiry.
  Registered customers earn on the post-discount merchandise subtotal
  (never shipping or tax) when an order reaches Paid, once per order.
  Checkout accepts `redeemPoints` (signed-in only): re-validated under a
  per-customer lock, applied as a pre-tax discount, reserved on the order,
  released when an unpaid order is cancelled (including the stale-unpaid
  job) and restored/reversed in proportion to refunds. Balances are the sum
  of an append-only, FORCE-RLS `loyalty_ledger` (migration 0070); reversals
  the balance can't cover are recorded as shortfall, never a negative
  balance. Admin: Points settings page, per-customer balance/ledger, and
  `loyalty`-permission-gated manual adjustments (audited). Shop API:
  `GET /v1/shop/account/loyalty`, `loyalty` terms on `/v1/shop/config`,
  `pointsToEarn` on cart estimates. Storefront: account balance card,
  points-to-earn on cart totals, and a redeem control at checkout.
- Importer: store-credit balances (`account_credit`) become loyalty
  `import` entries at the target's `pointsPerDollarOff` (optional
  `loyalty` block in the migration config); `account_credit_discount` and
  discount + free-shipping multi-action promotions are recorded as counted
  exclusions instead of failing the run.

### Changed

- Blog posts: `<h2>`/`<h3>` ids now survive sanitisation (new `blog` policy: ids only on h2/h3, lowercase hyphenated words, at most 80 characters), so the "In this guide" links point at rendered anchors. The related-post and body pipeline moved to `platform/blog.ts` and `platform/blog-content.ts`.
- Checkout loyalty: the checkout route reads the shopper's points account and resets an applied redemption when the discountable amount no longer allows it; the control no longer fetches by itself.
- Storefront `Price` no longer accepts the unused `variantSig` prop.
- `POST /v1/shop/orders/{code}/pay`: a settled tender is recorded before the reply. A payment policy may shape that reply to a 409 (for example `ORDER_NOT_PAYABLE`); with no override the success body is unchanged.

- Malformed typed extensions on trial and activation requests return 400 `INVALID_REQUEST` instead of 500.
- NMI test profiles can use an existing merchant account on the production
  endpoint with per-transaction test mode. Endpoint identity is retained for
  replay, reconciliation and refunds.

- Web/admin favicons, touch icons, and manifest artwork now use the selected
  SellRight mark from the verified cross-platform asset kit.

### Fixed

- Storefront: the base product page's add button is grey (#E7E5E4 / #A8A29E, no hover change) until the selection is complete, per the not-ready rule; it was the accent colour.
- Storefront: no fixed `og:image:width`/`og:image:height` (always 1200x630, product photos included); both are optional.
- Storefront: snapshot guard. A document-shaped path (`.html`/`.htm`, optionally `.gz`/`.br`, judged on the decoded, normalised path) is a plain no-store `404 text/plain` before the static handlers and the canonical redirect: `/shop/index%2ehtml` no longer gets a 301 and `/shop/index.html` no longer renders the HTML 404 page (rollout store profile samples `guard:*`, as the Rotten store answers today).
- Storefront: the cart drawer focuses its panel once it has rendered (the focus call ran before the drawer existed, so Escape was not captured and the panel never showed its focus ring).
- Storefront: two optional brand tokens for the root layout: `--brand-color-page` (the page background behind every route, default the parchment colour) and `--brand-header-offset` (the header height `<main>` clears, default 4rem); a brand whose header is not 64px tall no longer starts every page 4px off.
- Storefront: the base element typography (h1-h6, body/p/li/span/div, strong, form controls) moved from `@layer utilities` to `@layer base`. As utilities they overrode every base- and components-layer rule, so a brand theme could not set its body weight or let a span inherit its parent's display font; utility classes and unlayered component styles still override them.
- Storefront: the base `global.css` no longer imports Inter from Google Fonts (blocked by the `font-src 'self'` CSP); `googleFontsPreconnect` now defaults to off.
- Storefront: the home, about, contact, privacy, terms, returns, press, order-payment and order-confirmation heads passed the identity loader's wrapper instead of the store identity (`og:image` read `undefinedundefinedundefined`, the home `og:url`/canonical fell back to the static theme origin).

- Storefront: **converted carts keep their way back to the unpaid order.** A cart that became an order is no longer erased from the browser by a stale response, a second tab, a merged/converted 409 or a confirmation page for another order. The cart service now runs every operation under one origin-wide Web Lock (`sr-cart`; without Web Locks the cart-changing flows fail closed with "Please update your browser to use the cart."), binds every response to the token it was requested for, retires a cart only on proof (definitive `CART_NOT_FOUND`, merged, or its original order read as settled/cancelled — and for a confirmation page, that page's own order), and keeps a converted cart's token. Checkout of a converted cart resumes the **original order** from its own minimal payment view (reusing the read-only `GET /v1/shop/cart/{token}/checkout`; no address/shipping form, stock gate or order POST), and shows a cancelled order as cancelled. The cart drawer offers *Continue checkout* for a converted cart and *Start a new cart* only once the order is settled or cancelled; converted lines are read-only. New orders keep the live stock read, revision check and form validation unchanged. No API, schema or stock-architecture change. Design: `docs/plans/2026-10-11-stale-cart-recovery.md`.

- Stripe balance payments: the PaymentIntent idempotency key now carries the settled-tender count and a settled
  replay is skipped (a later edit raising the total by the same amount used to replay the earlier succeeded intent
  within Stripe's 24h window); `/pay` always namespaces the balance claim by settled-tender count; `/pay` no longer
  reports Settled for a failed or amount-mismatched intent on an already-Paid order.
- Admin: toggling a discount's enabled flag no longer applies schema defaults (it zeroed the value); the discount
  edit modal no longer shows stale values after save; admins with 2FA can sign in from the UI; customer detail
  includes tags so an edit no longer wipes them. `affiliate_payouts` was missing from `UI_PERMISSION_KEYS`.
- Storefront: the confirmation receipt poll aborts on unmount; CartService adopts only the latest snapshot (stale
  coupon/refresh responses could resurrect a removed coupon or a discarded cart); legacy `sr()` sends
  `sr_cust_csrf` for signed-in customers.
- Demo: the PDP reviews read was refused by the demo policy, so the reviews block hid itself; without a catalog
  manifest the PDP had no product id or rating (now taken from product detail and the reviews summary).
- Admin **Returns -> Approve**: the "Restock" choice is now honoured (`POST /v1/admin/returns/{id}/approve`
  accepts `restock`); it used to be silently dropped, so the flag set when the request was opened always won.
- Storefront **account**: a full page load of any `/account/*` page bounced signed-in customers to `/sign-in`
  (the server-side guard looked for a cookie name the API never sets); the address book could not add or
  edit an address (empty country list, missing name/phone fields, server-side write rejected by CSRF) and
  showed stale lists; the order detail page failed to render on a direct load (invalid `<div>` inside `<p>`);
  the bare `/orders/{code}` link in order emails was a dead end and now leads to the account order or the
  order-tracking lookup.
- NMI refund reconciliation requires successful matching refund evidence,
  rather than treating a known transaction reference as settlement.
- Gateway replay and verification reject endpoint changes with a controlled
  conflict response.
- Opt-in gateway tests require an explicitly named disposable database and
  independent single-use tokens for charge and refund acceptance.
- Container CI provides the required non-owner role password and empty gateway
  secret file.

- Postgres transactions no longer stay open while Stripe, SMTP, or APNs calls
  wait on the network. Payments and refunds use a cross-process advisory lock
  around short prepare/result transactions; outboxes use claim → send →
  conditional-finalize. This prevents the idle-transaction timeout from killing
  live commerce requests and keeps retry/idempotency behavior intact.
- Broken Postgres clients are evicted when rollback fails, while the original
  request error is preserved for diagnosis.

### Security

- Google and Apple sign-in no longer reveal whether an address has an account.
  A non-authoritative identity (an address its provider does not own) gets the
  same `202 { verificationRequired, nonce }` for every address and an emailed
  link. The link redeems once, only alongside the nonce the starting client
  holds (cookie for browsers, request body for native apps), at
  `POST /v1/shop/auth/federated/confirm`. A different existing Google or Apple
  link on the account is never overwritten.
- Sign in with Apple links to an existing account by email only for
  Apple-owned addresses (Private Relay, icloud.com, me.com, mac.com); an
  unverified Apple email is refused.
- Storefront Google sign-in and its CSP origins are decided per validated
  request host, so a second host on a pinned deployment never gets the pinned
  store's button.
- The no-Vendure source guard detects wrapped `gql` tags syntactically and
  fails closed if its scanner fails.

### Security

- Google and Apple account linking reads the account row under a lock, so a
  confirmation link for an address the account has just moved away from can no
  longer attach to that account. An already-linked Google or Apple identity
  signs in even when the address is mail-throttled or no link secret is set.

### Operations

- New storefront runtime settings: `SELLRIGHT_GOOGLE_SIGNIN_HOSTS` (the pinned
  store's public hosts; empty turns Google sign-in off) and
  `SELLRIGHT_TRUST_FORWARDED_HOST=1` (set in the compose deployment) so the CSRF
  origin and store host follow the HTTPS proxy. Newsletter confirm/unsubscribe
  form posts now work behind an HTTPS-terminating proxy.
- Migration 0096 adds `federated_link_redemption` (expand-only; rollback is
  dropping the table). Production needs a sign-in link secret of at least 32
  characters (`COOKIE_SECRET`, `LICENSING_HMAC_SECRET` or `DOWNLOAD_URL_SECRET`)
  or Google and Apple sign-in for non-authoritative addresses is refused.
- Postgres operations now enable `pg_stat_statements`, log queries over one
  second, and expose a repeatable top-query inspection loop before further
  tuning. The update-heavy email and push outboxes use lower per-table
  autovacuum thresholds to prevent queue bloat.
- Postgres connections now carry a deployment-specific `application_name`.
  The operator runbook defines database-qualified statement, lock, and
  idle-in-transaction timeouts and their verification queries.

## 2026-07-17

### Added

- Mobile-admin push delivery, including APNs device-token ownership and Live
  Activity payload support (`383b53c`, `bfac16a`).
- Order detail now exposes line IDs needed to construct per-line refunds
  (`7be6ad6`).

## 2026-07-05

### Added

- Self-service account deletion and export, SQL-compiled smart collections,
  server-authoritative shipping, and DB-backed route integration coverage.

### Security

- Stored HTML sanitization, newsletter and artifact-host SSRF defenses,
  CSRF/RBAC hardening, tenant RLS coverage, and safer error disclosure.
