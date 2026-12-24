-- Made-up rows for a store of the TypeScript engine (99 migrations). :downloads is the store's download folder.
\set store '''00000000-0000-4000-8000-0000000000a1'''
SELECT set_config('app.current_store', :store, false);
INSERT INTO store (id, slug, name, currency, tax_rate, config) VALUES (:store, 'older', 'Older Goods', 'USD', 0, '{"published": true}');
INSERT INTO asset (id, store_id, path, width, height, alt)
  SELECT ('00000000-0000-4000-8000-0000000001' || lpad(n::text, 2, '0'))::uuid, :store, 'older/2025-0' || n || '/picture-' || n || '.webp', 800, 800, 'Picture ' || n FROM generate_series(1, 6) n;
INSERT INTO product (id, store_id, slug, name, status, featured_asset_id)
  SELECT ('00000000-0000-4000-8000-0000000002' || lpad(n::text, 2, '0'))::uuid, :store, 'knife-' || n, 'Knife ' || n, 'active', ('00000000-0000-4000-8000-0000000001' || lpad(n::text, 2, '0'))::uuid FROM generate_series(1, 6) n;
INSERT INTO product_variant (id, store_id, product_id, sku, name, price)
  SELECT ('00000000-0000-4000-8000-0000000003' || lpad(n::text, 2, '0'))::uuid, :store, ('00000000-0000-4000-8000-0000000002' || lpad(n::text, 2, '0'))::uuid, 'KNIFE-' || n, 'Black ' || n, 1999 + n * 1000 FROM generate_series(1, 6) n;
INSERT INTO stock (variant_id, store_id, on_hand, allocated)
  SELECT ('00000000-0000-4000-8000-0000000003' || lpad(n::text, 2, '0'))::uuid, :store, 10 * n, n - 1 FROM generate_series(1, 6) n
  ON CONFLICT (variant_id) DO UPDATE SET on_hand = excluded.on_hand, allocated = excluded.allocated;
INSERT INTO customer (id, store_id, email, first_name)
  SELECT ('00000000-0000-4000-8000-0000000004' || lpad(n::text, 2, '0'))::uuid, :store, 'buyer' || n || '@example.test', 'Büyer ' || n FROM generate_series(1, 20) n;
-- 250 orders of one to three lines. The amounts follow from the number alone.
INSERT INTO "order" (id, store_id, code, customer_id, state, currency, subtotal, discount_total, shipping_total, tax_total, grand_total, placed_at)
  SELECT ('00000000-0000-4000-8001-' || lpad(n::text, 12, '0'))::uuid, :store, 'SR' || (1000 + n), ('00000000-0000-4000-8000-0000000004' || lpad((1 + n % 20)::text, 2, '0'))::uuid,
    (CASE WHEN n % 10 = 0 THEN 'Cancelled' ELSE 'Paid' END)::order_state, 'USD', s, n % 7, 500, n % 13, s - n % 7 + 500 + n % 13,
    timestamptz '2025-06-01' + n * interval '3 hours'
  FROM (SELECT n, (SELECT sum((l + n % 3 + 1) * (1999 + l * 1000)) FROM generate_series(1, 1 + n % 3) l)::int AS s FROM generate_series(1, 250) n) x;
INSERT INTO order_line (store_id, order_id, variant_id, quantity, unit_price, line_subtotal, line_total, variant_sku, variant_name)
  SELECT :store, ('00000000-0000-4000-8001-' || lpad(n::text, 12, '0'))::uuid, ('00000000-0000-4000-8000-0000000003' || lpad(l::text, 2, '0'))::uuid, q, 1999 + l * 1000, q * (1999 + l * 1000), q * (1999 + l * 1000), 'KNIFE-' || l, 'Black ' || l
  FROM generate_series(1, 250) n, LATERAL generate_series(1, 1 + n % 3) l, LATERAL (SELECT l + n % 3 + 1 AS q) q;
INSERT INTO payment (id, store_id, order_id, amount, method, provider_ref, state)
  SELECT ('00000000-0000-4000-8002-' || right(id::text, 12))::uuid, store_id, id, grand_total, 'stripe', 'pi_made_up_' || code, 'Settled' FROM "order" WHERE state = 'Paid';
INSERT INTO refund (store_id, payment_id, order_id, amount, reason, state)
  SELECT store_id, id, order_id, 500, 'Shipping', 'Settled' FROM payment WHERE right(id::text, 1) = '5';
INSERT INTO app_release (id, store_id, app_key, version, channel, platform, manifest) VALUES ('00000000-0000-4000-8000-000000000501', :store, 'app', '1.0.0', 'stable', 'mac', '{}');
INSERT INTO download_artifact (store_id, app_release_id, artifact_key, path) VALUES (:store, '00000000-0000-4000-8000-000000000501', 'app-mac', 'app/app-1.0.0.zip'), (:store, '00000000-0000-4000-8000-000000000501', 'app-guide', 'app/guide.pdf');
-- That engine kept authenticator secrets as they are at first.
INSERT INTO admin_user (id, email, password_hash, totp_secret, name) VALUES ('00000000-0000-4000-8000-000000000601', 'owner@example.test', 'not-a-password', 'JBSWY3DPEHPK3PXP', 'Owner');
INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ('00000000-0000-4000-8000-000000000601', :store, 'owner');
