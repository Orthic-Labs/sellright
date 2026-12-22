package effects

import (
	"encoding/json"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// TrialKeyMail is the mail with a trial key that works for days. It is sent at once and never through the outbox, which
// would store the key: only somebody who reads that mailbox may have it.
func (s *Service) TrialKeyMail(storeName string, storeConfig json.RawMessage, app, to, key string, days float64) Email {
	from, n := s.storeSender(storeName, storeConfig, jsnum.Lower(jsnum.Trim(app))), jsval.Number(days)
	code := from.panel(`<p style="margin:0;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:16px;letter-spacing:1px;text-align:center;word-break:break-all;color:` +
		from.theme.colors.text + `">` + escape(key) + `</p>`)
	body := `<p>Here's your ` + n + `-day Pro trial key. Paste it into ` + escape(from.name) + ` to activate. No card, no auto-renewal.</p>
` + code + `
<p>When the ` + n + ` days are up, the app stays free at its base tier.</p>
` + from.button(from.storefrontURL+"/pricing", "See Pro")
	return Email{Kind: "trial_license_key", Recipient: to, From: from.from, Message: from.shell("Your "+n+"-day Pro key", body, "Your "+n+"-day Pro trial key", "")}
}
