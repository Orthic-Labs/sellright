package nmi

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Query identifies the transaction to look up. ProviderRef "" means the original response was lost.
type Query struct {
	Account        *gateway.Account
	OrderReference string
	ProviderRef    string
	Amount         int64
	Currency       string
	Refund         bool
}

func unresolved(ref, reason string) gateway.PaymentResult {
	r := gateway.PaymentResult{State: gateway.Pending, ErrorMessage: gateway.Ptr("NMI transaction requires reconciliation"),
		Metadata: meta(unresolvedMeta{true, reason})}
	if ref != "" {
		r.ProviderRef = &ref
	}
	return r
}

// QueryPayment asks NMI what happened to a transaction. It is read-only, and no answer of any kind proves that a sale
// did not happen unless NMI reports this transaction itself as failed. status is the label for the attempt's provider
// observation, or "" when the response did not identify this attempt's transaction.
func (c *Client) QueryPayment(ctx context.Context, q Query) (result gateway.PaymentResult, status string) {
	unavailable := unresolved(q.ProviderRef, "query_unavailable")
	if q.Account == nil || q.Account.Method != gateway.NMI || q.Account.SecurityKey == "" || q.OrderReference == "" {
		return unavailable, ""
	}
	fields := []gateway.Field{{Name: "security_key", Value: q.Account.SecurityKey.Reveal()},
		{Name: "order_id", Value: q.OrderReference}, {Name: "result_limit", Value: "2"}}
	if q.ProviderRef != "" {
		fields = append(fields, gateway.Field{Name: "transaction_id", Value: q.ProviderRef})
	}
	body, err := c.post(ctx, q.Account, "/api/query.php", fields)
	if err != nil {
		return unavailable, ""
	}
	result = VerifyQuery(body, q)
	if _, ok := Condition(body, q); ok {
		status = observedLabel(result)
	}
	return result, status
}

func observedLabel(r gateway.PaymentResult) string {
	switch r.State {
	case gateway.Settled:
		return "settled"
	case gateway.Failed:
		return "failed"
	default:
		var m unresolvedMeta
		if json.Unmarshal(r.Metadata, &m) != nil || m.Reason == "" {
			m.Reason = "pending"
		}
		return "unresolved:" + m.Reason
	}
}

var (
	errXML      = errors.New("invalid NMI XML")
	errField    = errors.New("duplicate NMI field")
	errAmount   = errors.New("invalid NMI amount")
	amountShape = regexp.MustCompile(`^[0-9]+\.[0-9]{2}$`)
)

// VerifyQuery classifies a query response. Settled needs exactly one transaction, with this attempt's identity and
// currency, exactly one successful charge of exactly this amount, and no reversal.
func VerifyQuery(body string, q Query) gateway.PaymentResult {
	r, err := verifyQuery(body, q)
	if err != nil {
		return unresolved(q.ProviderRef, "invalid_query_response")
	}
	return r
}

