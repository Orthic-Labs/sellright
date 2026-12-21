package ratelimit

import (
	"context"
	"fmt"
	"math"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// longRetention are the buckets whose window is longer than the general retention, in hours.
var longRetention = []struct {
	bucket string
	hours  float64
}{{knownBucket, knownWindow.Hours()}}

// Reap deletes attempts older than any window, for keys nobody asks about again. It works in bounded batches, so a
// backlog drains over several runs. complete is false when it stopped at the batch limit.
func Reap(ctx context.Context, db Database, retentionHours float64, batchSize, maxBatches int) (deleted int64, complete bool, err error) {
	batchSize, maxBatches = max(1, min(batchSize, 50_000)), max(1, maxBatches)
	type pass struct {
		where string
		args  []any
	}
	hours := func(h float64) string { return strconv.FormatFloat(h, 'f', -1, 64) }
	var long []string
	for _, l := range longRetention {
		long = append(long, l.bucket)
	}
	passes := []pass{{"attempted_at < now() - ($1 || ' hours')::interval AND NOT (bucket = ANY($2::text[]))", []any{hours(retentionHours), long}}}
	for _, l := range longRetention {
		passes = append(passes, pass{"attempted_at < now() - ($1 || ' hours')::interval AND bucket = $2", []any{hours(math.Max(retentionHours, l.hours)), l.bucket}})
	}
	batches := 0
	for _, p := range passes {
		for {
			if batches >= maxBatches {
				return deleted, false, nil
			}
			var n int64
			err := db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
				n, err = tx.Exec(ctx, fmt.Sprintf("DELETE FROM rate_limit_attempt WHERE id IN (SELECT id FROM rate_limit_attempt WHERE %s LIMIT %d)", p.where, batchSize), p.args...)
				return err
			})
			if err != nil {
				return deleted, false, err
			}
			batches++
			if deleted += n; n < int64(batchSize) {
				break
			}
		}
	}
	return deleted, true, nil
}
