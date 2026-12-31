[English](../../README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · Français · [Deutsch](README.de.md) · [हिन्दी](README.hi.md)

> Cette page est une traduction. En cas de différence avec le [README en anglais](../../README.md), c’est la version anglaise qui est à jour.

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight : administration e-commerce multiboutique et API REST sur votre propre PostgreSQL" style="max-width:100%;height:auto"></picture>

<sub>Bannière : l’interface d’administration de la démo publique, avec des données synthétiques, capturée le 26 décembre 2026.</sub>

# SellRight

Un backend e-commerce multiboutique auto-hébergé : un **serveur Go**, une **interface d’administration React servie par Go** et une **vitrine Qwik facultative sur Node.js**. La base de données est PostgreSQL 17. Le serveur, ses tâches planifiées et l’administration forment un seul programme ; la vitrine en est un autre, que vous pouvez laisser de côté pour utiliser directement l’API REST.

SellRight réunit le catalogue, les paniers, le tunnel de commande, les paiements et la gestion des commandes dans un seul système adossé à PostgreSQL. La vitrine Qwik fournie détermine la boutique d’après l’hôte de chaque requête ; les autres vitrines consomment l’API de façon indépendante. Une vitrine de démonstration isolée, aux données synthétiques, est incluse à des fins d’évaluation, et non pour un déploiement marchand.

> **Démo :** essayez-la sur [demo.sellright.cc](https://demo.sellright.cc) avec son interface d’administration : une boutique synthétique, [un portfolio](https://demo.sellright.cc/?site=portfolio) ou [un portfolio qui vend des tirages](https://demo.sellright.cc/?site=prints). La barre du haut permet de passer de l’un à l’autre.

| Administration | Vitrine |
|---|---|
| [![Accueil de l’administration de la boutique de démonstration : commandes à expédier, chiffre d’affaires et commandes récentes](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![Vitrine de la boutique de démonstration : quatre produits avec leurs prix](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>Les deux images proviennent de [demo.sellright.cc](https://demo.sellright.cc), capturées le 26 décembre 2026.</sub>

> **Statut :** version antérieure à la 1.0 ; convient au développement et à l’évaluation. L’adoption en production exige la recette des passerelles de paiement, une répétition à blanc de la migration, des sauvegardes et la vérification du retour arrière. La présence d’adaptateurs implémentés ne signifie pas que chaque déploiement marchand a été validé en recette.

> **Licence :** Apache License 2.0. Voir [LICENSE](../../LICENSE) et [NOTICE](../../NOTICE).

## Ce que vous obtenez

| Domaine | Inclus |
|---|---|
| Catalogue | Produits, variantes, options, collections, images, stocks sur plusieurs emplacements, arrivages prévus et commandes en attente de réapprovisionnement, demandes d’alerte de retour en stock |
| Vente | Codes promo et remises automatiques, cartes cadeaux, avoirs sur le compte client, points et récompenses, zones de taxation, modes de livraison, taux de change, vérification SheerID |
| Tunnel de commande | Paniers persistants distincts des commandes ; prix déterminés par le serveur, qui fait foi ; stock réservé dans la base de données |
| Paiements | Stripe, NMI et Sezzle ; rapprochement, remboursements et suivi des litiges. Un adaptateur implémenté ne permet pas d’affirmer que chaque déploiement marchand a été validé en recette |
| Commandes | Commandes provisoires, modification des commandes avec paiement du solde, expédition partielle, import des numéros de suivi, retours clients, paniers abandonnés, synchronisation avec l’entrepôt (VeraCore) |
| Clients et contenu | Comptes, connexion avec Google, avis sur les produits, affiliés, newsletter, blog, galeries photo et sites portfolio, avec ou sans boutique, SEO et sitemaps, e-mails transactionnels |
| Vente de logiciels | Licences avec activation par appareil, mises à jour et téléchargements protégés, abonnements Stripe, achats App Store |
| Administration | Plusieurs boutiques, rôles et autorisations du personnel, authentification à deux facteurs et clés d’accès (passkeys), rapports, jetons d’API pour [les agents IA et les scripts](../../docs/ADMIN-AGENTS.md) |
| Intégration | REST avec un contrat OpenAPI, webhooks, exports statiques du catalogue, client typé pour vitrines |
| Vitrine | Vitrine Qwik générique qui détermine la boutique d’après l’hôte de la requête |
| Mobile | [SellRight Admin pour iOS](../../ios/README.md) couvre la gestion de la boutique ; les notifications push et les activités en direct (Live Activities) nécessitent la configuration d’APNs ([guide](../../docs/IOS-PUSH-SETUP.md)). Android est prévu. |

## Stack technique

| Partie | Technologies |
|---|---|
| Serveur | Un seul programme Go : API, tâches planifiées, migrations, HTTPS, programme d’installation et de mise à jour |
| Base de données | PostgreSQL 17, sécurité au niveau des lignes (row-level security) entre les boutiques, montants stockés en centimes entiers |
| Administration | React 19, Vite, Tailwind CSS |
| Vitrine (facultative) | Qwik 2 (release candidate) sur Node.js 26 |
| Application iOS | Swift natif |
| Versions publiées | Signées avec Sigstore ; installation native sur Ubuntu et Debian (x86-64, ARM64), ou images Docker |

Voir [l’architecture](../../docs/ARCHITECTURE.md) pour les frontières entre composants et [les fonctionnalités](../../docs/FEATURES.md) pour le détail.

## Installer sur votre serveur Linux

Il vous faut Ubuntu 22.04, 24.04 ou 26.04, ou Debian 12 ou 13, avec systemd, sur x86-64 ou ARM64 ; 1 Go de mémoire (2 Go avec la vitrine) et 5 Go d’espace disque libre ; un domaine pour l’administration, et un autre pour la boutique si vous voulez la vitrine, tous deux pointant vers le serveur ; et les ports 80 et 443 libres (ou `--no-tls` derrière votre propre serveur web).

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

Cette commande installe SellRight et PostgreSQL, obtient les certificats HTTPS et affiche un lien privé qui ne fonctionne qu’une fois. Ouvrez-le, créez le compte propriétaire, choisissez une boutique ou un portfolio (un portfolio peut aussi vendre des tirages), donnez-lui un nom, puis connectez Cloudflare et un stockage d’images si vous le souhaitez. Ne partagez pas le lien, ni le kit de récupération. `sudo sellright update` installe les nouvelles versions et revient de lui-même à la version précédente quand l’une d’elles ne fonctionne pas.

Pour vérifier et lire d’abord le programme d’installation, voir [Lire le programme d’installation avant de l’exécuter](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it). Les sauvegardes sont traitées dans [Sauvegarde et récupération](../../docs/runbooks/recovery.md).

## Exécuter avec Docker Compose

**Les images Docker sont privées.** Un pull anonyme est refusé : avant toute chose, vous devez avoir un accès en lecture aux paquets et exécuter `docker login ghcr.io` avec un jeton disposant de `read:packages`. HTTPS, les sauvegardes et les mises à jour sont à votre charge.

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.40 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

La dernière commande affiche un jeton à usage unique pour `https://admin.example.com/setup?token=<token>`. La configuration du serveur web, la connexion, les mises à jour, la sauvegarde et la restauration sont décrites dans [Avec Docker Compose](../../docs/runbooks/installation.md#with-docker-compose).

## Développer depuis les sources

Go 1.27.5 ou version ultérieure ([engine/go.mod](../../engine/go.mod)), Node.js 26.15.1 ou version ultérieure ([.nvmrc](../../.nvmrc)), pnpm 12.30.1 ou version ultérieure ([package.json](../../package.json)) et PostgreSQL 17.

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

Créez une base de données avec un propriétaire du schéma et un rôle d’exécution sans privilèges, sur un PostgreSQL à vous qui ne contient aucune donnée réelle. Les mots de passe ci-dessous sont réservés à votre machine ; voir le [runbook des rôles de base de données](../../docs/runbooks/postgres-app-role.md) pour les rôles.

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

Exécutez les migrations, puis créez une première boutique et son propriétaire (le mot de passe est saisi au clavier, et non conservé dans l’historique de votre shell) :

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` répond aux requêtes sur le port 3300 et n’exécute **aucune** tâche planifiée. Quand vous en avez besoin (e-mails, reprise des paiements, libération du stock réservé), exécutez `JOBS_ENABLED=1 engine/bin/sellright-engine worker` à la place ; cette commande fait les deux. Le contrat d’API de ce serveur de développement se trouve à l’adresse `http://localhost:3300/v1/openapi.json`.

Le serveur de développement de l’administration et la vitrine sont des processus à part entière. Chacun occupe un terminal :

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

Pour exécuter seule la vitrine compilée, reliée à une API, sans le serveur de développement :

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` lie le build à une seule boutique. Sans cette variable, la vitrine choisit la boutique d’après le nom d’hôte de la requête, qui doit alors être l’un des noms d’hôte de la boutique ([paramètres de la vitrine](../../packages/storefront/README.md)). Voir [le moteur](../../engine/README.md) pour ses règles et ses tests.

## Vérifier

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

À chaque pull request, GitHub exécute les tests, le formatage, vet et les builds du moteur ; le lint, les types ainsi que les tests et les builds de l’administration, du client et de la vitrine ; les suites de tests dans le navigateur ; et les répétitions à blanc de l’installation sur serveur et avec Docker Compose. Il n’exécute pas `pnpm deps:audit`. Un commit sur `main` dont les fichiers sont exactement ceux avec lesquels sa pull request a réussi n’est pas testé à nouveau.

## Documentation

- [Installation et exécution](../../docs/runbooks/installation.md)
- [Architecture](../../docs/ARCHITECTURE.md)
- [Envoi des e-mails](../../docs/EMAIL.md)
- [Migrations](../../docs/runbooks/migrations.md)
- [Démo synthétique isolée](../../deploy/demo/README.md)
- [Contribuer](../../CONTRIBUTING.md)
- [Signalement des problèmes de sécurité](../../SECURITY.md)
- [Journal des modifications](../../CHANGELOG.md)

## Licence

SellRight est distribué sous licence **Apache License 2.0**. Voir [LICENSE](../../LICENSE) et [NOTICE](../../NOTICE).

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · Autres projets : [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
