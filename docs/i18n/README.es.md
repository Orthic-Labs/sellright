[English](../../README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · Español · [Português (Brasil)](README.pt-BR.md) · [Français](README.fr.md) · [Deutsch](README.de.md) · [हिन्दी](README.hi.md)

> Esta página es una traducción. Si difiere del [README en inglés](../../README.md), la versión vigente es la inglesa.

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight: panel de administración y API REST de comercio multitienda sobre tu propio PostgreSQL" style="max-width:100%;height:auto"></picture>

<sub>Banner: el panel de administración de la demo pública, con datos sintéticos, capturado el 26 de diciembre de 2026.</sub>

# SellRight

Un backend de comercio multitienda y autoalojado: un **servidor en Go**, un **panel de administración en React servido por Go** y un **storefront opcional en Qwik sobre Node.js**. La base de datos es PostgreSQL 17. El servidor, sus tareas programadas y el panel de administración son un solo programa; el storefront (la tienda que ven los clientes) es otro, y puedes prescindir de él y usar la API REST.

SellRight mantiene el catálogo, los carritos, el checkout, los pagos y la gestión de pedidos en un único sistema respaldado por PostgreSQL. El storefront en Qwik incluido determina la tienda según el host de cada petición; otros storefronts consumen la API de forma independiente. Se incluye un storefront de demostración aislado y con datos sintéticos para evaluar el sistema, no para desplegarlo en un comercio.

> **Demo:** pruébala en [demo.sellright.cc](https://demo.sellright.cc) con su panel de administración: una tienda ficticia, [un portafolio](https://demo.sellright.cc/?site=portfolio) o [un portafolio que vende copias impresas](https://demo.sellright.cc/?site=prints). La barra superior permite cambiar entre ellos.

| Panel de administración | Storefront |
|---|---|
| [![Inicio del panel de administración de la tienda de demostración: pedidos por enviar, ingresos y pedidos recientes](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![Storefront de la tienda de demostración: cuatro productos con precios](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>Ambas de [demo.sellright.cc](https://demo.sellright.cc), capturadas el 26 de diciembre de 2026.</sub>

> **Estado:** anterior a la 1.0; adecuado para desarrollo y evaluación. Su adopción en producción exige pruebas de aceptación de la pasarela de pago, un ensayo de la migración, copias de seguridad y la verificación de la vuelta atrás (rollback). Que haya adaptadores implementados no significa que todos los despliegues de comercios hayan superado las pruebas de aceptación.

> **Licencia:** Apache License 2.0. Consulta [LICENSE](../../LICENSE) y [NOTICE](../../NOTICE).

## Qué incluye

| Área | Incluido |
|---|---|
| Catálogo | Productos, variantes, opciones, colecciones, imágenes, inventario en varias ubicaciones, stock entrante y pedidos sin stock (backorders), solicitudes de aviso de reposición |
| Ventas | Cupones y descuentos automáticos, tarjetas regalo, saldo a favor en la cuenta, puntos y recompensas, zonas de impuestos, métodos de envío, tipos de cambio, verificación con SheerID |
| Checkout | Carritos persistentes separados de los pedidos; precios determinados siempre por el servidor; stock reservado en la base de datos |
| Pagos | Stripe, NMI y Sezzle; conciliación, reembolsos y registros de disputas. Que un adaptador esté implementado no equivale a afirmar que todos los despliegues de comercios hayan superado las pruebas de aceptación |
| Pedidos | Borradores de pedido, edición de pedidos con pago de la diferencia, envíos parciales, importación de números de seguimiento, devoluciones de clientes, carritos abandonados, sincronización con el almacén (VeraCore) |
| Clientes y contenido | Cuentas, inicio de sesión con Google, reseñas de productos, afiliados, boletín, blog, galerías de fotos y sitios de portafolio, con o sin tienda, SEO y sitemaps, correo transaccional |
| Venta de software | Licencias con activación de dispositivos, actualizaciones y descargas protegidas, suscripciones de Stripe, compras de App Store |
| Administración | Varias tiendas, roles y permisos del personal, autenticación de dos factores y claves de acceso (passkeys), informes, tokens de API para [agentes de IA y scripts](../../docs/ADMIN-AGENTS.md) |
| Integración | REST con un contrato OpenAPI, webhooks, exportaciones estáticas del catálogo, cliente tipado para el storefront |
| Storefront | Storefront genérico en Qwik que determina la tienda a partir del host de la petición |
| Móvil | [SellRight Admin para iOS](../../ios/README.md) cubre las operaciones de la tienda; las notificaciones push y las Live Activities requieren configurar APNs ([guía](../../docs/IOS-PUSH-SETUP.md)). Android está planificado. |

## Stack

| Parte | Hecho con |
|---|---|
| Servidor | Un solo programa en Go: API, tareas programadas, migraciones, HTTPS, instalador y actualizador |
| Base de datos | PostgreSQL 17, seguridad a nivel de fila (row-level security) entre tiendas, importes en centavos enteros |
| Panel de administración | React 19, Vite, Tailwind CSS |
| Storefront (opcional) | Qwik 2 (release candidate) sobre Node.js 26 |
| App para iOS | Swift nativo |
| Versiones publicadas | Firmadas con Sigstore; instalación nativa en Ubuntu y Debian (x86-64, ARM64) o imágenes de Docker |

Consulta la [arquitectura](../../docs/ARCHITECTURE.md) para ver los límites entre las partes y las [funciones](../../docs/FEATURES.md) para más detalle.

## Instalar en tu servidor Linux

Necesitas Ubuntu 22.04, 24.04 o 26.04, o Debian 12 o 13, con systemd, en x86-64 o ARM64; 1 GB de memoria (2 GB con el storefront) y 5 GB de espacio libre en disco; un dominio para el panel de administración, y otro para la tienda si quieres el storefront, ambos apuntando al servidor; y los puertos 80 y 443 libres (o `--no-tls` detrás de tu propio servidor web).

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

Instala SellRight y PostgreSQL, obtiene los certificados HTTPS e imprime un enlace privado que funciona una sola vez. Ábrelo, crea la cuenta de propietario, elige una tienda o un portafolio (un portafolio también puede vender copias impresas), ponle nombre y conecta Cloudflare y el almacenamiento de imágenes si los quieres. No compartas el enlace ni el kit de recuperación. `sudo sellright update` instala las versiones nuevas y vuelve por sí solo a la anterior cuando una no funciona.

Para comprobar y leer antes el instalador, consulta [Lee el instalador antes de ejecutarlo](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it). Las copias de seguridad se explican en [Copias de seguridad y recuperación](../../docs/runbooks/recovery.md).

## Ejecutar con Docker Compose

**Las imágenes de Docker son privadas.** Un pull anónimo se rechaza: antes de cualquiera de estos pasos necesitas acceso de lectura a los paquetes y ejecutar `docker login ghcr.io` con un token que tenga `read:packages`. HTTPS, las copias de seguridad y las actualizaciones corren por tu cuenta.

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.16 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

El último comando imprime un token de un solo uso para `https://admin.example.com/setup?token=<token>`. La configuración del servidor web, el inicio de sesión, las actualizaciones, las copias de seguridad y la restauración están en [Con Docker Compose](../../docs/runbooks/installation.md#with-docker-compose).

## Desarrollar desde el código fuente

Go 1.27.5 o posterior ([engine/go.mod](../../engine/go.mod)), Node.js 26.15.1 o posterior ([.nvmrc](../../.nvmrc)), pnpm 12.30.1 o posterior ([package.json](../../package.json)) y PostgreSQL 17.

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

Crea una base de datos con un propietario del esquema y un rol de ejecución sin privilegios, en un PostgreSQL tuyo que no contenga datos reales. Las contraseñas siguientes son solo para tu máquina; consulta el [runbook de roles de base de datos](../../docs/runbooks/postgres-app-role.md) para conocer los roles.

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

Ejecuta las migraciones y luego crea una primera tienda y su propietario (la contraseña se escribe a mano, no se guarda en el historial de tu shell):

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` responde a las peticiones en el puerto 3300 y **no** ejecuta tareas programadas. Cuando las necesites (correo, recuperación de pagos, liberación del stock reservado), ejecuta en su lugar `JOBS_ENABLED=1 engine/bin/sellright-engine worker`, que hace ambas cosas. El contrato de la API de este servidor de desarrollo está en `http://localhost:3300/v1/openapi.json`.

El servidor de desarrollo del panel de administración y el storefront son procesos independientes. Cada uno ocupa una terminal:

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

Para ejecutar por sí solo el storefront ya compilado, conectado a una API y sin el servidor de desarrollo:

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` fija la compilación a una sola tienda. Sin esa variable, el storefront elige la tienda según el nombre de host de la petición, que entonces tiene que ser uno de los nombres de host de la tienda ([ajustes del storefront](../../packages/storefront/README.md)). Consulta [el motor](../../engine/README.md) para conocer sus reglas y pruebas.

## Verificar

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

En cada pull request, GitHub ejecuta las pruebas, el formato, vet y las compilaciones del motor; el lint, los tipos y las pruebas y compilaciones del panel de administración, el cliente y el storefront; las suites de navegador; y los ensayos del instalador de servidor y de Docker Compose. No ejecuta `pnpm deps:audit`. Un commit en `main` con exactamente los mismos archivos con los que su pull request superó las pruebas no se vuelve a probar.

## Documentación

- [Instalación y ejecución](../../docs/runbooks/installation.md)
- [Arquitectura](../../docs/ARCHITECTURE.md)
- [Envío de correo](../../docs/EMAIL.md)
- [Migraciones](../../docs/runbooks/migrations.md)
- [Demo aislada con datos sintéticos](../../deploy/demo/README.md)
- [Cómo contribuir](../../CONTRIBUTING.md)
- [Informar de problemas de seguridad](../../SECURITY.md)
- [Registro de cambios](../../CHANGELOG.md)

## Licencia

SellRight se distribuye bajo la **Apache License 2.0**. Consulta [LICENSE](../../LICENSE) y [NOTICE](../../NOTICE).

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · Más: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
