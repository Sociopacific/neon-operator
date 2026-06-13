package pageserverset

import (
	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// MemberPageserver synthesizes the singular Pageserver that describes member idx of a PageserverSet, so
// the proven specs/pageserver generators (StatefulSet/Service/HeadlessService/ConfigMap) can be reused
// verbatim. The synthetic object is never persisted — it only carries the member's identity (a distinct
// ID, used both for the object names <cluster>-pageserver-<ID> and the registered node id), the set's
// cluster/bucket, and the (un-computed) PVC size from StorageConfig. The resulting child objects are
// owner-referenced to the PageserverSet by the reconciler, not to this.
func MemberPageserver(set *v1alpha1.PageserverSet, idx int32) *v1alpha1.Pageserver {
	ps := &v1alpha1.Pageserver{}
	ps.Name = MemberName(set, idx)
	ps.Namespace = set.Namespace
	ps.Spec = v1alpha1.PageserverSpec{
		ID:                      MemberID(set.Name, idx),
		Cluster:                 set.Spec.Cluster,
		BucketCredentialsSecret: set.Spec.BucketCredentialsSecret,
		StorageConfig:           set.Spec.StorageConfig,
	}
	return ps
}
