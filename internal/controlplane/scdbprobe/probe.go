// Package scdbprobe is the conformance-probe for the BYO storage-controller placement DB (§8.2). It
// reuses the generic durability/HA conformance engine (cpdbprobe.CheckProfiled) against the placement DB,
// which the RFC requires to be durable because it holds the pageserver generation numbers: losing a
// committed generation on a crash or backup-restore lets a stale attachment win an S3 generation race
// (§8 failure mode 13). The verdict logic is identical to the control-plane DB probe (§4.4) — only the
// condition wording differs.
package scdbprobe

import (
	"context"
	"net/url"

	"oltp.molnett.org/neon-operator/internal/controlplane/cpdbprobe"
)

// placementProfile frames the §8.2 durability requirement for the conformance condition messages. The
// check itself (synchronous_commit durability + a synchronous replica under HA + failover-lag budget) is
// NECESSARY but NOT sufficient for §8 failure mode 13: it verifies the "synchronous replica when HA"
// protection from RFC line 523, while the other mode-13 protections (PITR, generation-rollback detection
// via watermark §4.3, attach-issuance quarantine, D.16) are separate, deferred concerns. The condition
// must therefore not be read as "mode-13 protected".
var placementProfile = cpdbprobe.Profile{
	DB:             "storage-controller placement DB",
	SpecRef:        "§8.2",
	AckWritesCarry: "pageserver generation numbers (data safety)",
}

// Probe opens a short-lived connection to the placement DB and evaluates conformance, returning a
// cpdbprobe.Result framed for the placement DB. A connection failure is itself a (non-conformant)
// result, not a returned error — the caller turns the Result into a condition.
func Probe(ctx context.Context, dsn string) cpdbprobe.Result {
	return cpdbprobe.ProbeProfiled(ctx, harden(dsn), placementProfile)
}

// harden defaults the BYO placement-DB URI to fail-closed TLS and tags the probe connection. Unlike the
// CP-DB probe (which builds its DSN via cpdbprobe.DSN and forces sslmode=require), the placement DB is a
// single BYO URI; pgx defaults an absent sslmode to "prefer", which silently falls back to cleartext —
// unacceptable for shipping DB credentials over the network. A dev DB can opt out with sslmode=disable.
func harden(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn // let pgx.Connect surface the parse failure as a (non-conformant) ProbeFailed
	}
	q := u.Query()
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "require")
	}
	if q.Get("application_name") == "" {
		q.Set("application_name", "neon-operator-scdbprobe")
	}
	u.RawQuery = q.Encode()
	return u.String()
}
