package safekeeperset

import (
	"testing"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

func spec(rate *int64, survival, sfPct int32, explicitSize string) v1alpha1.SafekeeperSetSpec {
	return v1alpha1.SafekeeperSetSpec{
		PeakWriteRateBytesPerSecond: rate,
		S3OutageSurvivalSeconds:     survival,
		SafetyFactorPercent:         sfPct,
		StorageConfig:               v1alpha1.StorageConfig{Size: explicitSize},
	}
}

func ptrI64(v int64) *int64 { return &v }

func TestDiskBytes(t *testing.T) {
	// explicit rate: 10 MB/s × 3600 × 1.5 = 56,623,104,000 bytes (§3.6 worked example ≈ 54 GB)
	got := DiskBytes(spec(ptrI64(10*1024*1024), 3600, 150, ""))
	if want := int64(10 * 1024 * 1024 * 3600 * 150 / 100); got != want {
		t.Fatalf("DiskBytes = %d, want %d", got, want)
	}
	// unset rate falls back to the documented default (10 MB/s)
	if d := DiskBytes(spec(nil, 3600, 150, "")); d != DiskBytes(spec(ptrI64(defaultPeakWriteRateBytesPerSecond), 3600, 150, "")) {
		t.Fatalf("unset rate did not use default: %d", d)
	}
	// zero safety factor defaults to 150
	if DiskBytes(spec(ptrI64(1000), 10, 0, "")) != DiskBytes(spec(ptrI64(1000), 10, 150, "")) {
		t.Fatal("zero safetyFactor must default to 150")
	}
}

func TestDiskQuantity(t *testing.T) {
	// formula ~52.73 GiB -> ceil to 53Gi
	if q := DiskQuantity(spec(ptrI64(10*1024*1024), 3600, 150, "")); q != "53Gi" {
		t.Fatalf("DiskQuantity = %q, want 53Gi", q)
	}
	// explicit floor larger than formula wins
	if q := DiskQuantity(spec(ptrI64(10*1024*1024), 3600, 150, "100Gi")); q != "100Gi" {
		t.Fatalf("DiskQuantity with larger explicit = %q, want 100Gi", q)
	}
	// explicit smaller than formula does NOT downgrade below the §3.6 minimum
	if q := DiskQuantity(spec(ptrI64(10*1024*1024), 3600, 150, "1Gi")); q != "53Gi" {
		t.Fatalf("DiskQuantity must not go below formula: %q, want 53Gi", q)
	}
	// never below 1Gi
	if q := DiskQuantity(spec(ptrI64(1), 1, 100, "")); q != "1Gi" {
		t.Fatalf("DiskQuantity floor = %q, want 1Gi", q)
	}
}

func TestMemberIDDistinctAndStable(t *testing.T) {
	a0, a1, a2 := MemberID("sks", 0), MemberID("sks", 1), MemberID("sks", 2)
	if a0 == 0 || a1 == 0 || a2 == 0 {
		t.Fatal("member IDs must be non-zero")
	}
	if a0 == a1 || a1 == a2 || a0 == a2 {
		t.Fatalf("member IDs must be distinct: %d %d %d", a0, a1, a2)
	}
	if MemberID("sks", 0) != a0 {
		t.Fatal("member ID must be stable")
	}
	if MemberID("other", 0) == a0 {
		t.Fatal("member ID must differ across sets")
	}
}
