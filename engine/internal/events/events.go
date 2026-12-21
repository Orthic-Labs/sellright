// Package events writes the webhook outbox: one delivery row per subscribed endpoint, in the transaction that produced
// the event, so an event is never lost and never sent for work that rolled back. Sending the rows is not done here.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// canary is both the topic and the marker of the health canary. Only EmitCanary may write it: a merchant endpoint must
// never receive canary traffic, and a real event must never be mistaken for a canary.
const canary = "health.canary"

// ReservedMarkerError refuses an event that carries the canary's topic or marker.
type ReservedMarkerError struct{ What string }

func (e *ReservedMarkerError) Error() string {
	return e.What + " carries the reserved marker " + canary
}

func encode(topic string, payload any) (string, error) {
	b, err := jsonx.Marshal(payload)
	if err != nil {
		return "", err
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(b, &top) == nil {
		_, reserved := top["canary"]
		var marker string
		if reserved || json.Unmarshal(top["marker"], &marker) == nil && marker == canary {
			return "", &ReservedMarkerError{"webhook topic " + topic}
		}
	}
	return string(b), nil
}

// Emit enqueues payload for every enabled endpoint of the store that subscribes to topic or to "*".
func Emit(ctx context.Context, tx *tenancy.Tx, topic string, payload any) error {
	return EmitAll(ctx, tx, topic, []any{payload})
}

// EmitAll is Emit for many payloads of one topic, in one lookup and one insert.
func EmitAll(ctx context.Context, tx *tenancy.Tx, topic string, payloads []any) error {
	if len(payloads) == 0 {
		return nil
	}
	if topic == canary {
		return &ReservedMarkerError{"webhook topic " + topic}
	}
	bodies := make([]string, len(payloads))
	for i, p := range payloads {
		var err error
		if bodies[i], err = encode(topic, p); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, "SELECT id::text, topics FROM webhook_endpoint WHERE store_id = $1 AND enabled = true", tx.StoreID())
	if err != nil {
		return err
	}
	defer rows.Close()
	var endpoints []string
	for rows.Next() {
		var id string
		var topics []string
		if err := rows.Scan(&id, &topics); err != nil {
			return err
		}
		if slices.Contains(topics, "*") || slices.Contains(topics, topic) {
			endpoints = append(endpoints, id)
		}
	}
	if err := rows.Err(); err != nil || len(endpoints) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO webhook_delivery (store_id, endpoint_id, topic, payload)
		SELECT $1::uuid, e.id::uuid, $2::text, p.body::jsonb
		  FROM unnest($3::text[]) WITH ORDINALITY AS p(body, n) CROSS JOIN unnest($4::text[]) WITH ORDINALITY AS e(id, n)
		 ORDER BY p.n, e.n`, tx.StoreID(), topic, bodies, endpoints)
	return err
}

// ErrNoCanaryEndpoint reports a canary endpoint that is missing, disabled or not subscribed to the canary topic.
var ErrNoCanaryEndpoint = errors.New("canary webhook endpoint missing or not subscribed to health.canary")

// EmitCanary writes one canary delivery to exactly one endpoint and returns its id. Only the health canary calls it.
func EmitCanary(ctx context.Context, tx *tenancy.Tx, endpointID string, payload map[string]any) (string, error) {
	var topics []string
	err := tx.QueryRow(ctx, "SELECT topics FROM webhook_endpoint WHERE id = $1 AND store_id = $2 AND enabled = true LIMIT 1", endpointID, tx.StoreID()).Scan(&topics)
	if tenancy.NoRows(err) || err == nil && !slices.Contains(topics, canary) {
		return "", ErrNoCanaryEndpoint
	}
	if err != nil {
		return "", err
	}
	marked := map[string]any{}
	for k, v := range payload {
		marked[k] = v
	}
	marked["canary"], marked["marker"] = true, canary
	b, err := jsonx.Marshal(marked)
	if err != nil {
		return "", err
	}
	var id string
	err = tx.QueryRow(ctx, "INSERT INTO webhook_delivery (store_id, endpoint_id, topic, payload) VALUES ($1, $2, $3, $4::text::jsonb) RETURNING id::text",
		tx.StoreID(), endpointID, canary, string(b)).Scan(&id)
	return id, err
}
