[English](../../README.md) · 简体中文 · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Français](README.fr.md) · [Deutsch](README.de.md) · [हिन्दी](README.hi.md)

> 本页是译文。如与[英文版 README](../../README.md) 不一致，以英文版为准。

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight：运行在你自己的 PostgreSQL 上的多店铺电商管理后台和 REST API" style="max-width:100%;height:auto"></picture>

<sub>横幅：公开演示站的管理后台，使用合成数据，截取于 2026 年 12 月 26 日。</sub>

# SellRight

一套自托管的多店铺电商后端：一个 **Go 服务器**、一个**由 Go 提供服务的 React 管理后台**，以及一个**可选的、运行在 Node.js 上的 Qwik 店铺前台**。数据库为 PostgreSQL 17。服务器、定时任务和管理后台是同一个程序；店铺前台是另一个独立的程序，你可以不用它，直接使用 REST API。

SellRight 把商品目录、购物车、结账、支付和订单业务都放在一个以 PostgreSQL 为基础的系统中。随附的 Qwik 店铺前台按每个请求的主机名确定对应的店铺；其他店铺前台则独立调用 API。项目还附带一个隔离的、使用合成数据的演示店铺前台，用于评估，不用于商家部署。

> **演示：** 可在 [demo.sellright.cc](https://demo.sellright.cc) 试用，管理后台也包括在内：一个使用合成数据的商店、[一个作品集](https://demo.sellright.cc/?site=portfolio)，或[一个出售印制作品的作品集](https://demo.sellright.cc/?site=prints)。用顶部的横条可以在它们之间切换。

| 管理后台 | 店铺前台 |
|---|---|
| [![演示商店的管理后台首页：待发货订单、营收和最近订单](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![演示商店的店铺前台：四件带价格的商品](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>两张图均来自 [demo.sellright.cc](https://demo.sellright.cc)，截取于 2026 年 12 月 26 日。</sub>

> **状态：** 1.0 之前的版本；适合开发和评估。用于生产环境之前，必须完成支付网关验收、迁移演练、备份和回滚验证。适配器已实现，并不意味着每个商家的部署都已通过验收。

> **许可证：** Apache License 2.0。见 [LICENSE](../../LICENSE) 和 [NOTICE](../../NOTICE)。

## 包含的功能

| 领域 | 包含内容 |
|---|---|
| 商品目录 | 商品、变体、选项、商品系列、图片、多地点库存、在途库存和缺货预订、到货通知请求 |
| 销售 | 优惠券和自动折扣、礼品卡、店铺抵用金、积分和奖励、税区、配送方式、汇率、SheerID 验证 |
| 结账 | 独立于订单的持久化购物车；价格以服务器端为准；在数据库中预留库存 |
| 支付 | Stripe、NMI 和 Sezzle；对账、退款和争议记录。适配器已实现，并不代表每个商家的部署都已通过验收 |
| 订单 | 草稿订单、可补付差额的订单编辑、部分发货、物流单号导入、客户退货、弃购的购物车、仓库同步（VeraCore） |
| 客户和内容 | 账号、Google 登录、商品评价、联盟推广、邮件通讯、博客、照片图库和作品集网站（可带商店，也可不带）、SEO 和站点地图、事务性邮件 |
| 软件销售 | 带设备激活的软件授权、受保护的更新和下载、Stripe 订阅、App Store 购买 |
| 管理后台 | 多店铺、员工角色和权限、双重验证和通行密钥、报表、供 [AI 智能体和脚本](../../docs/ADMIN-AGENTS.md)使用的 API 令牌 |
| 集成 | 附带 OpenAPI 契约的 REST、webhook、静态商品目录导出、带类型的店铺前台客户端 |
| 店铺前台 | 通用的 Qwik 店铺前台，根据请求的主机名确定对应的店铺 |
| 移动端 | [SellRight Admin for iOS](../../ios/README.md) 涵盖店铺运营；推送和实时活动需要配置 APNs（[指南](../../docs/IOS-PUSH-SETUP.md)）。Android 版在计划中。 |

## 技术栈

| 部分 | 所用技术 |
|---|---|
| 服务器 | 一个 Go 程序：API、定时任务、迁移、HTTPS、安装程序和更新程序 |
| 数据库 | PostgreSQL 17，店铺之间以行级安全隔离，金额以整数分存储 |
| 管理后台 | React 19、Vite、Tailwind CSS |
| 店铺前台（可选） | Node.js 26 上的 Qwik 2（候选发布版） |
| iOS 应用 | 原生 Swift |
| 发布版本 | 使用 Sigstore 签名；可在 Ubuntu 和 Debian（x86-64、ARM64）上原生安装，或使用 Docker 镜像 |

各部分的边界见[架构](../../docs/ARCHITECTURE.md)，详细说明见[功能](../../docs/FEATURES.md)。

## 安装到你的 Linux 服务器

你需要：带 systemd 的 Ubuntu 22.04、24.04 或 26.04，或者 Debian 12 或 13，架构为 x86-64 或 ARM64；1 GB 内存（使用店铺前台时为 2 GB）和 5 GB 可用磁盘空间；一个用于管理后台的域名，如果需要店铺前台，再准备一个用于商店的域名，两者都要指向该服务器；以及未被占用的 80 和 443 端口（如果放在你自己的 Web 服务器后面，则使用 `--no-tls`）。

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

它会安装 SellRight 和 PostgreSQL，获取 HTTPS 证书，并输出一个只能使用一次的私密链接。打开该链接，创建所有者账号，选择商店或作品集（作品集也可以出售印制作品），为它命名，并按需连接 Cloudflare 和图片存储。不要分享这个链接，也不要分享恢复文件包。`sudo sellright update` 会安装新版本，如果新版本无法正常工作，会自动退回原版本。

如果想先检查并阅读安装程序，见[运行安装程序之前先阅读它](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it)。备份相关内容见[备份与恢复](../../docs/runbooks/recovery.md)。

## 使用 Docker Compose 运行

**Docker 镜像是私有的。** 匿名拉取会被拒绝：在执行下面的任何步骤之前，你需要拥有这些软件包的读取权限，并使用具有 `read:packages` 权限的令牌运行 `docker login ghcr.io`。HTTPS、备份和更新由你自己负责。

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.15 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

最后一条命令会输出一个一次性令牌，用于 `https://admin.example.com/setup?token=<token>`。Web 服务器配置、登录、更新、备份和恢复见[使用 Docker Compose](../../docs/runbooks/installation.md#with-docker-compose)。

## 从源码开发

Go 1.27.5 或更高版本（[engine/go.mod](../../engine/go.mod)）、Node.js 26.15.1 或更高版本（[.nvmrc](../../.nvmrc)）、pnpm 12.30.1 或更高版本（[package.json](../../package.json)）以及 PostgreSQL 17。

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

在你自己的、不含真实数据的 PostgreSQL 上创建一个数据库，并配置一个 schema 所有者和一个无特权的运行时角色。下面的密码仅供你自己的机器使用；角色说明见[数据库角色操作手册](../../docs/runbooks/postgres-app-role.md)。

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

执行迁移，然后创建第一个店铺及其所有者（密码由你手动输入，不会保存在 shell 历史记录中）：

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` 在 3300 端口响应请求，**不**运行任何定时任务。需要定时任务时（邮件、支付恢复、释放预留库存），请改为运行 `JOBS_ENABLED=1 engine/bin/sellright-engine worker`；它同时承担这两项工作。这个开发服务器的 API 契约位于 `http://localhost:3300/v1/openapi.json`。

管理后台的开发服务器和店铺前台都是独立的进程，各占用一个终端：

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

如果要在没有开发服务器的情况下，单独运行构建好的店铺前台并连接到某个 API：

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` 把构建产物固定到一个店铺。如果不设置，店铺前台会根据请求的主机名选择店铺，此时该主机名必须是该店铺的主机名之一（[店铺前台设置](../../packages/storefront/README.md)）。引擎的规则和测试见[引擎](../../engine/README.md)。

## 验证

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

对于每个拉取请求，GitHub 都会运行引擎的测试、格式检查、vet 和构建；lint、类型检查，以及管理后台、客户端和店铺前台的测试与构建；浏览器测试套件；还有服务器安装程序和 Docker Compose 的演练。它不会运行 `pnpm deps:audit`。如果 `main` 上某个提交的文件与其拉取请求通过测试时的文件完全相同，则不会再次测试。

## 文档

- [安装与运行](../../docs/runbooks/installation.md)
- [架构](../../docs/ARCHITECTURE.md)
- [邮件投递](../../docs/EMAIL.md)
- [迁移](../../docs/runbooks/migrations.md)
- [隔离的合成数据演示](../../deploy/demo/README.md)
- [参与贡献](../../CONTRIBUTING.md)
- [报告安全问题](../../SECURITY.md)
- [更新日志](../../CHANGELOG.md)

## 许可证

SellRight 采用 **Apache License 2.0** 许可。见 [LICENSE](../../LICENSE) 和 [NOTICE](../../NOTICE)。

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · 更多：[Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
