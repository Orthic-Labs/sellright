[English](../../README.md) · [简体中文](README.zh-CN.md) · 日本語 · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Français](README.fr.md) · [Deutsch](README.de.md) · [हिन्दी](README.hi.md)

> このページは翻訳です。[英語版の README](../../README.md) と内容が異なる場合は、英語版が最新です。

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight: 自分の PostgreSQL で動かす、マルチストア対応コマースの管理画面と REST API" style="max-width:100%;height:auto"></picture>

<sub>バナー: 公開デモの管理画面。合成データを使用。2026年12月26日撮影。</sub>

# SellRight

セルフホスト型でマルチストア対応のコマースバックエンドです。**Go サーバー**、**Go が配信する React 製の管理画面**、**Node.js で動くオプションの Qwik ストアフロント**で構成されています。データベースは PostgreSQL 17 です。サーバー、定期実行ジョブ、管理画面はひとつのプログラムにまとまっています。ストアフロントは別のプログラムで、使わずに REST API を利用することもできます。

SellRight は、カタログ、カート、チェックアウト、決済、注文業務を、PostgreSQL を基盤とするひとつのシステムで管理します。付属の Qwik ストアフロントは、リクエストのホスト名からストアを判別します。ほかのストアフロントは、それぞれ独立して API を利用できます。評価用に、隔離された合成データのデモストアフロントも付属していますが、販売事業者の実運用向けではありません。

