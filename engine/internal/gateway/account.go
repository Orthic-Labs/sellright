package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Environment is the NMI host family. Existing merchant accounts run test transactions on the production host.
type Environment string

const (
	Sandbox    Environment = "sandbox"
	Production Environment = "production"
)

// Account is a gateway credential profile. Secrets come from server configuration or store_secret; only the identity
// fields may enter the ledger. Profiles are immutable account+mode identities: rotate secrets, never repurpose an ID.
type Account struct {
	AccountID, StoreID string
	Method             Method // nmi or sezzle
	Mode               Mode
	NMIEnvironment     Environment // "" = the mode's default

	SecurityKey, TokenizationKey, PublicKey, PrivateKey Credential
}

// DBAccountID marks an account assembled from store_secret. It is stored on payment attempts so reconciliation takes
// the same resolution path again.
const DBAccountID = "db"

// NotConfiguredError says that an account or its keys do not exist. Any other error from resolving credentials (the
// database, decryption, malformed configuration) is an outage: a webhook must answer it with a retryable status, never
// as an unknown account or a bad signature.
type NotConfiguredError struct{ Message string }

func (e *NotConfiguredError) Error() string { return e.Message }

// NotConfigured reports whether err is a missing account or key, and not an outage.
func NotConfigured(err error) bool {
	var e *NotConfiguredError
	return errors.As(err, &e)
}

var (
	errAccounts     = errors.New("Invalid gateway account configuration")
	errDuplicate    = errors.New("Duplicate gateway account identity")
	ErrNoAccount    = &NotConfiguredError{"Gateway account is not configured for this store and mode"}
	ErrNoSelection  = errors.New("Gateway account selection is missing")
	ErrNoNMIKey     = &NotConfiguredError{"NMI security key is not configured"}
	ErrNoSezzleKeys = &NotConfiguredError{"Sezzle keys are not configured"}
	errNoMode       = errors.New("mode is required to resolve a DB-backed gateway account")
	ErrEnvironment  = errors.New("Original NMI environment does not match the configured account")
	errOrigMode     = errors.New("Invalid original NMI mode")
	errOrigEnv      = errors.New("Invalid original NMI environment")
	errMethod       = errors.New("gateway accounts exist only for nmi and sezzle")
)

func (a Account) Environment() Environment {
	if a.NMIEnvironment != "" {
		return a.NMIEnvironment
	}
	if a.Mode == Test {
		return Sandbox
	}
	return Production
}

// Identity is the non-secret JSON recorded with a payment, keys in the source's order.
func (a Account) Identity() json.RawMessage {
	id := struct {
		AccountID      string      `json:"accountId"`
		StoreID        string      `json:"storeId"`
		Method         Method      `json:"method"`
		Mode           Mode        `json:"mode"`
		NMIEnvironment Environment `json:"nmiEnvironment,omitempty"`
	}{a.AccountID, a.StoreID, a.Method, a.Mode, ""}
	if a.Method == NMI {
		id.NMIEnvironment = a.Environment()
	}
	b, _ := jsonx.Marshal(id) // strings only
	return b
}

// RecordedEnvironment reads the NMI environment a past payment ran in. A payment recorded before the field existed ran
// in its mode's default.
func RecordedEnvironment(identity json.RawMessage, mode Mode) (Environment, error) {
	if !mode.Valid() {
		return "", errOrigMode
	}
	raw := path(identity, "nmiEnvironment")
	if len(raw) == 0 || string(raw) == "null" {
		return Account{Mode: mode}.Environment(), nil
	}
	s, _ := str(raw)
	if e := Environment(s); e == Sandbox || e == Production {
		return e, nil
	}
	return "", errOrigEnv
}

// AssertEnvironment refuses to run a later operation on a past payment after an operator edited the profile: the
// transaction would be looked up, or refunded, on the wrong NMI host.
func AssertEnvironment(a Account, identity json.RawMessage) error {
	if a.Method != NMI {
		return nil
	}
	e, err := RecordedEnvironment(identity, a.Mode)
	if err != nil {
		return err
	}
	if e != a.Environment() {
		return ErrEnvironment
	}
	return nil
}

