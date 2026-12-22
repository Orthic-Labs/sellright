package mail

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
