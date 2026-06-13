package frontcert_test

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/specs/frontcert"
	testutils "oltp.molnett.org/neon-operator/test/utils"
)

func TestCertificateGolden(t *testing.T) {
	rf := &v1alpha1.RouterFleet{}
	rf.Name = "test-cluster-router"
	rf.Namespace = "neon"
	rf.Spec.Cluster = "test-cluster"
	rf.Spec.TLS = v1alpha1.RouterTLS{
		CertSecretRef: &corev1.SecretReference{Name: "front-tls", Namespace: "neon"},
		Domain:        "db.example.com",
		IssuerRef:     &v1alpha1.RouterCertIssuerRef{Name: "neon-acme", Kind: "ClusterIssuer"},
	}

	cert := frontcert.Certificate(rf)
	if cert == nil {
		t.Fatal("expected a Certificate in cert-manager mode, got nil")
	}
	testutils.AssertGolden(t, "testdata/certificate.yaml", cert.Object)
}

func TestCertificateNilWhenBYO(t *testing.T) {
	// BYO mode: certSecretRef only, no domain/issuerRef -> no Certificate emitted.
	rf := &v1alpha1.RouterFleet{}
	rf.Name = "byo"
	rf.Spec.TLS = v1alpha1.RouterTLS{CertSecretRef: &corev1.SecretReference{Name: "byo-tls"}}
	if frontcert.Certificate(rf) != nil {
		t.Fatal("BYO mode must not emit a Certificate")
	}

	// fully unconfigured TLS -> nil
	if frontcert.Certificate(&v1alpha1.RouterFleet{}) != nil {
		t.Fatal("unconfigured TLS must not emit a Certificate")
	}
}
