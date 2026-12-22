package operator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type admin struct {
	id, kind string
	hash     *string
}

// findAdmin returns nil when no admin has the address.
func (r *run) findAdmin(db *tenancy.DB, email string) (out *admin, err error) {
	err = r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		var a admin
		err := tx.QueryRow(ctx, "SELECT id::text, kind, password_hash FROM admin_user WHERE email = $1 LIMIT 1", email).Scan(&a.id, &a.kind, &a.hash)
		if tenancy.NoRows(err) {
			return nil
		}
		out = &a
		return err
	})
	return out, err
}

func (r *run) createAdmin(db *tenancy.DB, email, hash string) (id string, err error) {
	err = r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "INSERT INTO admin_user (email, password_hash) VALUES ($1, $2) RETURNING id::text", email, hash).Scan(&id)
	})
	return id, err
}

func (r *run) setPassword(db *tenancy.DB, adminID, hash string) error {
	return r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE admin_user SET password_hash = $1 WHERE id = $2", hash, adminID)
		return err
	})
}

func (r *run) grantOwner(db *tenancy.DB, adminID, storeID string) error {
	return r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ($1, $2, 'owner') ON CONFLICT (admin_user_id, store_id) DO UPDATE SET role = 'owner'", adminID, storeID)
		return err
	})
}

// storeID returns "" when no store has the slug.
func (r *run) storeID(db *tenancy.DB, slug string) (id string, err error) {
	err = r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		err := tx.QueryRow(ctx, "SELECT id::text FROM store WHERE slug = $1 LIMIT 1", slug).Scan(&id)
		if tenancy.NoRows(err) {
			return nil
		}
		return err
	})
	return id, err
}

var slugShape = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

type storeConfig struct {
	Hostnames     []string        `json:"hostnames"`
	StorefrontURL string          `json:"storefrontUrl,omitempty"`
	Payments      map[string]bool `json:"payments"`
	Stripe        stripeMode      `json:"stripe"`
}

type stripeMode struct {
	Mode string `json:"mode"`
}

