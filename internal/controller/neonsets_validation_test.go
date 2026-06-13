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

func validPageserverSet(name, namespace string) *neonv1alpha1.PageserverSet {
	return &neonv1alpha1.PageserverSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: neonv1alpha1.PageserverSetSpec{
			Cluster:                 "my-cluster",
			BucketCredentialsSecret: &corev1.SecretReference{Name: "bucket", Namespace: namespace},
			StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi"},
		},
	}
}

func validSafekeeperSet(name, namespace string) *neonv1alpha1.SafekeeperSet {
	return &neonv1alpha1.SafekeeperSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: neonv1alpha1.SafekeeperSetSpec{
			Cluster:                 "my-cluster",
			BucketCredentialsSecret: &corev1.SecretReference{Name: "bucket", Namespace: namespace},
			StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi"},
		},
	}
}

var _ = Describe("PageserverSet / SafekeeperSet CEL validation", func() {
	var namespace string

	BeforeEach(func() { namespace = newTestNamespace() })

	It("accepts a valid PageserverSet and defaults replicas to 3", func() {
		ps := validPageserverSet("ps-valid", namespace)
		Expect(k8sClient.Create(ctx, ps)).To(Succeed())
		got := &neonv1alpha1.PageserverSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "ps-valid", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.Replicas).To(Equal(int32(3)))
	})

	It("accepts a valid SafekeeperSet and defaults replicas/s3OutageSurvivalSeconds", func() {
		sk := validSafekeeperSet("sk-valid", namespace)
		Expect(k8sClient.Create(ctx, sk)).To(Succeed())
		got := &neonv1alpha1.SafekeeperSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sk-valid", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.Replicas).To(Equal(int32(3)))
		Expect(got.Spec.S3OutageSurvivalSeconds).To(Equal(int32(3600)))
	})

	It("rejects a SafekeeperSet with fewer than 3 replicas (quorum)", func() {
		sk := validSafekeeperSet("sk-quorum", namespace)
		sk.Spec.Replicas = 2
		Expect(k8sClient.Create(ctx, sk)).ToNot(Succeed())
	})

	It("accepts a PageserverSet with a single replica (no quorum)", func() {
		ps := validPageserverSet("ps-single", namespace)
		ps.Spec.Replicas = 1
		Expect(k8sClient.Create(ctx, ps)).To(Succeed())
	})

	It("rejects an empty bucketCredentialsSecret name", func() {
		ps := validPageserverSet("ps-nobucket", namespace)
		ps.Spec.BucketCredentialsSecret.Name = ""
		Expect(k8sClient.Create(ctx, ps)).ToNot(Succeed())
	})

	It("rejects an empty cluster reference", func() {
		ps := validPageserverSet("ps-nocluster", namespace)
		ps.Spec.Cluster = ""
		Expect(k8sClient.Create(ctx, ps)).ToNot(Succeed())
	})

	It("rejects a negative s3OutageSurvivalSeconds", func() {
		sk := validSafekeeperSet("sk-negoutage", namespace)
		sk.Spec.S3OutageSurvivalSeconds = -1
		Expect(k8sClient.Create(ctx, sk)).ToNot(Succeed())
	})

	It("defaults safetyFactorPercent to 150 (§3.6 1.5x)", func() {
		sk := validSafekeeperSet("sk-sf", namespace)
		Expect(k8sClient.Create(ctx, sk)).To(Succeed())
		got := &neonv1alpha1.SafekeeperSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sk-sf", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.SafetyFactorPercent).To(Equal(int32(150)))
	})

	It("rejects a negative maxTimelineDiskUsageBytes", func() {
		sk := validSafekeeperSet("sk-negfuse", namespace)
		neg := int64(-5)
		sk.Spec.MaxTimelineDiskUsageBytes = &neg
		Expect(k8sClient.Create(ctx, sk)).ToNot(Succeed())
	})

	It("rejects an empty storageConfig.size and defaults it to 10Gi when omitted", func() {
		// empty string is present → MinLength rejects it
		bad := validPageserverSet("ps-emptysize", namespace)
		bad.Spec.StorageConfig.Size = ""
		Expect(k8sClient.Create(ctx, bad)).ToNot(Succeed())

		// omitted size (raw JSON, no size key) → CRD default 10Gi applies
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("PageserverSet"))
		u.SetName("ps-omitsize")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{
			"cluster":                 "my-cluster",
			"bucketCredentialsSecret": map[string]any{"name": "bucket", "namespace": namespace},
			"storageConfig":           map[string]any{}, // size omitted → default applies
		}, "spec")
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		got := &neonv1alpha1.PageserverSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "ps-omitsize", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.StorageConfig.Size).To(Equal("10Gi"))
	})

	It("rejects a literal replicas:0 on the wire (Minimum, not maskable by omitempty)", func() {
		// A Go-typed Replicas=0 would be dropped by omitempty and re-defaulted; send raw JSON so the
		// API server actually sees 0 and the Minimum guard fires.
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("PageserverSet"))
		u.SetName("ps-zero")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{
			"cluster":                 "my-cluster",
			"replicas":                int64(0),
			"bucketCredentialsSecret": map[string]any{"name": "bucket", "namespace": namespace},
			"storageConfig":           map[string]any{"size": "10Gi"},
		}, "spec")
		Expect(k8sClient.Create(ctx, u)).ToNot(Succeed())
	})
})
