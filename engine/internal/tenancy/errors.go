package tenancy

import (
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SQLState returns the Postgres error code of err, or "".
func SQLState(err error) string {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// PgMessage returns the Postgres server message of err, or "".
func PgMessage(err error) string {
	var e *pgconn.PgError
	if errors.As(err, &e) {
		return e.Message
	}
	return ""
}

// NoRows reports whether err is "no row matched".
func NoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
