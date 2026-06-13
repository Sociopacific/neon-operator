package cpdbprobe

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Integration test: needs a real Postgres. Set CPDB_TEST_DSN, e.g.
//
//	CPDB_TEST_DSN='postgres://postgres:test@127.0.0.1:55433/cpdb?sslmode=disable'
//
// Skips otherwise (not run in `make test`).
func dsnOrSkip(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("CPDB_TEST_DSN")
	if dsn == "" {
		t.Skip("CPDB_TEST_DSN not set — skipping CP-DB probe integration test")
	}
	return dsn
}

func TestProbeConformant(t *testing.T) {
	dsn := dsnOrSkip(t)
	res := Probe(context.Background(), dsn)
	if !res.Conformant {
		t.Fatalf("default standalone postgres should be conformant, got reason=%s msg=%q", res.Reason, res.Message)
	}
	if res.SynchronousCommit != "on" {
		t.Fatalf("want synchronous_commit on, got %q", res.SynchronousCommit)
	}
	// standalone test instance: no synchronous_standby_names, no connected standbys
	if res.ConnectedSyncStandbys != 0 {
		t.Fatalf("did not expect a sync standby on a standalone test instance, got %d", res.ConnectedSyncStandbys)
	}
	if res.HASyncReplica() {
		t.Fatal("HASyncReplica should be false standalone")
	}
	if res.PingLatency <= 0 {
		t.Fatalf("ping latency should be measured, got %v", res.PingLatency)
	}
}

func TestCheckNonConformantSyncCommitOff(t *testing.T) {
	dsn := dsnOrSkip(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	if _, err := conn.Exec(ctx, "SET synchronous_commit = off"); err != nil {
		t.Fatal(err)
	}
	res := Check(ctx, conn)
	if res.Conformant {
		t.Fatal("synchronous_commit=off must be non-conformant")
	}
	if res.SynchronousCommit != "off" {
		t.Fatalf("want observed synchronous_commit off, got %q", res.SynchronousCommit)
	}
}

func TestCheckRemoteApplyConformant(t *testing.T) {
	dsn := dsnOrSkip(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	// remote_apply is STRONGER than 'on' — must be accepted as conformant.
	if _, err := conn.Exec(ctx, "SET synchronous_commit = remote_apply"); err != nil {
		t.Fatal(err)
	}
	res := Check(ctx, conn)
	if !res.Conformant {
		t.Fatalf("synchronous_commit=remote_apply (stronger than on) must be conformant, got %q", res.Message)
	}
}

// TestCheckSyncConfiguredNoStandby is the critical case: synchronous_standby_names is set but no
// standby is connected, so COMMITs block — this MUST be non-conformant (not a benign non-HA box).
func TestCheckSyncConfiguredNoStandby(t *testing.T) {
	dsn := dsnOrSkip(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	if _, err := admin.Exec(ctx, "ALTER SYSTEM SET synchronous_standby_names = 'FIRST 1 (s1,s2)'"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "SELECT pg_reload_conf()"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = admin.Exec(ctx, "ALTER SYSTEM RESET synchronous_standby_names")
		_, _ = admin.Exec(ctx, "SELECT pg_reload_conf()")
	}()

	// fresh connection so it observes the reloaded GUC
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	res := Check(ctx, conn)
	if res.Conformant {
		t.Fatalf("sync replication configured with 0 standbys must be NON-conformant, got conformant msg=%q", res.Message)
	}
	if res.SyncStandbyNames == "" {
		t.Fatalf("expected synchronous_standby_names to be observed, got empty")
	}
	if res.ConnectedSyncStandbys != 0 {
		t.Fatalf("expected 0 connected standbys, got %d", res.ConnectedSyncStandbys)
	}
}

func TestProbeUnreachable(t *testing.T) {
	res := Probe(context.Background(), "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	if res.Conformant {
		t.Fatal("unreachable DB must not be conformant")
	}
	if res.Reason != "ProbeFailed" {
		t.Fatalf("want ProbeFailed, got %s", res.Reason)
	}
}

func TestDSN(t *testing.T) {
	got := DSN("h", "6543", "cpdb", "u", "p@ss/word", "")
	want := "postgres://u:p%40ss%2Fword@h:6543/cpdb?sslmode=require"
	if got != want {
		t.Fatalf("DSN got %q want %q", got, want)
	}
	// default port when empty; explicit sslmode honored
	if d := DSN("h", "", "db", "u", "p", "disable"); d != "postgres://u:p@h:5432/db?sslmode=disable" {
		t.Fatalf("DSN got %q", d)
	}
}
