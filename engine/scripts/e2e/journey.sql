-- What journey.mjs needs beyond the sandbox's template store. Run on both databases as the owner; the ids are fixed.
INSERT INTO promotion (id, store_id, code, type, value, stack_order) SELECT 'dddddddd-0000-4000-8000-000000000001', id, 'SAVE10', 'percentage', 10, 1 FROM store WHERE slug = 'phase0-shop';
INSERT INTO gift_card (id, store_id, code, initial_balance, balance) SELECT '55555555-0000-4000-8000-000000000001', id, 'JOURNEY', 10000, 10000 FROM store WHERE slug = 'phase0-shop';
UPDATE stock SET on_hand = 50 WHERE variant_id = (SELECT id FROM product_variant WHERE sku = 'E2E-INSTOCK-1');
INSERT INTO admin_user (id, email) VALUES ('eeeeeeee-0000-4000-8000-000000000001', 'journey-admin@example.com');
INSERT INTO admin_user_store (admin_user_id, store_id, role) SELECT 'eeeeeeee-0000-4000-8000-000000000001', id, 'owner' FROM store WHERE slug = 'phase0-shop';
INSERT INTO session (id, admin_user_id, token_hash, expires_at, step_up_at) VALUES ('ffffffff-0000-4000-8000-000000000001', 'eeeeeeee-0000-4000-8000-000000000001', encode(sha256('journey-admin'), 'hex'), '2090-01-01', now());
