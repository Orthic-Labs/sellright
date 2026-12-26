-- Synthetic catalogue, customers and order history for scripts/perf. No real data: names are built from word lists, e-mail
-- addresses end in .invalid. Run by db.sh seed as the sandbox superuser, in one disposable database.
-- psql variables: products, per (variants per product, even number), customers, orders, worst (0 or 1). worst: 19 products
-- in 20 are sold out, so the in-stock check reads every variant, and every cancelled order has two unsettled payments, so
-- its payment status takes every lookup.
\set ON_ERROR_STOP on
SELECT set_config('app.current_store', id::text, false), id AS shop FROM store WHERE slug = 'phase0-shop' \gset
SELECT setseed(0.42);

CREATE TEMP TABLE w AS SELECT
  ARRAY['Alder','Birch','Cedar','Delta','Ember','Fjord','Grove','Harbor','Indigo','Juniper','Kestrel','Lumen','Moss','Nimbus','Onyx','Pine','Quartz','Ridge','Slate','Tundra'] AS adj,
  ARRAY['Canvas','Denim','Fleece','Linen','Merino','Nylon','Oxford','Suede','Twill','Wool'] AS mat,
  ARRAY['Jacket','Shirt','Hoodie','Trouser','Cap','Beanie','Glove','Scarf','Vest','Parka','Sock','Belt'] AS noun;

-- 100 words for descriptions
CREATE TEMP TABLE words AS SELECT array_agg(a || b) AS list FROM
  unnest(ARRAY['lo','ran','mi','tel','vo','sun','dar','pel','qui','nor']) a, unnest(ARRAY['rem','tic','gan','ula','est','ova','ind','ath','ern','ish']) b;

CREATE TEMP TABLE p AS
SELECT i, gen_random_uuid() AS id,
  adj[1 + (i % 20)] || ' ' || mat[1 + ((i / 20) % 10)] || ' ' || noun[1 + ((i / 7) % 12)] || ' ' || lpad(i::text, 5, '0') AS name
FROM w, generate_series(1, :products) i;

INSERT INTO product (id, store_id, slug, name, description, status, tags, vendor, product_type)
SELECT p.id, :'shop', lower(replace(p.name, ' ', '-')), p.name,
  (SELECT string_agg(list[1 + floor(random() * 100)::int], ' ') FROM words, generate_series(1, 110) g WHERE g > 0 AND p.i > 0),
  'active', ARRAY[CASE WHEN p.i % 9 = 0 THEN 'New' ELSE 'Core' END], 'Synthetic Co', 'apparel'
FROM p;

CREATE TEMP TABLE a AS SELECT p.id AS product_id, gen_random_uuid() AS id, n FROM p, generate_series(1, 4) n;
INSERT INTO asset (id, store_id, type, path, width, height, alt) SELECT id, :'shop', 'image', 'perf/' || id || '.webp', 1400, 1750, 'synthetic' FROM a;
INSERT INTO product_asset (store_id, product_id, asset_id, position) SELECT :'shop', product_id, id, n FROM a;
UPDATE product SET featured_asset_id = a.id FROM a WHERE a.product_id = product.id AND a.n = 1;

CREATE TEMP TABLE g AS SELECT p.id AS product_id, gen_random_uuid() AS id, k.name, k.pos FROM p, (VALUES ('Size', 0), ('Colour', 1)) k(name, pos);
INSERT INTO product_option_group (id, store_id, product_id, name, position) SELECT id, :'shop', product_id, name, pos FROM g;
CREATE TEMP TABLE o AS SELECT g.product_id, g.name AS grp, gen_random_uuid() AS id, v.value, v.pos FROM g
  JOIN LATERAL (SELECT CASE WHEN g.name = 'Size' THEN 'S' || x ELSE (ARRAY['Black','Olive'])[x] END AS value, x - 1 AS pos
                FROM generate_series(1, CASE WHEN g.name = 'Size' THEN :per / 2 ELSE 2 END) x) v ON true;
