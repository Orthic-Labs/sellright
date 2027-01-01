[English](../../README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md) · [한국어](README.ko.md) · [Español](README.es.md) · [Português (Brasil)](README.pt-BR.md) · [Français](README.fr.md) · [Deutsch](README.de.md) · हिन्दी

> यह पेज एक अनुवाद है। अगर इसमें और [अंग्रेज़ी README](../../README.md) में कोई फ़र्क़ हो, तो अंग्रेज़ी वाला ही मौजूदा संस्करण है।

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/banner-dark.svg"><img src="../../.github/banner.svg" alt="SellRight: आपके अपने PostgreSQL पर कई स्टोर वाला कॉमर्स एडमिन और REST API" style="max-width:100%;height:auto"></picture>

<sub>बैनर: सार्वजनिक डेमो का एडमिन, सिंथेटिक डेटा के साथ; स्क्रीनशॉट 26 दिसंबर 2026 को लिया गया।</sub>

# SellRight

ख़ुद होस्ट किया जाने वाला, कई स्टोर सँभालने वाला कॉमर्स बैकएंड: एक **Go सर्वर**, एक **React एडमिन, जिसे Go सर्व करता है**, और एक **वैकल्पिक Qwik स्टोरफ़्रंट, जो Node.js पर चलता है**। डेटाबेस PostgreSQL 17 है। सर्वर, उसके शेड्यूल किए गए जॉब और एडमिन एक ही प्रोग्राम हैं; स्टोरफ़्रंट अलग प्रोग्राम है, और आप उसे छोड़कर सीधे REST API इस्तेमाल कर सकते हैं।

SellRight कैटलॉग, कार्ट, चेकआउट, पेमेंट और ऑर्डर से जुड़े काम PostgreSQL पर चलने वाले एक ही सिस्टम में रखता है। साथ आने वाला Qwik स्टोरफ़्रंट हर रिक्वेस्ट के होस्ट से स्टोर तय करता है; दूसरे स्टोरफ़्रंट API को स्वतंत्र रूप से इस्तेमाल करते हैं। सिंथेटिक डेटा वाला एक आइसोलेटेड डेमो स्टोरफ़्रंट भी शामिल है; वह मूल्यांकन के लिए है, किसी व्यापारी के डिप्लॉयमेंट के लिए नहीं।

