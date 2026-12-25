# Keep your original pictures private

By default SellRight stores a WebP version of every picture you upload and does not keep the file itself. Connect a private bucket, and
from then on the untouched file of every new picture is kept there. Visitors only get versions of up to 2048 pixels.

Any S3-compatible service works. The steps below are for Cloudflare R2.

1. **Make a bucket of its own.** Leave public access off: no `r2.dev` address and no custom domain. SellRight checks that the bucket's
   storage address refuses strangers, but it cannot see those two settings.
2. **Make an access key** (R2, Manage API tokens) with *Object Read & Write* for that bucket only.
3. **Connect it** in the admin: Settings, Picture storage. Save, then press Test connection. The bucket is used only after the test has
   passed; after a change of the settings, test again.
4. **Add the CORS rule** that the same page shows to the bucket (Settings, CORS policy). Without it the browser may not send files there.

5. **Watermark, if you want one:** choose a PNG or WebP with a transparent background on the same page. It goes on new gallery pictures,
   low in the middle. The original and versions of up to 640 pixels stay clean, and pictures that are already there do not change.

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
