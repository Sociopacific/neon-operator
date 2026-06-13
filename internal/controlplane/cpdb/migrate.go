// Package cpdb owns the control-plane database schema (§4.1/§4.3/§4.4) and its migrations.
// Schema is applied with goose (embedded migrations) over a pgx/stdlib database/sql handle;
// runtime queries (catalog-API P3.1, gate P4.4) use the native pgxpool below.
package cpdb

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx" for goose
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// migrationsSub re-roots the embedded FS at migrations/ — goose collects *.sql from the FS
// root, so the embed (which keeps the migrations/ prefix) must be sub-mounted first.
func migrationsSub() (fs.FS, error) {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("sub migrations fs: %w", err)
	}
	return sub, nil
}

// openDB opens a database/sql handle backed by pgx for goose to use.
func openDB(dsn string) (*sql.DB, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open control-plane db: %w", err)
	}
	return db, nil
}

// Advisory-lock namespace allocation (reserve once, here — P2.1 "design schema whole"):
//   - goose migration locker: pg_try_advisory_lock(4097083626) — the SINGLE-bigint form.
//   - gate shard leadership (RFC §4.3, P4.4): pg_advisory_lock(GATE_CLASSID, shard_id) — the TWO-int4 form.
// Postgres keeps the 1-arg and 2-arg advisory-lock key spaces DISJOINT, so these never collide.
// Any new advisory-lock user MUST be registered here and avoid 1-arg key 4097083626.

// newProvider builds a goose Provider over the embedded migrations with a Postgres
// session-advisory-lock locker, so concurrent operator startups serialize and only one
// runs migrations (the others wait). The locker pins a single connection internally.
func newProvider(db *sql.DB) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, fmt.Errorf("create session locker: %w", err)
	}
	sub, err := migrationsSub()
	if err != nil {
		return nil, err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, sub, goose.WithSessionLocker(locker))
	if err != nil {
		return nil, fmt.Errorf("create goose provider: %w", err)
	}
	return p, nil
}

// MigrateUp applies all pending migrations to the control-plane database at dsn.
func MigrateUp(ctx context.Context, dsn string) error {
	db, err := openDB(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	p, err := newProvider(db)
	if err != nil {
		return err
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	return nil
}

// MigrateDownTo rolls migrations back to the given version (0 = empty schema). Used by tests
// and the expand/contract workflow; not called on the operator hot path.
func MigrateDownTo(ctx context.Context, dsn string, version int64) error {
	db, err := openDB(dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	p, err := newProvider(db)
	if err != nil {
		return err
	}
	if _, err := p.DownTo(ctx, version); err != nil {
		return fmt.Errorf("migrate down to %d: %w", version, err)
	}
	return nil
}

// Version returns the current applied migration version.
func Version(ctx context.Context, dsn string) (int64, error) {
	db, err := openDB(dsn)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	p, err := newProvider(db)
	if err != nil {
		return 0, err
	}
	return p.GetDBVersion(ctx)
}

// OpenPool returns a native pgx connection pool for runtime queries (catalog-API, gate).
// Skeleton for P3.1/P4.4 — callers own pool lifecycle and dedicate a single conn for any
// session-level advisory lock (gate leadership), never the pool (see P2.1 research note).
func OpenPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open control-plane pool: %w", err)
	}
	return pool, nil
}
