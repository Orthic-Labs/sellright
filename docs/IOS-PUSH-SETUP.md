# iOS Push + Live Activity setup

Push needs Apple credentials and a few settings on the engine. Until then the push job sends nothing.

## 1. Mint the APNs key (Apple developer portal)

developer.apple.com → Certificates, Identifiers & Profiles → **Keys** → `+`

- Enable **Apple Push Notifications service (APNs)**.
- Download the `.p8` once. Apple does not let you download it again.
- Note the **Key ID**, your **Team ID** and the file contents.

One key works for every app of the team. The `.p8` is a signing key: never put it in the repository, a chat or a screenshot.

## 2. Enable the capability on the App ID

Under **Identifiers**, open `app.sellright.ios.admin` and tick **Push Notifications**.

## 3. Set the engine's environment

```sh
APNS_KEY_ID=ABC123DEFG
APNS_TEAM_ID=TEAMID1234
APNS_BUNDLE_ID=app.sellright.ios.admin
APNS_KEY_P8="-----BEGIN PRIVATE KEY-----\nMIGT...\n-----END PRIVATE KEY-----"
JOBS_ENABLED=1
JOBS_PUSH_ENABLED=1
```

`APNS_KEY_P8` accepts real or `\n`-escaped newlines, and `APNS_KEY_P8_FILE` names a file instead. Restart the `worker` process.

`JOBS_PUSH_ENABLED` is separate from `JOBS_ENABLED`: the outbox fills either way, so delivery can be turned on later.

## 4. Sandbox and production

The app reports its environment at registration and the engine sends to the matching host.

| Build | `aps-environment` | Host |
|---|---|---|
| Debug / dev-signed | `development` | `api.sandbox.push.apple.com` |
| TestFlight / App Store | `production` | `api.push.apple.com` |

A token sent to the wrong host fails with `BadDeviceToken`. `ios/project.yml` sets `aps-environment: development`; a release build needs `production`.

## 5. TestFlight

1. Create the app record in App Store Connect with bundle id `app.sellright.ios.admin`.
2. Archive the `SellRightAdmin` scheme in Release and upload it.
3. Fill in the privacy labels accurately, including the APNs device token.

## 6. Live Activity

- The deployment target is set in `ios/project.yml`. Push-to-start needs iOS 17.2 or later.
- The Live Activity token is separate from the alert token; the app registers both (`kind: 'apns'` and `kind: 'live_activity'`).
- Live Activity pushes use the topic `<bundle>.push-type.liveactivity`.
- `attributes-type` must stay `OrderActivityAttributes`, matching `ios/Shared/OrderActivityAttributes.swift`. A rename or changed field breaks the activity without an APNs error.

## 7. Verify

```sh
psql "<owner connection>" -c "SELECT topic, status, attempts, last_error FROM push_outbox ORDER BY created_at DESC LIMIT 5;"
```

Place a test-mode order. A `pending` row appears per registered device and turns `sent` within about a minute. A `dead` row with `unregistered` means the token was pruned, often because of a sandbox/production mismatch.
