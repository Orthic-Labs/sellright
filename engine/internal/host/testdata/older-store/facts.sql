-- What must be the same before the migration, after it, and after the restore. Only columns that every version has.
SELECT 'orders', count(*), sum(subtotal), sum(discount_total), sum(shipping_total), sum(tax_total), sum(grand_total), md5(string_agg(concat_ws('|', id, code, customer_id, state, status, currency, grand_total, placed_at AT TIME ZONE 'UTC'), ',' ORDER BY id)) FROM "order";
SELECT 'orders by state', state, status, count(*), sum(grand_total) FROM "order" GROUP BY 2, 3 ORDER BY 2, 3;
SELECT 'lines', count(*), sum(quantity), sum(line_total), md5(string_agg(concat_ws('|', order_id, variant_id, quantity, unit_price, line_total, variant_sku, variant_name), ',' ORDER BY order_id, variant_sku)) FROM order_line;
SELECT 'payments', count(*), sum(amount), md5(string_agg(concat_ws('|', id, order_id, amount, method, provider_ref, state), ',' ORDER BY id)) FROM payment;
SELECT 'refunds', count(*), sum(amount), md5(string_agg(concat_ws('|', payment_id, amount, reason, state), ',' ORDER BY payment_id)) FROM refund;
SELECT 'customers', count(*), md5(string_agg(concat_ws('|', id, email, first_name), ',' ORDER BY id)) FROM customer;
SELECT 'products', count(*), md5(string_agg(concat_ws('|', p.id, p.slug, p.name, p.status, v.sku, v.price, s.on_hand, s.allocated), ',' ORDER BY p.id)) FROM product p JOIN product_variant v ON v.product_id = p.id JOIN stock s ON s.variant_id = v.id;
SELECT 'files named', count(*), md5(string_agg(path, ',' ORDER BY path)) FROM (SELECT path FROM asset UNION ALL SELECT path FROM download_artifact) f;
