# Backup and recovery

This is for an installation on a server of its own. For Docker Compose see [installation](installation.md#with-docker-compose).

## Backup sets

`sudo sellright backup` writes a set to `/var/backups/sellright/<time>-manual/` while the shop runs. A timer makes one every night, and an update and a restore each make one first. The newest 14 nightly sets are kept, and the newest 5 of each of the other two. Sets you ask for stay until you remove them.

A set has five files: `database.dump`, `assets.tar.gz`, `downloads.tar.gz`, `manifest.json` with the version, the recovery kit's ID and the SHA-256 of those three, and `manifest.json.hmac`, which ties the set to that recovery kit. The settings in `/etc/sellright` are not in it.

The database and the files belong together, although the shop keeps running: a picture that is deleted during the backup is in the set, and so is one that is added before the database is read. Before a set gets its name, every picture and download that its database names is looked up in it. If one is missing, the set is thrown away and the backup fails.

A file that the shop had lost already before the backup began does not stop it. The backup warns, and the manifest lists the file under `missing`. Upload the picture again, or remove it in the admin.

## The recovery kit

The installer writes `/etc/sellright/recovery-kit.json`. It holds the master key, which opens the stored payment settings and the off-site backups. It cannot be made again. Copy it to a safe place away from the server:

```bash
sudo sellright recovery-kit
```

## Off-site copies

Install [rclone](https://rclone.org), set up a remote as root (`sudo rclone config`), and put its name and a folder into `/etc/sellright/sellright.env`:

```
SELLRIGHT_OFFSITE_REMOTE=offsite:sellright
```

From then on the nightly backup is copied there too. `sudo sellright backup --offsite` does it at once. Old copies are not removed: set that up at the storage provider.

The copies are encrypted, and each has a check code (HMAC) that is proven before anything is opened. The keys come from the recovery kit. The format is that of `openssl`, so a file can be opened without SellRight:

```
key(label)          = hex HMAC-SHA256(masterKey, "sellright-backup-<label>:<kitId>")
manifest.json.hmac  hex HMAC-SHA256(key("set"), manifest.json)
<part>.enc       openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -pass pass:<key("enc")>
<part>.enc.hmac  hex HMAC-SHA256(key("mac"), the .enc file)
```

## Restore

```bash
sudo sellright restore --kit recovery-kit.json --set /var/backups/sellright/<set>
```

This replaces the database, the pictures and the downloads. While the shop runs, it

1. checks that the set belongs to the recovery kit, is undamaged, and holds every file that its database names;
2. loads the database beside the live one and migrates it to the installed version;
3. checks that the stored payment settings and authenticator secrets in it open with the kit. Nothing is sent to a payment provider.

A set that fails any of this is refused, and nothing is changed. Then it turns the maintenance page on, backs up what is live, stops the shop, switches the database, the files and the key, starts and checks.

If the restored data does not work, the old data comes back by itself. "The old data is back" is said only when the database server confirms that the old database is live again, and the files, the settings and the recovery kit are the same as the copies made before. The old database and those copies are removed only after the restored shop has passed its check.

A set made by a newer version is refused. Run `sudo sellright update` first.

### Sets of versions 0.1.0 to 0.1.2

These sets do not say which recovery kit they belong to, and nobody checked their files against their database. The restore checks what it can, prints what it cannot prove, and stops before it changes anything. To go on, add `--older-set`. Read the output first: when it says that there are no stored secrets, nothing shows whether the kit is the right one. An off-site copy opens with its own kit alone, so for it the kit is proven; it needs `--older-set` only when files are missing.

### When a restore stops half way

After a power cut, or when it is uncertain which database is live, the shop is stopped and stays stopped, also after a restart of the machine. `sudo sellright status` says so. Backups, updates, `restart` and other restores refuse to run. Nothing is removed. Run:

```bash
sudo sellright restore --recover
```

It reads how far the restore came from `/var/backups/sellright/restore-unfinished.json` and asks the database server which database is live. If the restored shop had passed its check already, it finishes the restore. Otherwise it puts the old data back, proves it, and opens the shop. It can be run again as often as needed.

If it still refuses, its message names the reason and where everything is:

- **"it is uncertain which database is live"**: the record has the numbers (`oldId`, `newId`) of the old and the restored database and the three names they can have. Compare them with `SELECT oid, datname FROM pg_database`. Give the database with the number `oldId` the name in `live` again (`ALTER DATABASE ... RENAME TO ...`), and run `--recover` again.
- **"the shop does not work with it"**: the old data is back, but does not start. See `sudo sellright logs`. The old settings are written back every time; if the cause is in them, change the copy in the folder that the message names under "old settings".

## Going back to an older version is not a restore

| | An update that goes back | A restore |
|---|---|---|
| Program | The version before | Stays as installed |
| Database | Stays, with the newer schema and every order | Replaced by that of the set |
| Pictures and downloads | Stay | Replaced by those of the set |
| Orders since the backup | Kept | Not in the restored shop. They are in the `before-restore` set |

Going back does not undo a migration; every version accepts the schema of the next. Neither one takes back what happened outside of the server: payments and refunds at the provider, mails, shipments, and webhooks that were sent. After a restore, compare the orders and refunds since the backup with your payment provider.

## A new server after losing the old one

1. Install SellRight on the new server with the same domains.
2. Copy a backup set and the old server's recovery kit to it. An off-site set is copied as it is, with its `.enc` and `.hmac` files.
3. Run the restore above with the old kit.

The new server takes over the old master key, and the old kit becomes its kit. Mail settings are not in the backup: put them into `/etc/sellright/sellright.env` again.

## How this is tested

CI installs, backs up, updates and restores on every pull request, on each supported system (`scripts/release/rehearse-host.sh`). The engine's tests stop the switch at every step, on a real PostgreSQL (`engine/internal/host/promote_test.go`). `scripts/release/rehearse-older-store.sh` takes a made-up store with the schema of the former TypeScript engine through migration, backup and restore, and compares orders, totals and files.
