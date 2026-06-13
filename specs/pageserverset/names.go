// Package pageserverset materializes a PageserverSet pool (§3.2) into per-member StatefulSets. Each
// member is a single-pod STS with a distinct pageserver ID (the storage controller addresses members by
// node id); the proven singular-pageserver spec generators are reused per member, varying only the ID.
// Unlike SafekeeperSet there is no §3.6 disk-sizing formula — the PVC size is taken from StorageConfig
// directly, and pageservers do not form a quorum (a single member is valid).
package pageserverset

import (
	"fmt"
	"hash/fnv"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// MemberName is the synthetic singular-Pageserver name for member idx — a stable per-member identity the
// reused pageserver spec generators key their selector labels off.
func MemberName(set *v1alpha1.PageserverSet, idx int32) string {
	return fmt.Sprintf("%s-%d", set.Name, idx)
}

// MemberID derives a stable, non-zero pageserver ID for member idx of a set. Distinct IDs are required
// because the storage controller registers/addresses each pageserver by its node id; a fnv32 hash of
// "<set>-<idx>" keeps them deterministic and collision-resistant across pools.
//
// A fnv32 value is at most 10 decimal digits, which is deliberate: the reused singular generator names
// every child object "<cluster>-pageserver-<ID>" and the headless Service "...-headless", and a Service
// name is a DNS-1035 label hard-capped at 63 chars. A full uint64 fnv64a id (18-20 digits) would push
// the headless name past 63 for any cluster name >= ~23 chars and the API server would reject it,
// failing the ENTIRE pool. fnv32 keeps the worst case well inside the limit (matching SafekeeperSet) and
// also keeps the value positive when stored in storcon's int8 node_id column. NOTE: a global ID
// allocator is a follow-up — collision with a hand-set singular Pageserver.Spec.ID is vanishingly
// unlikely but not impossible (tracked, same as SafekeeperSet).
func MemberID(setName string, idx int32) uint64 {
	h := fnv.New32a()
	_, _ = fmt.Fprintf(h, "%s-%d", setName, idx)
	id := h.Sum32()
	if id == 0 {
		id = 1
	}
	return uint64(id)
}
