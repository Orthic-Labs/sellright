package trialmail

import (
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Mail is a message ready to send. From "" leaves the sender to the mailer.
type Mail struct {
	To, From string
	Message
}

// Render writes the mail for a key that works for days. Unlike the store's other mails it uses the deployment's sender,
// links and colours, not the store's own: the other engine does not give this mail the store's settings.
func Render(cfg Config, storeName, app, to, key string, days float64) Mail {
	app = jsnum.Lower(jsnum.Trim(app))
	link := first(appValue(cfg.StorefrontBy, app), cfg.StorefrontURL)
	s := sender{name: first(appValue(cfg.NameByApp, app), storeName), storefrontURL: trimSlashes(link), theme: defaultTheme()}
	if !webURL(s.storefrontURL) {
		s.storefrontURL = cfg.StorefrontURL
	}
	n := jsval.Number(days)
	code := s.panel(`<p style="margin:0;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:16px;letter-spacing:1px;text-align:center;word-break:break-all;color:` +
		s.theme.colors.text + `">` + escape(key) + `</p>`)
	body := `<p>Here's your ` + n + `-day Pro trial key. Paste it into ` + escape(s.name) + ` to activate. No card, no auto-renewal.</p>
` + code + `
<p>When the ` + n + ` days are up, the app stays free at its base tier.</p>
` + s.button(s.storefrontURL+"/pricing", "See Pro")
	return Mail{to, first(appValue(cfg.FromByApp, app), cfg.SMTPFrom), s.shell("Your "+n+"-day Pro key", body, "Your "+n+"-day Pro trial key", "")}
}

func trimSlashes(s string) string {
	s = jsnum.Trim(s)
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
