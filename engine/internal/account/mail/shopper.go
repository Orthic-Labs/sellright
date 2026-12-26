package mail

import (
	"strconv"
	"strings"
)

func (s Sender) ContactConfirm(name, subject, url string) Message {
	return s.shell("Confirm your submission", `<p>Hi `+escape(name)+`, you submitted a message to `+escape(s.Name)+` about <strong>`+escape(subject)+`</strong>.</p>
     <p>Please confirm your email address to deliver it to our team:</p>
     `+s.button(url, "Confirm my submission")+`
     `+s.linkFallback(url)+`
     <p>The link expires in 24 hours. If you didn't submit this form, ignore this email — nothing will be delivered.</p>`, "", "")
}

func (s Sender) ContactTeam(name, email, subject, message string) Message {
	return s.shell("Contact Form: "+subject, s.detailRows([2]string{"From", escape(name)}, [2]string{"Email", `<a href="mailto:` + escape(email) + `">` + escape(email) + `</a>`},
		[2]string{"Subject", escape(subject)})+`
     `+s.panel(`<p style="margin:0;white-space:pre-wrap">`+escape(message)+`</p>`)+`
     `+s.note("Reply to this email to answer the customer directly."), "", "")
}

func (s Sender) ContactAck(name, subject string) Message {
	return s.shell("We received your message", `<p>Hi `+escape(name)+`, thanks for contacting `+escape(s.Name)+` — we've received your message about <strong>`+escape(subject)+
		`</strong> and will get back to you soon.</p>`, "", "")
}

// ReturnedLine is one article of a return request.
type ReturnedLine struct {
	Name, SKU string
	Quantity  int64
}

func (s Sender) returnedLines(lines []ReturnedLine) string {
	var out strings.Builder
	for _, l := range lines {
		out.WriteString(`<li>` + strconv.FormatInt(l.Quantity, 10) + ` × ` + escape(l.Name) + ` (` + escape(l.SKU) + `)</li>`)
	}
	return `<ul>` + out.String() + `</ul>`
}

// ReturnTeam tells the store that a customer asks to return something. Nothing moves until staff approve it.
func (s Sender) ReturnTeam(order, email, reason string, lines []ReturnedLine, adminURL string) Message {
	return s.shell("Return requested for order "+order, s.detailRows([2]string{"Order", escape(order)},
		[2]string{"Customer", `<a href="mailto:` + escape(email) + `">` + escape(email) + `</a>`})+`
     `+s.returnedLines(lines)+`
     `+s.panel(`<p style="margin:0;white-space:pre-wrap">`+escape(reason)+`</p>`)+`
     `+s.button(adminURL, "Review the return")+`
     `+s.note("Reply to this email to answer the customer directly."), "", "")
}

func (s Sender) ReturnAck(order, reason string, lines []ReturnedLine, orderURL string) Message {
	return s.shell("We received your return request", `<p>You asked to return this from order <strong>`+escape(order)+`</strong>:</p>
     `+s.returnedLines(lines)+`
     <p>Your reason: `+escape(reason)+`</p>
     <p>We are reviewing your request. Its status is on your order page.</p>
     `+s.button(orderURL, "View your order"), "", "")
}

func (s Sender) BackInStock(product, variant, productURL, cancelURL string) Message {
	return s.shell("Back in stock: "+product, `<p>Good news — <strong>`+escape(product)+`</strong> (`+escape(variant)+`) is back in stock at `+escape(s.Name)+`.</p>
     `+s.button(productURL, "View product")+`
     <p style="color:`+s.theme.colors.footer+`;font-size:12px">You asked to be notified once when this came back. This is that one email — or <a href="`+escape(cancelURL)+`">cancel the request</a> if it already landed twice.</p>`, "", "")
}

func (s Sender) SubscriberConfirm(confirmURL, unsubscribeURL, topic string) Message {
	label := "the newsletter"
	if topic != "" {
		label = "the " + topic + " waitlist"
	}
	return s.shell("Confirm your subscription", `<p>Thanks for signing up for <strong>`+escape(label)+`</strong> from `+escape(s.Name)+`. Please confirm your email to finish subscribing:</p>
`+s.button(confirmURL, "Confirm subscription")+`
`+s.linkFallback(confirmURL)+`
`+s.note(`If you didn't sign up, you can safely ignore this email — no subscription will be created. Or <a href="`+escape(unsubscribeURL)+`">unsubscribe</a>.`), "One click to confirm your subscription", "")
}

func (s Sender) WaitlistConfirm(confirmURL, unsubscribeURL, product string) Message {
	return s.shell("Confirm your spot on the "+product+" waitlist", `<p>Thanks for joining the <strong>`+escape(product)+`</strong> waitlist at `+escape(s.Name)+`. We'll email you the moment it's ready.</p>
`+s.button(confirmURL, "Confirm my spot")+`
`+s.linkFallback(confirmURL)+`
`+s.note(`Changed your mind? <a href="`+escape(unsubscribeURL)+`">Unsubscribe</a>.`), "Confirm your "+product+" waitlist spot", "")
}