// zod 4 .uuid(): versions 1-8 with the RFC variant, plus the nil and max UUIDs.
var configUUID = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)

// ParseAccounts validates GATEWAY_ACCOUNTS_JSON. One bad profile rejects the whole value, and the error never quotes
// it: it holds secrets.
func ParseAccounts(source string) ([]Account, error) {
	var rows []json.RawMessage
	if json.Unmarshal([]byte(source), &rows) != nil || rows == nil {
		return nil, errAccounts
	}
	out := make([]Account, 0, len(rows))
	seen := map[[4]string]bool{}
	for _, raw := range rows {
		a, ok := parseAccount(raw)
		if !ok {
			return nil, errAccounts
		}
		out = append(out, a)
	}
	for _, a := range out {
		id := [4]string{a.StoreID, string(a.Method), a.AccountID, string(a.Mode)}
		if seen[id] {
			return nil, errDuplicate
		}
		seen[id] = true
	}
	return out, nil
}

func parseAccount(raw json.RawMessage) (Account, bool) {
	o := object(raw)
	if o == nil {
		return Account{}, false
	}
	var a Account
	ok := true
	field := func(name string, required bool, set func(string) bool) {
		v, present := o[name]
		delete(o, name)
		if !present {
			ok = ok && !required
			return
		}
		s, isStr := str(v)
		ok = ok && isStr && set(s)
	}
	secret := func(dst *Credential) func(string) bool {
		return func(s string) bool { *dst = Credential(s); return s != "" }
	}
	field("accountId", true, func(s string) bool {
		a.AccountID = jsnum.Trim(s)
		n := jsnum.Len(a.AccountID)
		return n >= 1 && n <= 128
	})
	field("storeId", true, func(s string) bool { a.StoreID = s; return configUUID.MatchString(s) })
	field("method", true, func(s string) bool { a.Method = Method(s); return a.Method == NMI || a.Method == Sezzle })
	field("mode", true, func(s string) bool { a.Mode = Mode(s); return a.Mode.Valid() })
	field("nmiEnvironment", false, func(s string) bool {
		a.NMIEnvironment = Environment(s)
		return a.NMIEnvironment == Sandbox || a.NMIEnvironment == Production
	})
	field("securityKey", false, secret(&a.SecurityKey))
	field("tokenizationKey", false, secret(&a.TokenizationKey))
	field("publicKey", false, secret(&a.PublicKey))
	field("privateKey", false, secret(&a.PrivateKey))
	if len(o) != 0 { // an unknown key is a typo that would otherwise be ignored silently
		return Account{}, false
	}
	if a.NMIEnvironment != "" && (a.Method != NMI || (a.Mode != Test && a.NMIEnvironment != Production)) {
		return Account{}, false
	}
	return a, ok
}

// StoreDB is the part of tenancy.DB that resolution needs.
type StoreDB interface {
	WithStore(ctx context.Context, storeID string, fn func(context.Context, *tenancy.Tx) error) error
	WithoutStore(ctx context.Context, fn func(context.Context, *tenancy.Tx) error) error
}

// Accounts resolves gateway credentials: profiles from server configuration first, then the store's encrypted rows.
type Accounts struct {
	db     StoreDB
	key    secrets.Key
	source string
}

// NewAccounts takes the raw GATEWAY_ACCOUNTS_JSON value ("" means none). It is validated on use, like the source, so
// one broken profile stops gateway payments and not the whole engine.
func NewAccounts(db StoreDB, key secrets.Key, accountsJSON string) *Accounts {
	if accountsJSON == "" {
		accountsJSON = "[]"
	}
	return &Accounts{db: db, key: key, source: accountsJSON}
}