func verifyQuery(body string, q Query) (gateway.PaymentResult, error) {
	none := gateway.PaymentResult{}
	root, err := parseXML(body)
	if err != nil {
		return none, err
	}
	txs := root.named("transaction")
	if len(txs) != 1 {
		return unresolved(q.ProviderRef, "missing_or_duplicate_transaction"), nil
	}
	tx := &reader{node: txs[0]}
	ref, ok := tx.identity(q)
	if tx.err != nil {
		return none, tx.err
	}
	if !ok {
		return unresolved(q.ProviderRef, "identity_mismatch"), nil
	}
	type action struct {
		kind   string
		amount int64
	}
	var done []action // successful actions only
	for _, n := range tx.node.named("action") {
		a := &reader{node: n}
		kind, success := a.value("action_type"), a.value("success") == "1"
		minor, err := cents(a.value("amount"))
		if err = errors.Join(a.err, err); err != nil {
			return none, err
		}
		if success {
			done = append(done, action{kind, minor})
		}
	}
	pick := func(kinds ...string) (out []action) {
		for _, a := range done {
			if slices.Contains(kinds, a.kind) {
				out = append(out, a)
			}
		}
		return out
	}
	charged, refunds := pick("sale", "capture"), pick("refund", "return", "credit")
	type settledMeta struct {
		Gateway   json.RawMessage `json:"gateway"`
		Condition string          `json:"condition,omitempty"`
		TestMode  *testMode       `json:"testMode,omitempty"`
	}
	result := func(s gateway.State, m settledMeta) gateway.PaymentResult {
		m.Gateway = q.Account.Identity()
		return gateway.PaymentResult{State: s, ProviderRef: &ref, Metadata: meta(m)}
	}
	if q.Refund {
		if len(refunds) != 1 || refunds[0].amount != q.Amount || len(charged) != 0 || !captured(tx.value("condition")) {
			if tx.err != nil {
				return none, tx.err
			}
			return unresolved(ref, "refund_not_confirmed"), nil
		}
		return result(gateway.Settled, settledMeta{}), tx.err
	}
	if len(refunds) != 0 || len(pick("void")) != 0 {
		return unresolved(ref, "reversal_requires_ledger_reconciliation"), nil
	}
	condition := tx.value("condition")
	if tx.err != nil {
		return none, tx.err
	}
	if len(charged) == 0 && (condition == "failed" || condition == "abandoned" || condition == "canceled") {
		return result(gateway.Failed, settledMeta{Condition: condition}), nil
	}
	if len(charged) != 1 || charged[0].amount != q.Amount {
		return unresolved(ref, "amount_or_action_mismatch"), nil
	}
	if q.Account.Mode == gateway.Live {
		avs := tx.value("avs_response")
		rejected := avs == "N" || avs == "C" || tx.value("csc_response") == "N"
		if tx.err != nil {
			return none, tx.err
		}
		if rejected {
			return unresolved(ref, "card_verification_reversal_required"), nil
		}
	}
	if !captured(condition) {
		return unresolved(ref, "transaction_not_captured"), nil
	}
	m := settledMeta{Condition: condition}
	// An approved charge on a documented test card ran in NMI test mode: nothing was processed.
	if isTestCard(tx.value("cc_bin"), tx.value("cc_number")) {
		m.TestMode = &testMode{true, "query:documented-test-card"}
	}
	return result(gateway.Settled, m), tx.err
}

func captured(condition string) bool {
	return condition == "complete" || condition == "pendingsettlement"
}

func cents(raw string) (int64, error) {
	if !amountShape.MatchString(raw) {
		return 0, errAmount
	}
	n, err := strconv.ParseInt(strings.Replace(raw, ".", "", 1), 10, 64)
	if err != nil || n > jsnum.MaxSafeInteger {
		return 0, errAmount
	}
	return n, nil
}

// Condition returns NMI's own condition of this attempt's transaction, "unknown" when it is blank. ok is false when the
// response does not identify exactly that transaction.
func Condition(body string, q Query) (condition string, ok bool) {
	root, err := parseXML(body)
	if err != nil {
		return "", false
	}
	txs := root.named("transaction")
	if len(txs) != 1 {
		return "", false
	}
	tx := &reader{node: txs[0]}
	if _, ok := tx.identity(q); !ok || tx.err != nil {
		return "", false
	}
	condition = tx.value("condition")
	if condition == "" {
		condition = "unknown"
	}
	return condition, tx.err == nil
}

type testMode struct {
	Detected bool   `json:"detected"`
	Source   string `json:"source"`
}

