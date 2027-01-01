[English](../../README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · 한국어 · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Français](README.fr.md) · [Deutsch](README.de.md) · [हिन्दी](README.hi.md)

> 이 페이지는 번역본입니다. [영어 README](../../README.md)와 내용이 다르면 영어판이 최신입니다.

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight: 내 PostgreSQL에서 실행하는 멀티 스토어 커머스 관리자와 REST API" style="max-width:100%;height:auto"></picture>

<sub>배너: 공개 데모의 관리자 화면, 합성 데이터 사용, 2026년 12월 26일 캡처.</sub>

# SellRight

직접 호스팅하는 멀티 스토어 커머스 백엔드로, **Go 서버**, **Go가 서빙하는 React 관리자**, **선택적으로 쓸 수 있는 Node.js 기반 Qwik 스토어프런트**로 구성됩니다. 데이터베이스는 PostgreSQL 17입니다. 서버와 예약 작업, 관리자는 하나의 프로그램이고, 스토어프런트는 별도의 프로그램이므로 빼고 REST API만 사용해도 됩니다.

SellRight는 카탈로그, 장바구니, 체크아웃, 결제, 주문 운영을 PostgreSQL 기반의 단일 시스템에서 관리합니다. 함께 제공되는 Qwik 스토어프런트는 요청 호스트에 따라 스토어를 결정하며, 다른 스토어프런트는 API를 독립적으로 사용합니다. 합성 데이터를 쓰는 격리된 데모 스토어프런트도 포함되어 있지만, 이는 평가용이며 실제 판매자 배포용이 아닙니다.

