/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/test/fixtures"
)

var _ = Describe("Cluster Controller", func() {
	const clusterName = "cluster-suite"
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

	It("reconciles a Cluster into JWT secret + storage-controller + storage-broker", func() {
		Eventually(func(g Gomega) {
			jwt := &corev1.Secret{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      "cluster-" + clusterName + "-jwt",
				Namespace: namespace,
			}, jwt)).To(Succeed())
			g.Expect(jwt.Data).To(HaveKey("private.pem"))
			g.Expect(jwt.Data).To(HaveKey("public.pem"))

			storcon := &appsv1.Deployment{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      clusterName + "-storage-controller",
				Namespace: namespace,
			}, storcon)).To(Succeed())

			broker := &appsv1.Deployment{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      clusterName + "-storage-broker",
				Namespace: namespace,
			}, broker)).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("surfaces a StorageControllerDBConformant condition without gating Available", func() {
		// the fixture cluster declares a placement DB, so the probe runs every reconcile; whether it
		// connects (a stray local Postgres) or not, the condition must be present and must NOT gate
		// Available (the placement DB is the customer's BYO contour — surfaced, §8.2, not blocked).
		Eventually(func(g Gomega) {
			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c)).To(Succeed())
			cond := meta.FindStatusCondition(c.Status.Conditions, "StorageControllerDBConformant")
			g.Expect(cond).ToNot(BeNil())
			avail := meta.FindStatusCondition(c.Status.Conditions, "Available")
			if avail != nil {
				g.Expect(avail.Reason).ToNot(Equal("Conformant"))
				g.Expect(avail.Reason).ToNot(Equal("NonConformant"))
				g.Expect(avail.Reason).ToNot(Equal("ProbeFailed"))
			}
		}, 15*time.Second, 300*time.Millisecond).Should(Succeed())
	})

	It("brings up PgBouncer when a control-plane DB is declared", func() {
		// the fixture cluster carries ControlPlaneDatabaseSecret, so the pooler is reconciled.
		Eventually(func(g Gomega) {
			dep := &appsv1.Deployment{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      clusterName + "-pgbouncer",
				Namespace: namespace,
			}, dep)).To(Succeed())

			svc := &corev1.Service{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      clusterName + "-pgbouncer",
				Namespace: namespace,
			}, svc)).To(Succeed())

			cm := &corev1.ConfigMap{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      clusterName + "-pgbouncer-config",
				Namespace: namespace,
			}, cm)).To(Succeed())
			g.Expect(cm.Data["pgbouncer.ini.tmpl"]).To(ContainSubstring("pool_mode = transaction"))
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("tears down PgBouncer when the control-plane DB is removed", func() {
		depKey := types.NamespacedName{Name: clusterName + "-pgbouncer", Namespace: namespace}

		// pooler is up (fixture declares a CP-DB)
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, depKey, &appsv1.Deployment{})).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// remove the CP-DB declaration
		cluster := &neonv1alpha1.Cluster{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, cluster)).To(Succeed())
		cluster.Spec.ControlPlaneDatabaseSecret = nil
		Expect(k8sClient.Update(ctx, cluster)).To(Succeed())

		// pooler Deployment is removed and the stale condition is dropped
		Eventually(func(g Gomega) {
			err := k8sClient.Get(ctx, depKey, &appsv1.Deployment{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue())

			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: clusterName, Namespace: namespace}, c)).To(Succeed())
			g.Expect(meta.FindStatusCondition(c.Status.Conditions, "PgBouncerAvailable")).To(BeNil())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("warns on DB colocation and reports a conformance condition", func() {
		const cn = "cluster-colo"
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(cn, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewStorcondDBSecret(cn, namespace))).To(Succeed())
		// CP-DB on the SAME host:port as the placement DB (localhost:5432) → colocation warning.
		Expect(k8sClient.Create(ctx, fixtures.NewCPDBSecret(cn, namespace, "localhost", "5432"))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewCluster(cn, namespace))).To(Succeed())

		Eventually(func(g Gomega) {
			c := &neonv1alpha1.Cluster{}
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: cn, Namespace: namespace}, c)).To(Succeed())

			colo := meta.FindStatusCondition(c.Status.Conditions, "DatabaseColocated")
			g.Expect(colo).ToNot(BeNil())
			g.Expect(colo.Status).To(Equal(metav1.ConditionTrue))

			// the probe ran (condition present); its verdict depends on reachability of localhost:5432.
			g.Expect(meta.FindStatusCondition(c.Status.Conditions, "ControlPlaneDBConformant")).ToNot(BeNil())
		}, 15*time.Second, 200*time.Millisecond).Should(Succeed())
	})

	It("does not bring up PgBouncer when no control-plane DB is declared", func() {
		const bare = "cluster-nopgb"
		Expect(k8sClient.Create(ctx, fixtures.NewBucketCredsSecret(bare, namespace))).To(Succeed())
		Expect(k8sClient.Create(ctx, fixtures.NewStorcondDBSecret(bare, namespace))).To(Succeed())
		c := fixtures.NewCluster(bare, namespace)
		c.Spec.ControlPlaneDatabaseSecret = nil
		Expect(k8sClient.Create(ctx, c)).To(Succeed())

		// Wait until reconcile has demonstrably run (storage controller exists)...
		Eventually(func(g Gomega) {
			g.Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      bare + "-storage-controller",
				Namespace: namespace,
			}, &appsv1.Deployment{})).To(Succeed())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// ...then the PgBouncer Deployment must stay absent.
		Consistently(func(g Gomega) {
			err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      bare + "-pgbouncer",
				Namespace: namespace,
			}, &appsv1.Deployment{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
		}, 2*time.Second, 200*time.Millisecond).Should(Succeed())
	})
})
