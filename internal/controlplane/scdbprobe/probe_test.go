package scdbprobe

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// A connection failure is a (non-conformant) result framed for the placement DB, not a returned error.
func TestProbeConnectFailIsPlacementWorded(t *testing.T) {
	res := Probe(context.Background(), "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if res.Conformant {
		t.Fatal("an unreachable placement DB must be non-conformant")
	}
	if res.Reason != "ProbeFailed" {
		t.Fatalf("want Reason=ProbeFailed, got %q", res.Reason)
	}
	if !strings.Contains(res.Message, "storage-controller placement DB") {
		t.Fatalf("message should name the storage-controller placement DB (not the control-plane DB), got %q", res.Message)
	}
}

// harden must fail closed on TLS (default sslmode=require) when the BYO URI omits it, and must respect
// an explicit sslmode (incl. dev opt-out).
func TestHardenDefaultsTLS(t *testing.T) {
	cases := []struct {
		name, in, wantSSL string
	}{
		{"no sslmode → require", "postgres://u:p@h:5432/db", "require"},
		{"explicit disable kept", "postgres://u:p@h:5432/db?sslmode=disable", "disable"},
		{"explicit verify-full kept", "postgres://u:p@h:5432/db?sslmode=verify-full", "verify-full"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := harden(tc.in)
			u, err := url.Parse(got)
			if err != nil {
				t.Fatalf("harden produced unparseable dsn %q: %v", got, err)
			}
			if u.Query().Get("sslmode") != tc.wantSSL {
				t.Fatalf("sslmode = %q, want %q (from %q)", u.Query().Get("sslmode"), tc.wantSSL, got)
			}
			if u.Query().Get("application_name") != "neon-operator-scdbprobe" {
				t.Fatalf("application_name not tagged, got %q", got)
			}
		})
	}
}
