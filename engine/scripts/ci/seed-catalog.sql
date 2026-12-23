-- The catalog the engine tests expect in the template store: one product in stock, one out of stock, one flat shipping rate.
-- Run as the owner with app.current_store set to the store.
WITH shop AS (SELECT id FROM store WHERE slug = 'phase0-shop'),
fixture (slug, name, sku, on_hand) AS (VALUES ('e2e-in-stock-tee', 'E2E In-Stock Tee', 'E2E-INSTOCK-1', 25), ('e2e-out-of-stock-tee', 'E2E Out-of-Stock Tee', 'E2E-OOS-1', 0)),
p AS (INSERT INTO product (store_id, slug, name, status) SELECT shop.id, slug, name, 'active' FROM shop, fixture RETURNING id, store_id, slug),
v AS (INSERT INTO product_variant (store_id, product_id, sku, name, price, fulfillment_type)
  SELECT p.store_id, p.id, f.sku, f.name, 2500, 'physical' FROM p JOIN fixture f USING (slug) RETURNING id, store_id, sku)
INSERT INTO stock (store_id, variant_id, on_hand) SELECT v.store_id, v.id, f.on_hand FROM v JOIN fixture f USING (sku);
INSERT INTO shipping_method (store_id, code, name, calculator, enabled) SELECT id, 'e2e-flat', 'E2E Flat Rate', '{"flat": 500}', true FROM store WHERE slug = 'phase0-shop';
