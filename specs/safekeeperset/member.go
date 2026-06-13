package safekeeperset

import (
	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// MemberSafekeeper synthesizes the singular Safekeeper that describes member idx of a SafekeeperSet,
// so the proven specs/safekeeper generators (StatefulSet/Service/HeadlessService) can be reused
// verbatim. The synthetic object is never persisted — it only carries the member's identity (a
// distinct ID for quorum), the set's cluster/bucket/fuse, and the formula-computed PVC size. The
// resulting child objects are owner-referenced to the SafekeeperSet by the reconciler, not to this.
func MemberSafekeeper(set *v1alpha1.SafekeeperSet, idx int32) *v1alpha1.Safekeeper {
	sk := &v1alpha1.Safekeeper{}
	sk.Name = MemberName(set, idx)
	sk.Namespace = set.Namespace
	sk.Spec = v1alpha1.SafekeeperSpec{
		ID:                        MemberID(set.Name, idx),
		Cluster:                   set.Spec.Cluster,
		BucketCredentialsSecret:   set.Spec.BucketCredentialsSecret,
		MaxTimelineDiskUsageBytes: set.Spec.MaxTimelineDiskUsageBytes,
		StorageConfig: v1alpha1.StorageConfig{
			StorageClass: set.Spec.StorageConfig.StorageClass,
			Size:         DiskQuantity(set.Spec), // §3.6 computed size (>= explicit floor)
		},
	}
	return sk
}
