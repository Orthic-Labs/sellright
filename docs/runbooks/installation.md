# Installing and running SellRight

SellRight is one program. It serves the API, the admin, the uploaded pictures and HTTPS, and it runs the scheduled jobs. It needs PostgreSQL 17. The storefront is a second, optional program.

There are two ways to run it. On a server of its own it installs and updates itself. With Docker Compose you get an image and an example, and you look after HTTPS, backups and updates.

## On a server of its own

You need Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13, on x86-64 or ARM64, with 1 GB of memory (2 GB with the storefront) and 5 GB of free disk. Point your domains at the server and open ports 80 and 443. Then:

```bash
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

| Option | Meaning |
|---|---|
| `--domain NAME` | The admin's domain. Without it the installer asks. |
| `--storefront NAME` | Also install the storefront, on this domain. |
| `--email ADDRESS` | Where the certificate authority may write to you. Optional. |
| `--no-tls` | A web server in front does HTTPS. See below. |

The installer checks the signature of the release, installs PostgreSQL 17 from the PostgreSQL project's packages, makes the database and its secrets, starts the services, and prints a link. The person who opens the link becomes the owner. Running the installer again keeps the settings that are there.

After that:

| Command | What it does |
|---|---|
| `sudo sellright status` | Shows what runs, and whether it is well. |
| `sudo sellright update` | Installs the newest release. |
| `sudo sellright update --check` | Only says whether there is one. |
| `sudo sellright backup` | Writes a backup set. One is made every night too. |
| `sudo sellright restore` | Puts a backup set back. See [recovery](recovery.md). |
| `sudo sellright recovery-kit` | Prints the recovery kit. Keep a copy away from the server. |
| `sudo sellright setup-link` | Prints a new link to claim an installation that has no owner. |
| `sudo sellright reset-admin EMAIL` | Gives an administrator a new password. |
| `sudo sellright maintenance on` | Closes the shop for a while; `off` opens it. |
| `sudo sellright restart` | Applies changed settings. Settings that do not work are refused, and the shop keeps running. |
| `sudo sellright logs` | Follows the log. |

### Where things are

| Path | Contents |
|---|---|
| `/etc/sellright/sellright.env` | The settings: domains, mail, secrets. |
| `/etc/sellright/database.env` | The database owner's address, for migrations. Only root can read it. |
| `/etc/sellright/recovery-kit.json` | The recovery kit. |
| `/opt/sellright/releases/` | The program, one folder per version. `current` points at the one in use. |
| `/var/lib/sellright/` | Pictures, downloads, certificates. |
| `/var/backups/sellright/` | Backup sets. |

The services are `sellright.service`, `sellright-storefront.service` and `sellright-backup.timer`.

### What an update does

It downloads the new release and checks its signature and checksums while the shop runs. Then it turns maintenance on, writes a backup, migrates the database, switches to the new version, starts it and checks that it works. If it does not work, the update goes back to the version before by itself and opens the shop again. The database is not taken back: every version accepts the schema of the next, and orders that came in meanwhile are kept.

A release is signed by the release workflow of this repository. The signature names the version, so a file from another place, another workflow or another version is refused.

### Another web server in front

Install with `--no-tls`. SellRight then listens on `127.0.0.1:3300` for all its domains. The web server does HTTPS and must set these headers itself, whatever the visitor sent: `Host`, `X-Real-IP` (the visitor's address) and `X-Forwarded-Proto: https`.

### Mail

Fill in the `SMTP_` lines of `/etc/sellright/sellright.env` and run `sudo sellright restart`. Without them no order mails are sent.

## With Docker Compose

The image writes the example into the folder you are in:

```bash
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright container init --domain admin.example.com --storefront shop.example.com
docker compose up -d
docker compose exec sellright sellright-engine setup-link
```

The last command prints a token. Open `https://admin.example.com/setup?token=<token>` to become the owner.

- **HTTPS**: your proxy sends the domains to `127.0.0.1:3300` and sets the headers named above.
- **Update**: change `SELLRIGHT_VERSION` in `.env` and run `docker compose up -d`. The `prepare` service migrates the database first. Back up before you do.
- **Back up**: `docker compose exec -T postgres pg_dump -U postgres -Fc sellright > sellright.dump`, the volume `data`, and `sellright.env`.

The images are signed. To check one: `cosign verify --certificate-identity https://github.com/Orthic-Labs/sellright/.github/workflows/release.yml@refs/tags/v<version> --certificate-oidc-issuer https://token.actions.githubusercontent.com ghcr.io/orthic-labs/sellright:<version>`.

## Making a release

1. Rename `## [Unreleased]` in `CHANGELOG.md` to `## <version>` in a pull request, start a new `## [Unreleased]` above it, and merge it.
2. Tag that commit of `main`: `git tag v<version> && git push origin v<version>`.

`.github/workflows/release.yml` does the rest: it waits for CI, builds and signs the files, installs them on every supported system on both processors, updates the previous release to the new one, publishes the GitHub release and the images, and finally runs the one-line install as published. Every installation then finds the version with `sellright update`.
