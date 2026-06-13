package cpdbprobe

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// fakeRow / fakeQ drive CheckProfiled deterministically without a real Postgres, so the verdict logic
// and the profile-specific wording are unit-tested in `make test` (the integration tests above need a
// live DB and skip).
type fakeRow struct{ vals []any }

func (r fakeRow) Scan(dest ...any) error {
	for i := range dest {
		switch d := dest[i].(type) {
		case *string:
			*d = r.vals[i].(string)
		case *int:
			*d = r.vals[i].(int)
		case *float64:
			*d = r.vals[i].(float64)
		}
	}
	return nil
}

type fakeQ struct {
	commit  string
	standby string
	count   int
	lag     float64
}

func (q fakeQ) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "synchronous_commit"):
		return fakeRow{vals: []any{q.commit}}
	case strings.Contains(sql, "synchronous_standby_names"):
		return fakeRow{vals: []any{q.standby}}
	case strings.Contains(sql, "pg_stat_replication"):
		return fakeRow{vals: []any{q.count, q.lag}}
	default: // SELECT 1
		return fakeRow{vals: []any{1}}
	}
}

func TestCheckProfiledHonorsProfile(t *testing.T) {
	ctx := context.Background()
	placement := Profile{DB: "placement DB", SpecRef: "§8.2", AckWritesCarry: "generation numbers"}

	// synchronous_commit=off → non-conformant, message carries the PROFILE's framing.
	off := CheckProfiled(ctx, fakeQ{commit: "off"}, placement)
	if off.Conformant {
		t.Fatal("synchronous_commit=off must be non-conformant")
	}
	if !strings.Contains(off.Message, "§8.2") || !strings.Contains(off.Message, "generation numbers") {
		t.Fatalf("placement profile must frame the message, got %q", off.Message)
	}

	// Same input with CPProfile must reproduce the original §4.4 wording (P2.2b behavior unchanged).
	offCP := CheckProfiled(ctx, fakeQ{commit: "off"}, CPProfile)
	if !strings.Contains(offCP.Message, "§4.4") || !strings.Contains(offCP.Message, "fencing/heartbeat_seq/outbox/catalog") {
		t.Fatalf("CPProfile must reproduce §4.4 wording, got %q", offCP.Message)
	}

	// commit=on, no standby names → conformant (non-HA warning).
	if r := CheckProfiled(ctx, fakeQ{commit: "on"}, placement); !r.Conformant {
		t.Fatalf("commit=on standalone should be conformant, got %q", r.Message)
	}
	// HA configured (standby_names set) but 0 connected standbys → hard violation.
	if r := CheckProfiled(ctx, fakeQ{commit: "on", standby: "*", count: 0}, placement); r.Conformant {
		t.Fatal("synchronous_standby_names set with 0 standbys must be non-conformant")
	}
	// HA configured, standby connected, lag within budget → conformant.
	if r := CheckProfiled(ctx, fakeQ{commit: "on", standby: "*", count: 1, lag: 1}, placement); !r.Conformant {
		t.Fatalf("healthy HA should be conformant, got %q", r.Message)
	}
}
