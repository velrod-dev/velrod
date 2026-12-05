package database

import (
	"database/sql"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/velrod-dev/velrod/apps/server/internal/database/migrations"
)

// NewMigrator returns a goose provider for the migrations compiled into the binary. A Postgres
// advisory lock makes concurrent runs wait for each other instead of applying a migration twice.
func NewMigrator(db *sql.DB) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectPostgres, db, migrations.FS,
		goose.WithSessionLocker(locker),
		// Only the embedded SQL files count, never Go migrations registered globally by a dependency
		goose.WithDisableGlobalRegistry(true),
	)
}