func parseHostnames(raw string) ([]string, error) {
	out := []string{}
	for _, value := range strings.Split(raw, ",") {
		trimmed := jsnum.Trim(value)
		if trimmed == "" {
			continue
		}
		address := trimmed
		if !strings.Contains(address, "://") {
			address = "https://" + address
		}
		host, ok := urlHostname(address)
		host = strings.TrimSuffix(jsnum.Lower(host), ".")
		if !ok || host == "" {
			return nil, fmt.Errorf("invalid BOOTSTRAP_STORE_HOSTNAMES entry: %s", trimmed)
		}
		if !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out, nil
}

// bootstrap is the create-only first run: it never changes an existing store's settings and never resets a password. It
// does nothing unless BOOTSTRAP_STORE_SLUG is set.
func bootstrap(r *run) int {
	const prefix = "[bootstrap] failed"
	c, err := r.config()
	if err != nil {
		return r.failed(prefix, err)
	}
	text := func(name string) string { v, _ := c.Lookup(name); return v }
	slug := lower(text("BOOTSTRAP_STORE_SLUG"))
	if slug == "" {
		r.out("[bootstrap] BOOTSTRAP_STORE_SLUG not set; skipping first-run bootstrap")
		return 0
	}
	if !slugShape.MatchString(slug) {
		return r.failed(prefix, errors.New("BOOTSTRAP_STORE_SLUG must contain lowercase letters/numbers separated by single hyphens"))
	}
	// A blank ADMIN_EMAIL or ADMIN_PASSWORD reads as not set.
	rawEmail, password := text("ADMIN_EMAIL"), text("ADMIN_PASSWORD")
	if jsnum.Trim(password) == "" {
		password = ""
	}
	if rawEmail == "" || password == "" {
		return r.failed(prefix, errors.New("BOOTSTRAP_STORE_SLUG requires ADMIN_EMAIL and ADMIN_PASSWORD"))
	}
	if jsnum.Len(password) < 12 {
		return r.failed(prefix, errors.New("ADMIN_PASSWORD must be at least 12 characters for first-run bootstrap"))
	}
	email := auth.NormalizeEmail(rawEmail)
	name := jsnum.Trim(text("BOOTSTRAP_STORE_NAME"))
	if name == "" {
		name = slug
	}
	currency := "USD"
	if v := text("BOOTSTRAP_STORE_CURRENCY"); jsnum.Trim(v) != "" {
		currency = strings.ToUpper(v)
	}
	hostnames, err := parseHostnames(text("BOOTSTRAP_STORE_HOSTNAMES"))
	if err != nil {
		return r.failed(prefix, err)
	}
	storefront := ""
	if raw := text("BOOTSTRAP_STORE_URL"); raw != "" {
		var ok bool
		if storefront, ok = storefrontURL(raw); !ok {
			return r.failed(prefix, errors.New("BOOTSTRAP_STORE_URL must be an https URL (http only for localhost)"))
		}
	}

	db, err := r.open(c)
	if err != nil {
		return r.failed(prefix, err)
	}
	found, err := r.findAdmin(db, email)
	if err != nil {
		return r.failed(prefix, err)
	}
	// An agent identity never gets a password or an owner grant: refuse before any write, the store included.
	if found != nil && found.kind == "agent" {
		r.errf("[script] refusing to touch agent identity %s", email)
		return 3
	}
	store, err := r.storeID(db, slug)
	if err != nil {
		return r.failed(prefix, err)
	}
	if store == "" {
		// Stripe fails closed until mode-matched keys are set; test mode until an operator turns live on.
		config, err := jsonx.Marshal(storeConfig{Hostnames: hostnames, StorefrontURL: storefront, Payments: map[string]bool{"stripe": true}, Stripe: stripeMode{"test"}})
		if err != nil {
			return r.failed(prefix, err)
		}
		if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "INSERT INTO store (slug, name, currency, config) VALUES ($1, $2, $3, $4::jsonb) RETURNING id::text", slug, name, currency, string(config)).Scan(&store)
		}); err != nil {
			return r.failed(prefix, err)
		}
		r.out("[bootstrap] created store %s (%s)", slug, store)
	} else {
		r.out("[bootstrap] store %s already exists; leaving settings unchanged", slug)
	}

	var id string
	switch {
	case found == nil:
		if id, err = r.createAdmin(db, email, auth.HashPassword(password)); err != nil {
			return r.failed(prefix, err)
		}
		r.out("[bootstrap] created admin %s (%s)", email, id)
	case found.hash == nil || *found.hash == "":
		id = found.id
		if err := r.setPassword(db, id, auth.HashPassword(password)); err != nil {
			return r.failed(prefix, err)
		}
		r.out("[bootstrap] initialized password for existing admin %s", email)
	default:
		id = found.id
		r.out("[bootstrap] admin %s already exists; password unchanged", email)
	}
	if err := r.grantOwner(db, id, store); err != nil {
		return r.failed(prefix, err)
	}
	r.out("[bootstrap] ensured %s is owner of %s", email, slug)
	return 0
}

// seedAdmin creates or resets an admin and makes it owner of every store.
func seedAdmin(r *run) int {
	const prefix = "[seed-admin] failed"
	c, err := r.config()
	if err != nil {
		return r.failed(prefix, err)
	}
	email := ""
	if a, _ := r.arg(0); a != "" {
		email = auth.NormalizeEmail(a)
	}
	// The variable is preferred: an argument shows in the process list and the shell history.
	password, set := c.Lookup("ADMIN_PASSWORD")
	if !set || jsnum.Trim(password) == "" {
		password, _ = r.arg(1)
	}
	if email == "" || password == "" {
		r.errf("usage: ADMIN_PASSWORD=<pw> tsx src/scripts/seed-admin.ts <email>")
		return 1
	}
	hash := auth.HashPassword(password)
	db, err := r.open(c)
	if err != nil {
		return r.failed(prefix, err)
	}
	found, err := r.findAdmin(db, email)
	if err != nil {
		return r.failed(prefix, err)
	}
	var id string
	switch {
	case found != nil && found.kind == "agent":
		r.errf("[script] refusing to touch agent identity %s", email)
		return 3
	case found != nil:
		id = found.id
		if err := r.setPassword(db, id, hash); err != nil {
			return r.failed(prefix, err)
		}
		r.out("[seed-admin] updated password for %s (%s)", email, id)
	default:
		if id, err = r.createAdmin(db, email, hash); err != nil {
			return r.failed(prefix, err)
		}
		r.out("[seed-admin] created admin %s (%s)", email, id)
	}
	type store struct{ id, slug string }
	var stores []store
	if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "SELECT id::text, slug FROM store")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s store
			if err := rows.Scan(&s.id, &s.slug); err != nil {
				return err
			}
			stores = append(stores, s)
		}
		return rows.Err()
	}); err != nil {
		return r.failed(prefix, err)
	}
	for _, s := range stores {
		if err := r.grantOwner(db, id, s.id); err != nil {
			return r.failed(prefix, err)
		}
		r.out("[seed-admin] granted owner on %s", s.slug)
	}
	r.out("[seed-admin] done")
	return 0
}

