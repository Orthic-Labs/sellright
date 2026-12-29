# Installing and running SellRight

SellRight is a Go server that also serves the React admin, the uploaded pictures and, if you want, HTTPS. The storefront (Qwik on Node.js) is a second, optional program. The database is PostgreSQL 17, which the installer and the Compose example bring along and which the PostgreSQL project maintains until November 2029. SellRight is tested on PostgreSQL 19 as well, for a server you run yourself; the installer cannot move a store from 17 to 19, and a data folder of 17 cannot be opened by 19, so do not only change the number in the Compose file.

## Which way is yours

| You want to | Go to |
|---|---|
| Look before installing | [demo.sellright.cc](https://demo.sellright.cc): a synthetic shop or portfolio with its admin, nothing to set up |
| Run a shop on a new server of its own (start here) | [On a server of its own](#on-a-server-of-its-own) |
| Keep an HTTPS proxy you already have (advanced) | [Another web server in front](#another-web-server-in-front), or [Compose with your proxy](#https-with-your-own-proxy) |
| Run it with Docker Compose | [With Docker Compose](#with-docker-compose), with your proxy or with [the Caddy in the example](#https-with-the-caddy-in-the-example) |

For a shop on a new server you need:

- a supported Linux server (listed below) and a terminal on it, or an agent you allow to use one;
- a domain and access to its DNS;
- for order e-mails, an e-mail provider that gives you SMTP access;
- to take payments, an account with a payment provider (Stripe, NMI or Sezzle): test keys first, live keys when you open.

That way needs no Redis, Node.js, Docker or separate web server. The storefront brings its own Node.js.

| | On a server of its own | With Docker Compose |
|---|---|---|
| Download | Public | The images are private: you need read access and `docker login` |
| PostgreSQL | Installed for you | A container in the example |
| HTTPS | Built in, or your web server | Your web server, or the Caddy in the example |
| Updates and backups | `sudo sellright update`, nightly backups | Yours, with the recipes below |

To build your own storefront with a coding agent, see the [agent guide](../guides/agent-storefront.md).

## On a server of its own

What you need:

- Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13, with systemd, on x86-64 or ARM64.
- 1 GB of memory (2 GB with the storefront) and 5 GB of free disk.
- A domain for the admin, and another one for the shop if you install the storefront, both pointing at this server.
- Ports 80 and 443 open and not used by another program. With a web server in front, use [`--no-tls`](#another-web-server-in-front) instead.

```bash
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

| Option | Meaning |
|---|---|
| `--domain NAME` | The admin's domain. Without it the installer asks. |
| `--storefront NAME` | Also install the storefront, on this domain. |
| `--email ADDRESS` | Where the certificate authority may write to you. Optional. |
| `--no-tls` | A web server in front does HTTPS. See below. |

The installer checks the signature of the release, installs PostgreSQL 17 from the PostgreSQL project's packages, makes the database and its secrets, and starts the services. Running it again keeps the settings that are there.

### Read the installer before you run it

Piped into `sudo sh`, the script itself is protected by HTTPS from GitHub only; it then checks the signature of the program before it runs it. To check the script too, download one version of it, verify and read it, then run it. This needs [cosign](https://docs.sigstore.dev/cosign/system_config/installation/).

```bash
v=0.4.34   # the version you want, from the releases page
base=https://github.com/Orthic-Labs/sellright/releases/download/v$v
curl -fsSL -O "$base/install.sh" -O "$base/SHA256SUMS" -O "$base/SHA256SUMS.sigstore.json"
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "https://github.com/Orthic-Labs/sellright/.github/workflows/release.yml@refs/tags/v$v" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
less install.sh
sudo sh install.sh --domain admin.example.com --storefront shop.example.com
```

The signature covers `SHA256SUMS`, which lists the installer and the archives. It does not cover PostgreSQL, which comes from apt.postgresql.org with that project's own key.

### Claim the installation

At the end the installer prints a private link. It works once, for 7 days, and only while there is no owner. Whoever opens it becomes the owner, so do not paste it into chats, tickets or logs. Open it, create the owner account, then name the store.

Then, in the admin: create a first product, look at the draft shop, set up payments, mail and shipping, download the recovery kit, and publish when the checklist allows it.

If the link does not open yet because the domain or the certificate is not ready (the installer warns about this), fix the DNS or the ports and run `sudo sellright setup-link`. It prints a new link and the old one stops working.

### Commands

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
| `/var/lib/sellright/` | Pictures, certificates, and the files of your apps for download: `downloads/<store id>/`, one folder for each store. |
| `/var/backups/sellright/` | Backup sets. |

The services are `sellright.service`, `sellright-storefront.service` and `sellright-backup.timer`. `sellright.service` runs `sellright-engine worker`: it answers requests and runs the scheduled jobs.

### What an update does

It downloads the new release and checks its signature and checksums while the shop runs. Then it turns maintenance on, writes a backup, migrates the database, switches to the new version, starts it and checks that it works. If it does not work, the update goes back to the version before by itself and opens the shop again. The database is not taken back: every version accepts the schema of the next, and orders that came in meanwhile are kept.

The storefront keeps the script files of earlier versions for 8 days in `/var/lib/sellright-storefront`, so a page that is open during the update goes on working.

A release is signed by the release workflow of this repository. The signature names the version, so a file from another place, another workflow or another version is refused.

### Another web server in front

Install with `--no-tls`. SellRight then listens on `127.0.0.1:3300` for all its domains. The web server does HTTPS and must set these headers itself, whatever the visitor sent: `Host`, `X-Real-IP` (the visitor's address) and `X-Forwarded-Proto: https`. An nginx example is [below](#https-with-your-own-proxy).

### Mail

Fill in the `SMTP_` lines of `/etc/sellright/sellright.env` and run `sudo sellright restart`. Without them no order mails are sent.

## With Docker Compose

### Get access to the images

The images `ghcr.io/orthic-labs/sellright` and `ghcr.io/orthic-labs/sellright-storefront` are **private**. An anonymous `docker pull` is refused. You need a GitHub account that has been given read access to both packages, and a personal access token (classic) with `read:packages`. Without that, [install on a server](#on-a-server-of-its-own): those downloads are public.

```bash
read -rs TOKEN   # paste the token; it is not shown
echo "$TOKEN" | docker login ghcr.io -u <your GitHub name> --password-stdin
unset TOKEN
```

Log in as the same user that runs `docker compose` (with `sudo` if you use it there).

### Install

What you need: Docker Engine with the Compose plugin, on x86-64 or ARM64; a domain for the admin, and another for the shop if you want the storefront, pointing at the server; and for HTTPS either your own web server holding ports 80 and 443, or those two ports free for the Caddy in the example. SellRight itself listens on `127.0.0.1:3300` only, and PostgreSQL publishes no port.

Use a new, empty folder, and name the version. The [Caddy in the example](#https-with-the-caddy-in-the-example) needs 0.2.0 or newer.

```bash
v=0.4.34   # the version you want, from the releases page; for the Caddy in the example, 0.2.0 or newer
mkdir sellright && cd sellright
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:$v container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

`container init` writes `compose.yaml`, `.env` (the version), `database.env` and `sellright.env`, and never replaces one that is there. `sellright.env` holds the master key that opens the stored payment settings: keep a copy away from this machine.

The last command prints a private token. After HTTPS works, open `https://admin.example.com/setup?token=<token>`, create the owner account and name the store. The token works once, for 7 days, while there is no owner; do not paste it into chats, tickets or logs. Running the command again makes a new one.

The `sellright` service runs `worker`, so it answers requests and runs the scheduled jobs. The `prepare` service runs before it, makes the database when it is missing and migrates it. For mail, fill in the `SMTP_` lines of `sellright.env` and run `docker compose up -d --wait`.

### HTTPS with your own proxy

The web server must pass the `Host` header on and set `X-Real-IP` and `X-Forwarded-Proto` itself. With nginx, and certificates you already have:

```nginx
server {
    listen 443 ssl;
    server_name admin.example.com shop.example.com;
    ssl_certificate     /path/to/fullchain.pem;
    ssl_certificate_key /path/to/privkey.pem;
    client_max_body_size 11m;   # uploads in the admin

    location / {
        proxy_pass http://127.0.0.1:3300;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-Proto https;
    }
}
```

Sign-in and claiming need HTTPS: the cookies are not sent over plain HTTP. Check the way through with `curl -fsS https://admin.example.com/v1/health`, which answers with the running version.

### HTTPS with the Caddy in the example

For a Linux server whose ports 80 and 443 are free and open, with the domains pointing straight at it. It needs 0.2.0 or newer: the `compose.yaml` written by releases up to 0.1.2 does not have it.

An existing folder keeps its old `compose.yaml`, so replace that first. [Update](#update) to the newer release, then, in the Compose folder, let `container init` of that release write its files into an empty folder and copy only its `compose.yaml` over yours (the domain given here goes into files that you do not copy):

```bash
v=X.Y.Z   # the release you updated to
new=$(mktemp -d)
docker run --rm --user "$(id -u):$(id -g)" -v "$new:/out" ghcr.io/orthic-labs/sellright:$v container init --domain admin.example.com &&
  cp "$new/compose.yaml" compose.yaml
```

Then, in the Compose folder, copy your two domain lines to `.env`, add `caddy` to the profiles there, and start:

```bash
grep -E '^SELLRIGHT_(DOMAIN|STOREFRONT_DOMAINS)=' sellright.env >> .env
if grep -q '^COMPOSE_PROFILES=' .env; then sed -i 's/^COMPOSE_PROFILES=storefront$/COMPOSE_PROFILES=storefront,caddy/' .env; else echo 'COMPOSE_PROFILES=caddy' >> .env; fi
if docker compose config --services | grep -qx caddy; then
  docker compose up -d --wait
else
  echo 'Caddy is not switched on: compose.yaml must have the caddy service, and COMPOSE_PROFILES in .env must name caddy' >&2
  false
fi
```

- Caddy gets and renews the certificates and sends HTTP to HTTPS. It answers 421 to any other name. It refuses to start when a name in `.env` is not a domain name; `docker compose logs caddy` says why, and why a certificate did not come.
- It uses the host's network, so that visitors' addresses are real ones. It passes on the public host name, `https` and that address, and replaces whatever a visitor claimed. It keeps no page cache.
- Certificates are in the volume `caddy_data`. It stays through restarts and updates; `docker compose down -v` deletes it with everything else.
- The volume `page_files` holds the storefront's script files of earlier versions, for 8 days: a page that is open during an update goes on working. It needs no backup. A `compose.yaml` from before it has no such volume; the storefront then says so in its log and runs as before. To add it, replace `compose.yaml` the way the section on Caddy above does.
- Behind a CDN or another proxy, Caddy would see that proxy's address as the visitor's: use [your own proxy](#https-with-your-own-proxy) setup there.
- When you change a domain, change it in `sellright.env` and in `.env`, then run `docker compose up -d --wait`.

### Back up

Run this in the Compose folder. The shop and the admin are down while it runs, so that the database and the files belong together.

```bash
umask 077
dir=$PWD/backup/$(date -u +%Y%m%dT%H%M%SZ); mkdir -p "$dir"
docker compose stop sellright
docker compose exec -T postgres pg_dump -U postgres -Fc sellright > "$dir/database.dump"
docker run --rm --volumes-from "$(docker compose ps -aq sellright)" -v "$dir:/backup" postgres:17-bookworm tar -C /var/lib/sellright -czf /backup/data.tar.gz .
cp compose.yaml .env database.env sellright.env "$dir/"
docker compose up -d --wait
```

Check that the commands succeeded, then copy the folder off the machine. It holds customer data and every secret of the installation: protect it.

### Update

1. Back up.
2. Set the new version in `.env` (`SELLRIGHT_VERSION=`).
3. `docker compose pull && docker compose up -d --wait`
4. `curl -fsS https://admin.example.com/v1/health`

The update does not rewrite `compose.yaml`. There is no automatic way back. To go back one release, put the old number in `.env` and run `docker compose up -d --wait` again: the database stays as it is, and every version accepts the schema of the next. To go back further, restore the backup made before the update.

### Restore

This replaces the database with the one of the backup. On a new machine, make an empty folder, log in to the registry, and start at the first command. The backup's version or a newer one must be in `.env`.

```bash
dir=/path/to/backup/<time>
cp "$dir/compose.yaml" "$dir/.env" "$dir/database.env" "$dir/sellright.env" .
docker compose down
docker compose run --rm prepare          # makes the database accounts when they are missing
docker compose exec -T postgres psql -U postgres -d postgres -v ON_ERROR_STOP=1 \
  -c "DROP DATABASE sellright WITH (FORCE)" \
  -c "CREATE DATABASE sellright OWNER sellright TEMPLATE template0 ENCODING 'UTF8' LOCALE 'C.UTF-8'" \
  -c "REVOKE ALL ON DATABASE sellright FROM PUBLIC" \
  -c "GRANT CONNECT ON DATABASE sellright TO sellright_app"
docker compose exec -T postgres pg_restore -U postgres -d sellright --exit-on-error --single-transaction < "$dir/database.dump"
docker compose up --no-start
docker run --rm --volumes-from "$(docker compose ps -aq sellright)" -v "$dir:/backup:ro" postgres:17-bookworm tar -C /var/lib/sellright -xzf /backup/data.tar.gz
docker compose up -d --wait
```

Stop at the first command that fails. Files added after the backup stay in the volume. CI rehearses the install, the claim and a change of version of this setup, with your own proxy and with the Caddy in the example, but not this backup and restore: try them on a spare machine before you rely on them.

### Check the images

The images are signed. After `docker login`: `cosign verify --certificate-identity https://github.com/Orthic-Labs/sellright/.github/workflows/release.yml@refs/tags/v<version> --certificate-oidc-issuer https://token.actions.githubusercontent.com ghcr.io/orthic-labs/sellright:<version>`.

## Making a release

1. Rename `## [Unreleased]` in `CHANGELOG.md` to `## <version>` in a pull request, start a new `## [Unreleased]` above it, and merge it.
2. Tag that commit of `main`: `git tag v<version> && git push origin v<version>`.

`.github/workflows/release.yml` does the rest: it waits for CI, builds and signs the files, installs them on every supported system on both processors, updates the previous release to the new one, publishes the GitHub release and the images, and finally runs the one-line install as published. Every installation then finds the version with `sellright update`.