> **데모:** [demo.sellright.cc](https://demo.sellright.cc)에서 관리자와 함께 직접 사용해 보세요. 합성 데이터로 만든 상점, [포트폴리오](https://demo.sellright.cc/?site=portfolio), [인화본을 판매하는 포트폴리오](https://demo.sellright.cc/?site=prints)가 있으며, 상단 막대에서 전환할 수 있습니다.

| 관리자 | 스토어프런트 |
|---|---|
| [![데모 상점의 관리자 홈: 출고할 주문, 매출, 최근 주문](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![데모 상점의 스토어프런트: 가격이 표시된 상품 네 개](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>두 화면 모두 [demo.sellright.cc](https://demo.sellright.cc)에서 2026년 12월 26일 캡처.</sub>

> **상태:** 1.0 이전 버전이며, 개발 및 평가 용도에 적합합니다. 운영 환경에 도입하려면 결제 게이트웨이 인수 테스트, 마이그레이션 리허설, 백업, 롤백 검증이 필요합니다. 어댑터가 구현되어 있다고 해서 모든 판매자 배포 환경이 인수 테스트를 통과했다는 뜻은 아닙니다.

> **라이선스:** Apache License 2.0. [LICENSE](../../LICENSE)와 [NOTICE](../../NOTICE)를 참고하세요.

## 제공 기능

| 영역 | 포함된 기능 |
|---|---|
| 카탈로그 | 상품, 상품 변형(variant), 옵션, 컬렉션, 이미지, 여러 위치의 재고, 입고 예정 재고와 백오더, 재입고 알림 신청 |
| 판매 | 쿠폰과 자동 할인, 기프트 카드, 스토어 크레딧, 포인트와 리워드, 과세 지역, 배송 방법, 환율, SheerID 인증 |
| 체크아웃 | 주문과 분리되어 유지되는 장바구니, 서버가 최종 결정하는 가격, 데이터베이스에서 선점하는 재고 |
| 결제 | Stripe, NMI, Sezzle, 결제 대사, 환불 및 분쟁 기록. 어댑터가 구현되어 있다는 것이 모든 판매자 배포 환경이 인수 테스트를 통과했다는 주장은 아님 |
| 주문 | 임시 주문(직원이 작성), 차액 결제를 포함한 주문 수정, 부분 출고, 운송장 정보 가져오기, 고객 반품, 방치된 장바구니, 창고 동기화(VeraCore) |
| 고객 및 콘텐츠 | 계정, Google 로그인, 상품 리뷰, 제휴 마케팅, 뉴스레터, 블로그, 상점이 있거나 없는 사진 갤러리 및 포트폴리오 사이트, SEO와 사이트맵, 트랜잭션 이메일 |
| 소프트웨어 판매 | 기기 활성화를 지원하는 라이선스, 보호된 업데이트와 다운로드, Stripe 구독, App Store 구매 |
| 관리자 | 여러 스토어, 직원 역할과 권한, 2단계 인증과 패스키, 보고서, [AI 에이전트와 스크립트](../../docs/ADMIN-AGENTS.md)용 API 토큰 |
| 연동 | OpenAPI 계약을 갖춘 REST, 웹훅, 정적 카탈로그 내보내기, 타입이 지정된 스토어프런트 클라이언트 |
| 스토어프런트 | 요청 호스트로 스토어를 결정하는 범용 Qwik 스토어프런트 |
| 모바일 | [iOS용 SellRight Admin](../../ios/README.md)으로 스토어 운영 가능, 푸시와 실시간 현황에는 APNs 설정 필요([가이드](../../docs/IOS-PUSH-SETUP.md)). Android는 계획 중. |

## 기술 스택

| 구성 요소 | 사용 기술 |
|---|---|
| 서버 | 하나의 Go 프로그램: API, 예약 작업, 마이그레이션, HTTPS, 설치 및 업데이트 프로그램 |
| 데이터베이스 | PostgreSQL 17, 스토어 간 행 수준 보안(row-level security), 금액은 센트 단위 정수로 저장 |
| 관리자 | React 19, Vite, Tailwind CSS |
| 스토어프런트(선택 사항) | Node.js 26 기반 Qwik 2(릴리스 후보) |
| iOS 앱 | 네이티브 Swift |
| 릴리스 | Sigstore로 서명, Ubuntu와 Debian(x86-64, ARM64)에 네이티브 설치 또는 Docker 이미지 |

구성 요소 간 경계는 [아키텍처](../../docs/ARCHITECTURE.md)를, 자세한 기능은 [기능 문서](../../docs/FEATURES.md)를 참고하세요.

## Linux 서버에 설치

x86-64 또는 ARM64에서 systemd를 사용하는 Ubuntu 22.04, 24.04, 26.04 또는 Debian 12, 13이 필요합니다. 메모리 1GB(스토어프런트 포함 시 2GB)와 디스크 여유 공간 5GB도 필요합니다. 관리자용 도메인이 있어야 하고, 스토어프런트를 쓰려면 상점용 도메인도 따로 있어야 하며, 두 도메인 모두 서버를 가리켜야 합니다. 80번과 443번 포트는 비어 있어야 합니다(자체 웹 서버 뒤에 둘 때는 `--no-tls` 사용).

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

이 명령은 SellRight와 PostgreSQL을 설치하고, HTTPS 인증서를 발급받고, 한 번만 작동하는 비공개 링크를 출력합니다. 링크를 열어 소유자 계정을 만들고, 상점이나 포트폴리오를 선택하고(포트폴리오에서도 인화본을 판매할 수 있음), 이름을 정한 다음, 원하면 Cloudflare와 사진 저장소를 연결하세요. 이 링크와 복구 키트는 공유하지 마세요. `sudo sellright update`는 새 버전을 설치하며, 새 버전이 작동하지 않으면 스스로 이전 버전으로 되돌아갑니다.

설치 프로그램을 먼저 확인하고 읽어 보려면 [실행하기 전에 설치 프로그램 읽어 보기](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it)를 참고하세요. 백업은 [백업 및 복구](../../docs/runbooks/recovery.md)에서 다룹니다.

## Docker Compose로 실행

**Docker 이미지는 비공개입니다.** 익명 pull은 거부됩니다. 아래 작업을 하기 전에 먼저 패키지 읽기 권한을 받고, `read:packages` 권한이 있는 토큰으로 `docker login ghcr.io`를 실행해야 합니다. HTTPS, 백업, 업데이트는 직접 관리해야 합니다.

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.45 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

마지막 명령은 `https://admin.example.com/setup?token=<token>`에 사용할 일회용 토큰을 출력합니다. 웹 서버 설정, 로그인, 업데이트, 백업과 복원은 [Docker Compose 사용](../../docs/runbooks/installation.md#with-docker-compose)에 있습니다.

## 소스에서 개발하기

Go 1.27.5 이상([engine/go.mod](../../engine/go.mod)), Node.js 26.15.1 이상([.nvmrc](../../.nvmrc)), pnpm 12.30.1 이상([package.json](../../package.json)), PostgreSQL 17이 필요합니다.

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

실제 데이터가 없는 본인의 PostgreSQL에 스키마 소유자와 권한이 제한된 런타임 역할을 갖춘 데이터베이스를 만드세요. 아래 비밀번호는 본인의 컴퓨터에서만 사용하세요. 역할에 대한 설명은 [데이터베이스 역할 런북](../../docs/runbooks/postgres-app-role.md)을 참고하세요.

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

마이그레이션을 실행한 다음 첫 스토어와 소유자를 만드세요(비밀번호는 직접 입력하며 셸 기록에 저장되지 않습니다).

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve`는 3300번 포트에서 요청에 응답하며, 예약 작업은 **전혀** 실행하지 않습니다. 예약 작업(메일, 결제 복구, 선점된 재고 해제)이 필요하면 대신 `JOBS_ENABLED=1 engine/bin/sellright-engine worker`를 실행하세요. 이 명령은 두 가지를 모두 수행합니다. 이 개발 서버의 API 계약은 `http://localhost:3300/v1/openapi.json`에 있습니다.

관리자 개발 서버와 스토어프런트는 각각 별도의 프로세스입니다. 터미널을 하나씩 사용하세요.

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

개발 서버 없이, 빌드한 스토어프런트만 API에 연결해 실행하려면 다음과 같이 하세요.

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG`는 빌드를 하나의 스토어로 고정합니다. 이 값이 없으면 스토어프런트는 요청의 호스트 이름으로 스토어를 선택하며, 이때 그 호스트 이름은 스토어에 등록된 호스트 이름 중 하나여야 합니다([스토어프런트 설정](../../packages/storefront/README.md)). 엔진의 규칙과 테스트는 [엔진 문서](../../engine/README.md)를 참고하세요.

## 검증

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

풀 리퀘스트마다 GitHub에서 다음을 실행합니다. 엔진의 테스트, 포맷 검사, vet, 빌드; 린트와 타입 검사, 그리고 관리자, 클라이언트, 스토어프런트의 테스트와 빌드; 브라우저 테스트 모음; 서버 설치 프로그램과 Docker Compose의 리허설. `pnpm deps:audit` 명령은 실행하지 않습니다. 풀 리퀘스트가 통과했을 때와 파일이 완전히 같은 `main`의 커밋은 다시 테스트하지 않습니다.

## 문서

- [설치 및 실행](../../docs/runbooks/installation.md)
- [아키텍처](../../docs/ARCHITECTURE.md)
- [이메일 발송](../../docs/EMAIL.md)
- [마이그레이션](../../docs/runbooks/migrations.md)
- [합성 데이터를 쓰는 격리된 데모](../../deploy/demo/README.md)
- [기여하기](../../CONTRIBUTING.md)
- [보안 제보](../../SECURITY.md)
- [변경 이력](../../CHANGELOG.md)

## 라이선스

SellRight에는 **Apache License 2.0**이 적용됩니다. [LICENSE](../../LICENSE)와 [NOTICE](../../NOTICE)를 참고하세요.

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · 더 보기: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