// Configured returns the one server-configured profile. mode "" matches both modes, and two matches are an error:
// the engine never guesses between a test and a live account.
func (r *Accounts) Configured(storeID string, method Method, accountID string, mode Mode) (Account, error) {
	all, err := ParseAccounts(r.source)
	if err != nil {
		return Account{}, err
	}
	matches := slices.DeleteFunc(all, func(a Account) bool {
		return a.AccountID != accountID || a.StoreID != storeID || a.Method != method || (mode != "" && a.Mode != mode)
	})
	if len(matches) != 1 {
		return Account{}, ErrNoAccount
	}
	a := matches[0]
	if method == NMI && a.SecurityKey == "" {
		return Account{}, ErrNoNMIKey
	}
	if method == Sezzle && (a.PublicKey == "" || a.PrivateKey == "") {
		return Account{}, ErrNoSezzleKeys
	}
	return a, nil
}

// Named resolves the account recorded on a payment attempt.
func (r *Accounts) Named(ctx context.Context, storeID string, method Method, accountID string, mode Mode) (Account, error) {
	if accountID != DBAccountID {
		return r.Configured(storeID, method, accountID, mode)
	}
	if mode == "" {
		return Account{}, errNoMode
	}
	return r.fromDB(ctx, storeID, method, mode)
}

// ForStore resolves the account a store charges through now: the profile its config selects, else its encrypted rows
// in the configured mode.
func (r *Accounts) ForStore(ctx context.Context, storeID string, method Method, config json.RawMessage) (Account, error) {
	if id, _ := str(path(config, "paymentAccounts", string(method))); id != "" {
		return r.Configured(storeID, method, id, "")
	}
	return r.fromDB(ctx, storeID, method, ModeFromConfig(config, method))
}

// Selected is ForStore without the database fallback.
func (r *Accounts) Selected(storeID string, method Method, config json.RawMessage) (Account, error) {
	id, _ := str(path(config, "paymentAccounts", string(method)))
	if id == "" {
		return Account{}, ErrNoSelection
	}
	return r.Configured(storeID, method, id, "")
}

// ModeFromConfig is the store's mode for the encrypted-credential path. It is test until a store says live.
func ModeFromConfig(config json.RawMessage, method Method) Mode {
	if SettingFor(config, method).Mode == Live {
		return Live
	}
	return Test
}

// SezzleSecretModes lists the spellings a Sezzle secret may be sealed under, in the order they are tried: the admin
// page stores the provider's own words, older rows use test and live.
func SezzleSecretModes(mode string) []string {
	switch mode {
	case "test", "sandbox":
		return []string{"sandbox", "test"}
	case "live", "production":
		return []string{"production", "live"}
	default:
		return []string{mode}
	}
}

func (r *Accounts) fromDB(ctx context.Context, storeID string, method Method, mode Mode) (Account, error) {
	a := Account{AccountID: DBAccountID, StoreID: storeID, Method: method, Mode: mode}
	err := r.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		get := func(p secrets.Provider, mode, field string) (Credential, error) {
			v, err := secrets.Resolve(ctx, tx, r.key, secrets.Scope{Provider: p, Mode: mode, Field: field}, "")
			return v.Value, err
		}
		var err error
		switch method {
		case NMI:
			if a.SecurityKey, err = get(secrets.NMI, string(mode), "securityKey"); err != nil {
				return err
			}
			if a.TokenizationKey, err = get(secrets.NMI, string(mode), "tokenizationKey"); err != nil {
				return err
			}
			// The chargeback webhook's signing secret. Optional: without it chargebacks are not wired.
			if a.PrivateKey, err = get(secrets.NMI, string(mode), "privateKey"); err != nil {
				return err
			}
			if a.SecurityKey == "" {
				return ErrNoNMIKey
			}
		case Sezzle:
			sezzle := func(field string) (v Credential, err error) {
				for _, m := range SezzleSecretModes(string(mode)) {
					if v, err = get(secrets.Sezzle, m, field); err != nil || v != "" {
						return v, err
					}
				}
				return "", nil
			}
			if a.PublicKey, err = sezzle("publicKey"); err != nil {
				return err
			}
			if a.PrivateKey, err = sezzle("privateKey"); err != nil {
				return err
			}
			if a.PublicKey == "" || a.PrivateKey == "" {
				return ErrNoSezzleKeys
			}
		default:
			return errMethod
		}
		return nil
	})
	if err != nil {
		return Account{}, err
	}
	return a, nil
}
