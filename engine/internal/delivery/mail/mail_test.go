package mail

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/orderedit"
)

func TestRendersAsTheSource(t *testing.T) {
	path := os.Getenv("ENGINE_MAIL_CORPUS")
	plain := path != ""
	if !plain {
		path = "testdata/mail.jsonl.gz"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var r io.Reader = f
	if !plain {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	s := bufio.NewScanner(r)
	s.Buffer(nil, 4<<20)
	cfg := effects.Config{StorefrontURL: "https://default.example.com", SMTPFrom: "orders@default.example.com"}
	n, bad, kinds := 0, 0, map[string]int{}
	for ; s.Scan(); n++ {
		var c struct {
			Kind, Name, From, Subject, HTML, Text string
			Config, Data                          json.RawMessage
		}
		var d struct {
			Code, Currency, Token, AcceptURL, Role, InviterEmail, URL string
			BeforeTotal, AfterTotal, Balance, AmountDue, Points       int64
			TTLMinutes                                                int
			Changes                                                   []string
			Reason                                                    *string
			Lines                                                     []loyalty.MailLine
			Passkeys                                                  []struct {
				Label     string
				CreatedAt time.Time
			}
			Details struct {
				PlacedAt time.Time
				Email    *string
				Lines    []struct {
					Name, SKU                      string
					Quantity, UnitPrice, LineTotal int64
					Notice                         *string
				}
				Subtotal, DiscountTotal, ShippingTotal, TaxTotal, GrandTotal int64
				CouponCodes                                                  []string
				ShippingMethod, Payment                                      *string
				Ship, Bill                                                   address
			}
		}
		if err := json.Unmarshal(s.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(c.Data, &d); err != nil {
			t.Fatal(err)
		}
		from := New(cfg).For(c.Name, c.Config)
		var m Message
		switch c.Kind {
		case "updated":
			x := d.Details
			o := orderDetails{placedAt: x.PlacedAt, email: deref(x.Email), subtotal: x.Subtotal, discount: x.DiscountTotal, shipping: x.ShippingTotal, tax: x.TaxTotal, total: x.GrandTotal,
				currency: d.Currency, coupons: x.CouponCodes, shippingMethod: deref(x.ShippingMethod), payment: deref(x.Payment), shippingAddress: x.Ship, billingAddress: x.Bill}
			for _, l := range x.Lines {
				o.lines = append(o.lines, mailLine{name: l.Name, sku: l.SKU, quantity: l.Quantity, unitPrice: l.UnitPrice, lineTotal: l.LineTotal, notice: deref(l.Notice)})
			}
			m = from.orderUpdated(orderedit.UpdatedMail{Code: d.Code, Currency: d.Currency, BeforeTotal: d.BeforeTotal, AfterTotal: d.AfterTotal, Changes: d.Changes, Balance: d.Balance, PayToken: d.Token, Reason: d.Reason}, o)
		case "due":
			m = from.balanceDue(orderedit.BalanceDueMail{Code: d.Code, Currency: d.Currency, AmountDue: d.AmountDue, PayToken: d.Token})
		case "points":
			m = from.points(loyalty.PointsMail{Points: d.Points, Balance: d.Balance, Lines: d.Lines})
		case "invite":
			m = from.StaffInvite(d.AcceptURL, d.Role, d.InviterEmail)
		case "reset":
			var keys []Passkey
			for _, k := range d.Passkeys {
				keys = append(keys, Passkey{k.Label, k.CreatedAt})
			}
			m = from.AdminReset(d.URL, d.TTLMinutes, keys)
		default:
			t.Fatalf("unknown kind %q", c.Kind)
		}
		kinds[c.Kind]++
		for _, p := range [][3]string{{"from", from.Address(), c.From}, {"subject", m.Subject, c.Subject}, {"html", m.HTML, c.HTML}, {"text", m.Text, c.Text}} {
			if p[1] == p[2] {
				continue
			}
			if bad++; bad < 6 {
				i := 0
				for i < min(len(p[1]), len(p[2])) && p[1][i] == p[2][i] {
					i++
				}
				t.Errorf("line %d, %s: %s differs at %d\n go %q\n ts %q", n, c.Kind, p[0], i, p[1][max(0, i-60):min(len(p[1]), i+80)], p[2][max(0, i-60):min(len(p[2]), i+80)])
			}
		}
	}
	t.Logf("%d messages, %d mismatches: %v", n, bad, kinds)
	if len(kinds) != 5 || bad > 0 {
		t.Fail()
	}
}
