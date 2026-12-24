package orders

import "github.com/Orthic-Labs/sellright/engine/internal/orderstate"

// The SQL below is for list filters only, where the page and its count need the predicate in the database. Everything
// else derives a status in Go. A test holds the two against each other. The table must be named "order" in the query
// and every reference to it stays qualified: inside a subquery a bare "id" is the subquery's own.

// PaymentStatusSQL is DerivePaymentStatus without the balance.
func PaymentStatusSQL() string { return paymentStatus(anyPayment) }

func paymentStatus(has func(state string) string) string {
	return `(case
		when "order"."state" = 'Refunded' then 'refunded'
		when "order"."state" = 'PartiallyRefunded' then 'partially_refunded'
		when "order"."state" = 'Paid' then 'paid'
		when "order"."state" = 'Cancelled' then (case
			when ` + has(`= 'Settled'`) + ` then 'paid'
			when ` + has(`= 'Authorized'`) + ` then 'voided'
			when ` + has(`in ('Declined', 'Failed')`) + ` then 'failed'
			else 'pending' end)
		else coalesce((select case p2.state when 'Authorized' then 'authorized' when 'Declined' then 'failed' when 'Failed' then 'failed' else 'pending' end
			from payment p2 where p2.order_id = "order"."id" order by p2.created_at desc limit 1), 'pending')
	end)`
}

func anyPayment(state string) string {
	return `exists (select 1 from payment p where p.order_id = "order"."id" and p.state ` + state + `)`
}

// onePayment is anyPayment for a select list. There PostgreSQL may plan an exists as a hash of every payment in the store;
// a scalar subquery runs once for each row returned.
func onePayment(state string) string {
	return `coalesce((select true from payment p where p.order_id = "order"."id" and p.state ` + state + ` limit 1), false)`
}

// FulfillmentStatusSQL is DeriveFulfillmentStatus.
func FulfillmentStatusSQL() string {
	const (
		total    = `(select coalesce(sum(greatest(ol.quantity - ol.cancelled_qty, 0)), 0) from order_line ol where ol.order_id = "order"."id")`
		shipped  = `(select coalesce(sum(ol.fulfilled_qty), 0) from order_line ol where ol.order_id = "order"."id")`
		shipment = `exists (select 1 from fulfillment f where f.order_id = "order"."id" and f.state `
	)
	return `(case
		when ` + total + ` <= 0 then 'fulfilled'
		when ` + shipped + ` <= 0 then 'unfulfilled'
		when ` + shipped + ` < ` + total + ` then 'partially_fulfilled'
		when not ` + shipment + `<> 'Cancelled') then 'fulfilled'
		when ` + shipment + `= 'Delivered') and ` + shipment + `not in ('Cancelled', 'Delivered')) then 'partially_delivered'
		when ` + shipment + `not in ('Cancelled', 'Delivered')) then 'fulfilled'
		else 'delivered'
	end)`
}

// BalanceDueSQL is orderstate.AmountDue as an expression.
func BalanceDueSQL() string { return balanceDue(`"order"`) }

func balanceDue(order string) string {
	return `(` + order + `.grand_total
		- coalesce((select sum(p.amount) from payment p where p.order_id = ` + order + `.id and ` + orderstate.UsableTenderSQL("p") + `), 0)
		+ coalesce((select sum(rf.amount) from refund rf where rf.order_id = ` + order + `.id and ` + orderstate.CountedEditRefundSQL("rf") + `), 0))::bigint`
}

// PaymentStatusWithBalanceSQL is DerivePaymentStatus with the balance. An import whose finances were never reconciled
// has no known balance, so it never reads as owing one.
func PaymentStatusWithBalanceSQL() string { return withBalance(PaymentStatusSQL()) }

// PaymentStatusWithBalanceColumnSQL is PaymentStatusWithBalanceSQL for the select list of a page of orders.
func PaymentStatusWithBalanceColumnSQL() string { return withBalance(paymentStatus(onePayment)) }

func withBalance(status string) string {
	return `(case
		when ("order"."metadata" #> '{vendure,financialReconciliationV1}'::text[]) is null and "order"."state" in ('Paid', 'PartiallyRefunded') and ` + BalanceDueSQL() + ` > 0 then 'balance_due'
		else ` + status + `
	end)`
}