const agentActor = "agent-token script"

// agentToken creates an agent seat or rotates its token. The token alone goes to stdout.
func agentToken(r *run) int {
	const prefix = "[agent-token] failed"
	slug, _ := r.arg(0)
	name, _ := r.arg(1)
	role, given := r.arg(2)
	if !given {
		role = "staff"
	}
	if slug == "" || name == "" || !auth.AgentRole(auth.Role(role)) {
		r.errf("usage: node dist/scripts/agent-token.js <store-slug> <name> [staff|manager|read_only]")
		return 1
	}
	c, db, err := r.database()
	if err != nil {
		return r.failed(prefix, err)
	}
	store, err := r.storeID(db, slug)
	if err != nil {
		return r.failed(prefix, err)
	}
	if store == "" {
		r.errf("[agent-token] no store with slug %s", slug)
		return 2
	}
	settings, err := auth.ConfigFromLookup(c.Lookup)
	if err != nil {
		return r.failed(prefix, err)
	}
	seats := auth.New(settings, db, r.log)
	existing := ""
	if err := db.WithStore(r.ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		err := tx.QueryRow(ctx, `SELECT au.id::text FROM admin_user au JOIN admin_user_store aus ON aus.admin_user_id = au.id AND aus.store_id = $1
			WHERE au.kind = 'agent' AND au.name = $2 LIMIT 1`, store, "Agent: "+name).Scan(&existing)
		if tenancy.NoRows(err) {
			return nil
		}
		return err
	}); err != nil {
		return r.failed(prefix, err)
	}
	var token string
	if existing != "" {
		token, err = rotateSeat(r.ctx, db, seats, store, existing)
	} else {
		token, err = createSeat(r.ctx, db, seats, store, slug, name, role)
	}
	if err != nil {
		return r.failed(prefix, err)
	}
	verb, as := "created", " as "+role
	if existing != "" {
		verb, as = "rotated", ""
	}
	r.errf(`[agent-token] %s "%s" on %s%s`, verb, name, slug, as)
	r.out("%s", token)
	return 0
}

func seatAudit(ctx context.Context, tx *tenancy.Tx, adminID, action string, data any) error {
	body, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, $2, 'agent', $3, $4, $5::jsonb)",
		tx.StoreID(), agentActor, adminID, action, string(body))
	return err
}

