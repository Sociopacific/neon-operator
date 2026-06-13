package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
)

func validRouterFleet(name, namespace string) *neonv1alpha1.RouterFleet {
	return &neonv1alpha1.RouterFleet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       neonv1alpha1.RouterFleetSpec{Cluster: "my-cluster"},
	}
}

func validPoolerFleet(name, namespace string) *neonv1alpha1.PoolerFleet {
	return &neonv1alpha1.PoolerFleet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       neonv1alpha1.PoolerFleetSpec{Cluster: "my-cluster"},
	}
}

var _ = Describe("RouterFleet / PoolerFleet CEL validation", func() {
	var namespace string

	BeforeEach(func() { namespace = newTestNamespace() })

	It("accepts a valid RouterFleet and applies upstream cache/lock defaults (E.1)", func() {
		rf := validRouterFleet("rf-valid", namespace)
		Expect(k8sClient.Create(ctx, rf)).To(Succeed())
		got := &neonv1alpha1.RouterFleet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "rf-valid", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.Replicas).To(Equal(int32(2)))
		Expect(got.Spec.CplaneRequestTimeoutMillis).To(Equal(int32(1000)))
		Expect(got.Spec.ProjectInfoCache.Size).To(Equal(int32(10000)))
		Expect(got.Spec.ProjectInfoCache.TTLSeconds).To(Equal(int32(240)))
		Expect(got.Spec.NodeInfoCache.Size).To(Equal(int32(4000)))
		Expect(got.Spec.ConnectComputeLock.Shards).To(Equal(int32(64)))
		Expect(got.Spec.ConnectComputeLock.TimeoutMillis).To(Equal(int32(10)))
	})

	It("materializes E.1 cache/lock defaults even when the blocks are omitted on the wire", func() {
		// kubectl/Helm/GitOps path: omit the nested blocks entirely. default:={} on the parent
		// objects must make the API server materialize them so the leaf defaults fire (not zeros).
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("RouterFleet"))
		u.SetName("rf-omit")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{"cluster": "my-cluster"}, "spec")
		Expect(k8sClient.Create(ctx, u)).To(Succeed())

		got := &neonv1alpha1.RouterFleet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "rf-omit", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.ProjectInfoCache.Size).To(Equal(int32(10000)))
		Expect(got.Spec.NodeInfoCache.Size).To(Equal(int32(4000)))
		Expect(got.Spec.ConnectComputeLock.TimeoutMillis).To(Equal(int32(10)))
		Expect(got.Spec.CplaneRequestTimeoutMillis).To(Equal(int32(1000)))
	})

	It("accepts a valid PoolerFleet and defaults tier/provider/per-tenant (incl. omitted blocks)", func() {
		pf := validPoolerFleet("pf-valid", namespace)
		Expect(k8sClient.Create(ctx, pf)).To(Succeed())
		got := &neonv1alpha1.PoolerFleet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pf-valid", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.Tier).To(Equal("shared"))
		Expect(got.Spec.Provider).To(Equal("PgBouncer"))
		Expect(got.Spec.MaxInstancesPerNode).To(Equal(int32(100)))
		Expect(got.Spec.ClientIdleTimeoutSeconds).To(Equal(int32(86400)))

		// omitted perTenant block still materializes its three §5 cutoffs
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("PoolerFleet"))
		u.SetName("pf-omit")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{"cluster": "my-cluster"}, "spec")
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		got2 := &neonv1alpha1.PoolerFleet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pf-omit", Namespace: namespace}, got2)).To(Succeed())
		Expect(got2.Spec.PerTenant.MaxDbClientConnections).To(Equal(int32(1000)))
		Expect(got2.Spec.PerTenant.DefaultPoolSize).To(Equal(int32(20)))
	})

	It("rejects an out-of-enum PoolerFleet tier", func() {
		pf := validPoolerFleet("pf-tier", namespace)
		pf.Spec.Tier = "xxl"
		Expect(k8sClient.Create(ctx, pf)).ToNot(Succeed())
	})

	It("rejects an out-of-enum PoolerFleet provider", func() {
		pf := validPoolerFleet("pf-provider", namespace)
		pf.Spec.Provider = "Frobnicate"
		Expect(k8sClient.Create(ctx, pf)).ToNot(Succeed())
	})

	It("rejects an empty cluster reference on both fleets", func() {
		rf := validRouterFleet("rf-nocluster", namespace)
		rf.Spec.Cluster = ""
		Expect(k8sClient.Create(ctx, rf)).ToNot(Succeed())

		pf := validPoolerFleet("pf-nocluster", namespace)
		pf.Spec.Cluster = ""
		Expect(k8sClient.Create(ctx, pf)).ToNot(Succeed())
	})

	It("accepts BYO front TLS (certSecretRef alone) and rejects partial cert-manager mode", func() {
		// BYO: certSecretRef only — accepted
		byo := validRouterFleet("rf-byo", namespace)
		byo.Spec.TLS = neonv1alpha1.RouterTLS{CertSecretRef: &corev1.SecretReference{Name: "front-tls", Namespace: namespace}}
		Expect(k8sClient.Create(ctx, byo)).To(Succeed())

		// cert-manager mode missing issuerRef — rejected (all-or-nothing)
		bad := validRouterFleet("rf-cm-partial", namespace)
		bad.Spec.TLS = neonv1alpha1.RouterTLS{
			CertSecretRef: &corev1.SecretReference{Name: "front-tls", Namespace: namespace},
			Domain:        "db.example.com",
		}
		Expect(k8sClient.Create(ctx, bad)).ToNot(Succeed())

		// full cert-manager mode (domain + issuerRef + certSecretRef) — accepted
		ok := validRouterFleet("rf-cm-full", namespace)
		ok.Spec.TLS = neonv1alpha1.RouterTLS{
			CertSecretRef: &corev1.SecretReference{Name: "front-tls", Namespace: namespace},
			Domain:        "db.example.com",
			IssuerRef:     &neonv1alpha1.RouterCertIssuerRef{Name: "neon-acme", Kind: "ClusterIssuer"},
		}
		Expect(k8sClient.Create(ctx, ok)).To(Succeed())
	})

	It("rejects an out-of-enum issuerRef kind", func() {
		bad := validRouterFleet("rf-cm-kind", namespace)
		bad.Spec.TLS = neonv1alpha1.RouterTLS{
			CertSecretRef: &corev1.SecretReference{Name: "front-tls", Namespace: namespace},
			Domain:        "db.example.com",
			IssuerRef:     &neonv1alpha1.RouterCertIssuerRef{Name: "x", Kind: "Bogus"},
		}
		Expect(k8sClient.Create(ctx, bad)).ToNot(Succeed())
	})

	It("rejects a literal RouterFleet replicas:0 on the wire (Minimum)", func() {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("RouterFleet"))
		u.SetName("rf-zero")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{
			"cluster":  "my-cluster",
			"replicas": int64(0),
		}, "spec")
		Expect(k8sClient.Create(ctx, u)).ToNot(Succeed())
	})
})
