[English](../../README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · Português (Brasil) · [Français](README.fr.md) · [Deutsch](README.de.md) · [हिन्दी](README.hi.md)

> Esta página é uma tradução. Se houver diferença em relação ao [README em inglês](../../README.md), vale a versão em inglês.

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight: painel administrativo multiloja e API REST para e-commerce no seu próprio PostgreSQL" style="max-width:100%;height:auto"></picture>

<sub>Banner: o painel administrativo da demonstração pública, com dados fictícios, capturado em 26 de dezembro de 2026.</sub>

# SellRight

Um backend de e-commerce multiloja e auto-hospedado: um **servidor em Go**, um **painel administrativo em React servido pelo Go** e um **storefront opcional em Qwik no Node.js**. O banco de dados é o PostgreSQL 17. O servidor, suas tarefas agendadas e o painel administrativo são um único programa; o storefront é outro, e você pode deixá-lo de fora e usar a API REST.

O SellRight mantém catálogo, carrinhos, checkout, pagamentos e operações de pedidos em um único sistema baseado em PostgreSQL. O storefront em Qwik incluído identifica a loja pelo host de cada requisição; outros storefronts consomem a API de forma independente. Um storefront de demonstração isolado, com dados fictícios, está incluído para avaliação, não para implantação por lojistas.

> **Demonstração:** Experimente em [demo.sellright.cc](https://demo.sellright.cc), com o painel administrativo: uma loja fictícia, [um portfólio](https://demo.sellright.cc/?site=portfolio) ou [um portfólio que vende impressões](https://demo.sellright.cc/?site=prints). A barra no topo alterna entre eles.

| Painel administrativo | Storefront |
|---|---|
| [![Tela inicial do painel administrativo da loja de demonstração: pedidos a enviar, receita e pedidos recentes](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![Storefront da loja de demonstração: quatro produtos com preços](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>Ambas as imagens são de [demo.sellright.cc](https://demo.sellright.cc), capturadas em 26 de dezembro de 2026.</sub>

> **Status:** Pré-1.0; adequado para desenvolvimento e avaliação. O uso em produção exige homologação do gateway de pagamento, ensaio da migração, backups e verificação do rollback. Ter adaptadores implementados não significa que toda implantação de lojista tenha passado pela homologação.

> **Licença:** Apache License 2.0. Veja [LICENSE](../../LICENSE) e [NOTICE](../../NOTICE).

## O que você recebe

| Área | Incluído |
|---|---|
| Catálogo | Produtos, variantes, opções, coleções, imagens, estoque em vários locais, estoque a receber e pedidos pendentes por falta de estoque (backorders), pedidos de aviso de reposição |
| Vendas | Cupons e descontos automáticos, vales-presente, crédito na loja, pontos e recompensas, zonas de impostos, métodos de envio, taxas de câmbio, verificação SheerID |
| Checkout | Carrinhos persistentes separados dos pedidos; preços determinados pelo servidor; estoque reservado no banco de dados |
| Pagamentos | Stripe, NMI e Sezzle; conciliação, reembolsos e registros de contestações. Um adaptador implementado não é uma afirmação de que toda implantação de lojista tenha passado pela homologação |
| Pedidos | Rascunhos de pedidos, edição de pedidos com pagamento da diferença, envio parcial, importação de códigos de rastreamento, devoluções de clientes, carrinhos abandonados, sincronização com o armazém (VeraCore) |
| Clientes e conteúdo | Contas, login com o Google, avaliações de produtos, afiliados, newsletter, blog, galerias de fotos e sites de portfólio, com ou sem loja, SEO e sitemaps, e-mails transacionais |
| Venda de software | Licenças com ativação de dispositivos, atualizações e downloads protegidos, assinaturas pelo Stripe, compras pela App Store |
| Painel administrativo | Várias lojas, funções e permissões da equipe, autenticação de dois fatores e chaves de acesso (passkeys), relatórios, tokens de API para [agentes de IA e scripts](../../docs/ADMIN-AGENTS.md) |
| Integração | REST com um contrato OpenAPI, webhooks, exportações estáticas do catálogo, cliente tipado para o storefront |
| Storefront | Storefront genérico em Qwik que identifica a loja pelo host da requisição |
| Celular | O [SellRight Admin para iOS](../../ios/README.md) cobre as operações da loja; notificações push e Atividades ao Vivo exigem a configuração do APNs ([guia](../../docs/IOS-PUSH-SETUP.md)). O Android está planejado. |

## Stack

| Parte | Feita com |
|---|---|
| Servidor | Um único programa em Go: API, tarefas agendadas, migrações, HTTPS, instalador e atualizador |
| Banco de dados | PostgreSQL 17, segurança em nível de linha (row-level security) entre as lojas, valores monetários em centavos inteiros |
| Painel administrativo | React 19, Vite, Tailwind CSS |
| Storefront (opcional) | Qwik 2 (release candidate) no Node.js 26 |
| App para iOS | Swift nativo |
| Versões | Assinadas com Sigstore; instalação nativa no Ubuntu e no Debian (x86-64, ARM64) ou imagens Docker |

Veja a [arquitetura](../../docs/ARCHITECTURE.md) para os limites entre as partes e os [recursos](../../docs/FEATURES.md) para mais detalhes.

## Instalação no seu servidor Linux

Você precisa do Ubuntu 22.04, 24.04 ou 26.04, ou do Debian 12 ou 13, com systemd, em x86-64 ou ARM64; 1 GB de memória (2 GB com o storefront) e 5 GB livres em disco; um domínio para o painel administrativo, e outro para a loja se quiser o storefront, ambos apontando para o servidor; e as portas 80 e 443 livres (ou `--no-tls` atrás do seu próprio servidor web).

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

O comando instala o SellRight e o PostgreSQL, obtém os certificados HTTPS e exibe um link privado que funciona uma única vez. Abra o link, crie a conta do proprietário, escolha uma loja ou um portfólio (um portfólio também pode vender impressões), dê um nome e conecte a Cloudflare e o armazenamento de imagens, se quiser. Não compartilhe o link nem o kit de recuperação. `sudo sellright update` instala novas versões e volta sozinho à anterior quando uma delas não funciona.

Para verificar e ler o instalador antes, veja [Leia o instalador antes de executá-lo](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it). Os backups estão em [Backup e recuperação](../../docs/runbooks/recovery.md).

## Execução com Docker Compose

**As imagens Docker são privadas.** Um pull anônimo é recusado: antes de tudo isto, você precisa ter acesso de leitura aos pacotes e executar `docker login ghcr.io` com um token que tenha `read:packages`. HTTPS, backups e atualizações ficam por sua conta.

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.16 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

O último comando exibe um token de uso único para `https://admin.example.com/setup?token=<token>`. A configuração do servidor web, o login, as atualizações, o backup e a restauração estão em [Com Docker Compose](../../docs/runbooks/installation.md#with-docker-compose).

## Desenvolvimento a partir do código-fonte

Go 1.27.5 ou posterior ([engine/go.mod](../../engine/go.mod)), Node.js 26.15.1 ou posterior ([.nvmrc](../../.nvmrc)), pnpm 12.30.1 ou posterior ([package.json](../../package.json)) e PostgreSQL 17.

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

Crie um banco de dados com uma role dona do schema e uma role de runtime sem privilégios, em um PostgreSQL seu que não contenha dados reais. As senhas abaixo são só para a sua máquina; veja o [runbook das roles do banco de dados](../../docs/runbooks/postgres-app-role.md) para entender as roles.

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

Execute as migrações e depois crie a primeira loja e o proprietário dela (a senha é digitada, não fica no histórico do shell):

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` responde a requisições na porta 3300 e **não** executa tarefas agendadas. Quando precisar delas (e-mail, recuperação de pagamentos, liberação de estoque reservado), execute no lugar dele `JOBS_ENABLED=1 engine/bin/sellright-engine worker`, que faz as duas coisas. O contrato da API deste servidor de desenvolvimento está em `http://localhost:3300/v1/openapi.json`.

O servidor de desenvolvimento do painel administrativo e o storefront são processos separados. Cada um ocupa um terminal:

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

Para executar sozinho o storefront já compilado, conectado a uma API e sem o servidor de desenvolvimento:

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` fixa o build em uma única loja. Sem ela, o storefront escolhe a loja pelo nome de host da requisição, que então precisa ser um dos nomes de host da loja ([configurações do storefront](../../packages/storefront/README.md)). Veja [o motor](../../engine/README.md) para conhecer as regras e os testes dele.

## Verificação

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

Em cada pull request, o GitHub executa os testes, a formatação, o vet e os builds do motor; o lint, os tipos e os testes e builds do painel administrativo, do cliente e do storefront; as suítes de navegador; e os ensaios do instalador do servidor e do Docker Compose. Ele não executa `pnpm deps:audit`. Um commit na `main` com exatamente os mesmos arquivos com que o pull request passou não é testado de novo.

## Documentação

- [Instalação e execução](../../docs/runbooks/installation.md)
- [Arquitetura](../../docs/ARCHITECTURE.md)
- [Entrega de e-mails](../../docs/EMAIL.md)
- [Migrações](../../docs/runbooks/migrations.md)
- [Demonstração isolada com dados fictícios](../../deploy/demo/README.md)
- [Como contribuir](../../CONTRIBUTING.md)
- [Relato de problemas de segurança](../../SECURITY.md)
- [Changelog](../../CHANGELOG.md)

## Licença

O SellRight é licenciado sob a **Apache License 2.0**. Veja [LICENSE](../../LICENSE) e [NOTICE](../../NOTICE).

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · Mais: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
