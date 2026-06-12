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
	"oltp.molnett.org/neon-operator/utils"
)

var _ = Describe("Safekeeper Controller", func() {
	const (
		clusterName    = "sk-suite"
		safekeeperName = "sk-suite-sk0"
		safekeeperID   = uint32(0)
	)
	var (
		namespace string
		stsName   = clusterName + "-safekeeper-0"
	)

	BeforeEach(func() {
		namespace = newTestNamespace()
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewSafekeeper(safekeeperName, namespace, clusterName, safekeeperID))).To(Succeed())
	})

	It("creates StatefulSet and services owned by the Safekeeper CR", func() {
		Eventually(func(g Gomega) {
			sts := &appsv1.StatefulSet{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: stsName, Namespace: namespace}, sts)).To(Succeed())
			g.Expect(sts.OwnerReferences).To(HaveLen(1))
			g.Expect(sts.OwnerReferences[0].Kind).To(Equal("Safekeeper"))
			g.Expect(sts.Spec.ServiceName).To(Equal(stsName + "-headless"))
			g.Expect(sts.Spec.VolumeClaimTemplates).To(HaveLen(1))

			svc := &corev1.Service{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: stsName, Namespace: namespace}, svc)).To(Succeed())
			g.Expect(svc.Spec.ClusterIP).NotTo(Equal(corev1.ClusterIPNone))

			headless := &corev1.Service{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: stsName + "-headless", Namespace: namespace}, headless)).To(Succeed())
			g.Expect(headless.Spec.ClusterIP).To(Equal(corev1.ClusterIPNone))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("flips Available to True once the StatefulSet reports ready replicas", func() {
		sts := &appsv1.StatefulSet{}
		Eventually(func() error {
			return k8sClient.Get(ctx, types.NamespacedName{Name: stsName, Namespace: namespace}, sts)
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			sk := &neonv1alpha1.Safekeeper{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: safekeeperName, Namespace: namespace}, sk)).To(Succeed())
			cond := meta.FindStatusCondition(sk.Status.Conditions, utils.ConditionAvailable)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		patch := sts.DeepCopy()
		patch.Status.ObservedGeneration = sts.Generation
		patch.Status.Replicas = 1
		patch.Status.ReadyReplicas = 1
		patch.Status.AvailableReplicas = 1
		Expect(k8sClient.Status().Patch(ctx, patch, client.MergeFrom(sts))).To(Succeed())

		Eventually(func(g Gomega) {
			sk := &neonv1alpha1.Safekeeper{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: safekeeperName, Namespace: namespace}, sk)).To(Succeed())
			cond := meta.FindStatusCondition(sk.Status.Conditions, utils.ConditionAvailable)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})
})

// fail-closed (1.2): SK с пустым/неполным bucket-секретом НЕ должен получить StatefulSet —
// иначе он тихо пишет WAL «в никуда» и никогда не усекает локальный диск (урок P1.21).
var _ = Describe("Safekeeper fail-closed on bucket secret", func() {
	const clusterName = "sk-failclosed"

	It("does not create a StatefulSet when BUCKET_NAME is empty", func() {
		namespace := newTestNamespace()
		secret := fixtures.NewBucketCredsSecret(clusterName, namespace)
		secret.Data["BUCKET_NAME"] = []byte("")
		Expect(k8sClient.Create(ctx, secret)).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewSafekeeper(clusterName+"-sk0", namespace, clusterName, 0))).To(Succeed())

		stsName := clusterName + "-safekeeper-0"
		Consistently(func() error {
			sts := &appsv1.StatefulSet{}
			return k8sClient.Get(ctx, types.NamespacedName{Name: stsName, Namespace: namespace}, sts)
		}, 3*time.Second, 300*time.Millisecond).ShouldNot(Succeed())
	})

	It("does not create a StatefulSet when the secret is missing entirely", func() {
		namespace := newTestNamespace()
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewSafekeeper(clusterName+"-sk0", namespace, clusterName, 0))).To(Succeed())

		stsName := clusterName + "-safekeeper-0"
		Consistently(func() error {
			sts := &appsv1.StatefulSet{}
			return k8sClient.Get(ctx, types.NamespacedName{Name: stsName, Namespace: namespace}, sts)
		}, 3*time.Second, 300*time.Millisecond).ShouldNot(Succeed())
	})
})
