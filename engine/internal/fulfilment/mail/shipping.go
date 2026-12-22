package mail

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Service writes the mails to the outbox on the caller's transaction, so a mail exists exactly when the shipment does.
type Service struct{ cfg effects.Config }

func New(cfg effects.Config) *Service { return &Service{cfg} }

var (
	usps, ups         = regexp.MustCompile(`(?i)usps|postal`), regexp.MustCompile(`(?i)^ups$|united parcel`)
	fedex, dhl        = regexp.MustCompile(`(?i)fedex`), regexp.MustCompile(`(?i)dhl`)
	uspsCode, upsCode = regexp.MustCompile(`^9\d{19,21}$`), regexp.MustCompile(`(?i)^1Z[0-9A-Z]{16}$`)
)

// trackingURL is the carrier's own page: by the carrier's name, else by the well-known shape of the number; "" = none.
func trackingURL(carrier, tracking string) string {
	n := spaces.ReplaceAllString(tracking, "")
	if tracking == "" {
		return ""
	}
	name, id := jsnum.Trim(carrier), encodeURIComponent(n)
	known := func(shape *regexp.Regexp) bool { return carrier != "" && shape.MatchString(name) }
	atUSPS, atUPS := "https://tools.usps.com/go/TrackConfirmAction?tLabels="+id, "https://www.ups.com/track?tracknum="+id
	switch {
	case known(usps):
		return atUSPS
	case known(ups):
		return atUPS
	case known(fedex):
		return "https://www.fedex.com/fedextrack/?trknbr=" + id
	case known(dhl):
		return "https://www.dhl.com/global-en/home/tracking/tracking-express.html?tracking-id=" + id
	case uspsCode.MatchString(n):
		return atUSPS
	case upsCode.MatchString(n):
		return atUPS
	}
	return ""
}

// Shipment is what the customer is told about. DedupeKey keeps one mail per shipment.
type Shipment struct {
	OrderID, Code, Recipient, DedupeKey string
	TrackingCode, Carrier               *string
	StoreName                           string
	StoreConfig                         json.RawMessage
}

// SendShipped reports whether it queued the mail.
func (s *Service) SendShipped(ctx context.Context, tx *tenancy.Tx, m Shipment) (bool, error) {
	d, _, err := loadOrderDetails(ctx, tx, m.OrderID)
	if err != nil {
		return false, err
	}
	from := s.storeSender(m.StoreName, m.StoreConfig, "")
	return effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "shipping_notification", Recipient: m.Recipient, From: from.from, DedupeKey: m.DedupeKey,
		Message: from.shipped(m.Code, deref(m.TrackingCode), deref(m.Carrier), d)})
}

func (s sender) shipped(code, tracking, carrier string, d orderDetails) Message {
	c := s.theme.colors
	greeting := ""
	if d.shippingAddress.usable() {
		if name := spaces.Split(jsnum.Trim(d.shippingAddress.get("fullName")), 2)[0]; name != "" {
			greeting = ", " + Escape(name)
		}
	}
	box, preview := "", "Order "+code+" has shipped"
	if tracking != "" || carrier != "" {
		label, number := "Tracking number", ""
		if carrier != "" {
			label = Escape(carrier) + " tracking number"
		}
		if tracking != "" {
			number = `<p style="margin:4px 0 0;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:17px;font-weight:700;letter-spacing:.5px;word-break:break-all;color:` +
				c.text + `">` + Escape(tracking) + `</p>`
			preview += " · tracking " + tracking
		}
		box = s.panel(`<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:` + c.muted + `">` + label + "</p>\n" + number)
	}
	order := s.storefrontURL + "/orders/" + encodeURIComponent(code)
	target, action, also := order, "View your order", ""
	if t := trackingURL(carrier, tracking); t != "" {
		target, action = t, "Track your package"
		also = `<p style="font-size:14px"><a href="` + Escape(order) + `">View your order</a></p>`
	}
	return s.shell("Your order is on the way", `<p>Good news`+greeting+`: your order <strong>`+Escape(code)+`</strong> has shipped.</p>
`+box+`
`+s.button(target, action)+`
<p style="font-size:13px;line-height:1.55;color:`+c.muted+`">If tracking shows no update yet, check back later: the first scan can take a little while after the label is created.</p>
`+s.orderParties(d)+"\n"+s.orderItems(d)+`
`+also, preview, "Your order "+code+" is on the way")
}

// Reviewable is a product the customer received. Path is its page in the store's shop.
type Reviewable struct{ Name, Path string }

// ReviewRequest asks for reviews of a delivered order, once per order.
type ReviewRequest struct {
	OrderID, Code, Recipient, StoreName string
	StoreConfig                         json.RawMessage
	Items                               []Reviewable
}

func (s *Service) SendReviewRequest(ctx context.Context, tx *tenancy.Tx, m ReviewRequest) (bool, error) {
	from := s.storeSender(m.StoreName, m.StoreConfig, "")
	c := from.theme.colors
	var rows strings.Builder
	for _, i := range m.Items {
		rows.WriteString(`<tr><td style="padding:14px 12px 14px 0;border-bottom:1px solid ` + c.rule + `;font-size:15px;font-weight:600">` + Escape(i.Name) +
			`</td><td align="right" style="padding:14px 0;border-bottom:1px solid ` + c.rule + `;white-space:nowrap"><a href="` + Escape(from.storefrontURL+i.Path+"?review=1") +
			`" style="font-weight:600;color:` + c.accent + `">Write a review</a></td></tr>`)
	}
	return effects.EnqueueEmail(ctx, tx, effects.Email{Kind: "review_request", Recipient: m.Recipient, From: from.from, DedupeKey: "review_request:" + m.OrderID,
		Message: from.shell("How was your order?", `<p>Your order <strong>`+Escape(m.Code)+`</strong> has been delivered. If you have a minute, tell other shoppers what you thought:</p>
`+table+` style="margin:16px 0">`+rows.String()+`</table>
<p>Thanks for shopping with `+Escape(from.name)+`.</p>`, "Tell us what you think of your order "+m.Code, "How was your order "+m.Code+"?")})
}
