// Package cpdbprobe implements the continuous conformance-probe for the BYO control-plane DB
// (§4.4): it connects to the CP-DB and checks the normative requirements — synchronous_commit,
// a synchronous replica (required under HA), and a round-trip latency sample — surfacing
// degradation of the customer's DBA contour as a NeonCluster condition + Prometheus metric before
// it turns into an incident. Heavy per-class p99 profiling stays in the measurement harness (D.12);
// this runtime probe is a light synthetic check.
package cpdbprobe

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// failoverLagBudget bounds the replay lag of a synchronous standby before failover is considered
// not-ready (§4.4 failover ≤ 30s). A healthy sync standby normally shows near-zero lag.
const failoverLagBudget = 30 * time.Second

// Result is the outcome of one probe pass. Conformant=false means a hard violation. The HA fields
// distinguish the three sync-replication states (§4.4): no replication configured (non-HA, a
// warning), configured-and-healthy (conformant HA), and configured-but-no-standby (a hard
// violation — commits block).
type Result struct {
	Conformant            bool
	Reason                string // a utils.Reason* value
	Message               string
	SynchronousCommit     string
	SyncStandbyNames      string
	ConnectedSyncStandbys int
	MaxReplayLag          time.Duration
	PingLatency           time.Duration
}

// HASyncReplica reports whether at least one synchronous standby is connected (for metrics).
func (r Result) HASyncReplica() bool { return r.ConnectedSyncStandbys > 0 }

// DSN builds a libpq URL DSN from the control-plane DB secret's discrete fields. sslmode defaults
// to "require" (fail-closed): pgx's own default is "prefer", which silently falls back to cleartext
// against a BYO DB that doesn't enforce TLS — unacceptable for shipping CP credentials over the
// network. A dev/local DB can opt out with sslmode=disable in the secret.
func DSN(host, port, dbname, user, password, sslmode string) string {
	if port == "" {
		port = "5432"
	}
	if sslmode == "" {
		sslmode = "require"
	}
	q := url.Values{}
	q.Set("sslmode", sslmode)
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     host + ":" + port,
		Path:     "/" + dbname,
		RawQuery: q.Encode(),
	}
	return u.String()
}

// row is the minimal surface of pgx needed by check — lets tests drive it with a real *pgx.Conn.
type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Probe opens a short-lived connection and evaluates conformance. A connection failure is itself a
// (non-conformant) result, not a returned error — the caller turns the Result into a condition.
func Probe(ctx context.Context, dsn string) Result {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return Result{Conformant: false, Reason: "ProbeFailed", Message: fmt.Sprintf("cannot connect to control-plane DB: %v", err)}
	}
	defer conn.Close(ctx)
	return Check(ctx, conn)
}

// Check runs the conformance queries against an already-open connection.
func Check(ctx context.Context, q queryer) Result {
	var res Result

	if err := q.QueryRow(ctx, "SHOW synchronous_commit").Scan(&res.SynchronousCommit); err != nil {
		return Result{Conformant: false, Reason: "ProbeFailed", Message: fmt.Sprintf("SHOW synchronous_commit: %v", err)}
	}
	if err := q.QueryRow(ctx, "SHOW synchronous_standby_names").Scan(&res.SyncStandbyNames); err != nil {
		return Result{Conformant: false, Reason: "ProbeFailed", Message: fmt.Sprintf("SHOW synchronous_standby_names: %v", err)}
	}

	// One scan of pg_stat_replication gives both the connected sync-standby count and the worst
	// replay lag (failover readiness) — the §4.4 checks beyond synchronous_commit.
	var maxLagSec float64
	if err := q.QueryRow(ctx,
		`SELECT count(*), coalesce(max(extract(epoch from replay_lag)), 0)
		   FROM pg_stat_replication WHERE sync_state IN ('sync','quorum')`).Scan(&res.ConnectedSyncStandbys, &maxLagSec); err != nil {
		return Result{Conformant: false, Reason: "ProbeFailed", Message: fmt.Sprintf("query pg_stat_replication: %v", err)}
	}
	res.MaxReplayLag = time.Duration(maxLagSec * float64(time.Second))

	start := time.Now()
	var one int
	if err := q.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
		return Result{Conformant: false, Reason: "ProbeFailed", Message: fmt.Sprintf("ping SELECT 1: %v", err)}
	}
	res.PingLatency = time.Since(start)

	// Verdict (§4.4). Per-class p99 profiling stays in the measurement harness (D.12); this runtime
	// probe checks durability + sync-replication health + a latency sample.
	haExpected := strings.TrimSpace(res.SyncStandbyNames) != ""
	// on/remote_write/remote_apply all wait for the standby (when configured) and flush local WAL;
	// 'off' and 'local' do not provide the §4.4 durability the control plane's fencing/outbox needs.
	durable := res.SynchronousCommit == "on" || res.SynchronousCommit == "remote_write" || res.SynchronousCommit == "remote_apply"

	switch {
	case !durable:
		res.Conformant = false
		res.Reason = "NonConformant"
		res.Message = fmt.Sprintf("synchronous_commit=%q must be on/remote_write/remote_apply (§4.4): acknowledged writes carry fencing/heartbeat_seq/outbox/catalog and must not be lost", res.SynchronousCommit)
	case haExpected && res.ConnectedSyncStandbys == 0:
		// The dangerous state: sync replication configured but no standby connected → every COMMIT
		// blocks indefinitely. This is a HARD violation, not a benign non-HA instance.
		res.Conformant = false
		res.Reason = "NonConformant"
		res.Message = fmt.Sprintf("synchronous_standby_names=%q is set but 0 synchronous standbys are connected — COMMITs block indefinitely (§4.4)", res.SyncStandbyNames)
	case haExpected && res.MaxReplayLag > failoverLagBudget:
		res.Conformant = false
		res.Reason = "NonConformant"
		res.Message = fmt.Sprintf("synchronous standby replay lag %s exceeds the %s failover budget (§4.4)", res.MaxReplayLag, failoverLagBudget)
	case haExpected:
		res.Conformant = true
		res.Reason = "Conformant"
		res.Message = fmt.Sprintf("synchronous_commit=%s; %d synchronous standby(s) connected, max replay lag %s within budget", res.SynchronousCommit, res.ConnectedSyncStandbys, res.MaxReplayLag)
	default:
		// synchronous_standby_names empty → genuinely non-HA. Acceptable on M0 as a WARNING; a
		// synchronous replica is required for HA (§4.4).
		res.Conformant = true
		res.Reason = "Conformant"
		res.Message = fmt.Sprintf("synchronous_commit=%s; no synchronous replication configured — acceptable for a non-HA instance, required for HA (§4.4)", res.SynchronousCommit)
	}
	return res
}
