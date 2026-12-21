package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/cart/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) replay.Owner {
	t.Helper()
	c := testdb.Owner(t)
	return replay.Owner{
		Exec: func(sql string) error { _, err := c.Exec(context.Background(), sql); return err },
		One: func(sql string) (s string, err error) {
			err = c.QueryRow(context.Background(), sql).Scan(&s)
			return s, err
		},
	}
}

type published struct {
	Slug        string   `json:"slug"`
	ID          string   `json:"id"`
	Collections []string `json:"collections"`
}

// The scenarios are random events of the TypeScript emitters (testdata/README.md): errors, what is published after the
// commit and every delivery row must match. ENGINE_EVENTS_CORPUS points at a larger generated file.
func TestMatchesTypeScriptScenarios(t *testing.T) {
	db := testdb.Open(t, "4")
	want := []string{"emit", "emit!", "many", "many!", "canary", "canary!", "product", "variant", "rollback!"}
	replay.Scenarios(t, owner(t), "scenarios.jsonl.gz", "ENGINE_EVENTS_CORPUS", want, func(store, _ string, o *replay.Op) string {
		var c struct {
			Topic, EndpointID, ID string
			Payload               json.RawMessage
			Payloads              []json.RawMessage
			Published             []published
		}
		if err := o.Decode(&c); err != nil {
			return err.Error()
		}
		var got any
		sent := []published{}
		publish := func(p events.ProductChange) {
			sent = append(sent, published{p.StoreSlug, p.ProductID, p.CollectionSlugs})
		}
		err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			switch o.Op {
			case "emit":
				return events.Emit(ctx, tx, c.Topic, c.Payload)
			case "many":
				payloads := make([]any, len(c.Payloads))
				for i, p := range c.Payloads {
					payloads[i] = p
				}
				return events.EmitAll(ctx, tx, c.Topic, payloads)
			case "canary":
				var p map[string]any
				if err := json.Unmarshal(c.Payload, &p); err != nil {
					return err
				}
				got, err = events.EmitCanary(ctx, tx, c.EndpointID, p)
				return err
			case "product":
				return events.ProductChanged(ctx, tx, c.ID, publish)
			case "variant":
				return events.VariantProductChanged(ctx, tx, c.ID, publish)
			case "rollback":
				if err := events.ProductChanged(ctx, tx, c.ID, publish); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "SELECT 1/0")
				return err
			}
			return errors.New("unknown call " + o.Op)
		})
		switch {
		case o.SQLState != "" && tenancy.SQLState(err) != o.SQLState, o.Error != "" && (err == nil || err.Error() != o.Error), o.SQLState+o.Error == "" && err != nil:
			return "error: got " + errText(err) + ", want " + o.SQLState + o.Error
		case err == nil:
			if msg := replay.Diff(got, o.Out); msg != "" {
				return msg
			}
		}
		want, _ := json.Marshal(append([]published{}, c.Published...))
		return replay.Diff(sent, want)
	})
}

func errText(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}
