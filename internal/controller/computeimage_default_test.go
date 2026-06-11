package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

// Проверяет CRD-defaulting реальным apiserver'ом (envtest): Cluster, созданный БЕЗ
// computeImage (unstructured — typed-клиент сериализует пустую строку и не получает default),
// обязан получить шаблон по умолчанию из схемы. (Критерий 0.4b-i №5.)
var _ = Describe("Cluster computeImage CRD default", func() {
	It("defaults computeImage when the field is absent", func() {
		namespace := newTestNamespace()

		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "neon.oltp.molnett.org/v1alpha1",
			"kind":       "Cluster",
			"metadata":   map[string]any{"name": "cluster-default-check", "namespace": namespace},
			"spec": map[string]any{
				"numSafekeepers":   3,
				"defaultPGVersion": fixtures.DefaultPGVersion,
				"neonImage":        fixtures.DefaultNeonImage,
				// computeImage намеренно отсутствует
				"bucketCredentialsSecret": map[string]any{
					"name": "cluster-default-check-bucket-creds", "namespace": namespace,
				},
				"storageControllerDatabaseSecret": map[string]any{
					"name": "cluster-default-check-storcon-db", "key": "uri",
				},
			},
		}}
		Expect(k8sClient.Create(ctx, u)).To(Succeed())

		got := &neonv1alpha1.Cluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: "cluster-default-check", Namespace: namespace}, got)).To(Succeed())
		Expect(got.Spec.ComputeImage).To(Equal("neondatabase/compute-node-v%d"))
	})
})
