package legal

import (
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type ReceiptDocument struct {
	Role      string `json:"role"`
	ID        string `json:"id"`
	Version   string `json:"version"`
	SHA256    string `json:"sha256"`
	URL       string `json:"url"`
	Treatment string `json:"treatment"`
}

// Receipt is stored as order.metadata.legal_acceptance and never changed.
type Receipt struct {
	Schema             int               `json:"schema"`
	Suite              string            `json:"suite"`
	AppKey             string            `json:"app_key"`
	AcceptanceVersion  string            `json:"acceptance_version"`
	EligibilityBasis   string            `json:"eligibility_basis"` // individual | enterprise
	AuthorityConfirmed bool              `json:"authority_confirmed"`
	AgreementStatement string            `json:"agreement_statement"`
	AcceptedAt         string            `json:"accepted_at"`
	AcceptedVia        string            `json:"accepted_via"`
	Documents          []ReceiptDocument `json:"documents"`
}

var agrees = regexp.MustCompile(`\b[Aa][Gg][Rr][Ee][Ee]\b`)

func refuse(format string, args ...any) error {
	return fmt.Errorf("legal acceptance: "+format, args...)
}

func claimText(v any, field string, limit int) (string, error) {
	s, ok := v.(string)
	if ok && jsnum.Len(s) <= limit {
		if t := jsnum.Trim(s); t != "" {
			return t, nil
		}
	}
	return "", refuse("%s is required", field)
}

// ReceiptForOrder turns a shopper's acceptance claim into the receipt stored with the order. It is the only acceptance
// boundary checkout trusts: every field is compared with the configured manifest, and the receipt is built from the
// configured values, not from the claim. claim is the request field as decoded from JSON.
func ReceiptForOrder(m *Manifest, claim any, acceptedAt time.Time) (*Receipt, error) {
	if !appKeyShape.MatchString(m.AppKey) {
		return nil, refuse("licensed product app key is invalid")
	}
	c, isObject := claim.(map[string]any)
	if _, isList := claim.([]any); !isObject && !isList {
		return nil, refuse("an affirmative receipt is required for software licenses")
	}
	version, err := claimText(c["acceptanceVersion"], "acceptanceVersion", 128)
	if err != nil {
		return nil, err
	}
	if version != m.AcceptanceVersion {
		return nil, refuse(`acceptanceVersion does not match the current legal acceptance version for "%s"`, m.AppKey)
	}
	basis, _ := c["eligibilityBasis"].(string)
	if basis != "individual" && basis != "enterprise" {
		return nil, refuse("eligibility basis is invalid")
	}
	if c["authorityConfirmed"] != true {
		return nil, refuse("authority confirmation is required")
	}
	statement, err := claimText(c["agreementStatement"], "agreementStatement", 1000)
	if err != nil {
		return nil, err
	}
	if !agrees.MatchString(statement) {
		return nil, refuse("agreement statement must record affirmative agreement")
	}
	claimed, ok := c["documents"].([]any)
	if !ok {
		return nil, refuse("documents must be an array")
	}
	configured := map[string]Document{}
	for _, d := range m.Documents {
		configured[d.Role] = d
	}
	seen, documents := map[string]bool{}, []ReceiptDocument{}
	for _, raw := range claimed {
		d, err := receiptDocument(raw, configured, seen, m.AppKey)
		if err != nil {
			return nil, err
		}
		documents = append(documents, d)
	}
	for _, role := range checkoutRoles {
		if !seen[role] {
			return nil, refuse("required %s document is missing", role)
		}
	}
	if acceptedAt.IsZero() {
		return nil, refuse("server acceptance timestamp is invalid")
	}
	return &Receipt{Schema: 2, Suite: m.Suite, AppKey: m.AppKey, AcceptanceVersion: version, EligibilityBasis: basis, AuthorityConfirmed: true,
		AgreementStatement: statement, AcceptedAt: acceptedAt.UTC().Format("2006-01-02T15:04:05.000Z"), AcceptedVia: "checkout", Documents: documents}, nil
}

func receiptDocument(raw any, configured map[string]Document, seen map[string]bool, appKey string) (out ReceiptDocument, err error) {
	d, isObject := raw.(map[string]any)
	if _, isList := raw.([]any); !isObject && !isList {
		return out, refuse("document descriptor is invalid")
	}
	role, err := claimText(d["role"], "document role", 256)
	if err != nil {
		return out, err
	}
	if !slices.Contains(checkoutRoles, role) {
		return out, refuse("document role %s is unsupported", role)
	}
	if seen[role] {
		return out, refuse("document role %s is duplicated", role)
	}
	seen[role] = true
	want, ok := configured[role]
	if !ok {
		return out, refuse(`no configured %s document exists for app "%s"`, role, appKey)
	}
	if want.Treatment != "agree" && want.Treatment != "acknowledge" {
		return out, refuse("%s configured treatment is not valid for checkout", role)
	}
	var got [4]string
	for i, f := range []struct {
		name  string
		limit int
	}{{"id", 256}, {"version", 128}, {"sha256", 64}, {"url", 2048}} {
		if got[i], err = claimText(d[f.name], role+"."+f.name, f.limit); err != nil {
			return out, err
		}
	}
	digest := jsnum.Lower(want.SHA256)
	for _, c := range []struct{ name, got, want string }{{"id", got[0], want.ID}, {"version", got[1], want.Version}, {"sha256", jsnum.Lower(got[2]), digest}, {"URL", got[3], want.PublicURL}} {
		if c.got != c.want {
			return out, refuse("%s document %s does not match the configured legal document", role, c.name)
		}
	}
	return ReceiptDocument{role, want.ID, want.Version, digest, want.PublicURL, want.Treatment}, nil
}
