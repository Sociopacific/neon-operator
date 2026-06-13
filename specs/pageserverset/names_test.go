package pageserverset

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/specs/pageserver"
)

func newSet(name string) *v1alpha1.PageserverSet {
	return &v1alpha1.PageserverSet{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

// TestMemberHeadlessServiceNameFitsDNSLabel locks the §HIGH-1 fix: a Service name is a DNS-1035 label
// capped at 63 chars, and the reused singular generator names the headless Service
// "<cluster>-pageserver-<MemberID>-headless". A full uint64 fnv64a id (18-20 digits) overflows this for
// any cluster name >= ~23 chars and the API server rejects it, failing the WHOLE pool; fnv32 (<=10
// digits) keeps even a 32-char cluster name within the limit.
func TestMemberHeadlessServiceNameFitsDNSLabel(t *testing.T) {
	const dns1035LabelMax = 63
	set := &v1alpha1.PageserverSet{
		ObjectMeta: metav1.ObjectMeta{Name: "pool"},
		Spec:       v1alpha1.PageserverSetSpec{Cluster: strings.Repeat("c", 32)}, // 32 + "-pageserver-" + 10-digit id + "-headless" == 63
	}
	for idx := int32(0); idx < 64; idx++ {
		member := MemberPageserver(set, idx)
		if hn := pageserver.HeadlessName(member); len(hn) > dns1035LabelMax {
			t.Fatalf("member %d headless Service name %q is %d chars (> %d DNS-1035 label limit)", idx, hn, len(hn), dns1035LabelMax)
		}
	}
}

func TestMemberIDDistinctAndStable(t *testing.T) {
	seen := map[uint64]int32{}
	for idx := int32(0); idx < 16; idx++ {
		id := MemberID("ps-pool", idx)
		if id == 0 {
			t.Fatalf("member %d: ID must be non-zero", idx)
		}
		if other, dup := seen[id]; dup {
			t.Fatalf("member %d collides with member %d (both ID %d)", idx, other, id)
		}
		seen[id] = idx
		// stable across calls
		if again := MemberID("ps-pool", idx); again != id {
			t.Fatalf("member %d: ID not stable: %d vs %d", idx, id, again)
		}
	}
	// distinct across pools for the same idx
	if MemberID("pool-a", 0) == MemberID("pool-b", 0) {
		t.Fatalf("distinct pools must yield distinct member-0 IDs")
	}
}

func TestMemberName(t *testing.T) {
	if got := MemberName(newSet("ps-pool"), 2); got != "ps-pool-2" {
		t.Fatalf("MemberName = %q, want ps-pool-2", got)
	}
}
