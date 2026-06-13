package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
)

func validComputePool(name, namespace string) *neonv1alpha1.ComputePool {
	return &neonv1alpha1.ComputePool{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       neonv1alpha1.ComputePoolSpec{Cluster: "my-cluster"},
	}
}

func validBackupPolicy(name, namespace string) *neonv1alpha1.BackupPolicy {
	return &neonv1alpha1.BackupPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:       neonv1alpha1.BackupPolicySpec{Cluster: "my-cluster"},
	}
}

var _ = Describe("ComputePool / BackupPolicy CEL validation", func() {
	var namespace string

	BeforeEach(func() { namespace = newTestNamespace() })

	It("accepts a valid ComputePool and applies defaults (incl. omitted nested blocks)", func() {
		cp := validComputePool("cp-valid", namespace)
		Expect(k8sClient.Create(ctx, cp)).To(Succeed())
		got := &neonv1alpha1.ComputePool{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "cp-valid", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.Prepull).To(Equal("daemonSet"))
		Expect(got.Spec.MaxIdleSeconds).To(Equal(int32(1800)))
		Expect(got.Spec.WarmTarget.Mode).To(Equal("auto"))
		Expect(got.Spec.WarmTarget.SafetyCoefficient).To(Equal(int32(2))) // §3.7 additive c, not ×1.5
		Expect(got.Spec.Headroom.ProportionalPercent).To(Equal(int32(15)))
		Expect(got.Spec.Headroom.PriorityClassName).To(Equal("neon-balloon"))

		// omitted nested blocks still materialize defaults (default:={} on warmTarget/headroom)
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("ComputePool"))
		u.SetName("cp-omit")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{"cluster": "my-cluster"}, "spec")
		Expect(k8sClient.Create(ctx, u)).To(Succeed())
		got2 := &neonv1alpha1.ComputePool{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "cp-omit", Namespace: namespace}, got2)).To(Succeed())
		Expect(got2.Spec.WarmTarget.Mode).To(Equal("auto"))
		Expect(got2.Spec.Headroom.ProportionalPercent).To(Equal(int32(15)))
	})

	It("rejects an out-of-enum warmTarget.mode and prepull", func() {
		cp := validComputePool("cp-mode", namespace)
		cp.Spec.WarmTarget.Mode = "turbo"
		Expect(k8sClient.Create(ctx, cp)).ToNot(Succeed())

		cp2 := validComputePool("cp-prepull", namespace)
		cp2.Spec.Prepull = "always"
		Expect(k8sClient.Create(ctx, cp2)).ToNot(Succeed())
	})

	It("rejects negative warmTarget static/max counts (map-value CEL)", func() {
		cp := validComputePool("cp-negstatic", namespace)
		cp.Spec.WarmTarget.Static = map[string]int32{"0.25cu-pg17": -1}
		Expect(k8sClient.Create(ctx, cp)).ToNot(Succeed())

		cp2 := validComputePool("cp-negmax", namespace)
		cp2.Spec.WarmTarget.Max = map[string]int32{"0.25cu-pg17": -1}
		Expect(k8sClient.Create(ctx, cp2)).ToNot(Succeed())
	})

	It("rejects a per-class ceiling below its floor (max[k] < static[k])", func() {
		cp := validComputePool("cp-invertbounds", namespace)
		cp.Spec.WarmTarget.Static = map[string]int32{"0.25cu-pg17": 50}
		cp.Spec.WarmTarget.Max = map[string]int32{"0.25cu-pg17": 8}
		Expect(k8sClient.Create(ctx, cp)).ToNot(Succeed())
	})

	It("accepts a valid BackupPolicy and applies retention/scrubber defaults", func() {
		bp := validBackupPolicy("bp-valid", namespace)
		Expect(k8sClient.Create(ctx, bp)).To(Succeed())
		got := &neonv1alpha1.BackupPolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "bp-valid", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.Retention.OperationsDays).To(Equal(int32(90)))
		Expect(got.Spec.Retention.AuditDays).To(Equal(int32(365)))
		Expect(got.Spec.Scrubber.Schedule).To(Equal("0 3 * * *"))
		Expect(got.Spec.Scrubber.DeleteEnabled).To(BeFalse())
		Expect(got.Spec.Scrubber.DeleteGraceHours).To(Equal(int32(24)))
		Expect(got.Spec.RestoreQuarantineHours).To(Equal(int32(24))) // §8.11 default 24h
	})

	It("rejects scrubber deleteEnabled with a zero grace window (§2)", func() {
		// raw JSON: a typed deleteGraceHours=0 would be dropped by omitempty and re-defaulted to 24.
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("BackupPolicy"))
		u.SetName("bp-zerograce")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{
			"cluster":  "my-cluster",
			"scrubber": map[string]any{"deleteEnabled": true, "deleteGraceHours": int64(0)},
		}, "spec")
		Expect(k8sClient.Create(ctx, u)).ToNot(Succeed())
	})

	It("rejects an empty cluster on both types and an empty scrubber schedule", func() {
		cp := validComputePool("cp-nocluster", namespace)
		cp.Spec.Cluster = ""
		Expect(k8sClient.Create(ctx, cp)).ToNot(Succeed())

		bp := validBackupPolicy("bp-nocluster", namespace)
		bp.Spec.Cluster = ""
		Expect(k8sClient.Create(ctx, bp)).ToNot(Succeed())

		// explicit empty schedule must be rejected by MinLength; send via unstructured because the
		// typed client's omitempty would drop "" and let the default re-apply (masking the guard).
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(neonv1alpha1.GroupVersion.WithKind("BackupPolicy"))
		u.SetName("bp-noschedule")
		u.SetNamespace(namespace)
		_ = unstructured.SetNestedField(u.Object, map[string]any{
			"cluster":  "my-cluster",
			"scrubber": map[string]any{"schedule": ""},
		}, "spec")
		Expect(k8sClient.Create(ctx, u)).ToNot(Succeed())
	})
})
