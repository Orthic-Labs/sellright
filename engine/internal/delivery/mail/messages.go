package mail

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderedit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Mailer queues the messages. Its methods satisfy orderedit.Mailer.
type Mailer struct{ cfg effects.Config }

func New(cfg effects.Config) *Mailer { return &Mailer{cfg} }

type storeRow struct {
	name   string
	config json.RawMessage
}

func (m *Mailer) store(ctx context.Context, tx *tenancy.Tx) (st storeRow, err error) {
	err = tx.QueryRow(ctx, "SELECT name, config FROM store WHERE id = $1", tx.StoreID()).Scan(&st.name, &st.config)
	return st, err
}

func (s sender) queue(ctx context.Context, tx *tenancy.Tx, kind, to, dedupeKey string, msg Message) (bool, error) {
	return effects.EnqueueEmail(ctx, tx, effects.Email{Kind: kind, Recipient: to, From: s.from, DedupeKey: dedupeKey, Message: msg})
}

const caption = `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:`

func (s sender) linkFallback(url string) string {
	return `<p style="font-size:13px;color:` + s.theme.colors.muted + `">Or paste this link into your browser:<br><span style="word-break:break-all">` + escape(url) + `</span></p>`
}

func (s sender) note(html string) string {
	return `<p style="font-size:13px;line-height:1.55;color:` + s.theme.colors.muted + `">` + html + `</p>`
}

// detailRows takes labels as text and values as HTML the caller has escaped.
func (s sender) detailRows(rows ...[2]string) string {
	c := s.theme.colors
	out := table + ` style="margin:16px 0">`
	for _, r := range rows {
		out += `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ` + c.rule + `;font-size:14px;color:` + c.muted + `;white-space:nowrap;vertical-align:top;width:38%">` + escape(r[0]) +
			`</td><td style="padding:7px 0;border-bottom:1px solid ` + c.rule + `;font-size:14px;color:` + c.text + `;vertical-align:top">` + r[1] + `</td></tr>`
	}
	return out + `</table>`
}

// amount is a panel with one large figure.
func (s sender) amount(label, value string) string {
	return s.panel(caption + s.theme.colors.muted + `">` + label + `</p><p style="margin:4px 0 0;font-size:26px;font-weight:700;color:` + s.theme.colors.text + `">` + value + `</p>`)
}

func (s sender) orderURL(code string) string {
	return s.storefrontURL + "/orders/" + encodeURIComponent(code)
}

func (s sender) payURL(code, token string) string {
	return s.orderURL(code) + "?rt=" + encodeURIComponent(token) + "&pay=balance"
}

