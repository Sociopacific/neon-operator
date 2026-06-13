package pgbouncer_test

import (
	"testing"

	"oltp.molnett.org/neon-operator/specs/pgbouncer"
	"oltp.molnett.org/neon-operator/test/fixtures"
	testutils "oltp.molnett.org/neon-operator/test/utils"
)

func TestSpecs(t *testing.T) {
	cluster := fixtures.NewCluster("test-cluster", "neon")
	const image = "neondatabase/compute-node-v17"

	cases := []struct {
		name string
		obj  any
	}{
		{"configmap", pgbouncer.ConfigMap(cluster)},
		{"deployment", pgbouncer.Deployment(cluster, image, "rev-123")},
		{"service", pgbouncer.Service(cluster)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testutils.AssertGolden(t, "testdata/"+tc.name+".yaml", tc.obj)
		})
	}
}
