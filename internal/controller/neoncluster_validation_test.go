package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
)

// validNeonCluster builds a NeonCluster that satisfies all required fields and CEL rules. Callers
// mutate the returned value to exercise a single violation.
func validNeonCluster(name, namespace string) *neonv1alpha1.NeonCluster {
	ref := func(n string) *corev1.SecretReference {
		return &corev1.SecretReference{Name: n, Namespace: namespace}
	}
	return &neonv1alpha1.NeonCluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: neonv1alpha1.NeonClusterSpec{
			Profile:           "lite",
			Images:            neonv1alpha1.NeonClusterImages{Registry: "registry.internal/neon", UpstreamPin: "8f60b04"},
			ObjectStorage:     neonv1alpha1.NeonObjectStorage{S3SecretRef: ref("s3")},
			ControlPlane:      neonv1alpha1.NeonControlPlane{DatabaseSecretRef: ref("cp-dsn")},
			StorageController: neonv1alpha1.NeonStorageController{DatabaseSecretRef: ref("storctl-dsn"), Replicas: 2},
			GateFleet:         neonv1alpha1.NeonGateFleet{Replicas: 3, Shards: 256, HeartbeatSeconds: 2, LeaseSeconds: 6},
		},
	}
}

var _ = Describe("NeonCluster CEL validation", func() {
	var namespace string

	BeforeEach(func() { namespace = newTestNamespace() })

	It("accepts a valid NeonCluster and defaults profile to lite", func() {
		nc := validNeonCluster("nc-valid", namespace)
		nc.Spec.Profile = "" // omit → CRD default should apply
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())

		got := &neonv1alpha1.NeonCluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "nc-valid", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.Profile).To(Equal("lite"))
		Expect(got.Spec.GateFleet.Shards).To(Equal(int32(256)))
	})

	It("rejects an out-of-enum profile", func() {
		nc := validNeonCluster("nc-badprofile", namespace)
		nc.Spec.Profile = "xxl"
		Expect(k8sClient.Create(ctx, nc)).ToNot(Succeed())
	})

	It("rejects gateFleet.replicas below 3", func() {
		nc := validNeonCluster("nc-minrepl", namespace)
		nc.Spec.GateFleet.Replicas = 2
		Expect(k8sClient.Create(ctx, nc)).ToNot(Succeed())
	})

	It("rejects leaseSeconds <= heartbeatSeconds (object CEL)", func() {
		nc := validNeonCluster("nc-lease", namespace)
		nc.Spec.GateFleet.HeartbeatSeconds = 6
		nc.Spec.GateFleet.LeaseSeconds = 6
		Expect(k8sClient.Create(ctx, nc)).ToNot(Succeed())
	})

	It("rejects mutating shards after creation (immutable CEL)", func() {
		nc := validNeonCluster("nc-shards", namespace)
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())

		got := &neonv1alpha1.NeonCluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "nc-shards", Namespace: namespace}, got)).To(Succeed())
		got.Spec.GateFleet.Shards = 512
		Expect(k8sClient.Update(ctx, got)).ToNot(Succeed())
	})

	// Immutability hinges on shards having a default: omitting it on update re-applies the default,
	// which the transition rule pins. Lock both branches so a future removal of the default can't
	// silently break immutability.
	It("rejects an update that omits shards when shards was set to a non-default value", func() {
		nc := validNeonCluster("nc-shards-omit", namespace)
		nc.Spec.GateFleet.Shards = 128
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())

		got := &neonv1alpha1.NeonCluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "nc-shards-omit", Namespace: namespace}, got)).To(Succeed())
		got.Spec.GateFleet.Shards = 0 // omitempty → server re-defaults to 256 != 128 → immutability fires
		Expect(k8sClient.Update(ctx, got)).ToNot(Succeed())
	})

	It("accepts an update that omits shards when shards is at the default", func() {
		nc := validNeonCluster("nc-shards-default", namespace) // shards = 256 (default value)
		Expect(k8sClient.Create(ctx, nc)).To(Succeed())

		got := &neonv1alpha1.NeonCluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "nc-shards-default", Namespace: namespace}, got)).To(Succeed())
		got.Spec.GateFleet.Shards = 0 // omit → re-defaults to 256 == 256
		got.Spec.ProxyBus.Replicas = 3
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
	})

	It("rejects an empty required image field", func() {
		nc := validNeonCluster("nc-emptyimg", namespace)
		nc.Spec.Images.Registry = ""
		Expect(k8sClient.Create(ctx, nc)).ToNot(Succeed())
	})

	It("rejects an empty secret-ref name", func() {
		nc := validNeonCluster("nc-emptysecret", namespace)
		nc.Spec.ObjectStorage.S3SecretRef.Name = ""
		Expect(k8sClient.Create(ctx, nc)).ToNot(Succeed())
	})
})
