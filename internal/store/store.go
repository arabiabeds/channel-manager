// Package store is the service's gateway to Postgres: connection pool and
// migrations. All SQL uses schema-qualified names (channel_manager.*) and
// never relies on search_path, so it works behind pgbouncer. With pgbouncer
// the database URL needs default_query_exec_mode=exec.
package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/arabiabeds/channel-manager/migrations"
)

// Store wraps the pgx pool.
type Store struct {
	pool *pgxpool.Pool
}

// Open creates the pool and pings the database.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate creates the channel_manager schema and applies every embedded
// migration. The goose version table is channel_manager.goose_db_version.
// There is no migration lock: the service runs as one replica, and a session
// advisory lock does not survive pgbouncer's transaction pooling.
func Migrate(ctx context.Context, databaseURL string) error {
	pc, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("store: migrate: parse url: %w", err)
	}
	db := stdlib.OpenDB(*pc.ConnConfig)
	defer func() { _ = db.Close() }()

	if _, err := db.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS channel_manager"); err != nil {
		return fmt.Errorf("store: migrate: create schema: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS,
		goose.WithTableName("channel_manager.goose_db_version"))
	if err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("store: migrate up: %w", err)
	}
	return nil
}
