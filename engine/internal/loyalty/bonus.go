package loyalty

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Bonus is why a bonus was granted. Each grant has a deterministic source_ref, so a trigger pays once however often it
// is replayed; a reversal keeps the original row, so replaying the trigger never pays again:
//
//	review      bonus:review:<reviewId>
//	signup      bonus:signup:<customerId>
//	first_order bonus:first_order:<customerId>
//	birthday    bonus:birthday:<customerId>:<year>
type Bonus string

const (
	BonusReview     Bonus = "review"
	BonusSignup     Bonus = "signup"
	BonusFirstOrder Bonus = "first_order"
	BonusBirthday   Bonus = "birthday"
)

// Label is the name shown to the customer.
func (b Bonus) Label() string {
	switch b {
	case BonusReview:
		return "Review bonus"
	case BonusSignup:
		return "Welcome bonus"
	case BonusFirstOrder:
		return "First order bonus"
	case BonusBirthday:
		return "Birthday bonus"
	}
	panic("loyalty: unknown bonus " + string(b))
}

// StoreFacts is what the points e-mail needs to know about the store.
type StoreFacts struct {
	Name, Currency string
	Config         json.RawMessage
}

type MailLine struct {
	Label  string `json:"label"`
	Points int64  `json:"points"`
}

// PointsMail announces earned points. DedupeKey is unique per occasion: the outbox writes it once.
type PointsMail struct {
	Store           StoreFacts
	To              string
	Points, Balance int64
	Lines           []MailLine
	DedupeKey       string
}

// PointsMailer enqueues the message on tx.
type PointsMailer func(ctx context.Context, tx *tenancy.Tx, m PointsMail) error

type program struct {
	settings money.LoyaltySettings
	store    StoreFacts
}

