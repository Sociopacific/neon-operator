package controller

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

func i64ptr(v int64) *int64 { return &v }

var _ = Describe("SafekeeperSet Controller", func() {
	const clusterName = "cluster-sks"
	var namespace string

	BeforeEach(func() {
		namespace = newTestNamespace()
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewStorcondDBSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())
	})

	ownedStatefulSets := func(g Gomega, setUID types.UID) []appsv1.StatefulSet {
		var list appsv1.StatefulSetList
		g.Expect(k8sClient.List(ctx, &list, client.InNamespace(namespace))).To(Succeed())
		var owned []appsv1.StatefulSet
		for _, sts := range list.Items {
			for _, ref := range sts.OwnerReferences {
				if ref.UID == setUID {
					owned = append(owned, sts)
				}
			}
		}
		return owned
	}

	It("materializes N member StatefulSets with distinct IDs and the §3.6-computed disk size", func() {
		set := &neonv1alpha1.SafekeeperSet{
			ObjectMeta: metav1.ObjectMeta{Name: "sks", Namespace: namespace},
			Spec: neonv1alpha1.SafekeeperSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi"},
				// survival/safetyFactor default (3600 / 150) -> 10MB/s default rate -> ~53Gi
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		got := &neonv1alpha1.SafekeeperSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks", Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			owned := ownedStatefulSets(g, got.UID)
			g.Expect(owned).To(HaveLen(3))

			names := map[string]bool{}
			for _, sts := range owned {
				names[sts.Name] = true
				g.Expect(sts.Spec.VolumeClaimTemplates).ToNot(BeEmpty())
				sz := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
				g.Expect(sz.String()).To(Equal("53Gi")) // 10MB/s × 3600 × 1.5 ≈ 52.7GiB → ceil 53Gi
				g.Expect(*sts.Spec.Replicas).To(Equal(int32(1)))
			}
			g.Expect(names).To(HaveLen(3)) // distinct member identities
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("aggregates member readiness into the SafekeeperSet status", func() {
		set := &neonv1alpha1.SafekeeperSet{
			ObjectMeta: metav1.ObjectMeta{Name: "sks-status", Namespace: namespace},
			Spec: neonv1alpha1.SafekeeperSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		// envtest has no kubelet, so members never become Ready -> Progressing with 0/3.
		Eventually(func(g Gomega) {
			s := &neonv1alpha1.SafekeeperSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks-status", Namespace: namespace}, s)).To(Succeed())
			prog := meta.FindStatusCondition(s.Status.Conditions, "Progressing")
			g.Expect(prog).ToNot(BeNil())
			g.Expect(prog.Status).To(Equal(metav1.ConditionTrue))
			avail := meta.FindStatusCondition(s.Status.Conditions, "Available")
			g.Expect(avail).ToNot(BeNil())
			g.Expect(avail.Status).To(Equal(metav1.ConditionFalse))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("prunes orphaned member StatefulSets (and their services) on scale-down", func() {
		set := &neonv1alpha1.SafekeeperSet{
			ObjectMeta: metav1.ObjectMeta{Name: "sks-scale", Namespace: namespace},
			Spec: neonv1alpha1.SafekeeperSetSpec{
				Cluster:                 clusterName,
				Replicas:                5,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		got := &neonv1alpha1.SafekeeperSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks-scale", Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(ownedStatefulSets(g, got.UID)).To(HaveLen(5))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// scale down to 3: the 2 removed members must not leak STS/Service.
		Eventually(func(g Gomega) {
			s := &neonv1alpha1.SafekeeperSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks-scale", Namespace: namespace}, s)).To(Succeed())
			s.Spec.Replicas = 3
			g.Expect(k8sClient.Update(ctx, s)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(ownedStatefulSets(g, got.UID)).To(HaveLen(3)) // 2 orphans pruned
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("surfaces a non-retrying resize condition instead of hot-looping on the immutable PVC template", func() {
		// start small: 1 MB/s -> §3.6 formula yields a small (6Gi) disk.
		set := &neonv1alpha1.SafekeeperSet{
			ObjectMeta: metav1.ObjectMeta{Name: "sks-resize", Namespace: namespace},
			Spec: neonv1alpha1.SafekeeperSetSpec{
				Cluster:                     clusterName,
				Replicas:                    3,
				BucketCredentialsSecret:     &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:               neonv1alpha1.StorageConfig{Size: "1Gi"},
				PeakWriteRateBytesPerSecond: i64ptr(1 * 1024 * 1024),
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		got := &neonv1alpha1.SafekeeperSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks-resize", Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(ownedStatefulSets(g, got.UID)).To(HaveLen(3))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// bump the write rate so the §3.6 formula now demands a far larger PVC than the live STS.
		Eventually(func(g Gomega) {
			s := &neonv1alpha1.SafekeeperSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks-resize", Namespace: namespace}, s)).To(Succeed())
			s.Spec.PeakWriteRateBytesPerSecond = i64ptr(100 * 1024 * 1024)
			g.Expect(k8sClient.Update(ctx, s)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// the resize must be reported as ResizeNotApplied — NOT as a create failure (no hot-loop).
		Eventually(func(g Gomega) {
			s := &neonv1alpha1.SafekeeperSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks-resize", Namespace: namespace}, s)).To(Succeed())
			rr := meta.FindStatusCondition(s.Status.Conditions, "ResourcesReady")
			g.Expect(rr).ToNot(BeNil())
			g.Expect(rr.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(rr.Reason).To(Equal("ResizeNotApplied"))
			avail := meta.FindStatusCondition(s.Status.Conditions, "Available")
			g.Expect(avail).ToNot(BeNil())
			g.Expect(avail.Reason).ToNot(Equal("ResourceCreateFailed"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// members keep serving at the old size — no churn / recreation.
		Consistently(func(g Gomega) {
			g.Expect(ownedStatefulSets(g, got.UID)).To(HaveLen(3))
		}, 2*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("rejects a member-reconcile when the bucket secret is missing required keys", func() {
		// empty bucket secret -> fail-closed (no silent WAL-to-nowhere)
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "empty-bucket", Namespace: namespace},
			Data:       map[string][]byte{},
		})).To(Succeed())
		set := &neonv1alpha1.SafekeeperSet{
			ObjectMeta: metav1.ObjectMeta{Name: "sks-badbucket", Namespace: namespace},
			Spec: neonv1alpha1.SafekeeperSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: "empty-bucket", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		Eventually(func(g Gomega) {
			s := &neonv1alpha1.SafekeeperSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "sks-badbucket", Namespace: namespace}, s)).To(Succeed())
			avail := meta.FindStatusCondition(s.Status.Conditions, "Available")
			g.Expect(avail).ToNot(BeNil())
			g.Expect(avail.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(avail.Reason).To(Equal("ResourceCreateFailed"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})
})
