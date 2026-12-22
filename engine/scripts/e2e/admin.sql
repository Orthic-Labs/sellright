-- What admin.mjs needs beyond journey.sql. Run on both databases as the owner, after journey.sql; the ids are fixed.
INSERT INTO store (id, slug, name, currency, config) VALUES ('aaaaaaaa-0000-4000-8000-000000000002', 'neighbour', 'Neighbour', 'USD', '{"hostnames":["taken.example.org"]}');
INSERT INTO admin_user (id, email) VALUES ('eeeeeeee-0000-4000-8000-000000000002', 'journey-clerk@example.com'), ('eeeeeeee-0000-4000-8000-000000000003', 'journey-reader@example.com');
INSERT INTO admin_user_store (admin_user_id, store_id, role) SELECT u.id::uuid, s.id, u.role::admin_role FROM store s, (VALUES ('eeeeeeee-0000-4000-8000-000000000002', 'staff'), ('eeeeeeee-0000-4000-8000-000000000003', 'read_only')) u (id, role) WHERE s.slug = 'phase0-shop';
-- Staff sign in with 'journey password 1'; the session journey.sql seeds for journey.mjs is not used here.
UPDATE admin_user SET password_hash = '$argon2id$v=19$m=19456,t=2,p=1$3LgQ7VVy/KvzzSNOTWs8Aw$lv/HwoWQvlvOJLIF8JR1SQSc0kd+ZIMrIu/g0fIT9TI' WHERE email LIKE 'journey-%@example.com';
DELETE FROM session WHERE id = 'ffffffff-0000-4000-8000-000000000001';
INSERT INTO subscriber (id, store_id, email, kind, topic, status, token, created_at) SELECT '77777777-0000-4000-8000-000000000001', id, 'reader@example.com', 'newsletter', '', 'confirmed', '88888888-0000-4000-8000-000000000001', '2026-01-01' FROM store WHERE slug = 'phase0-shop';
-- Entries of one transaction have one time; their ids then put them in order, so both engines must count alike.
CREATE SEQUENCE journey_audit; GRANT USAGE ON SEQUENCE journey_audit TO sellright_app;
ALTER TABLE audit_log ALTER id SET DEFAULT ('99999999-0000-4000-8000-' || lpad(to_hex(nextval('journey_audit')), 12, '0'))::uuid;
