package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
)

// probesActive must be true whenever EITHER BYO DB is declared — in particular for the canonical cluster
// that declares only the (required) placement DB and no CP-DB, so its placement conformance-probe keeps
// requeuing instead of running exactly once.
func TestProbesActive(t *testing.T) {
	cpSel := &corev1.SecretReference{Name: "cp"}
	scSel := &corev1.SecretKeySelector{Key: "uri"}

	cases := []struct {
		name string
		cp   *corev1.SecretReference
		sc   *corev1.SecretKeySelector
		want bool
	}{
		{"placement-only (canonical)", nil, scSel, true},
		{"cp-only", cpSel, nil, true},
		{"both", cpSel, scSel, true},
		{"neither", nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &neonv1alpha1.Cluster{}
			c.Spec.ControlPlaneDatabaseSecret = tc.cp
			c.Spec.StorageControllerDatabaseSecret = tc.sc
			if got := probesActive(c); got != tc.want {
				t.Fatalf("probesActive = %v, want %v", got, tc.want)
			}
		})
	}
}