// isTestCard matches the cards in NMI's testing documentation. It needs both the first 6 to 8 digits and the last 4,
// so an ordinary card is never taken for a test card by one of them alone.
func isTestCard(bin, number string) bool {
	number = strings.Join(strings.Fields(number), "")
	digits := func(s string) int {
		n := 0
		for n < len(s) && '0' <= s[n] && s[n] <= '9' {
			n++
		}
		return n
	}
	if len(number) < 4 || digits(number[len(number)-4:]) != 4 {
		return false
	}
	last4 := number[len(number)-4:]
	if n := digits(bin); n != len(bin) || n < 6 || n > 8 {
		if bin = number[:min(digits(number), 8)]; len(bin) < 6 {
			return false
		}
	}
	for _, pan := range []string{"4111111111111111", "5431111111111111", "6011000991300009", "341111111111111",
		"30205252489926", "3541963594572595", "6799990100000000019"} {
		if len(pan) >= len(bin)+4 && strings.HasPrefix(pan, bin) && strings.HasSuffix(pan, last4) {
			return true
		}
	}
	return false
}

type element struct {
	name     string
	children []*element
	text     strings.Builder // all descendant text, in document order
}

func (e *element) named(name string) (out []*element) {
	for _, c := range e.children {
		if c.name == name {
			out = append(out, c)
		}
	}
	return out
}

// reader reads child fields and keeps the first error. A field that appears twice makes the response unusable, but only
// if the classification reads it.
type reader struct {
	node *element
	err  error
}

func (r *reader) value(name string) string {
	n := r.node.named(name)
	if len(n) == 0 || r.err != nil {
		return ""
	}
	if len(n) > 1 {
		r.err = errField
		return ""
	}
	return jsnum.Trim(n[0].text.String())
}

func (r *reader) identity(q Query) (ref string, ok bool) {
	ref = r.value("transaction_id")
	return ref, ref != "" && r.value("order_id") == q.OrderReference &&
		(q.ProviderRef == "" || ref == q.ProviderRef) && r.value("currency") == q.Currency
}

var (
	forbidden = regexp.MustCompile(`(?i)<!DOCTYPE|<!ENTITY`)
	xmlDecl   = regexp.MustCompile(`^<\?xml[ \t\n]+version[ \t\n]*=[ \t\n]*(?:"1\.[0-9]+"|'1\.[0-9]+')` +
		`(?:[ \t\n]+encoding[ \t\n]*=[ \t\n]*(?:"[A-Za-z][A-Za-z0-9._-]*"|'[A-Za-z][A-Za-z0-9._-]*'))?` +
		`(?:[ \t\n]+standalone[ \t\n]*=[ \t\n]*(?:"(?:yes|no)"|'(?:yes|no)'))?[ \t\n]*\?>`)
	xmlLines = strings.NewReplacer("\r\n", "\n", "\r\u0085", "\n", "\r", "\n", "\u0085", "\n", " ", "\n")
	// encoding/xml accepts looser tags than the source's parser (attributes with no space between them), so each tag
	// is also held to this shape.
	xmlTag = regexp.MustCompile(`^<` + qname + `(?:[ \t\n]+` + qname + `[ \t\n]*=[ \t\n]*(?:"[^<"]*"|'[^<']*'))*[ \t\n]*/?>$`)
	xmlEnd = regexp.MustCompile(`^</` + qname + `[ \t\n]*>$`)
)

const qname = `[A-Za-z_][A-Za-z0-9_.\-]*(?::[A-Za-z_][A-Za-z0-9_.\-]*)?`