> **デモ:** [demo.sellright.cc](https://demo.sellright.cc) で、管理画面も含めて試せます。合成データのショップ、[ポートフォリオ](https://demo.sellright.cc/?site=portfolio)、[プリントを販売するポートフォリオ](https://demo.sellright.cc/?site=prints)があり、上部のバーで切り替えられます。

| 管理画面 | ストアフロント |
|---|---|
| [![デモショップの管理画面のホーム: 出荷待ちの注文、売上、最近の注文](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![デモショップのストアフロント: 価格付きの 4 つの商品](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>どちらも [demo.sellright.cc](https://demo.sellright.cc) の画面。2026年12月26日撮影。</sub>

> **ステータス:** 1.0 より前のバージョンで、開発と評価に適しています。本番環境で採用するには、決済ゲートウェイの受け入れテスト、移行リハーサル、バックアップ、ロールバックの検証が必要です。アダプターが実装されていても、すべての販売事業者の導入環境が受け入れテストに合格したという意味ではありません。

> **ライセンス:** Apache License 2.0。[LICENSE](../../LICENSE) と [NOTICE](../../NOTICE) を参照してください。

## 機能一覧

| 分野 | 含まれるもの |
|---|---|
| カタログ | 商品、バリエーション、オプション、コレクション、画像、複数拠点の在庫、入荷予定とバックオーダー、再入荷通知のリクエスト |
| 販売 | クーポンと自動割引、ギフトカード、ストアクレジット、ポイントと特典、税ゾーン、配送方法、為替レート、SheerID による資格確認 |
| チェックアウト | 注文とは別に保持される永続カート、サーバー側で確定する価格、データベース上での在庫引き当て |
| 決済 | Stripe、NMI、Sezzle。照合、返金、支払い異議申し立ての記録。アダプターが実装されていることは、すべての販売事業者の導入環境が受け入れテストに合格したと主張するものではない |
| 注文 | 下書き注文、差額の支払いを伴う注文編集、一部出荷、追跡情報のインポート、顧客からの返品、カゴ落ち、倉庫との同期 (VeraCore) |
| 顧客とコンテンツ | アカウント、Google サインイン、商品レビュー、アフィリエイト、ニュースレター、ブログ、フォトギャラリーとポートフォリオサイト（ショップの有無は問わない）、SEO とサイトマップ、トランザクションメール |
| ソフトウェア販売 | デバイスのアクティベーションに対応したライセンス、保護されたアップデートとダウンロード、Stripe のサブスクリプション、App Store での購入 |
| 管理画面 | 複数ストア、スタッフの役割と権限、二要素認証とパスキー、レポート、[AI エージェントとスクリプト](../../docs/ADMIN-AGENTS.md)用の API トークン |
| 連携 | OpenAPI コントラクト付きの REST、Webhook、静的なカタログのエクスポート、型付きのストアフロントクライアント |
| ストアフロント | リクエストのホスト名からストアを判別する汎用の Qwik ストアフロント |
| モバイル | [SellRight Admin for iOS](../../ios/README.md) でストア運営に対応。プッシュ通知とライブアクティビティには APNs の設定が必要（[ガイド](../../docs/IOS-PUSH-SETUP.md)）。Android 版は計画中。 |

## 技術スタック

| 部分 | 使用技術 |
|---|---|
| サーバー | ひとつの Go プログラム: API、定期実行ジョブ、マイグレーション、HTTPS、インストーラー、アップデーター |
| データベース | PostgreSQL 17、ストア間を分離する行レベルセキュリティ、金額はセント単位の整数 |
| 管理画面 | React 19、Vite、Tailwind CSS |
| ストアフロント（オプション） | Node.js 26 上の Qwik 2（リリース候補版） |
| iOS アプリ | ネイティブの Swift |
| リリース | Sigstore で署名。Ubuntu と Debian（x86-64、ARM64）へのネイティブインストール、または Docker イメージ |

各部分の境界は[アーキテクチャ](../../docs/ARCHITECTURE.md)、詳細は[機能](../../docs/FEATURES.md)を参照してください。

## Linux サーバーへのインストール

必要なものは次のとおりです。systemd を備えた Ubuntu 22.04、24.04、26.04、または Debian 12、13（x86-64 または ARM64）。1 GB のメモリ（ストアフロントも使う場合は 2 GB）と 5 GB の空きディスク容量。管理画面用のドメインと、ストアフロントを使う場合はショップ用の別のドメイン（どちらもサーバーに向けておきます）。空いているポート 80 と 443（自前の Web サーバーの背後に置く場合は `--no-tls`）。

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

このコマンドは、SellRight と PostgreSQL をインストールし、HTTPS 証明書を取得して、一度だけ使える非公開のリンクを表示します。リンクを開いてオーナーアカウントを作成し、ショップかポートフォリオを選び（ポートフォリオでもプリントを販売できます）、名前を付け、必要に応じて Cloudflare と画像ストレージを接続してください。このリンクとリカバリーキットは、誰とも共有しないでください。`sudo sellright update` は新しいバージョンをインストールし、正常に動作しない場合は自動的に元のバージョンに戻します。

先にインストーラーを検証して中身を読みたい場合は、[実行する前にインストーラーを読む](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it)を参照してください。バックアップについては[バックアップと復旧](../../docs/runbooks/recovery.md)を参照してください。

## Docker Compose で動かす

**Docker イメージは非公開です。** 匿名での pull は拒否されます。以下の作業の前に、パッケージの読み取り権限を得たうえで、`read:packages` を持つトークンを使って `docker login ghcr.io` を実行する必要があります。HTTPS、バックアップ、アップデートは自分で管理してください。

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.36 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

最後のコマンドは、`https://admin.example.com/setup?token=<token>` で使うワンタイムトークンを表示します。Web サーバーの設定、ログイン、アップデート、バックアップと復元については、[Docker Compose を使う場合](../../docs/runbooks/installation.md#with-docker-compose)を参照してください。

## ソースから開発する

Go 1.27.5 以降（[engine/go.mod](../../engine/go.mod)）、Node.js 26.15.1 以降（[.nvmrc](../../.nvmrc)）、pnpm 12.30.1 以降（[package.json](../../package.json)）、PostgreSQL 17 が必要です。

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

実データの入っていない自分の PostgreSQL に、スキーマ所有者のロールと特権を持たない実行時ロールを備えたデータベースを作成します。下のパスワードは自分のマシン専用です。ロールについては[データベースロールのランブック](../../docs/runbooks/postgres-app-role.md)を参照してください。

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

マイグレーションを実行し、最初のストアとそのオーナーを作成します（パスワードは手で入力するため、シェルの履歴には残りません）。

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` はポート 3300 でリクエストに応答しますが、定期実行ジョブは**一切実行しません**。ジョブ（メール、決済のリカバリー、引き当て済み在庫の解放）が必要なときは、代わりに `JOBS_ENABLED=1 engine/bin/sellright-engine worker` を実行してください。こちらは両方を行います。この開発サーバーの API コントラクトは `http://localhost:3300/v1/openapi.json` にあります。

管理画面の開発サーバーとストアフロントは、それぞれ独立したプロセスです。ターミナルをひとつずつ使います。

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

開発サーバーを使わず、ビルド済みのストアフロントだけを API に接続して動かすには、次のようにします。

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` は、ビルドをひとつのストアに固定します。指定しない場合、ストアフロントはリクエストのホスト名でストアを選びます。その場合、そのホスト名はストアのホスト名のいずれかでなければなりません（[ストアフロントの設定](../../packages/storefront/README.md)）。エンジンのルールとテストについては[エンジン](../../engine/README.md)を参照してください。

## 検証

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

GitHub は、すべてのプルリクエストで次を実行します。エンジンのテスト、フォーマット、vet、ビルド。lint、型チェック、および管理画面・クライアント・ストアフロントのテストとビルド。ブラウザーテストスイート。サーバーインストーラーと Docker Compose のリハーサル。`pnpm deps:audit` は実行しません。`main` のコミットは、元のプルリクエストが合格したときとファイルが完全に同じであれば、再テストされません。

## ドキュメント

- [インストールと運用](../../docs/runbooks/installation.md)
- [アーキテクチャ](../../docs/ARCHITECTURE.md)
- [メール配信](../../docs/EMAIL.md)
- [マイグレーション](../../docs/runbooks/migrations.md)
- [隔離された合成データのデモ](../../deploy/demo/README.md)
- [コントリビューション](../../CONTRIBUTING.md)
- [セキュリティに関する報告](../../SECURITY.md)
- [変更履歴](../../CHANGELOG.md)

## ライセンス

SellRight は **Apache License 2.0** のもとで提供しています。[LICENSE](../../LICENSE) と [NOTICE](../../NOTICE) を参照してください。

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · その他のプロジェクト: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
