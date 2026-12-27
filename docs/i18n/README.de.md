[English](../../README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Français](README.fr.md) · Deutsch · [हिन्दी](README.hi.md)

> Diese Seite ist eine Übersetzung. Weicht sie vom [englischen README](../../README.md) ab, gilt die englische Fassung.

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight: Commerce-Admin für mehrere Shops und REST-API auf deinem eigenen PostgreSQL" style="max-width:100%;height:auto"></picture>

<sub>Banner: die Admin-Oberfläche der öffentlichen Demo mit synthetischen Daten, aufgenommen am 26. Dezember 2026.</sub>

# SellRight

Ein selbst gehostetes Commerce-Backend für mehrere Shops: ein **Go-Server**, eine **von Go ausgelieferte React-Admin-Oberfläche** und eine **optionale Qwik-Storefront auf Node.js**. Als Datenbank dient PostgreSQL 17. Der Server, seine geplanten Jobs und die Admin-Oberfläche sind ein einziges Programm; die Storefront ist ein separates, das du weglassen kannst, um stattdessen die REST-API zu nutzen.

SellRight hält Katalog, Warenkörbe, Checkout, Zahlungen und Bestellabwicklung in einem einzigen System auf PostgreSQL-Basis. Die mitgelieferte Qwik-Storefront ermittelt den Shop anhand des Hosts der Anfrage; andere Storefronts nutzen die API eigenständig. Eine isolierte, synthetische Demo-Storefront liegt zur Evaluierung bei, nicht für den Einsatz bei Händlern.