INSERT INTO product_option (id, store_id, group_id, value, position)
SELECT o.id, :'shop', g.id, o.value, o.pos FROM o JOIN g ON g.product_id = o.product_id AND g.name = o.grp;

CREATE TEMP TABLE v AS
SELECT gen_random_uuid() AS id, p.id AS product_id, p.i, s.pos AS s, c.pos AS c, p.name AS product_name, s.value || ' / ' || c.value AS name,
  'PF-' || p.i || '-' || s.pos || c.pos AS sku, 1500 + (p.i % 80) * 100 AS price, s.id AS size_id, c.id AS colour_id
FROM p JOIN o s ON s.product_id = p.id AND s.grp = 'Size' JOIN o c ON c.product_id = p.id AND c.grp = 'Colour';
INSERT INTO product_variant (id, store_id, product_id, sku, name, price, sale_price, fulfillment_type, weight_g)
SELECT id, :'shop', product_id, sku, name, price, CASE WHEN i % 10 = 0 THEN price - 200 END, 'physical', 300 FROM v;
INSERT INTO variant_option (store_id, variant_id, option_id) SELECT :'shop'::uuid, id, size_id FROM v UNION ALL SELECT :'shop'::uuid, id, colour_id FROM v;
INSERT INTO variant_asset (store_id, variant_id, asset_id, position) SELECT :'shop', v.id, a.id, 1 FROM v JOIN a ON a.product_id = v.product_id AND a.n = 1 + v.c;
-- about one variant in twelve is sold out; the rest hold enough for every test order
INSERT INTO stock (store_id, variant_id, on_hand, allocated) SELECT :'shop', id, CASE WHEN (i + s + c) % 12 = 0 OR (:worst = 1 AND i % 20 <> 0) THEN 0 ELSE 100000 END, 0 FROM v;

CREATE TEMP TABLE col AS SELECT n, gen_random_uuid() AS id FROM generate_series(1, 12) n;
INSERT INTO collection (id, store_id, slug, name, published, published_at) SELECT id, :'shop', 'perf-c' || n, 'Collection ' || n, true, now() FROM col;
INSERT INTO collection_product (store_id, collection_id, product_id, position) SELECT :'shop', col.id, p.id, p.i FROM p JOIN col ON col.n = 1 + (p.i % 12);

CREATE TEMP TABLE cu AS SELECT i, gen_random_uuid() AS id FROM generate_series(1, :customers) i;
INSERT INTO customer (id, store_id, email, first_name, last_name, created_at)
SELECT cu.id, :'shop', 'shopper' || cu.i || '@perf.invalid', adj[1 + (cu.i % 20)], mat[1 + (cu.i % 10)], now() - (cu.i % 700) * interval '1 day' FROM cu, w;

-- Order history: ~5 % pending, ~10 % cancelled, ~5 % refunded, ~80 % paid. Of the paid ones the newest 4000 (at most a
-- quarter) are still to ship (the tracking-import fixture consumes them).
CREATE TEMP TABLE od AS
SELECT i, gen_random_uuid() AS id, (SELECT id FROM cu WHERE cu.i = 1 + (od.i * 7919 % :customers)) AS customer_id,
  (CASE WHEN i % 20 = 0 THEN 'PendingPayment' WHEN i % 20 IN (1, 2) THEN 'Cancelled' WHEN i % 20 = 3 THEN 'Refunded' ELSE 'Paid' END)::order_state AS state,
  now() - ((:orders - i) * (540.0 / :orders)) * interval '1 day' AS at,
  i > :orders - least(4000, :orders / 4) AS open