// parseXML reads an nm_response document. It refuses document types and entities outright, and anything else that is
// not well formed: a half-readable response must not classify a payment.
func parseXML(body string) (*element, error) {
	if len(body) > gateway.MaxResponseBytes || strings.Contains(body, "�") || forbidden.MatchString(body) {
		return nil, errXML
	}
	body = xmlLines.Replace(body)
	if strings.HasPrefix(body, "<?xml") && len(body) > 5 && strings.IndexByte(" \t\n?", body[5]) >= 0 {
		decl := xmlDecl.FindString(body)
		if decl == "" {
			return nil, errXML
		}
		body = body[len(decl):]
	}
	body, ok := tolerate(body)
	if !ok {
		return nil, errXML
	}
	d := xml.NewDecoder(strings.NewReader(body))
	var root *element
	var open []*element
	prefixes := [][]string{{"xml"}}
	for {
		start := d.InputOffset()
		t, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errXML
		}
		raw := body[start:d.InputOffset()]
		switch t := t.(type) {
		case xml.StartElement:
			if !xmlTag.MatchString(raw) || (len(open) == 0 && root != nil) {
				return nil, errXML
			}
			scope := prefixes[len(prefixes)-1]
			seen := map[xml.Name]bool{}
			for _, a := range t.Attr {
				if seen[a.Name] {
					return nil, errXML
				}
				seen[a.Name] = true
				if a.Name.Space == "xmlns" {
					scope = append(slices.Clone(scope), a.Name.Local)
				}
			}
			for _, a := range append(t.Attr, xml.Attr{Name: t.Name}) {
				if p := a.Name.Space; p != "" && p != "xmlns" && !slices.Contains(scope, p) {
					return nil, errXML
				}
			}
			e := &element{name: qualified(t.Name)}
			if len(open) == 0 {
				root = e
			} else {
				open[len(open)-1].children = append(open[len(open)-1].children, e)
			}
			open, prefixes = append(open, e), append(prefixes, scope)
		case xml.EndElement:
			// The end of a self-closing element has no text of its own.
			if len(open) == 0 || open[len(open)-1].name != qualified(t.Name) || (raw != "" && !xmlEnd.MatchString(raw)) {
				return nil, errXML
			}
			open, prefixes = open[:len(open)-1], prefixes[:len(prefixes)-1]
		case xml.CharData:
			if len(open) == 0 && (strings.Trim(string(t), " \t\n") != "" || strings.HasPrefix(raw, "<")) {
				return nil, errXML
			}
			for _, e := range open {
				e.text.WriteString(restoreControls(string(t)))
			}
		case xml.ProcInst:
			if strings.EqualFold(t.Target, "xml") {
				return nil, errXML
			}
		case xml.Comment:
		default:
			return nil, errXML
		}
	}
	if root == nil || len(open) != 0 || root.name != "nm_response" {
		return nil, errXML
	}
	return root, nil
}

func qualified(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

// tolerate rewrites the sloppiness the source's parser accepts and encoding/xml does not, so that one odd character in
// a customer's name does not leave a paid order pending: "&" that cannot start a reference ("Smith & Sons") and "]]>"
// in text are escaped, and control characters travel as private-use ones until the text is read.
func tolerate(s string) (string, bool) {
	if strings.ContainsFunc(s, func(r rune) bool { return controlBase <= r && r < controlBase+0x20 || r == 0 }) {
		return "", false
	}
	s = strings.Map(func(r rune) rune {
		if r < ' ' && r != '\t' && r != '\n' {
			return controlBase + r
		}
		return r
	}, s)
	var b strings.Builder
	for s != "" {
		text, cdata := s, ""
		if i := strings.Index(s, "<![CDATA["); i >= 0 {
			text, cdata = s[:i], s[i:]
			if j := strings.Index(cdata, "]]>"); j >= 0 {
				cdata = cdata[:j+3]
			}
		}
		s = s[len(text)+len(cdata):]
		for i := range len(text) {
			switch {
			case text[i] == '&' && !startsReference(text[i+1:]):
				b.WriteString("&amp;")
			case text[i] == '>' && strings.HasSuffix(text[:i], "]]"):
				b.WriteString("&gt;")
			default:
				b.WriteByte(text[i])
			}
		}
		b.WriteString(cdata)
	}
	return b.String(), true
}

const controlBase = 0xE000

func restoreControls(s string) string {
	return strings.Map(func(r rune) rune {
		if controlBase <= r && r < controlBase+0x20 {
			return r - controlBase
		}
		return r
	}, s)
}

func startsReference(s string) bool {
	s = strings.TrimPrefix(s, "#")
	return s != "" && (s[0] == '_' || '0' <= s[0] && s[0] <= '9' || 'a' <= s[0] && s[0] <= 'z' || 'A' <= s[0] && s[0] <= 'Z')
}