> **Demo:** Probiere SellRight auf [demo.sellright.cc](https://demo.sellright.cc) samt Admin-Oberfläche aus: einen synthetischen Shop, [ein Portfolio](https://demo.sellright.cc/?site=portfolio) oder [ein Portfolio, das Prints verkauft](https://demo.sellright.cc/?site=prints). Über die Leiste oben wechselst du zwischen ihnen.

| Admin-Oberfläche | Storefront |
|---|---|
| [![Startseite der Admin-Oberfläche des Demo-Shops: zu versendende Bestellungen, Umsatz und neueste Bestellungen](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![Storefront des Demo-Shops: vier Produkte mit Preisen](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>Beide von [demo.sellright.cc](https://demo.sellright.cc), aufgenommen am 26. Dezember 2026.</sub>

> **Status:** Vor Version 1.0; geeignet für Entwicklung und Evaluierung. Der Produktiveinsatz erfordert die Abnahme des Zahlungs-Gateways, eine Probemigration, Backups und die Überprüfung des Rollbacks. Implementierte Adapter bedeuten nicht, dass jede Händlerinstallation die Abnahme bestanden hat.

> **Lizenz:** Apache License 2.0. Siehe [LICENSE](../../LICENSE) und [NOTICE](../../NOTICE).

## Was du bekommst

| Bereich | Enthalten |
|---|---|
| Katalog | Produkte, Varianten, Optionen, Kollektionen, Bilder, Bestand über mehrere Standorte, erwartete Wareneingänge und Lieferrückstände, Anfragen zur Benachrichtigung bei Wiederverfügbarkeit |
| Verkauf | Gutscheincodes und automatische Rabatte, Geschenkkarten, Guthaben im Kundenkonto, Punkte und Prämien, Steuerzonen, Versandarten, Wechselkurse, SheerID-Verifizierung |
| Checkout | Persistente, von Bestellungen getrennte Warenkörbe; maßgeblich sind die Preise des Servers; Bestand wird in der Datenbank reserviert |
| Zahlungen | Stripe, NMI und Sezzle; Zahlungsabgleich, Erstattungen und Aufzeichnungen zu Zahlungsanfechtungen. Mit einem implementierten Adapter wird nicht behauptet, dass jede Händlerinstallation die Abnahme bestanden hat |
| Bestellungen | Bestellentwürfe, Bearbeitung von Bestellungen mit Zahlung des Differenzbetrags, Teillieferungen, Import von Sendungsdaten, Kundenretouren, abgebrochene Warenkörbe, Synchronisierung mit dem Lager (VeraCore) |
| Kunden und Inhalte | Konten, Anmeldung mit Google, Produktbewertungen, Affiliates, Newsletter, Blog, Fotogalerien und Portfolio-Websites, mit oder ohne Shop, SEO und Sitemaps, Transaktions-E-Mails |
| Softwareverkauf | Lizenzen mit Geräteaktivierung, geschützte Updates und Downloads, Stripe-Abonnements, App-Store-Käufe |
| Administration | Mehrere Shops, Rollen und Berechtigungen für Mitarbeitende, Zwei-Faktor-Authentifizierung und Passkeys, Berichte, API-Tokens für [KI-Agenten und Skripte](../../docs/ADMIN-AGENTS.md) |
| Integration | REST mit OpenAPI-Vertrag, Webhooks, statische Katalogexporte, typisierter Storefront-Client |
| Storefront | Generische Qwik-Storefront, die den Shop anhand des Hosts der Anfrage ermittelt |
| Mobil | [SellRight Admin für iOS](../../ios/README.md) deckt den Shop-Betrieb ab; Push-Mitteilungen und Live-Aktivitäten erfordern die Einrichtung von APNs ([Anleitung](../../docs/IOS-PUSH-SETUP.md)). Android ist geplant. |

## Stack

| Teil | Umgesetzt mit |
|---|---|
| Server | Ein Go-Programm: API, geplante Jobs, Migrationen, HTTPS, Installer und Updater |
| Datenbank | PostgreSQL 17, Row-Level Security zwischen Shops, Geldbeträge als ganzzahlige Cent-Werte |
| Admin-Oberfläche | React 19, Vite, Tailwind CSS |
| Storefront (optional) | Qwik 2 (Release Candidate) auf Node.js 26 |
| iOS-App | Natives Swift |
| Releases | Mit Sigstore signiert; native Installation unter Ubuntu und Debian (x86-64, ARM64) oder Docker-Images |

Zu den Systemgrenzen siehe [Architektur](../../docs/ARCHITECTURE.md), zu den Details [Funktionen](../../docs/FEATURES.md).

## Auf deinem Linux-Server installieren

Du brauchst Ubuntu 22.04, 24.04 oder 26.04 oder Debian 12 oder 13, mit systemd, auf x86-64 oder ARM64; 1 GB Arbeitsspeicher (2 GB mit der Storefront) und 5 GB freien Speicherplatz; eine Domain für die Admin-Oberfläche und eine weitere für den Shop, wenn du die Storefront möchtest, wobei beide auf den Server zeigen; sowie die Ports 80 und 443, die frei sein müssen (oder `--no-tls` hinter deinem eigenen Webserver).

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

Der Befehl installiert SellRight und PostgreSQL, holt die HTTPS-Zertifikate und gibt einen privaten Link aus, der nur einmal funktioniert. Öffne ihn, lege das Inhaberkonto an, wähle einen Shop oder ein Portfolio (auch ein Portfolio kann Prints verkaufen), gib ihm einen Namen und verbinde Cloudflare und einen Bildspeicher, wenn du möchtest. Gib den Link nicht weiter, und auch nicht das Wiederherstellungspaket. `sudo sellright update` installiert neue Versionen und kehrt von selbst zur vorherigen zurück, wenn eine nicht funktioniert.

Wenn du den Installer zuerst prüfen und lesen möchtest, siehe [Den Installer vor dem Ausführen lesen](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it). Backups werden in [Backup und Wiederherstellung](../../docs/runbooks/recovery.md) beschrieben.

## Mit Docker Compose betreiben

**Die Docker-Images sind privat.** Ein anonymer Pull wird abgelehnt: Du brauchst Lesezugriff auf die Pakete und musst vor allen folgenden Schritten `docker login ghcr.io` mit einem Token ausführen, das die Berechtigung `read:packages` hat. Um HTTPS, Backups und Updates kümmerst du dich selbst.

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.16 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

Der letzte Befehl gibt ein einmalig verwendbares Token für `https://admin.example.com/setup?token=<token>` aus. Webserver-Einrichtung, Anmeldung, Updates, Backup und Wiederherstellung stehen unter [Mit Docker Compose](../../docs/runbooks/installation.md#with-docker-compose).

## Aus dem Quellcode entwickeln

Go 1.27.5 oder neuer ([engine/go.mod](../../engine/go.mod)), Node.js 26.15.1 oder neuer ([.nvmrc](../../.nvmrc)), pnpm 12.30.1 oder neuer ([package.json](../../package.json)) und PostgreSQL 17.

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

Lege auf einem eigenen PostgreSQL, das keine echten Daten enthält, eine Datenbank mit einem Schema-Eigentümer und einer unprivilegierten Laufzeitrolle an. Die Passwörter unten sind nur für deinen Rechner gedacht; zu den Rollen siehe das [Runbook zu den Datenbankrollen](../../docs/runbooks/postgres-app-role.md).

```sh
psql -h 127.0.0.1 -U postgres -d postgres -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE sellright LOGIN PASSWORD 'dev-owner';
CREATE ROLE sellright_app LOGIN NOINHERIT PASSWORD 'dev-app';
CREATE ROLE sellright_resolver NOLOGIN NOINHERIT BYPASSRLS;
GRANT sellright_resolver TO sellright WITH INHERIT TRUE;
CREATE DATABASE sellright_dev OWNER sellright;
\connect sellright_dev
GRANT CONNECT ON DATABASE sellright_dev TO sellright_app;
GRANT USAGE ON SCHEMA public TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO sellright_app;
SQL
```

Führe die Migrationen aus und lege dann einen ersten Shop und dessen Inhaber an (das Passwort wird eingetippt und nicht in deiner Shell-History gespeichert):

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` beantwortet Anfragen auf Port 3300 und führt **keine** geplanten Jobs aus. Wenn du sie brauchst (E-Mail, Wiederherstellung von Zahlungen, Freigabe von reserviertem Bestand), führe stattdessen `JOBS_ENABLED=1 engine/bin/sellright-engine worker` aus; das erledigt beides. Der API-Vertrag dieses Entwicklungsservers liegt unter `http://localhost:3300/v1/openapi.json`.

Der Entwicklungsserver der Admin-Oberfläche und die Storefront sind eigene Prozesse. Jeder braucht ein eigenes Terminal:

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

So betreibst du die gebaute Storefront für sich allein gegen eine API, ohne den Entwicklungsserver:

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` legt den Build auf einen Shop fest. Ohne diese Variable wählt die Storefront den Shop anhand des Hostnamens der Anfrage, der dann einer der Hostnamen des Shops sein muss ([Storefront-Einstellungen](../../packages/storefront/README.md)). Regeln und Tests der Engine findest du unter [Engine](../../engine/README.md).

## Prüfen

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

Bei jedem Pull Request führt GitHub Folgendes aus: Tests, Formatprüfung, vet und Builds der Engine; Lint, Typprüfung sowie Tests und Builds von Admin-Oberfläche, Client und Storefront; die Browser-Testsuiten; und die Probeläufe des Server-Installers und von Docker Compose. `pnpm deps:audit` wird dabei nicht ausgeführt. Ein Commit auf `main` mit exakt den Dateien, mit denen sein Pull Request bestanden hat, wird nicht erneut getestet.

## Dokumentation

- [Installation und Betrieb](../../docs/runbooks/installation.md)
- [Architektur](../../docs/ARCHITECTURE.md)
- [E-Mail-Versand](../../docs/EMAIL.md)
- [Migrationen](../../docs/runbooks/migrations.md)
- [Isolierte synthetische Demo](../../deploy/demo/README.md)
- [Mitwirken](../../CONTRIBUTING.md)
- [Sicherheitslücken melden](../../SECURITY.md)
- [Changelog](../../CHANGELOG.md)

## Lizenz

SellRight steht unter der **Apache License 2.0**. Siehe [LICENSE](../../LICENSE) und [NOTICE](../../NOTICE).

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · Mehr: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
