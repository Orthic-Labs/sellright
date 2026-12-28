# Keep your original pictures private

By default SellRight stores a WebP version of every picture you upload and does not keep the file itself. Connect a private bucket, and
from then on the untouched file of every new picture is kept there. Visitors only get versions of up to 2048 pixels.

## Cloudflare R2, with one key

In the first setup, or in Settings, Picture storage:

1. **Open Cloudflare** from the form. Its page for a new key opens with the permissions filled in: edit R2, and read the account.
   Create the key and paste it.
2. **Connect.** SellRight finds your account, makes a private bucket (or uses one you already have), lets the admin's address send
   files to it, and tests it. A bucket that anyone can read, at an `r2.dev` address or a domain of its own, is refused.

R2 has to be switched on in your Cloudflare account once; Cloudflare asks for a way to pay, also for the free amount. The key reaches
every R2 bucket of the account. SellRight stores, encrypted, the R2 access key that follows from it, which reaches the same buckets and
nothing else in the account. Deleting the key at Cloudflare ends the access. For a key limited to one bucket, use the steps below.

## Any S3-compatible service

1. **Make a bucket of its own.** Leave public access off; for R2 that is no `r2.dev` address and no custom domain. SellRight checks that
   the bucket's storage address refuses strangers, but with these keys it cannot see those two settings.
2. **Make an access key** for that bucket only, which may read, write and delete objects (R2: Manage API tokens, *Object Read & Write*).
3. **Connect it** in the admin: Settings, Picture storage. Save, then press Test connection. The bucket is used only after the test has
   passed; after a change of the settings, test again.
4. **Add the CORS rule** that the same page shows to the bucket (R2: Settings, CORS policy). Without it the browser may not send files there.

## Watermark

Choose a PNG or WebP with a transparent background on the same page, if you want one. It goes on new gallery pictures, low in the
middle. The original and versions of up to 640 pixels stay clean, and pictures that are already there do not change.

## Good to know

- One file can be up to 100 MB. JPEG, PNG, WebP, AVIF and GIF are accepted, up to 64 million pixels. RAW files are not.
- An owner downloads the original from the menu of a picture in a gallery. Managers, staff and agents cannot.
- Pictures from before the bucket was connected have no original there.
- Files that are in the bucket already can become pictures without another upload: `POST /v1/admin/assets/import` with their `key`. Each
  file stays where it is and becomes the original of one picture.
- *Check originals* on the same page lists pictures whose original is missing or has changed its size.
- If the bucket does not answer, uploads fail and nothing is published. Pages keep working: they do not use the bucket.
- When you delete a picture, its original stays for 30 days, so that a restored backup still finds it. Files of uploads that were never
  finished are removed after a day.
- **Your store's backup does not contain the originals.** It only knows which file belongs to which picture. Keep a second copy of them
  yourself.
- After a change to another bucket, files in the old one are left alone, and their originals can no longer be downloaded from the admin.