func createSeat(ctx context.Context, db *tenancy.DB, seats *auth.Service, store, slug, name, role string) (token string, err error) {
	raw := make([]byte, 4)
	_, _ = rand.Read(raw)
	email := slug + "-agent-" + hex.EncodeToString(raw) + "@agents.invalid"
	err = db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		var id, tokenID string
		if err := tx.QueryRow(ctx, "INSERT INTO admin_user (email, password_hash, name, kind) VALUES ($1, NULL, $2, 'agent') RETURNING id::text", email, "Agent: "+name).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ($1, $2, $3::text::admin_role)", id, store, role); err != nil {
			return err
		}
		actor := agentActor
		if tokenID, token, err = seats.MintAgentToken(ctx, tx, id, name, &actor, seats.DefaultAgentTokenExpiry()); err != nil {
			return err
		}
		return seatAudit(ctx, tx, id, "create", struct {
			Name    string `json:"name"`
			Email   string `json:"email"`
			Role    string `json:"role"`
			TokenID string `json:"tokenId"`
		}{name, email, role, tokenID})
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// rotateSeat ends every live token of the agent and starts one. The expiry carries over.
func rotateSeat(ctx context.Context, db *tenancy.DB, seats *auth.Service, store, adminID string) (token string, err error) {
	err = db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		var kind string
		var name *string
		// The lock on the grant serialises rotate, remove and browser sign-in for one agent.
		err := tx.QueryRow(ctx, `SELECT au.kind, au.name FROM admin_user_store aus JOIN admin_user au ON au.id = aus.admin_user_id
			WHERE aus.admin_user_id = $1 AND aus.store_id = $2 LIMIT 1 FOR UPDATE OF aus`, adminID, store).Scan(&kind, &name)
		if tenancy.NoRows(err) || (err == nil && kind != "agent") {
			return errors.New("agent not found in this store")
		}
		if err != nil {
			return err
		}
		revoked, expires, err := seats.RevokeAgentTokens(ctx, tx, adminID)
		if err != nil {
			return err
		}
		if expires == nil {
			expires = seats.DefaultAgentTokenExpiry()
		}
		label := "Agent"
		if name != nil {
			label = *name
		}
		actor := agentActor
		var tokenID string
		if tokenID, token, err = seats.MintAgentToken(ctx, tx, adminID, strings.TrimPrefix(label, "Agent: "), &actor, expires); err != nil {
			return err
		}
		return seatAudit(ctx, tx, adminID, "rotate", struct {
			Revoked int    `json:"revoked"`
			TokenID string `json:"tokenId"`
		}{revoked, tokenID})
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// totpSecrets seals the plaintext TOTP secrets, or with --decrypt (rollback to an older engine only) opens them again.
// It prints counts, never a secret.
func totpSecrets(r *run) int {
	const prefix = "[totp-secrets] failed"
	fail := func(err error) int {
		// The scripts print the message alone.
		r.errf("%s %s", prefix, err)
		return 1
	}
	decrypt := slices.Contains(r.args, "--decrypt")
	if !decrypt {
		if v, _ := r.Env("SELLRIGHT_MASTER_KEY"); jsnum.Trim(v) == "" {
			return fail(errors.New("SELLRIGHT_MASTER_KEY is not set — nothing to seal with"))
		}
	}
	c, db, err := r.database()
	if err != nil {
		return fail(err)
	}
	query := "SELECT id::text, totp_secret FROM admin_user WHERE totp_secret IS NOT NULL AND totp_secret NOT LIKE 'enc1:%'"
	verb := "sealed"
	if decrypt {
		query, verb = "SELECT id::text, totp_secret FROM admin_user WHERE totp_secret LIKE 'enc1:%'", "unsealed"
	}
	type row struct{ id, stored string }
	var found []row
	if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x row
			if err := rows.Scan(&x.id, &x.stored); err != nil {
				return err
			}
			found = append(found, x)
		}
		return rows.Err()
	}); err != nil {
		return fail(err)
	}
	n := int64(0)
	for _, x := range found {
		var next string
		if decrypt {
			next, err = auth.OpenTOTPSecret(c.MasterKey, x.id, x.stored)
		} else {
			next, err = auth.SealTOTPSecret(c.MasterKey, x.id, x.stored)
		}
		if err != nil {
			return fail(nodeText(err, decrypt))
		}
		// A row is rewritten only while it still holds what was read.
		if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
			changed, err := tx.Exec(ctx, "UPDATE admin_user SET totp_secret = $1 WHERE id = $2 AND totp_secret = $3", next, x.id, x.stored)
			n += changed
			return err
		}); err != nil {
			return fail(err)
		}
	}
	r.out("[totp-secrets] %s %d admin TOTP secret(s)", verb, n)
	return 0
}

// nodeText gives a sealing failure the message the TypeScript command prints for it.
func nodeText(err error, opening bool) error {
	switch text := err.Error(); {
	case text == "SELLRIGHT_MASTER_KEY is not configured":
		return errors.New(text + " — refusing to encrypt/decrypt secrets")
	case text == "SELLRIGHT_MASTER_KEY must decode to at least 32 bytes":
		return errors.New(text + " (hex or base64)")
	case text == "a TOTP secret must not be empty":
		return errors.New("encryptSecret: plaintext must be a non-empty string")
	case opening && text == "sealed secret cannot be opened":
		return errors.New("Unsupported state or unable to authenticate data")
	}
	return err
}
