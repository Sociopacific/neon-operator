package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrl "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
)

// internalCASecretName is the operator-held internal CA (§6): the root from which per-compute leaf
// server certs (scoped to tenant/timeline/endpoint/component) are later issued at claim time. It is
// the load-bearing isolation invariant (§3.7) — proxy/pooler verify compute SANs against this CA
// (NEON_INTERNAL_CA_FILE, §2). Distinct from the front wildcard cert (§3.8, P2.4b).
func internalCASecretName(clusterName string) string {
	return fmt.Sprintf("cluster-%s-internal-ca", clusterName)
}

// caValidity is the internal CA lifetime. Long-lived (leaf certs are per-compute-session); rotation
// is a follow-up.
const caValidity = 10 * 365 * 24 * time.Hour

// isCACert reports whether der/PEM tls.crt holds a parseable, IsCA certificate. Guards against a
// pre-existing but empty/corrupt CA Secret being blindly trusted.
func isValidCASecret(s *corev1.Secret) bool {
	crt, ok := s.Data["tls.crt"]
	if !ok || len(crt) == 0 || len(s.Data["tls.key"]) == 0 {
		return false
	}
	block, _ := pem.Decode(crt)
	if block == nil {
		return false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	return err == nil && cert.IsCA
}

// reconcileInternalCA generates the operator's internal CA once and stores it in an immutable
// kubernetes.io/tls Secret (tls.crt + tls.key — a layout a cert-manager CA Issuer can consume later).
// Idempotent: a present, valid CA is left untouched; a present-but-invalid (empty/corrupt) Secret is
// replaced. Create tolerates AlreadyExists (the existence Get is cache-served and can lag a fresh
// Create during the bring-up event burst).
func (r *ClusterReconciler) reconcileInternalCA(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	log := logf.FromContext(ctx)
	name := internalCASecretName(cluster.Name)

	var existing corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Name: name, Namespace: cluster.Namespace}, &existing)
	switch {
	case err == nil && isValidCASecret(&existing):
		return nil
	case err == nil:
		// present but invalid — delete and regenerate (immutable Secret cannot be updated in place)
		log.Info("Internal CA secret is invalid; regenerating", "cluster", cluster.Name)
		if delErr := r.Delete(ctx, &existing); delErr != nil && !apierrors.IsNotFound(delErr) {
			return delErr
		}
	case !apierrors.IsNotFound(err):
		return err
	}
	log.Info("Generating internal CA for cluster", "cluster", cluster.Name)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate internal CA key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return fmt.Errorf("generate CA serial: %w", err)
	}
	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: fmt.Sprintf("neon-internal-ca-%s", cluster.Name)},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		// This CA only signs end-entity compute/pooler leaf certs — it must NOT be able to mint
		// subordinate CAs. pathLen=0 forbids any CA beneath it (leaf end-entity certs still allowed).
		MaxPathLen:     0,
		MaxPathLenZero: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return fmt.Errorf("self-sign internal CA: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal CA key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cluster.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":       name,
				"app.kubernetes.io/component":  "internal-ca",
				"app.kubernetes.io/managed-by": "neon-operator",
			},
		},
		Type: corev1.SecretTypeTLS,
		// Write-once trust anchor: immutable prevents silent Data overwrite by SSA/kubectl/restore.
		Immutable: ptr.To(true),
		Data:      map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM},
	}
	if err := ctrl.SetControllerReference(cluster, secret, r.Scheme); err != nil {
		return fmt.Errorf("set controller reference on internal CA: %w", err)
	}
	// Tolerate AlreadyExists: the existence Get above is cache-served and can lag a just-created
	// Secret during the bring-up event burst; a redundant Create must not fail the reconcile.
	if err := r.Create(ctx, secret); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}