FROM generate_series(1, :orders) od(i);
CREATE TEMP TABLE vn AS SELECT row_number() OVER (ORDER BY sku) AS n, id, sku, name, product_name, price FROM v;
CREATE INDEX ON vn (n);
CREATE TEMP TABLE ol AS
SELECT gen_random_uuid() AS id, od.id AS order_id, od.state, od.open, vn.id AS variant_id, vn.sku, vn.name, vn.product_name, vn.price, 1 + ((od.i + k) % 2) AS qty
FROM od CROSS JOIN LATERAL generate_series(1, 1 + (od.i % 3)) k JOIN vn ON vn.n = 1 + ((od.i * 31 + k * 977) % (:products * :per));

INSERT INTO "order" (id, store_id, code, customer_id, state, currency, subtotal, discount_total, shipping_total, tax_total, grand_total,
  shipping_address, billing_address, placed_at, created_at, updated_at, shipping_method_code, shipping_method_name)
SELECT od.id, :'shop', 'PERF-' || lpad(od.i::text, 7, '0'), od.customer_id, od.state, 'USD', t.sum, 0, 500, 0, t.sum + 500,
  addr, addr, od.at, od.at, od.at, 'e2e-flat', 'E2E Flat Rate'
FROM od JOIN (SELECT order_id, sum(price * qty)::int AS sum FROM ol GROUP BY order_id) t ON t.order_id = od.id
CROSS JOIN LATERAL (SELECT jsonb_build_object('fullName', 'Perf Shopper ' || od.i, 'line1', od.i || ' Synthetic Way', 'city', 'Testville',
  'province', 'CA', 'postalCode', '90000', 'country', 'US', 'phone', '5550100') AS addr) x;

INSERT INTO order_line (id, store_id, order_id, variant_id, quantity, unit_price, line_subtotal, line_total, fulfilled_qty, variant_sku, variant_name, product_name)
SELECT id, :'shop', order_id, variant_id, qty, price, price * qty, price * qty, CASE WHEN state = 'Paid' AND NOT open THEN qty ELSE 0 END, sku, name, product_name FROM ol;
UPDATE stock s SET allocated = x.q FROM (SELECT variant_id, sum(qty)::int AS q FROM ol WHERE state = 'Paid' AND open GROUP BY variant_id) x
WHERE s.variant_id = x.variant_id AND s.on_hand > 0;

INSERT INTO payment (store_id, order_id, amount, method, provider_ref, state, created_at, currency, gateway_mode)
SELECT :'shop', o.id, o.grand_total, 'stripe', 'pi_seed_' || od.i, (CASE WHEN od.state = 'PendingPayment' THEN 'Pending' ELSE 'Settled' END)::payment_state, od.at, 'USD', 'test'
FROM od JOIN "order" o ON o.id = od.id WHERE od.state <> 'Cancelled';
INSERT INTO payment (store_id, order_id, amount, method, provider_ref, state, created_at, currency, gateway_mode)
SELECT :'shop', o.id, o.grand_total, 'stripe', 'pi_seed_' || od.i || '_' || k, (CASE WHEN od.i % 20 = 1 THEN 'Pending' ELSE 'Declined' END)::payment_state,
  od.at + k * interval '1 second', 'USD', 'test'
FROM od JOIN "order" o ON o.id = od.id CROSS JOIN generate_series(1, 2) k WHERE od.state = 'Cancelled' AND :worst = 1;
INSERT INTO fulfillment (store_id, order_id, state, tracking_code, carrier, created_at)
SELECT :'shop', id, 'Delivered', 'SEED' || i, 'USPS', at FROM od WHERE state = 'Paid' AND NOT open;

VACUUM ANALYZE;
SELECT 'products' AS what, count(*) FROM product UNION ALL SELECT 'variants', count(*) FROM product_variant UNION ALL SELECT 'customers', count(*) FROM customer
UNION ALL SELECT 'orders', count(*) FROM "order" UNION ALL SELECT 'order_lines', count(*) FROM order_line UNION ALL SELECT 'payments', count(*) FROM payment
UNION ALL SELECT 'database_mb', pg_database_size(current_database()) / 1048576;
