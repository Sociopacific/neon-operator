// Package frontcert generates the cert-manager Certificate for the proxy fleet's wildcard front TLS
// (§3.8). It is emitted only in cert-manager mode (RouterFleet.tls domain + issuerRef set); in BYO
// mode (certSecretRef alone) no Certificate is produced. The Certificate is rendered as an
// unstructured cert-manager.io/v1 object so the operator does not depend on the cert-manager Go types;
// it is reconciled when the proxy fleet deploys (P4.1).
package frontcert

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"oltp.molnett.org/neon-operator/api/v1alpha1"
)

// front-cert lifetime ≤ 90 days (§3.8): 90d duration, renew 30d before expiry.
const (
	certDuration    = "2160h" // 90d
	certRenewBefore = "720h"  // 30d
)

// CertificateName is the cert-manager Certificate object name for a RouterFleet.
func CertificateName(routerFleetName string) string {
	return routerFleetName + "-front-tls"
}

// Certificate builds the cert-manager Certificate for the RouterFleet's wildcard front TLS, or nil
// when the fleet is not in cert-manager mode (no domain/issuerRef — BYO or unconfigured).
func Certificate(rf *v1alpha1.RouterFleet) *unstructured.Unstructured {
	tls := rf.Spec.TLS
	if tls.Domain == "" || tls.IssuerRef == nil || tls.CertSecretRef == nil || tls.CertSecretRef.Name == "" {
		return nil
	}
	wildcard := fmt.Sprintf("*.%s", tls.Domain)
	kind := tls.IssuerRef.Kind
	if kind == "" {
		kind = "ClusterIssuer"
	}

	u := &unstructured.Unstructured{}
	u.SetAPIVersion("cert-manager.io/v1")
	u.SetKind("Certificate")
	u.SetName(CertificateName(rf.Name))
	u.SetNamespace(rf.Namespace)
	u.SetLabels(map[string]string{"app.kubernetes.io/name": rf.Name, "app.kubernetes.io/component": "front-tls"})
	u.Object["spec"] = map[string]any{
		"secretName":  tls.CertSecretRef.Name,
		"dnsNames":    []any{wildcard}, // SAN only; commonName omitted (ignored by modern TLS, 64-byte CN footgun)
		"duration":    certDuration,
		"renewBefore": certRenewBefore,
		"privateKey":  map[string]any{"algorithm": "ECDSA", "size": int64(256), "rotationPolicy": "Always"},
		// Explicit usages REPLACE cert-manager's defaults — list all three a TLS server needs, so
		// non-ACME (CA/SelfSigned) issuers that honor the CSR usages still mint a usable server cert.
		"usages": []any{"digital signature", "key encipherment", "server auth"},
		"issuerRef": map[string]any{
			"name":  tls.IssuerRef.Name,
			"kind":  kind,
			"group": "cert-manager.io",
		},
	}
	return u
}
