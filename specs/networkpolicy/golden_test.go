package networkpolicy_test

import (
	"testing"

	"oltp.molnett.org/neon-operator/specs/networkpolicy"
	"oltp.molnett.org/neon-operator/test/fixtures"
	testutils "oltp.molnett.org/neon-operator/test/utils"
)

func TestSpecs(t *testing.T) {
	cluster := fixtures.NewCluster("test-cluster", "neon")

	cases := []struct {
		name string
		obj  any
	}{
		{"broker", networkpolicy.Broker(cluster)},
		{"pageserver", networkpolicy.Pageserver(cluster)},
		{"safekeeper", networkpolicy.Safekeeper(cluster)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testutils.AssertGolden(t, "testdata/"+tc.name+".yaml", tc.obj)
		})
	}
}
