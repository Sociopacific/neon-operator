package controller

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

var _ = Describe("Internal CA (PKI sync-wave)", func() {
	const clusterName = "cluster-pki"
	var namespace string

	BeforeEach(func() {
		namespace = newTestNamespace()
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewStorcondDBSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())
	})

	AfterEach(func() {
		cluster := &neonv1alpha1.Cluster{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, cluster); err == nil {
			Expect(k8sClient.Delete(ctx, cluster)).To(Succeed())
		}
	})

	It("generates a valid self-signed internal CA secret owned by the cluster", func() {
		secretName := "cluster-" + clusterName + "-internal-ca"
		secret := &corev1.Secret{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: secretName, Namespace: namespace}, secret)).To(Succeed())
			g.Expect(secret.Type).To(Equal(corev1.SecretTypeTLS))
			g.Expect(secret.Data).To(HaveKey("tls.crt"))
			g.Expect(secret.Data).To(HaveKey("tls.key"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// tls.crt parses as a CA cert
		block, _ := pem.Decode(secret.Data["tls.crt"])
		Expect(block).ToNot(BeNil())
		cert, err := x509.ParseCertificate(block.Bytes)
		Expect(err).ToNot(HaveOccurred())
		Expect(cert.IsCA).To(BeTrue())
		Expect(cert.BasicConstraintsValid).To(BeTrue())
		Expect(cert.KeyUsage & x509.KeyUsageCertSign).ToNot(BeZero())
		Expect(cert.Subject.CommonName).To(Equal("neon-internal-ca-" + clusterName))
		Expect(cert.NotAfter).To(BeTemporally(">", time.Now().AddDate(9, 0, 0)))

		// tls.key parses as an ECDSA private key
		kblock, _ := pem.Decode(secret.Data["tls.key"])
		Expect(kblock).ToNot(BeNil())
		key, err := x509.ParsePKCS8PrivateKey(kblock.Bytes)
		Expect(err).ToNot(HaveOccurred())
		_, ok := key.(*ecdsa.PrivateKey)
		Expect(ok).To(BeTrue())

		// owner-referenced to the cluster (GC)
		Expect(secret.OwnerReferences).ToNot(BeEmpty())
		Expect(secret.OwnerReferences[0].Kind).To(Equal("Cluster"))
	})

	It("regenerates a present-but-invalid CA secret and keeps reconcile error-free", func() {
		const cn = "cluster-pki-bad"
		// pre-seed a structurally-invalid CA secret (garbage tls.crt) before the cluster exists
		bad := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-" + cn + "-internal-ca", Namespace: namespace},
			Data:       map[string][]byte{"tls.crt": []byte("not-a-cert"), "tls.key": []byte("x")},
		}
		Expect(k8sClient.Create(ctx, bad)).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(cn, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewStorcondDBSecret(cn, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(cn, namespace))).To(Succeed())

		// the invalid secret is replaced by a valid self-signed CA
		Eventually(func(g Gomega) {
			s := &corev1.Secret{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "cluster-" + cn + "-internal-ca", Namespace: namespace}, s)).To(Succeed())
			block, _ := pem.Decode(s.Data["tls.crt"])
			g.Expect(block).ToNot(BeNil())
			cert, err := x509.ParseCertificate(block.Bytes)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(cert.IsCA).To(BeTrue())
			g.Expect(cert.MaxPathLenZero).To(BeTrue()) // pathLen=0: cannot mint sub-CAs
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		cluster := &neonv1alpha1.Cluster{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: cn, Namespace: namespace}, cluster); err == nil {
			Expect(k8sClient.Delete(ctx, cluster)).To(Succeed())
		}
	})

	It("does not regenerate the CA on a subsequent reconcile (idempotent)", func() {
		secretName := "cluster-" + clusterName + "-internal-ca"
		secret := &corev1.Secret{}
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: secretName, Namespace: namespace}, secret)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
		firstCert := secret.Data["tls.crt"]

		// poke a reconcile by touching the cluster
		cluster := &neonv1alpha1.Cluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, cluster)).To(Succeed())
		if cluster.Labels == nil {
			cluster.Labels = map[string]string{}
		}
		cluster.Labels["poke"] = "1"
		Expect(k8sClient.Update(ctx, cluster)).To(Succeed())

		Consistently(func(g Gomega) {
			s := &corev1.Secret{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: secretName, Namespace: namespace}, s)).To(Succeed())
			g.Expect(s.Data["tls.crt"]).To(Equal(firstCert))
		}, 2*time.Second, 200*time.Millisecond).Should(Succeed())
	})
})
