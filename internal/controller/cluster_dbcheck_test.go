package controller

import "testing"

func TestParsePostgresURI(t *testing.T) {
	cases := []struct {
		name, uri        string
		wantHost, wantPt string
		wantErr          bool
	}{
		{"full", "postgres://u:p@db.example:6543/cpdb", "db.example", "6543", false},
		{"default port", "postgres://u:p@db.example/cpdb", "db.example", "5432", false},
		{"postgresql scheme", "postgresql://u@host:5432/d", "host", "5432", false},
		{"no host", "postgres:///cpdb", "", "", true},
		{"garbage", "://::", "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ep, err := parsePostgresURI(tc.uri)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error for %q, got %v", tc.uri, ep)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ep.host != tc.wantHost || ep.port != tc.wantPt {
				t.Fatalf("got %s:%s, want %s:%s", ep.host, ep.port, tc.wantHost, tc.wantPt)
			}
		})
	}
}

func TestColocated(t *testing.T) {
	placement, err := parsePostgresURI("postgres://u:p@shared-pg:5432/storcon")
	if err != nil {
		t.Fatal(err)
	}

	same, _ := controlPlaneEndpoint("shared-pg", "5432")
	if !colocated(placement, same) {
		t.Fatal("same host:port must be colocated")
	}

	// default-port equivalence: placement has explicit 5432, CP omits port → defaults to 5432
	cpDefault, _ := controlPlaneEndpoint("shared-pg", "")
	if !colocated(placement, cpDefault) {
		t.Fatal("explicit 5432 and defaulted port must be colocated")
	}

	diffHost, _ := controlPlaneEndpoint("cp-pg", "5432")
	if colocated(placement, diffHost) {
		t.Fatal("different host must not be colocated")
	}

	diffPort, _ := controlPlaneEndpoint("shared-pg", "6543")
	if colocated(placement, diffPort) {
		t.Fatal("different port must not be colocated")
	}
}

func TestControlPlaneEndpoint(t *testing.T) {
	if _, err := controlPlaneEndpoint("", "5432"); err == nil {
		t.Fatal("empty host must error")
	}
	ep, err := controlPlaneEndpoint("h", "")
	if err != nil {
		t.Fatal(err)
	}
	if ep.port != "5432" {
		t.Fatalf("want default port 5432, got %s", ep.port)
	}
}
