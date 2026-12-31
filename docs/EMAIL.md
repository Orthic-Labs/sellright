# Email Delivery

The engine sends mail over SMTP (`engine/internal/delivery`). Transactional mail waits in `email_outbox` and is sent by the worker's `emails` job.

## Base SMTP

Set these as environment variables, or in the file named by `DOTENV_CONFIG_PATH`:

```env
SMTP_HOST=smtp.gmail.com
SMTP_PORT=587
SMTP_USER=sender@example.com
SMTP_PASS=app-password
SMTP_FROM=sender@example.com
SMTP_ENABLED=true
STOREFRONT_URL=https://store.example.com
```

A set `SMTP_HOST` serves every store. Without it, a store can use its own SMTP account from the admin's email settings. `SMTP_ENABLED=false` stops all sending. With no relay at all, a send fails with `smtp_not_configured`.

A relay with a user name must offer encryption: TLS from the first byte, or STARTTLS. Otherwise neither the login nor the mail is sent. Only a relay on the same machine (`localhost` or a loopback address) may do without. The password saved in the admin stays with its server, port, TLS setting and user name; when one of them changes, it has to be entered again.

## Vendure Gmail Aliases

The Gmail names used by older Vendure stores also work:

```env
GMAIL_USER=sender@example.com
EMAIL_PASS=app-password
FROM_EMAIL=sender@example.com
```

When `SMTP_HOST` is empty and a user is set, the host is `smtp.gmail.com`.

## Per-App Sender Routing

A store that sells several apps can route email by app:

```env
EMAIL_FROM_BY_APP=appkey=hello@app.example,otherapp=hello@other.example
EMAIL_NAME_BY_APP=appkey=Example App
STOREFRONT_URL_BY_APP=appkey=https://app.example,otherapp=https://other.example
```

The app key comes from the purchased variants' `product_variant.app_key`. If all order lines belong to one app, the confirmation uses that app's values. A mixed cart, or one without an app key, uses the store's own values.

Keep the mapped addresses configured as allowed senders at your provider; otherwise it may reject or rewrite `From`.

Look and theme are set per store: see [EMAIL-THEME](policies/EMAIL-THEME.md).
