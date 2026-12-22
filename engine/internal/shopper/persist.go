package shopper

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Signup is a signup a trusted adapter records: nothing in it was checked here.
type Signup struct {
	Email, Kind, Topic, Source string
	// Meta is merged into the row; Initial only into a row that does not exist yet.
	Meta, Initial map[string]any
}

// Persist records a signup from a retired system (persistSubscriberSignup, modes legacy and import). A repeat only
// merges the metadata: it cannot revive consent or send mail. With importing the row is new without mail, and keys the
// row already has win.
func (s *Service) Persist(ctx context.Context, st *stores.Store, in Signup, importing bool) (existed, enqueued bool, err error) {
	x := signup{email: jsnum.Lower(jsnum.Trim(in.Email)), kind: in.Kind, topic: in.Topic, source: in.Source}
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "subscriber-confirm:"+st.ID+":"+x.email); err != nil {
			return err
		}
		at := now()
		var recent int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM subscriber WHERE store_id = $1 AND email = $2 AND last_sent_at > $3", st.ID, x.email, at.Add(-confirmCooldown)).Scan(&recent); err != nil {
			return err
		}
		capped := recent >= confirmsPerOwner
		var id string
		var prior json.RawMessage
		err := tx.QueryRow(ctx, "SELECT id::text, meta FROM subscriber WHERE store_id = $1 AND email = $2 AND kind = $3 AND topic = $4 LIMIT 1", st.ID, x.email, x.kind, x.topic).Scan(&id, &prior)
		if err == nil {
			existed = true
			merged := map[string]any{}
			held := map[string]any{}
			if json.Unmarshal(prior, &held) != nil {
				held = map[string]any{}
			}
			if importing {
				maps.Copy(merged, in.Meta)
				maps.Copy(merged, held)
			} else {
				maps.Copy(merged, held)
				maps.Copy(merged, in.Meta)
			}
			b, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "UPDATE subscriber SET meta = $3::text::jsonb, updated_at = $4 WHERE store_id = $1 AND id = $2::text::uuid", st.ID, id, string(b), at)
			return err
		}
		if !tenancy.NoRows(err) {
			return err
		}
		var meta *string
		if in.Initial != nil || in.Meta != nil {
			merged := map[string]any{}
			maps.Copy(merged, in.Initial)
			maps.Copy(merged, in.Meta)
			b, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			text := string(b)
			meta = &text
		}
		var sent *time.Time
		if !importing && !capped {
			sent = &at
		}
		var token string
		err = tx.QueryRow(ctx, `INSERT INTO subscriber (store_id, email, name, kind, topic, status, source, meta, last_sent_at) VALUES ($1, $2, NULL, $3, $4, 'pending', $5, $6::text::jsonb, $7)
			ON CONFLICT DO NOTHING RETURNING token::text`, st.ID, x.email, x.kind, x.topic, x.source, meta, sent).Scan(&token)
		switch {
		case tenancy.NoRows(err): // lost the race to insert: the winner already queued the mail
			existed = true
			return nil
		case err != nil || importing || capped:
			return err
		}
		enqueued = true
		return s.mailConfirmation(ctx, tx, st, x, token)
	})
	return existed, enqueued, err
}
