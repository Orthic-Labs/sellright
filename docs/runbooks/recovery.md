# Backup and recovery

This is for an installation on a server of its own. For Docker Compose see [installation](installation.md#with-docker-compose).

## Backup sets

`sudo sellright backup` writes a set to `/var/backups/sellright/<time>-manual/` while the shop runs. A timer makes one every night, and an update and a restore each make one first. The newest 14 nightly sets are kept, and the newest 5 of each of the other two. Sets you ask for stay until you remove them.

A set has four files: `database.dump`, `assets.tar.gz`, `downloads.tar.gz`, and `manifest.json` with the version and the SHA-256 of the other three. The settings in `/etc/sellright` are not in it.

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
key(label) = hex HMAC-SHA256(masterKey, "sellright-backup-<label>:<kitId>")
<part>.enc       openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -pass pass:<key("enc")>
<part>.enc.hmac  hex HMAC-SHA256(key("mac"), the .enc file)
```

## Restore

```bash
sudo sellright restore --kit recovery-kit.json --set /var/backups/sellright/<set>
```

This replaces the database, the pictures and the downloads. It checks the set, loads the database beside the live one and migrates it to the installed version, all while the shop runs. Then it backs up what is live, stops the shop, switches, starts and checks. If the restored data does not work, the old data comes back by itself.

A set made by a newer version is refused. Run `sudo sellright update` first.

## A new server after losing the old one

1. Install SellRight on the new server with the same domains.
2. Copy a backup set and the old server's recovery kit to it. An off-site set is copied as it is, with its `.enc` and `.hmac` files.
3. Run the restore above with the old kit.

The new server takes over the old master key, and the old kit becomes its kit. Mail settings are not in the backup: put them into `/etc/sellright/sellright.env` again.

CI goes through all of this on every pull request, on each supported system (`scripts/release/rehearse-host.sh`).
