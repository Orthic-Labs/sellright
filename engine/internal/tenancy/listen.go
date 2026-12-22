package tenancy

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Listen calls on for every notification sent to one of the channels, until ctx ends. It holds one connection of its own,
// outside every pool, and opens a new one when that is lost; what was sent in between is missed, so every use needs
// another way to find out. on gets the channel and the payload and nothing else, and must not block.
func (db *DB) Listen(ctx context.Context, channels []string, on func(channel, payload string)) {
	for {
		wait := listenRetry
		if err := db.listen(ctx, channels, on, func() { wait = listenAgain }); ctx.Err() != nil {
			return
		} else if err != nil {
			db.log.Error("notification listener lost its connection; reconnecting", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

const (
	listenRetry = 5 * time.Second // after a connection that failed
	listenAgain = 2 * time.Second // after one that worked
)

func (db *DB) listen(ctx context.Context, channels []string, on func(channel, payload string), connected func()) error {
	conn, err := pgx.ConnectConfig(ctx, db.listener.Copy())
	if err != nil {
		return err
	}
	defer func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		_ = conn.Close(end)
	}()
	for _, c := range channels {
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{c}.Sanitize()); err != nil {
			return err
		}
	}
	connected()
	db.log.Info("notification listener active", "channels", channels)
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		on(n.Channel, n.Payload)
	}
}