// grouped is toLocaleString('en-US') of a whole number.
func grouped(n int64) string {
	s, sign := strconv.FormatInt(n, 10), ""
	if n < 0 {
		s, sign = s[1:], "-"
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}

// ── order edits ──

func (m *Mailer) OrderUpdated(ctx context.Context, tx *tenancy.Tx, u orderedit.UpdatedMail) (bool, error) {
	var st storeRow
	if u.Store != nil {
		st = storeRow{u.Store.Name, u.Store.Config}
	} else if live, err := m.store(ctx, tx); err != nil {
		return false, err
	} else {
		st = live
	}
	details, _, err := loadOrderDetails(ctx, tx, u.OrderID)
	if err != nil {
		return false, err
	}
	s := storeSender(m.cfg, st.name, st.config, singleApp(u.AppKeys))
	return s.queue(ctx, tx, "order_updated", u.To, u.DedupeKey, s.orderUpdated(u, details))
}

func (s sender) orderUpdated(u orderedit.UpdatedMail, d orderDetails) Message {
	money := func(cents int64) string { return escape(formatMoney(cents, u.Currency)) }
	hello := ""
	if d.shippingAddress.usable() {
		if name := spaces.Split(jsnum.Trim(d.shippingAddress.get("fullName")), 2)[0]; name != "" {
			hello = ", " + escape(name)
		}
	}
	reason, changes, balance := "", "", ""
	if deref(u.Reason) != "" {
		reason = "<p>" + escape(*u.Reason) + "</p>"
	}
	if len(u.Changes) > 0 {
		changes = s.section("What changed") + "<ul>"
		for _, c := range u.Changes {
			changes += "<li>" + escape(c) + "</li>"
		}
		changes += "</ul>"
	}
	switch {
	case u.Balance > 0:
		if balance = s.amount("Amount due", money(u.Balance)); u.PayToken != "" {
			link := s.payURL(u.Code, u.PayToken)
			balance += s.button(link, "Pay the balance") + s.linkFallback(link)
		}
	case u.Balance < 0:
		balance = s.panel(`<p style="margin:0">The difference of <strong>` + money(-u.Balance) + `</strong> is being returned to you.</p>`)
	}
	return s.shell("Your order was updated", `<p>We made changes to your order <strong>`+escape(u.Code)+`</strong>`+hello+`.</p>
`+reason+`
`+changes+`
`+s.detailRows([2]string{"Previous total", money(u.BeforeTotal)}, [2]string{"New total", "<strong>" + money(u.AfterTotal) + "</strong>"})+`
`+balance+`
`+s.orderItems(d)+"\n"+s.orderParties(d)+`
`+s.button(s.orderURL(u.Code), "View your order"),
		"Order "+u.Code+" updated · new total "+formatMoney(u.AfterTotal, u.Currency), "Your order "+u.Code+" was updated")
}

func (m *Mailer) BalanceDue(ctx context.Context, tx *tenancy.Tx, b orderedit.BalanceDueMail) (bool, error) {
	st, err := m.store(ctx, tx)
	if err != nil {
		return false, err
	}
	s := storeSender(m.cfg, st.name, st.config, singleApp(b.AppKeys))
	return s.queue(ctx, tx, "order_balance_due", b.To, b.DedupeKey, s.balanceDue(b))
}

func (s sender) balanceDue(b orderedit.BalanceDueMail) Message {
	link := s.payURL(b.Code, b.PayToken)
	return s.shell("Balance due on order "+b.Code, `<p>There is a balance due on your order <strong>`+escape(b.Code)+`</strong>.</p>
`+s.amount("Amount due", escape(formatMoney(b.AmountDue, b.Currency)))+`
`+s.button(link, "Pay the balance")+`
`+s.linkFallback(link), formatMoney(b.AmountDue, b.Currency)+" due on order "+b.Code, "")
}

// ── points ──

// Points is the mailer package loyalty announces earned points with.
func (m *Mailer) Points(ctx context.Context, tx *tenancy.Tx, p loyalty.PointsMail) error {
	s := storeSender(m.cfg, p.Store.Name, p.Store.Config, "")
	_, err := s.queue(ctx, tx, "points_earned", p.To, p.DedupeKey, s.points(p))
	return err
}

func (s sender) points(p loyalty.PointsMail) Message {
	rows := make([][2]string, len(p.Lines))
	for i, l := range p.Lines {
		rows[i] = [2]string{l.Label, "<strong>+" + grouped(l.Points) + "</strong>"}
	}
	return s.shell("You earned "+grouped(p.Points)+" points", `<p>Your points balance was updated.</p>
`+s.detailRows(rows...)+`
`+s.amount("New balance", grouped(p.Balance)+" points")+`
`+s.button(s.storefrontURL+"/account/rewards", "See your points"), "+"+grouped(p.Points)+" points · balance "+grouped(p.Balance), "")
}

// ── staff ──

// For is the sender for mail about a store that is not about an order.
func (m *Mailer) For(name string, config json.RawMessage) Sender {
	return storeSender(m.cfg, name, config, "")
}

// Address is the From address.
func (s sender) Address() string { return s.from }

// StaffInvite is sent at once and never queued: the link in it is the credential.
func (s sender) StaffInvite(link, role, inviter string) Message {
	return s.shell(inviter+" invited you to "+s.name, `<p>You've been invited to help manage <strong>`+escape(s.name)+`</strong> as a <strong>`+escape(role)+`</strong>.</p>
`+s.button(link, "Accept invite")+`
`+s.linkFallback(link), "Join "+s.name+" as "+role, "")
}

// Passkey is one of the passkeys an administrator should recognise after a reset.
type Passkey struct {
	Label   string
	Created time.Time
}

// AdminReset is sent at once and never queued: the link in it is the credential.
func (s sender) AdminReset(link string, minutes int, keys []Passkey) Message {
	list := ""
	if len(keys) > 0 {
		rows := make([][2]string, len(keys))
		for i, k := range keys {
			rows[i] = [2]string{k.Label, "added " + k.Created.UTC().Format("2006-01-02")}
		}
		list = s.section("Passkeys on this account") + "\n" + s.detailRows(rows...) + "\n<p>After the reset, the next sign-in asks you to confirm which of these to keep. Remove any you don't recognise.</p>"
	}
	n := strconv.Itoa(minutes)
	return s.shell("Reset your "+s.name+" admin password", `<p>Someone asked to reset the password for your `+escape(s.name)+` admin account.</p>
`+s.button(link, "Choose a new password")+`
<p>The link works once, for `+n+` minutes. Resetting signs out every session; two-factor authentication stays on.</p>
`+list+`
`+s.note("If you didn't ask for this, ignore this email — your password stays the same."), "Admin password reset link", "")
}

func object(raw json.RawMessage) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(raw, &m) // anything but an object reads as no keys
	return m
}

func nested(m map[string]any, key string) map[string]any {
	o, _ := m[key].(map[string]any)
	return o
}

func distinct(in []string) (out []string) {
	for _, s := range in {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
