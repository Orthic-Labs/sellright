package jobs_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type refusing struct{}

func (refusing) Do(context.Context, outbound.Request) (*outbound.Response, error) {
	return nil, errors.New("refused")
}

// A delivery whose process ended in the middle is tried again. One that is still under way is left alone.
func TestALostDeliveryIsTriedAgain(t *testing.T) {
	db, c := testdb.Open(t, "4"), testdb.Owner(t)
	store := testdb.Store(t, c, "lost-delivery", "{}")
	for id, claimed := range map[string]string{"5 minutes": "lost", "5 seconds": "busy"} {
		if _, err := c.Exec(t.Context(), `WITH e AS (INSERT INTO webhook_endpoint (store_id, url, topics, secret) VALUES ($1, 'https://h.example.com', '{*}', 's') RETURNING id)
			INSERT INTO webhook_delivery (store_id, endpoint_id, topic, payload, status, attempts, claimed_at) SELECT $1, id, $3, '{}', 'processing', 1, now() - $2::text::interval FROM e`, store, id, claimed); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := (&delivery.Webhooks{DB: db, Send: refusing{}, Log: quiet}).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	for topic, want := range map[string]string{"lost": "pending 2", "busy": "processing 1"} {
		var got string
		if err := c.QueryRow(t.Context(), "SELECT status || ' ' || attempts FROM webhook_delivery WHERE store_id = $1 AND topic = $2", store, topic).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q (%v), want %q", topic, got, err, want)
		}
	}
}
