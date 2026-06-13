package networkpolicy_test

import (
	"sort"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"

	"oltp.molnett.org/neon-operator/specs/networkpolicy"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

// admitted returns the set of source identities the ingress rule listing `port` admits: molnett
// component values ("compute"/"pageserver"/"safekeeper") and "app:<name>" for app.kubernetes.io/name
// selectors. It fails if no rule lists the port, or if any peer is an unscoped (all-pods) selector.
// This asserts the allowlist's actual (src, dst-port) tuples — coverage a byte-pinned golden cannot give.
func admitted(t *testing.T, np *networkingv1.NetworkPolicy, port int32) []string {
	t.Helper()
	for _, rule := range np.Spec.Ingress {
		listsPort := false
		for _, p := range rule.Ports {
			if p.Port != nil && p.Port.IntVal == port {
				listsPort = true
			}
		}
		if !listsPort {
			continue
		}
		var got []string
		for _, peer := range rule.From {
			sel := peer.PodSelector
			if sel == nil || (len(sel.MatchLabels) == 0 && len(sel.MatchExpressions) == 0) {
				t.Fatalf("port %d: an empty/all-pods peer selector would over-admit", port)
			}
			if v, ok := sel.MatchLabels["molnett.org/component"]; ok {
				got = append(got, v)
			}
			if v, ok := sel.MatchLabels["app.kubernetes.io/name"]; ok {
				got = append(got, "app:"+v)
			}
			for _, req := range sel.MatchExpressions {
				if req.Key == "molnett.org/component" && req.Operator == "In" {
					got = append(got, req.Values...)
				}
			}
		}
		sort.Strings(got)
		return got
	}
	t.Fatalf("no ingress rule admits port %d", port)
	return nil
}

func eqSet(t *testing.T, name string, got, want []string) {
	t.Helper()
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("%s: admitted %v, want %v", name, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: admitted %v, want %v", name, got, want)
		}
	}
}

func TestAllowlistMatrix(t *testing.T) {
	c := fixtures.NewCluster("test-cluster", "neon")
	const storcon = "app:test-cluster-storage-controller"

	ps := networkpolicy.Pageserver(c)
	eqSet(t, "pageserver:6400(page reads)", admitted(t, ps, 6400), []string{"compute"})
	eqSet(t, "pageserver:9898(http mgmt)", admitted(t, ps, 9898), []string{storcon})

	sk := networkpolicy.Safekeeper(c)
	eqSet(t, "safekeeper:5454(WAL)", admitted(t, sk, 5454), []string{"compute", "pageserver", "safekeeper"})
	// 7676 must admit storcon (timeline mgmt) AND safekeeper peers (pull_timeline) — the review's HIGH.
	eqSet(t, "safekeeper:7676(http)", admitted(t, sk, 7676), []string{"safekeeper", storcon})

	br := networkpolicy.Broker(c)
	eqSet(t, "broker:50051(grpc)", admitted(t, br, 50051), []string{"pageserver", "safekeeper"})
}
