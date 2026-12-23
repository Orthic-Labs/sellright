# Release registration

The engine owns `POST /v1/admin/apps/releases` (`engine/internal/releases`). A private build adds rules with `compose.Extensions.Releases`.

## Body

`{appKey, version, channel, platform, manifest, artifacts: [{artifactKey, path, sha256, sizeBytes}]}`. `manifest` is required. The answer is `{id}`.

## Order of checks

1. **Authenticate.** A bearer that matches a policy's `Credential` (only its SHA-256 is stored) publishes into that policy's `StoreSlug`; another `x-store-slug` gives 403. Otherwise an admin session with write access and the `releases` permission is needed.
2. **Claim and validate.** Without policies any app is accepted. With policies the app must be claimed (`Apps` nil claims all), a credential may publish only its own policy's apps, and `Channels` must include the channel. `Validate` may change the body but not `appKey`. Failures answer 400 `invalid release payload`.
3. **Write, in one transaction.** `app_release` is updated in place on a repeat of the same app, channel, platform and version. With a null platform each call adds a new row. An existing `artifactKey` is left alone unless the policy sets `RepointArtifacts`.

## Start-up conflicts

The engine does not start when two policies claim the same app or share a credential, a credential is not 64 hexadecimal characters or has no store slug, or a policy has an empty app list.
