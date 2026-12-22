package operator

import (
	"context"

	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/migrator"
)

// MigrateTracks is the migrate step of a private build: every track in turn, under the engines' shared lock.
func MigrateTracks(ctx context.Context, ownerURL string, tracks []migrations.Track, log func(string)) ([]migrator.Applied, error) {
	return migrator.RunTracks(ctx, ownerURL, tracks, migrator.Options{Log: log})
}

// LedgerRows counts the rows of the journal a database has in place of the expected one.
func LedgerRows(ctx context.Context, ownerURL string, expected, other migrations.Track) (int64, error) {
	return migrator.LedgerRows(ctx, ownerURL, expected, other)
}