> **डेमो:** इसे एडमिन के साथ [demo.sellright.cc](https://demo.sellright.cc) पर आज़माएँ: एक सिंथेटिक दुकान, [एक पोर्टफ़ोलियो](https://demo.sellright.cc/?site=portfolio), या [प्रिंट बेचने वाला एक पोर्टफ़ोलियो](https://demo.sellright.cc/?site=prints)। सबसे ऊपर की पट्टी से आप इनके बीच स्विच कर सकते हैं।

| एडमिन | स्टोरफ़्रंट |
|---|---|
| [![डेमो दुकान के एडमिन का होम: भेजे जाने वाले ऑर्डर, रेवेन्यू और हाल के ऑर्डर](../../.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![डेमो दुकान का स्टोरफ़्रंट: क़ीमतों के साथ चार प्रोडक्ट](../../.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>दोनों स्क्रीनशॉट [demo.sellright.cc](https://demo.sellright.cc) से, 26 दिसंबर 2026 को लिए गए।</sub>

> **स्थिति:** 1.0 से पहले का वर्शन; डेवलपमेंट और मूल्यांकन के लिए उपयुक्त। प्रोडक्शन में अपनाने के लिए पेमेंट गेटवे की एक्सेप्टेंस टेस्टिंग, माइग्रेशन की रिहर्सल, बैकअप और रोलबैक की जाँच ज़रूरी है। अडैप्टर बने होने का मतलब यह नहीं कि हर व्यापारी के डिप्लॉयमेंट ने एक्सेप्टेंस टेस्टिंग पास कर ली है।

> **लाइसेंस:** Apache License 2.0। देखें [LICENSE](../../LICENSE) और [NOTICE](../../NOTICE)।

## आपको क्या मिलता है

| क्षेत्र | क्या शामिल है |
|---|---|
| कैटलॉग | प्रोडक्ट, वैरिएंट, विकल्प, कलेक्शन, इमेज, कई लोकेशन की इन्वेंट्री, आने वाला स्टॉक और बैकऑर्डर, प्रोडक्ट दोबारा स्टॉक में आने पर बताने के लिए ग्राहकों के अनुरोध |
| बिक्री | कूपन और अपने-आप लगने वाली छूट, गिफ़्ट कार्ड, स्टोर क्रेडिट, पॉइंट और रिवॉर्ड, टैक्स ज़ोन, शिपिंग के तरीक़े, करेंसी रेट, SheerID वेरिफ़िकेशन |
| चेकआउट | ऑर्डर से अलग, बने रहने वाले कार्ट; मान्य क़ीमत वही जो सर्वर तय करे; डेटाबेस में रिज़र्व किया गया स्टॉक |
| पेमेंट | Stripe, NMI और Sezzle; मिलान (reconciliation), रिफ़ंड और डिस्प्यूट के रिकॉर्ड। अडैप्टर बना होना यह दावा नहीं है कि हर व्यापारी के डिप्लॉयमेंट ने एक्सेप्टेंस टेस्टिंग पास कर ली है |
| ऑर्डर | ड्राफ़्ट ऑर्डर, ऑर्डर में बदलाव और बाक़ी रक़म का पेमेंट, ऑर्डर को हिस्सों में भेजना, ट्रैकिंग इंपोर्ट, ग्राहकों के रिटर्न, अधूरे छोड़े गए कार्ट, वेयरहाउस सिंक (VeraCore) |
| ग्राहक और कॉन्टेंट | अकाउंट, Google साइन-इन, प्रोडक्ट रिव्यू, एफ़िलिएट, न्यूज़लेटर, ब्लॉग, फ़ोटो गैलरी और पोर्टफ़ोलियो साइट (दुकान के साथ या उसके बिना), SEO और साइटमैप, ट्रांज़ैक्शनल ईमेल |
| सॉफ़्टवेयर की बिक्री | डिवाइस एक्टिवेशन वाले लाइसेंस, प्रोटेक्टेड अपडेट और डाउनलोड, Stripe सब्सक्रिप्शन, App Store से ख़रीदारी |
| एडमिन | कई स्टोर, स्टाफ़ के रोल और परमिशन, टू-फ़ैक्टर और पासकी, रिपोर्ट, [AI एजेंट और स्क्रिप्ट](../../docs/ADMIN-AGENTS.md) के लिए API टोकन |
| इंटीग्रेशन | OpenAPI कॉन्ट्रैक्ट के साथ REST, वेबहुक, कैटलॉग के स्टैटिक एक्सपोर्ट, टाइप्ड (typed) स्टोरफ़्रंट क्लाइंट |
| स्टोरफ़्रंट | जेनेरिक Qwik स्टोरफ़्रंट, जो रिक्वेस्ट के होस्ट से स्टोर तय करता है |
| मोबाइल | [iOS के लिए SellRight Admin](../../ios/README.md) में स्टोर चलाने के काम शामिल हैं; पुश और Live Activities के लिए APNs सेटअप ज़रूरी है ([गाइड](../../docs/IOS-PUSH-SETUP.md))। Android की योजना है। |

## स्टैक

| हिस्सा | किससे बना है |
|---|---|
| सर्वर | एक Go प्रोग्राम: API, शेड्यूल किए गए जॉब, माइग्रेशन, HTTPS, इंस्टॉलर और अपडेटर |
| डेटाबेस | PostgreSQL 17, स्टोर के बीच रो-लेवल सिक्योरिटी (row-level security), रक़म पूरे सेंट में, इंटीजर के रूप में |
| एडमिन | React 19, Vite, Tailwind CSS |
| स्टोरफ़्रंट (वैकल्पिक) | Node.js 26 पर Qwik 2 (रिलीज़ कैंडिडेट) |
| iOS ऐप | नेटिव Swift |
| रिलीज़ | Sigstore से साइन की हुई; Ubuntu और Debian (x86-64, ARM64) पर नेटिव इंस्टॉल, या Docker इमेज |

सिस्टम के हिस्सों के बीच की सीमाएँ समझने के लिए [आर्किटेक्चर](../../docs/ARCHITECTURE.md) और विस्तार के लिए [फ़ीचर](../../docs/FEATURES.md) देखें।

## अपने Linux सर्वर पर इंस्टॉल करना

आपको चाहिए: systemd के साथ Ubuntu 22.04, 24.04 या 26.04, या Debian 12 या 13, x86-64 या ARM64 पर; 1 GB मेमोरी (स्टोरफ़्रंट के साथ 2 GB) और 5 GB ख़ाली डिस्क; एडमिन के लिए एक डोमेन, और स्टोरफ़्रंट चाहिए तो दुकान के लिए एक और, दोनों इसी सर्वर की ओर पॉइंट करते हुए; और पोर्ट 80 और 443 ख़ाली (या आपके अपने वेब सर्वर के पीछे `--no-tls`)।

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

यह SellRight और PostgreSQL इंस्टॉल करता है, HTTPS सर्टिफ़िकेट लेता है, और एक निजी लिंक प्रिंट करता है जो एक ही बार काम करता है। उसे खोलें, ओनर अकाउंट बनाएँ, दुकान या पोर्टफ़ोलियो चुनें (पोर्टफ़ोलियो भी प्रिंट बेच सकता है), उसे नाम दें, और चाहें तो Cloudflare और तस्वीरों का स्टोरेज जोड़ें। यह लिंक किसी से शेयर न करें, और रिकवरी किट भी किसी से शेयर न करें। `sudo sellright update` नए वर्शन इंस्टॉल करता है, और कोई वर्शन काम न करे तो अपने-आप पिछले पर लौट जाता है।

पहले इंस्टॉलर की जाँच करने और उसे पढ़ने के लिए [इंस्टॉलर चलाने से पहले उसे पढ़ें](../../docs/runbooks/installation.md#read-the-installer-before-you-run-it) देखें। बैकअप की जानकारी [बैकअप और रिकवरी](../../docs/runbooks/recovery.md) में है।

## Docker Compose से चलाना

**Docker इमेज प्राइवेट हैं।** बिना लॉगिन के pull करने पर मना कर दिया जाता है: इनमें से कुछ भी करने से पहले आपके पास पैकेज का रीड एक्सेस होना चाहिए, और `read:packages` वाले टोकन से `docker login ghcr.io` चलाना ज़रूरी है। HTTPS, बैकअप और अपडेट आपकी ज़िम्मेदारी हैं।

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.47 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

आख़िरी कमांड `https://admin.example.com/setup?token=<token>` के लिए एक ही बार काम करने वाला टोकन प्रिंट करता है। वेब सर्वर का सेटअप, लॉगिन, अपडेट, बैकअप और रीस्टोर [Docker Compose के साथ](../../docs/runbooks/installation.md#with-docker-compose) में बताए गए हैं।

## सोर्स से डेवलप करना

Go 1.27.5 या नया ([engine/go.mod](../../engine/go.mod)), Node.js 26.15.1 या नया ([.nvmrc](../../.nvmrc)), pnpm 12.30.1 या नया ([package.json](../../package.json)) और PostgreSQL 17।

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

अपने ऐसे PostgreSQL पर, जिसमें कोई असली डेटा न हो, एक डेटाबेस बनाएँ, जिसमें एक स्कीमा ओनर रोल और एक बिना ख़ास अधिकारों वाला रनटाइम रोल हो। नीचे दिए पासवर्ड सिर्फ़ आपकी मशीन के लिए हैं; रोल के बारे में [डेटाबेस-रोल रनबुक](../../docs/runbooks/postgres-app-role.md) देखें।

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

माइग्रेट करें, फिर पहला स्टोर और उसका ओनर बनाएँ (पासवर्ड टाइप किया जाता है, आपकी शेल हिस्ट्री में सेव नहीं होता):

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` पोर्ट 3300 पर रिक्वेस्ट का जवाब देता है और शेड्यूल किए गए जॉब बिल्कुल **नहीं** चलाता। जब उनकी ज़रूरत हो (मेल, पेमेंट रिकवरी, रिज़र्व स्टॉक छोड़ना), तो उसकी जगह `JOBS_ENABLED=1 engine/bin/sellright-engine worker` चलाएँ; वह दोनों काम करता है। इस डेवलपमेंट सर्वर का API कॉन्ट्रैक्ट `http://localhost:3300/v1/openapi.json` पर है।

एडमिन का डेवलपमेंट सर्वर और स्टोरफ़्रंट अलग-अलग प्रोसेस हैं। हर एक के लिए एक टर्मिनल चाहिए:

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

बिल्ड किए हुए स्टोरफ़्रंट को डेवलपमेंट सर्वर के बिना, अकेले किसी API के साथ चलाने के लिए:

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` बिल्ड को एक ही स्टोर से बाँध देता है। उसके बिना स्टोरफ़्रंट रिक्वेस्ट के होस्ट नेम से स्टोर चुनता है, और तब वह होस्ट नेम उसी स्टोर के होस्ट नेम में से एक होना चाहिए ([स्टोरफ़्रंट सेटिंग](../../packages/storefront/README.md))। इंजन के नियमों और टेस्ट के लिए [इंजन](../../engine/README.md) देखें।

## जाँचना

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

हर पुल रिक्वेस्ट पर GitHub ये सब चलाता है: इंजन के टेस्ट, फ़ॉर्मैट, vet और बिल्ड; लिंट, टाइप और एडमिन, क्लाइंट और स्टोरफ़्रंट के टेस्ट और बिल्ड; ब्राउज़र टेस्ट सूट; और सर्वर इंस्टॉलर और Docker Compose की रिहर्सल। वह `pnpm deps:audit` नहीं चलाता। `main` पर जिस कमिट में ठीक वही फ़ाइलें हों जिनके साथ उसका पुल रिक्वेस्ट पास हुआ था, उसे दोबारा टेस्ट नहीं किया जाता।

## डॉक्यूमेंटेशन

- [इंस्टॉल करना और चलाना](../../docs/runbooks/installation.md)
- [आर्किटेक्चर](../../docs/ARCHITECTURE.md)
- [ईमेल डिलीवरी](../../docs/EMAIL.md)
- [माइग्रेशन](../../docs/runbooks/migrations.md)
- [आइसोलेटेड सिंथेटिक डेमो](../../deploy/demo/README.md)
- [योगदान](../../CONTRIBUTING.md)
- [सुरक्षा समस्याओं की रिपोर्ट](../../SECURITY.md)
- [चेंजलॉग](../../CHANGELOG.md)

## लाइसेंस

SellRight **Apache License 2.0** के तहत उपलब्ध है। देखें [LICENSE](../../LICENSE) और [NOTICE](../../NOTICE)।

---

<picture><source media="(prefers-color-scheme: dark)" srcset="../../.github/orthic-labs-mark.svg"><img src="../../.github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · और देखें: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
