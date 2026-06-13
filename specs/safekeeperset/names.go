package safekeeperset

import (
	"fmt"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// MemberName is the synthetic singular-Safekeeper name for member idx — a stable per-member identity
// the reused safekeeper spec generators key their object names off.
func MemberName(set *v1alpha1.SafekeeperSet, idx int32) string {
	return fmt.Sprintf("%s-%d", set.Name, idx)
}
