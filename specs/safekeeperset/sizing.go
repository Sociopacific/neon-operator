// Package safekeeperset materializes a SafekeeperSet pool into per-member StatefulSets (§3.2/§3.6).
// Each member is a single-pod STS with a distinct safekeeper ID (quorum needs distinct IDs); the
// proven singular-safekeeper spec generators are reused per member, varying only the ID and the
// formula-computed PVC size.
package safekeeperset

import (
	"fmt"
	"hash/fnv"

	"k8s.io/apimachinery/pkg/api/resource"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// defaultPeakWriteRateBytesPerSecond is the §3.6 worked-example rate (10 MB/s) used when the spec
// does not declare peakWriteRateBytesPerSecond. The real SK-floor calibration is open (RFC §3.6 /
// P1.6: "SK-пол открыт, калибровка → P2.5") — this is a documented starting default, not a measured
// number, and an operator should set peakWriteRateBytesPerSecond from its own write profile.
const defaultPeakWriteRateBytesPerSecond int64 = 10 * 1024 * 1024

// DiskBytes computes the §3.6 minimum safekeeper disk:
//
//	disk >= peak_write_rate * s3OutageSurvivalSeconds * safetyFactor
//
// safetyFactorPercent is integer percent (150 = 1.5x). peakWriteRate defaults when unset.
func DiskBytes(spec v1alpha1.SafekeeperSetSpec) int64 {
	rate := defaultPeakWriteRateBytesPerSecond
	if spec.PeakWriteRateBytesPerSecond != nil && *spec.PeakWriteRateBytesPerSecond > 0 {
		rate = *spec.PeakWriteRateBytesPerSecond
	}
	survival := int64(spec.S3OutageSurvivalSeconds)
	sf := int64(spec.SafetyFactorPercent)
	if sf <= 0 {
		sf = 150
	}
	// rate(B/s) * survival(s) * sf/100
	return rate * survival * sf / 100
}

// DiskQuantity returns the PVC size string for a member: the larger of the §3.6 formula result and
// any explicit StorageConfig.Size (the explicit size acts as a floor/override, never a silent
// downgrade below the formula minimum). Rounded up to whole Gi for a clean PVC request.
func DiskQuantity(spec v1alpha1.SafekeeperSetSpec) string {
	formula := DiskBytes(spec)
	explicit := int64(0)
	if spec.StorageConfig.Size != "" {
		if q, err := resource.ParseQuantity(spec.StorageConfig.Size); err == nil {
			explicit = q.Value()
		}
	}
	want := formula
	if explicit > want {
		want = explicit
	}
	const gi = int64(1024 * 1024 * 1024)
	giCount := (want + gi - 1) / gi // ceil to Gi
	if giCount < 1 {
		giCount = 1
	}
	return fmt.Sprintf("%dGi", giCount)
}

// MemberID derives a stable, non-zero safekeeper ID for member idx of a set. Distinct IDs are
// required for quorum/identity; a fnv32 hash of "<set>-<idx>" keeps them deterministic and
// collision-resistant across pools. NOTE: a global ID allocator is a follow-up — hash collision with
// a hand-set singular Safekeeper.Spec.ID is vanishingly unlikely but not impossible (tracked).
func MemberID(setName string, idx int32) uint32 {
	h := fnv.New32a()
	_, _ = fmt.Fprintf(h, "%s-%d", setName, idx)
	id := h.Sum32()
	if id == 0 {
		id = 1
	}
	return id
}
