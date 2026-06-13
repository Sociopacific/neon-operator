package controller

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	networkingv1 "k8s.io/api/networking/v1"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

var _ = Describe("Cluster Controller — storage-plane NetworkPolicies", func() {
	const clusterName = "cluster-np"
	var namespace string

	BeforeEach(func() {
		namespace = newTestNamespace()
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(clusterName, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewStorcondDBSecret(clusterName, namespace))).To(Succeed())
	})

	AfterEach(func() {
		c := &neonv1alpha1.Cluster{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c); err == nil {
			Expect(k8sClient.Delete(ctx, c)).To(Succeed())
		}
	})

	npNames := []string{
		clusterName + "-storage-broker-netpol",
		clusterName + "-pageserver-netpol",
		clusterName + "-safekeeper-netpol",
	}

	It("generates the storage-plane allowlist by default with owner-refs and an Enforced=True condition", func() {
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())
		got := &neonv1alpha1.Cluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, got)).To(Succeed())

		Eventually(func(g Gomega) {
			for _, n := range npNames {
				np := &networkingv1.NetworkPolicy{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: n, Namespace: namespace}, np)).To(Succeed())
				owned := false
				for _, ref := range np.OwnerReferences {
					if ref.UID == got.UID {
						owned = true
					}
				}
				g.Expect(owned).To(BeTrue(), "%s must be owned by the Cluster", n)
				g.Expect(np.Spec.PolicyTypes).To(ContainElement(networkingv1.PolicyTypeIngress))
			}

			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c)).To(Succeed())
			cond := meta.FindStatusCondition(c.Status.Conditions, "NetworkPoliciesEnforced")
			g.Expect(cond).ToNot(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("does not generate policies when opted out, and warns in status (non-gating)", func() {
		c := fixtures.NewCluster(clusterName, namespace)
		c.Spec.NetworkPolicy = &neonv1alpha1.NetworkPolicyConfig{Disabled: true}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())

		Eventually(func(g Gomega) {
			got := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, got)).To(Succeed())
			cond := meta.FindStatusCondition(got.Status.Conditions, "NetworkPoliciesEnforced")
			g.Expect(cond).ToNot(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(cond.Reason).To(Equal("OptedOut"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Consistently(func(g Gomega) {
			for _, n := range npNames {
				np := &networkingv1.NetworkPolicy{}
				err := k8sClient.Get(ctx, types.NamespacedName{Name: n, Namespace: namespace}, np)
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "%s must not exist when opted out", n)
			}
		}, 2*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("tears down policies when toggled to disabled after creation", func() {
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(clusterName, namespace))).To(Succeed())

		Eventually(func(g Gomega) {
			for _, n := range npNames {
				np := &networkingv1.NetworkPolicy{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: n, Namespace: namespace}, np)).To(Succeed())
			}
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c)).To(Succeed())
			c.Spec.NetworkPolicy = &neonv1alpha1.NetworkPolicyConfig{Disabled: true}
			g.Expect(k8sClient.Update(ctx, c)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			for _, n := range npNames {
				np := &networkingv1.NetworkPolicy{}
				err := k8sClient.Get(ctx, types.NamespacedName{Name: n, Namespace: namespace}, np)
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "%s must be removed on opt-out", n)
			}
			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c)).To(Succeed())
			cond := meta.FindStatusCondition(c.Status.Conditions, "NetworkPoliciesEnforced")
			g.Expect(cond).ToNot(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			// the opt-out must not be the reason Available is set (it is non-gating).
			avail := meta.FindStatusCondition(c.Status.Conditions, "Available")
			if avail != nil {
				g.Expect(avail.Reason).ToNot(Equal("OptedOut"))
			}
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// flip back to enabled — the policies must be recreated and the condition flip back to True.
		Eventually(func(g Gomega) {
			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c)).To(Succeed())
			c.Spec.NetworkPolicy = nil
			g.Expect(k8sClient.Update(ctx, c)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		Eventually(func(g Gomega) {
			for _, n := range npNames {
				np := &networkingv1.NetworkPolicy{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: n, Namespace: namespace}, np)).To(Succeed())
			}
			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c)).To(Succeed())
			cond := meta.FindStatusCondition(c.Status.Conditions, "NetworkPoliciesEnforced")
			g.Expect(cond).ToNot(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionTrue))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})
})
