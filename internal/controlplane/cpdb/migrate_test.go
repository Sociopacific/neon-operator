package cpdb

import (
	"context"
	"database/sql"
	"os"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// seedEndpoint inserts principal->project->branch->endpoint and returns the endpoint id.
// suffix keeps names unique across the partial-unique catalog indexes.
func seedEndpoint(t *testing.T, db *sql.DB, suffix string) int64 {
	t.Helper()
	var epID int64
	if err := db.QueryRow(`
		WITH p AS (INSERT INTO principals(kind, display_name) VALUES ('api_key', $1) RETURNING id),
		     pr AS (INSERT INTO projects(owner_principal_id, name) SELECT id, $1 FROM p RETURNING id),
		     b AS (INSERT INTO branches(project_id, name) SELECT id, $1 FROM pr RETURNING id)
		INSERT INTO endpoints(branch_id, name) SELECT id, $1 FROM b RETURNING id`, suffix).Scan(&epID); err != nil {
		t.Fatalf("seed endpoint (%s): %v", suffix, err)
	}
	return epID
}

// Integration test: needs a real Postgres. Set CPDB_TEST_DSN, e.g.
//
//	CPDB_TEST_DSN='postgres://postgres:test@127.0.0.1:55432/cpdb?sslmode=disable'
//
// Skips otherwise (not run in `make test`).
func dsnOrSkip(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("CPDB_TEST_DSN")
	if dsn == "" {
		t.Skip("CPDB_TEST_DSN not set — skipping CP-DB migration integration test")
	}
	return dsn
}

func TestMigrateUpDownUp(t *testing.T) {
	dsn := dsnOrSkip(t)
	ctx := context.Background()

	// clean slate
	if err := MigrateDownTo(ctx, dsn, 0); err != nil {
		t.Fatalf("initial down: %v", err)
	}

	// expand: full schema
	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("up: %v", err)
	}
	v, err := Version(ctx, dsn)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if v != 5 {
		t.Fatalf("want version 5, got %d", v)
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// all core tables present
	for _, tbl := range []string{
		"principals", "projects", "branches", "endpoints", "databases", "roles",
		"role_secrets", "quotas", "project_acl",
		"gate_shard_lease", "gate_shard_fence", "gate_members", "gate_state", "routing_state",
		"jobs", "operations", "audit", "idempotency_keys",
	} {
		var ok bool
		if err := db.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&ok); err != nil || !ok {
			t.Fatalf("table %s missing (err=%v)", tbl, err)
		}
	}

	// monthly partitions: current + 3 next = 4 for operations and 4 for audit
	for _, parent := range []string{"operations", "audit"} {
		var n int
		if err := db.QueryRow(
			`SELECT count(*) FROM pg_inherits i JOIN pg_class p ON p.oid=i.inhparent
			 WHERE p.relname=$1`, parent).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 4 {
			t.Fatalf("%s: want 4 initial partitions, got %d", parent, n)
		}
	}

	// idempotency global uniqueness
	if _, err := db.Exec(`INSERT INTO idempotency_keys(key, op_id, op_created_at) VALUES ('k1', 1, now())`); err != nil {
		t.Fatalf("insert idem key: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO idempotency_keys(key, op_id, op_created_at) VALUES ('k1', 2, now())`); err == nil {
		t.Fatal("duplicate idempotency key should conflict")
	}

	// operations partition routing: insert now() succeeds, far-future fails (no default partition)
	if _, err := db.Exec(`INSERT INTO operations(kind) VALUES ('test')`); err != nil {
		t.Fatalf("insert operations(now): %v", err)
	}
	if _, err := db.Exec(`INSERT INTO operations(kind, created_at) VALUES ('test', now() + interval '10 years')`); err == nil {
		t.Fatal("far-future insert should fail (no partition / no default)")
	}

	// version trigger bumps monotonically on insert AND update
	var v1, v2 int64
	if err := db.QueryRow(
		`INSERT INTO principals(kind, display_name) VALUES ('api_key','p') RETURNING version`).Scan(&v1); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(
		`UPDATE principals SET display_name='p2' WHERE display_name='p' RETURNING version`).Scan(&v2); err != nil {
		t.Fatal(err)
	}
	if v2 <= v1 {
		t.Fatalf("version not bumped on update: insert=%d update=%d", v1, v2)
	}

	// version indexes exist on the HOT poll-target tables (role_secrets, routing_state, endpoints).
	// projects/branches/databases/roles deliberately carry version but are NOT poll targets (read by
	// catalog-API by PK/FK), so they get no version index — that is by design, not an oversight.
	for _, idx := range []string{"endpoints_version_idx", "role_secrets_version_idx", "routing_state_version_idx"} {
		var ok bool
		if err := db.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, idx).Scan(&ok); err != nil || !ok {
			t.Fatalf("version index %s missing (err=%v)", idx, err)
		}
	}

	// ensure_month_partition must be search_path-robust: the runtime cron (P2.5) may connect with a
	// different/empty search_path. Pin a connection, blank its search_path, and prove the helper still
	// resolves operations/audit and creates the partition.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SET search_path = ''`); err != nil {
		t.Fatal(err)
	}
	// Caller qualifies the function name (cron does too); the function's own SET search_path is what
	// makes its body resolve the unqualified operations/audit parents.
	if _, err := conn.ExecContext(ctx, `SELECT public.ensure_month_partition('operations', DATE '2030-01-01')`); err != nil {
		t.Fatalf("ensure_month_partition under empty search_path: %v", err)
	}
	var partOK bool
	if err := conn.QueryRowContext(ctx, `SELECT to_regclass('public.operations_2030_01') IS NOT NULL`).Scan(&partOK); err != nil || !partOK {
		t.Fatalf("operations_2030_01 not created under empty search_path (err=%v)", err)
	}

	// ON DELETE CASCADE: hard-deleting an endpoint removes its derived runtime state (gate_state,
	// routing_state, jobs) atomically — teardown/GC is well-defined, not blocked by an FK.
	var epID int64
	if err := db.QueryRow(`
		WITH p AS (INSERT INTO principals(kind, display_name) VALUES ('api_key','casc') RETURNING id),
		     pr AS (INSERT INTO projects(owner_principal_id, name) SELECT id, 'casc-proj' FROM p RETURNING id),
		     b AS (INSERT INTO branches(project_id, name) SELECT id, 'casc-branch' FROM pr RETURNING id)
		INSERT INTO endpoints(branch_id, name) SELECT id, 'casc-ep' FROM b RETURNING id`).Scan(&epID); err != nil {
		t.Fatalf("seed cascade chain: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO gate_state(endpoint_id, shard_id, state, epoch) VALUES ($1, 1, 'active', 1)`, epID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO routing_state(endpoint_id) VALUES ($1)`, epID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO jobs(endpoint_id, epoch, action) VALUES ($1, 1, 'configure')`, epID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM endpoints WHERE id = $1`, epID); err != nil {
		t.Fatalf("delete endpoint (cascade): %v", err)
	}
	for _, tbl := range []string{"gate_state", "routing_state", "jobs"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM `+tbl+` WHERE endpoint_id = $1`, epID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s rows not cascaded on endpoint delete: %d remain", tbl, n)
		}
	}

	// contract: down to empty, tables gone
	if err := MigrateDownTo(ctx, dsn, 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	var stillThere bool
	if err := db.QueryRow(`SELECT to_regclass('principals') IS NOT NULL`).Scan(&stillThere); err != nil {
		t.Fatal(err)
	}
	if stillThere {
		t.Fatal("principals should be gone after down")
	}

	// re-expand (idempotent expand/contract)
	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("re-up: %v", err)
	}

	// a second Up is a no-op (already at head) — does not error.
	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("idempotent re-up: %v", err)
	}
}

// TestJobsSkipLocked proves the fenced job queue's claim path: two concurrent claimers using
// FOR UPDATE SKIP LOCKED over the pending partial index pick DIFFERENT jobs (no double-claim).
func TestJobsSkipLocked(t *testing.T) {
	dsn := dsnOrSkip(t)
	ctx := context.Background()
	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("up: %v", err)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ep := seedEndpoint(t, db, "skiplocked")
	for i := 0; i < 2; i++ {
		if _, err := db.Exec(`INSERT INTO jobs(endpoint_id, epoch, action) VALUES ($1, 1, 'configure')`, ep); err != nil {
			t.Fatalf("seed job: %v", err)
		}
	}

	claim := func() (int64, *sql.Tx) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := tx.QueryRow(
			`SELECT job_id FROM jobs WHERE state = 'pending' ORDER BY job_id FOR UPDATE SKIP LOCKED LIMIT 1`).Scan(&id); err != nil {
			tx.Rollback()
			t.Fatalf("claim: %v", err)
		}
		return id, tx
	}

	id1, tx1 := claim()
	defer tx1.Rollback()
	id2, tx2 := claim() // must skip tx1's locked row
	defer tx2.Rollback()
	if id1 == id2 {
		t.Fatalf("two claimers got the same job %d (SKIP LOCKED failed)", id1)
	}
}

// TestLeaseFenceNoConflict proves the design reason lease and fence live in SEPARATE rows/tables:
// a heartbeat (FOR UPDATE on lease) and a fenced anchor (FOR SHARE on fence) for the SAME shard do
// not block each other — a hot shard's fenced reads never starve its heartbeat.
func TestLeaseFenceNoConflict(t *testing.T) {
	dsn := dsnOrSkip(t)
	ctx := context.Background()
	if err := MigrateUp(ctx, dsn); err != nil {
		t.Fatalf("up: %v", err)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const shard = 7
	if _, err := db.Exec(
		`INSERT INTO gate_shard_lease(shard_id, owner_id, epoch, heartbeat_seq, expires_at)
		 VALUES ($1, 'o', 1, 1, now() + interval '1 minute')
		 ON CONFLICT (shard_id) DO NOTHING`, shard); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO gate_shard_fence(shard_id, owner_id, epoch) VALUES ($1, 'o', 1)
		 ON CONFLICT (shard_id) DO NOTHING`, shard); err != nil {
		t.Fatal(err)
	}

	// tx1 holds FOR SHARE on the fence row and stays open.
	tx1, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback()
	if _, err := tx1.Exec(`SELECT 1 FROM gate_shard_fence WHERE shard_id = $1 FOR SHARE`, shard); err != nil {
		t.Fatalf("tx1 FOR SHARE fence: %v", err)
	}

	// tx2 takes FOR UPDATE on the lease row with a short timeout: a conflict would surface as a timeout.
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback()
	if _, err := tx2.Exec(`SET LOCAL statement_timeout = '3s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx2.Exec(`SELECT 1 FROM gate_shard_lease WHERE shard_id = $1 FOR UPDATE`, shard); err != nil {
		t.Fatalf("lease heartbeat blocked by fence FOR SHARE (separation broken): %v", err)
	}
}

// TestConcurrentMigrate proves the goose Postgres session-advisory-lock locker serializes concurrent
// operator startups: two MigrateUp calls race on an empty DB, both succeed (one migrates, the other
// waits then finds head), and the final version is the head.
func TestConcurrentMigrate(t *testing.T) {
	dsn := dsnOrSkip(t)
	ctx := context.Background()
	if err := MigrateDownTo(ctx, dsn, 0); err != nil {
		t.Fatalf("down to 0: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = MigrateUp(ctx, dsn)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate %d failed: %v", i, err)
		}
	}
	v, err := Version(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if v != 5 {
		t.Fatalf("want head version 5 after concurrent migrate, got %d", v)
	}
}
