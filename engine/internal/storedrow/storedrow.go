// Package storedrow reads whole database rows as the JSON the TypeScript engine makes of them: column names in camel case
// and times in milliseconds UTC. Order edits hash and store such rows, so an edit one engine prepared can be finished by
// the other only when both write them alike.
package storedrow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Row is one row's JSON. Its keys carry no order: both the hash and jsonb arrange them themselves.
type Row = json.RawMessage

const (
	timeColumns = " deletedAt placedAt createdAt updatedAt shipDate "
	isoMillis   = "2006-01-02T15:04:05.000Z"
)

// ISO is a time as JavaScript prints it.
func ISO(t time.Time) string { return t.UTC().Format(isoMillis) }

func camel(name string) string {
	parts := strings.Split(name, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

func fromDatabase(raw []byte) (Row, error) {
	var row map[string]json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(row))
	for name, value := range row {
		key := camel(name)
		if strings.Contains(timeColumns, " "+key+" ") && string(value) != "null" {
			var t time.Time
			if err := json.Unmarshal(value, &t); err != nil {
				return nil, fmt.Errorf("stored row: %s: %w", name, err)
			}
			value = json.RawMessage(`"` + ISO(t) + `"`)
		}
		out[key] = value
	}
	return jsonx.Marshal(out)
}

// Query reads the rows of a table. where follows WHERE and may end in an ORDER BY or a lock; it names the table t.
func Query(ctx context.Context, tx *tenancy.Tx, table, where string, args ...any) ([]Row, error) {
	rows, err := tx.Query(ctx, `SELECT to_jsonb(t) FROM "`+table+`" t WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		row, err := fromDatabase(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// Decode reads rows into structs whose JSON names are the camel case columns.
func Decode[T any](rows []Row) ([]T, error) {
	out := make([]T, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal(r, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}
