package mail

import (
	"strconv"
	"strings"
)

// Review is what the author of an approved review is told. Balance is nil for a guest.
type Review struct {
	Product, URL string
	Points       int64
	Balance      *int64
}

// grouped is toLocaleString('en-US') of a whole number.
func grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	sign := ""
	if n < 0 {
		sign, s = "-", s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}

func (s Sender) ReviewApproved(r Review) Message {
	points := ""
	if r.Points > 0 {
		balance := ""
		if r.Balance != nil {
			balance = " (balance: " + grouped(*r.Balance) + " points)"
		}
		points = s.Panel(`<p style="margin:0">We added <strong>` + grouped(r.Points) + ` points</strong> to your account` + balance + `.</p>`)
	}
	return s.Shell("Your review is live", `<p>Thanks for reviewing <strong>`+escape(r.Product)+`</strong>. Your review has been approved and is now published.</p>
`+points+"\n"+s.Button(r.URL, "View your review"), "Your review of "+r.Product+" is published", "")
}

// Invite is an affiliate's coupon with the link to the dashboard. The link is the credential.
type Invite struct {
	Code, Link string
	Discount   string // "10%" or "5.00 USD"; "" when it cannot be shown
	Percent    int64  // the commission
}

func (s Sender) AffiliateWelcome(i Invite) Message {
	gives := "gives your audience a discount"
	if i.Discount != "" {
		gives = "gives your audience <strong>" + escape(i.Discount) + " off</strong>"
	}
	return s.Shell("You're a "+s.Name+" affiliate — here's your dashboard", strings.Join([]string{
		"<p>Welcome aboard. You're now a " + escape(s.Name) + " affiliate.</p>",
		"<p>Your code <strong>" + escape(i.Code) + "</strong> " + gives + ", and you earn <strong>" + strconv.FormatInt(i.Percent, 10) +
			"%</strong> of every order's product subtotal (shipping and tax excluded). Payouts go out monthly.</p>",
		s.Button(i.Link, "Open my dashboard"),
		"<p>Your dashboard link (keep it private — it IS the credential): " + escape(i.Link) + "</p>",
		"<p>Bookmark the link above — it's unique to you and won't expire. If you ever lose it, just reply to this email and we'll send a new one.</p>",
		"<p>Reply to this email with any questions.</p>"}, "\n     "), "", "")
}

func (s Sender) AffiliateReassigned(i Invite) Message {
	return s.Shell("Your "+s.Name+" affiliate link changed — code "+i.Code, strings.Join([]string{
		"<p>This affiliate coupon (<strong>" + escape(i.Code) + "</strong>) was reassigned to you. For security the previous access link was revoked — use the new one below.</p>",
		s.Button(i.Link, "Open your dashboard"),
		"<p>Your new dashboard link: " + escape(i.Link) + "</p>"}, "\n     "), "", "")
}
