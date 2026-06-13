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

func sptr(s string) *string { return &s }

var _ = Describe("PageserverSet Controller", func() {
	const clusterName = "cluster-pss"
	var namespace string

	BeforeEach(func() {
		namespace = newTestNamespace()
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewStorcondDBSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())
	})

	ownedStatefulSetsP := func(g Gomega, setUID types.UID) []appsv1.StatefulSet {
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

	ownedConfigMapsP := func(g Gomega, setUID types.UID) []corev1.ConfigMap {
		var list corev1.ConfigMapList
		g.Expect(k8sClient.List(ctx, &list, client.InNamespace(namespace))).To(Succeed())
		var owned []corev1.ConfigMap
		for _, cm := range list.Items {
			for _, ref := range cm.OwnerReferences {
				if ref.UID == setUID {
					owned = append(owned, cm)
				}
			}
		}
		return owned
	}

	It("materializes N member StatefulSets (+ConfigMaps) with distinct IDs and the StorageConfig disk size", func() {
		set := &neonv1alpha1.PageserverSet{
			ObjectMeta: metav1.ObjectMeta{Name: "pss", Namespace: namespace},
			Spec: neonv1alpha1.PageserverSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "20Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		got := &neonv1alpha1.PageserverSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss", Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			owned := ownedStatefulSetsP(g, got.UID)
			g.Expect(owned).To(HaveLen(3))

			names := map[string]bool{}
			for _, sts := range owned {
				names[sts.Name] = true
				g.Expect(sts.Spec.VolumeClaimTemplates).ToNot(BeEmpty())
				sz := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
				g.Expect(sz.String()).To(Equal("20Gi")) // no §3.6 formula — explicit size used verbatim
				g.Expect(*sts.Spec.Replicas).To(Equal(int32(1)))
			}
			g.Expect(names).To(HaveLen(3)) // distinct member identities

			// one ConfigMap (pageserver.toml) per member.
			g.Expect(ownedConfigMapsP(g, got.UID)).To(HaveLen(3))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("aggregates member readiness into the PageserverSet status", func() {
		set := &neonv1alpha1.PageserverSet{
			ObjectMeta: metav1.ObjectMeta{Name: "pss-status", Namespace: namespace},
			Spec: neonv1alpha1.PageserverSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "20Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		// envtest has no kubelet, so members never become Ready -> Progressing with 0/3.
		Eventually(func(g Gomega) {
			s := &neonv1alpha1.PageserverSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-status", Namespace: namespace}, s)).To(Succeed())
			prog := meta.FindStatusCondition(s.Status.Conditions, "Progressing")
			g.Expect(prog).ToNot(BeNil())
			g.Expect(prog.Status).To(Equal(metav1.ConditionTrue))
			avail := meta.FindStatusCondition(s.Status.Conditions, "Available")
			g.Expect(avail).ToNot(BeNil())
			g.Expect(avail.Status).To(Equal(metav1.ConditionFalse))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("rejects a member-reconcile when the bucket secret is missing required keys", func() {
		Expect(k8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "empty-bucket", Namespace: namespace},
			Data:       map[string][]byte{},
		})).To(Succeed())
		set := &neonv1alpha1.PageserverSet{
			ObjectMeta: metav1.ObjectMeta{Name: "pss-badbucket", Namespace: namespace},
			Spec: neonv1alpha1.PageserverSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: "empty-bucket", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "20Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		Eventually(func(g Gomega) {
			s := &neonv1alpha1.PageserverSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-badbucket", Namespace: namespace}, s)).To(Succeed())
			avail := meta.FindStatusCondition(s.Status.Conditions, "Available")
			g.Expect(avail).ToNot(BeNil())
			g.Expect(avail.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(avail.Reason).To(Equal("ResourceCreateFailed"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("prunes orphaned member StatefulSets, ConfigMaps and services on scale-down", func() {
		set := &neonv1alpha1.PageserverSet{
			ObjectMeta: metav1.ObjectMeta{Name: "pss-scale", Namespace: namespace},
			Spec: neonv1alpha1.PageserverSetSpec{
				Cluster:                 clusterName,
				Replicas:                5,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "20Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		got := &neonv1alpha1.PageserverSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-scale", Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(ownedStatefulSetsP(g, got.UID)).To(HaveLen(5))
			g.Expect(ownedConfigMapsP(g, got.UID)).To(HaveLen(5))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			s := &neonv1alpha1.PageserverSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-scale", Namespace: namespace}, s)).To(Succeed())
			s.Spec.Replicas = 3
			g.Expect(k8sClient.Update(ctx, s)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(ownedStatefulSetsP(g, got.UID)).To(HaveLen(3)) // 2 orphans pruned
			g.Expect(ownedConfigMapsP(g, got.UID)).To(HaveLen(3))   // their ConfigMaps too
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("surfaces a non-retrying resize condition instead of hot-looping on the immutable PVC template", func() {
		set := &neonv1alpha1.PageserverSet{
			ObjectMeta: metav1.ObjectMeta{Name: "pss-resize", Namespace: namespace},
			Spec: neonv1alpha1.PageserverSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi"},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		got := &neonv1alpha1.PageserverSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-resize", Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(ownedStatefulSetsP(g, got.UID)).To(HaveLen(3))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// bump the requested PVC size — VolumeClaimTemplate is immutable, must NOT hot-loop.
		Eventually(func(g Gomega) {
			s := &neonv1alpha1.PageserverSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-resize", Namespace: namespace}, s)).To(Succeed())
			s.Spec.StorageConfig.Size = "50Gi"
			g.Expect(k8sClient.Update(ctx, s)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			s := &neonv1alpha1.PageserverSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-resize", Namespace: namespace}, s)).To(Succeed())
			rr := meta.FindStatusCondition(s.Status.Conditions, "ResourcesReady")
			g.Expect(rr).ToNot(BeNil())
			g.Expect(rr.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(rr.Reason).To(Equal("ResizeNotApplied"))
			avail := meta.FindStatusCondition(s.Status.Conditions, "Available")
			g.Expect(avail).ToNot(BeNil())
			g.Expect(avail.Reason).ToNot(Equal("ResourceCreateFailed"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Consistently(func(g Gomega) {
			g.Expect(ownedStatefulSetsP(g, got.UID)).To(HaveLen(3))
		}, 2*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("treats a storage-class change on a live Set as a non-retrying resize, not a hot-loop", func() {
		// StorageClassName is as immutable in a VolumeClaimTemplate as the size — a class change must be
		// caught by the resize-skip too, otherwise ReconcileSSA hot-loops on the forbidden patch.
		set := &neonv1alpha1.PageserverSet{
			ObjectMeta: metav1.ObjectMeta{Name: "pss-sc", Namespace: namespace},
			Spec: neonv1alpha1.PageserverSetSpec{
				Cluster:                 clusterName,
				Replicas:                3,
				BucketCredentialsSecret: &corev1.SecretReference{Name: clusterName + "-bucket-creds", Namespace: namespace},
				StorageConfig:           neonv1alpha1.StorageConfig{Size: "10Gi", StorageClass: sptr("fast")},
			},
		}
		Expect(k8sClient.Create(ctx, set)).To(Succeed())

		got := &neonv1alpha1.PageserverSet{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-sc", Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			g.Expect(ownedStatefulSetsP(g, got.UID)).To(HaveLen(3))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			s := &neonv1alpha1.PageserverSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-sc", Namespace: namespace}, s)).To(Succeed())
			s.Spec.StorageConfig.StorageClass = sptr("slow")
			g.Expect(k8sClient.Update(ctx, s)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			s := &neonv1alpha1.PageserverSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "pss-sc", Namespace: namespace}, s)).To(Succeed())
			rr := meta.FindStatusCondition(s.Status.Conditions, "ResourcesReady")
			g.Expect(rr).ToNot(BeNil())
			g.Expect(rr.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(rr.Reason).To(Equal("ResizeNotApplied"))
			avail := meta.FindStatusCondition(s.Status.Conditions, "Available")
			g.Expect(avail).ToNot(BeNil())
			g.Expect(avail.Reason).ToNot(Equal("ResourceCreateFailed"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})
})