func programOf(ctx context.Context, tx *tenancy.Tx) (program, error) {
	p := program{store: StoreFacts{Currency: "USD"}}
	err := tx.QueryRow(ctx, "SELECT config, name, currency FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&p.store.Config, &p.store.Name, &p.store.Currency)
	if err != nil && !tenancy.NoRows(err) {
		return p, err
	}
	p.settings = money.LoyaltySettingsFromConfig(p.store.Config)
	return p, nil
}

type grant struct {
	customerID string
	points     int64
	rule       Bonus
	sourceRef  *string
	expiryDays *int64
	orderID    *string
	metadata   map[string]any
	at         time.Time
}

// grantBonus returns the new row's id, or "" when the bonus had been paid before.
func grantBonus(ctx context.Context, tx *tenancy.Tx, g grant) (string, error) {
	if g.points <= 0 {
		return "", nil
	}
	if err := Lock(ctx, tx, g.customerID); err != nil {
		return "", err
	}
	metadata := map[string]any{"rule": g.rule}
	for k, v := range g.metadata {
		metadata[k] = v
	}
	return post(ctx, tx, posting{customerID: g.customerID, orderID: g.orderID, kind: "bonus", points: g.points, expiresAt: expiry(g.at, g.expiryDays),
		sourceRef: g.sourceRef, actor: "system:bonus-" + string(g.rule), reason: "bonus_" + string(g.rule), metadata: metadata, createdAt: g.at})
}

// GrantReview pays the author of an approved review and returns the points, 0 when nothing was granted. By default only
// a verified buyer qualifies, and the purchase is proven again now: who owns the order may have changed since the
// review was written.
func (s *Service) GrantReview(ctx context.Context, tx *tenancy.Tx, reviewID string) (points int64, ledgerID string, err error) {
	var status, productID string
	var customerID, orderID *string
	var verified bool
	err = tx.QueryRow(ctx, "SELECT status, product_id::text, customer_id::text, order_id::text, verified_buyer FROM product_review WHERE id = $1 LIMIT 1", reviewID).
		Scan(&status, &productID, &customerID, &orderID, &verified)
	if tenancy.NoRows(err) || err == nil && (status != "approved" || customerID == nil) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	p, err := programOf(ctx, tx)
	if err != nil || !p.settings.Enabled || p.settings.ReviewBonusPoints <= 0 || p.settings.ReviewBonusVerifiedOnly && !verified {
		return 0, "", err
	}
	c := auth.Customer{ID: *customerID}
	var deleted bool
	err = tx.QueryRow(ctx, "SELECT email, email_verified, deleted_at IS NOT NULL FROM customer WHERE id = $1 LIMIT 1", c.ID).Scan(&c.Email, &c.EmailVerified, &deleted)
	if tenancy.NoRows(err) || err == nil && deleted {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	if p.settings.ReviewBonusVerifiedOnly {
		if orderID == nil {
			return 0, "", nil
		}
		var o orderFacts
		err := tx.QueryRow(ctx, `SELECT customer_id::text, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, *orderID, tx.StoreID()).Scan(&o.customerID, &o.metadata)
		if tenancy.NoRows(err) || err == nil && !auth.CustomerOwnsOrder(&c, o.customerID, o.metadata) {
			return 0, "", nil
		}
		if err != nil {
			return 0, "", err
		}
	}
	id, err := grantBonus(ctx, tx, grant{customerID: c.ID, points: p.settings.ReviewBonusPoints, rule: BonusReview, sourceRef: ref("bonus:review:%s", reviewID),
		expiryDays: p.settings.ExpiryDays, metadata: map[string]any{"reviewId": reviewID, "productId": productID}, at: s.nowMS()})
	if err != nil || id == "" {
		return 0, "", err
	}
	_, err = tx.Exec(ctx, "UPDATE product_review SET bonus_points = $2, updated_at = $3 WHERE id = $1", reviewID, p.settings.ReviewBonusPoints, s.nowMS())
	return p.settings.ReviewBonusPoints, id, err
}

// GrantSignup pays a customer whose address is verified, once. Only accounts created since signupBonusSince qualify, so
// imported accounts are never paid; without that date nobody is.
func (s *Service) GrantSignup(ctx context.Context, tx *tenancy.Tx, customerID string) (int64, error) {
	p, err := programOf(ctx, tx)
	if err != nil || !p.settings.Enabled || p.settings.SignupBonusPoints <= 0 || p.settings.SignupBonusSince == nil {
		return 0, err
	}
	since, err := time.Parse(time.RFC3339Nano, *p.settings.SignupBonusSince)
	if err != nil {
		return 0, err
	}
	var verified, deleted bool
	var created time.Time
	err = tx.QueryRow(ctx, "SELECT email_verified, created_at, deleted_at IS NOT NULL FROM customer WHERE id = $1 LIMIT 1", customerID).Scan(&verified, &created, &deleted)
	if tenancy.NoRows(err) || err == nil && (!verified || deleted || created.UnixMilli() < since.UnixMilli()) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	id, err := grantBonus(ctx, tx, grant{customerID: customerID, points: p.settings.SignupBonusPoints, rule: BonusSignup, sourceRef: ref("bonus:signup:%s", customerID),
		expiryDays: p.settings.ExpiryDays, at: s.nowMS()})
	if err != nil || id == "" {
		return 0, err
	}
	return p.settings.SignupBonusPoints, nil
}

// GrantFirstOrder pays a customer's first Paid order. Any other order that was ever paid, imported ones included, rules
// it out. The caller has established that orderID is Paid.
func (s *Service) GrantFirstOrder(ctx context.Context, tx *tenancy.Tx, orderID string) (int64, error) {
	p, err := programOf(ctx, tx)
	if err != nil || !p.settings.Enabled || p.settings.FirstOrderBonusPoints <= 0 {
		return 0, err
	}
	o, err := factsOf(ctx, tx, orderID)
	if err != nil || o == nil || o.customerID == nil {
		return 0, err
	}
	c, err := mailbox(ctx, tx, *o.customerID)
	if err != nil || !auth.CustomerOwnsOrder(c, o.customerID, o.metadata) {
		return 0, err
	}
	if err := Lock(ctx, tx, *o.customerID); err != nil {
		return 0, err
	}
	var other bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "order" WHERE customer_id = $1 AND id <> $2 AND state IN ('Paid', 'PartiallyRefunded', 'Refunded'))`,
		*o.customerID, orderID).Scan(&other); err != nil || other {
		return 0, err
	}
	id, err := grantBonus(ctx, tx, grant{customerID: *o.customerID, orderID: &orderID, points: p.settings.FirstOrderBonusPoints, rule: BonusFirstOrder,
		sourceRef: ref("bonus:first_order:%s", *o.customerID), expiryDays: p.settings.ExpiryDays, at: s.nowMS()})
	if err != nil || id == "" {
		return 0, err
	}
	return p.settings.FirstOrderBonusPoints, nil
}

// PostPaidOrderRewards posts everything a newly Paid order earns and announces it in one message. It is idempotent per
// order.
func (s *Service) PostPaidOrderRewards(ctx context.Context, tx *tenancy.Tx, orderID string, paidAt time.Time, store StoreFacts) (earned, bonus int64, err error) {
	if earned, err = s.PostEarnForPaidOrder(ctx, tx, orderID, paidAt); err != nil {
		return 0, 0, err
	}
	if bonus, err = s.GrantFirstOrder(ctx, tx, orderID); err != nil || earned+bonus <= 0 {
		return earned, bonus, err
	}
	var customerID *string
	var code string
	if err := tx.QueryRow(ctx, `SELECT customer_id::text, code FROM "order" WHERE id = $1 LIMIT 1`, orderID).Scan(&customerID, &code); err != nil {
		return earned, bonus, err
	}
	if customerID == nil {
		return earned, bonus, nil
	}
	c, err := mailbox(ctx, tx, *customerID)
	if err != nil || c == nil || c.Email == "" {
		return earned, bonus, err
	}
	p, err := Balance(ctx, tx, c.ID, s.nowMS())
	if err != nil {
		return earned, bonus, err
	}
	var lines []MailLine
	if earned > 0 {
		lines = append(lines, MailLine{"Order " + code, earned})
	}
	if bonus > 0 {
		lines = append(lines, MailLine{BonusFirstOrder.Label(), bonus})
	}
	return earned, bonus, s.mail(ctx, tx, PointsMail{Store: store, To: c.Email, Points: earned + bonus, Balance: p.Available, Lines: lines, DedupeKey: "points_earned:order:" + orderID})
}

// BirthdayBatch is how many customers one transaction of the birthday job handles.
const BirthdayBatch = 100

// GrantBirthdays pays up to limit customers whose birthday is today in UTC, once per calendar year, starting after the
// customer id after ("" from the start). 29 February counts on the 28th in other years. next is where the following
// batch starts, "" at the end. Customers paid this year are left out, so that they cannot fill every batch.
func (s *Service) GrantBirthdays(ctx context.Context, tx *tenancy.Tx, now time.Time, after string, limit int) (granted int, next string, err error) {
	p, err := programOf(ctx, tx)
	if err != nil || !p.settings.Enabled || p.settings.BirthdayBonusPoints <= 0 {
		return 0, "", err
	}
	now = now.UTC()
	year, month, day := now.Date()
	days := []int{day}
	if month == time.February && day == 28 && time.Date(year, 2, 29, 0, 0, 0, 0, time.UTC).Month() != time.February {
		days = []int{28, 29}
	}
	var cursor *string
	if after != "" {
		cursor = &after
	}
	rows, err := tx.Query(ctx, `SELECT c.id::text, c.email FROM customer c
		WHERE c.store_id = $1 AND c.birth_month = $2 AND c.birth_day = ANY($3::int[]) AND c.email_verified = true AND c.deleted_at IS NULL
		  AND ($4::uuid IS NULL OR c.id > $4::uuid)
		  AND NOT EXISTS (SELECT 1 FROM loyalty_ledger ll WHERE ll.store_id = $1 AND ll.customer_id = c.id AND ll.source_ref = 'bonus:birthday:' || c.id::text || ':' || $5)
		ORDER BY c.id LIMIT $6`, tx.StoreID(), int(month), days, cursor, strconv.Itoa(year), limit)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	type person struct{ id, email string }
	var due []person
	for rows.Next() {
		var c person
		if err := rows.Scan(&c.id, &c.email); err != nil {
			return 0, "", err
		}
		due = append(due, c)
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	points := p.settings.BirthdayBonusPoints
	for _, c := range due {
		id, err := grantBonus(ctx, tx, grant{customerID: c.id, points: points, rule: BonusBirthday, sourceRef: ref("bonus:birthday:%s:%d", c.id, year),
			expiryDays: p.settings.ExpiryDays, metadata: map[string]any{"year": year}, at: now})
		if err != nil {
			return granted, "", err
		}
		if id == "" {
			continue
		}
		granted++
		balance, err := Balance(ctx, tx, c.id, now)
		if err != nil {
			return granted, "", err
		}
		if err := s.mail(ctx, tx, PointsMail{Store: p.store, To: c.email, Points: points, Balance: balance.Available,
			Lines: []MailLine{{BonusBirthday.Label(), points}}, DedupeKey: "points_earned:bonus:" + id}); err != nil {
			return granted, "", err
		}
	}
	if len(due) == limit && limit > 0 {
		next = due[len(due)-1].id
	}
	return granted, next, nil
}

// ReverseError refuses to reverse a bonus. Its message is safe to show to the operator.
type ReverseError struct{ Message string }

func (e *ReverseError) Error() string { return e.Message }

// ReverseBonus takes one bonus back, once, as far as the balance allows. found is false for an unknown row.
func (s *Service) ReverseBonus(ctx context.Context, tx *tenancy.Tx, ledgerID, actor, note string) (reversed, shortfall int64, found bool, err error) {
	var customerID, kind string
	var orderID *string
	var points int64
	err = tx.QueryRow(ctx, "SELECT id::text, customer_id::text, kind, points, order_id::text FROM loyalty_ledger WHERE id = $1 AND store_id = $2 LIMIT 1", ledgerID, tx.StoreID()).
		Scan(&ledgerID, &customerID, &kind, &points, &orderID)
	if tenancy.NoRows(err) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	if kind != "bonus" {
		return 0, 0, true, &ReverseError{"only bonus entries can be reversed here"}
	}
	if err := Lock(ctx, tx, customerID); err != nil {
		return 0, 0, true, err
	}
	now := s.nowMS()
	if reversed, shortfall, err = s.take(ctx, tx, customerID, points, now); err != nil {
		return 0, 0, true, err
	}
	id, err := post(ctx, tx, posting{customerID: customerID, orderID: orderID, kind: "reverse", points: -reversed, shortfall: shortfall, sourceRef: ref("bonus_reverse:%s", ledgerID),
		actor: actor, reason: "bonus_reversal", metadata: map[string]any{"reversesLedgerId": ledgerID, "note": note}, createdAt: now})
	if err == nil && id == "" {
		err = &ReverseError{"this bonus was already reversed"}
	}
	return reversed, shortfall, true, err
}
