package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrl "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/specs/networkpolicy"
	"oltp.molnett.org/neon-operator/specs/pgbouncer"
	"oltp.molnett.org/neon-operator/specs/storagebroker"
	"oltp.molnett.org/neon-operator/specs/storagecontroller"
	"oltp.molnett.org/neon-operator/utils"
)

func (r *ClusterReconciler) createClusterResources(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	log := logf.FromContext(ctx)

	log.Info("Reconciling JWT keys")
	if err := r.reconcileJWTKeys(ctx, cluster); err != nil {
		return err
	}

	// PKI sync-wave (§10): the internal CA precedes the components that will present/verify certs.
	log.Info("Reconciling internal CA")
	if err := r.reconcileInternalCA(ctx, cluster); err != nil {
		return err
	}

	log.Info("Reconciling storage controller")
	if err := r.reconcileStorageController(ctx, cluster); err != nil {
		return err
	}

	log.Info("Reconciling storage broker")
	if err := r.reconcileStorageBroker(ctx, cluster); err != nil {
		return err
	}

	log.Info("Reconciling storage-plane NetworkPolicies")
	if err := r.reconcileNetworkPolicies(ctx, cluster); err != nil {
		return err
	}

	log.Info("Reconciling PgBouncer")
	return r.reconcilePgBouncer(ctx, cluster)
}

// reconcileNetworkPolicies brings up the storage-plane ingress allowlist (§3.1/§6). Generation is ON by
// default; an explicit opt-out (spec.networkPolicy.disabled) tears down any policies the operator created
// (level-triggered, like the pooler — they are owner-referenced to the still-alive Cluster, so owner-GC
// won't collect them) and is surfaced as a NetworkPoliciesEnforced=False warning by updateStatus.
func (r *ClusterReconciler) reconcileNetworkPolicies(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	if cluster.NetworkPoliciesDisabled() {
		return r.deleteNetworkPolicies(ctx, cluster)
	}
	for _, desired := range networkpolicy.All(cluster) {
		np := desired
		// Exact (not subset) comparison: a security allowlist must re-apply on ANY divergence so a
		// Force SSA prunes both an injected EXTRA ingress rule and a stale entry left by a narrowing
		// of the operator's own policy (DeepDerivative, a subset check, would miss both).
		if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, np, func(cur *networkingv1.NetworkPolicy) bool {
			return !equality.Semantic.DeepEqual(np.Spec, cur.Spec)
		}); err != nil {
			return err
		}
	}
	return nil
}

// deleteNetworkPolicies best-effort removes the operator-generated storage-plane policies on opt-out. It
// derives the names from networkpolicy.All so a future generator (e.g. P2.5d storcon ingress) is torn
// down automatically, and only deletes a policy this Cluster actually controls — so opt-out can never
// clobber a same-named user/third-party policy.
func (r *ClusterReconciler) deleteNetworkPolicies(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	for _, gen := range networkpolicy.All(cluster) {
		var existing networkingv1.NetworkPolicy
		if err := r.Get(ctx, client.ObjectKey{Name: gen.GetName(), Namespace: cluster.Namespace}, &existing); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return err
		}
		if ref := metav1.GetControllerOf(&existing); ref == nil || ref.UID != cluster.UID {
			// not ours — leave it alone.
			continue
		}
		if err := r.Delete(ctx, &existing); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (r *ClusterReconciler) reconcileJWTKeys(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	log := logf.FromContext(ctx)

	var secret corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Name: fmt.Sprintf("cluster-%s-jwt", cluster.Name), Namespace: cluster.Namespace}, &secret)
	if err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	log.Info("Creating new JWT keys secret for cluster", "cluster", cluster.Name)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}

	privKeyVBytes, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	privKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privKeyVBytes})

	pubKeyVBytes, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return err
	}
	pubKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubKeyVBytes})

	jwtSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("cluster-%s-jwt", cluster.Name),
			Namespace: cluster.Namespace,
		},
		Data: map[string][]byte{
			"private.pem": privKeyPEM,
			"public.pem":  pubKeyPEM,
		},
	}

	if err := ctrl.SetControllerReference(cluster, jwtSecret, r.Scheme); err != nil {
		return fmt.Errorf("failed to set controller reference: %w", err)
	}
	// Tolerate AlreadyExists: the existence Get is cache-served and can lag a fresh Create.
	if err := r.Create(ctx, jwtSecret); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

func (r *ClusterReconciler) reconcileStorageController(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	dep := storagecontroller.Deployment(cluster)
	if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, dep, func(cur *appsv1.Deployment) bool {
		return !equality.Semantic.DeepDerivative(dep.Spec, cur.Spec)
	}); err != nil {
		return err
	}

	svc := storagecontroller.Service(cluster)
	return utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, svc, func(cur *corev1.Service) bool {
		return !equality.Semantic.DeepDerivative(svc.Spec, cur.Spec)
	})
}

// reconcilePgBouncer brings up the transaction-mode pooler in front of the BYO control-plane DB
// (G.8, §4.4). No-op when the cluster declares no control-plane DB (level-triggered: the pooler
// is only meaningful once a CP-DB exists). gate connects to the DB directly, bypassing this pooler.
func (r *ClusterReconciler) reconcilePgBouncer(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	if cluster.Spec.ControlPlaneDatabaseSecret == nil {
		// Level-triggered: if a CP-DB was previously declared and then removed, tear the pooler
		// down (it is owner-referenced to the still-alive Cluster, so owner-GC won't collect it).
		// Leaving it running would hold a server connection against the §4.4 connection budget.
		return r.deletePgBouncer(ctx, cluster)
	}

	image, err := resolveComputeImage(cluster.Spec.ComputeImage, cluster.Spec.DefaultPGVersion)
	if err != nil {
		return err
	}

	// Stamp the CP-DB Secret's resourceVersion into the pod template so credential rotation rolls
	// the pod (the entrypoint reads the secret env only at startup). Absent secret → empty revision
	// (the pod still comes up and rolls once the secret appears/changes).
	var cpdbSecret corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Name: cluster.Spec.ControlPlaneDatabaseSecret.Name, Namespace: cluster.Namespace}, &cpdbSecret); err != nil && !apierrors.IsNotFound(err) {
		return err
	}

	cm := pgbouncer.ConfigMap(cluster)
	if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, cm, func(cur *corev1.ConfigMap) bool {
		return !equality.Semantic.DeepDerivative(cm.Data, cur.Data)
	}); err != nil {
		return err
	}

	dep := pgbouncer.Deployment(cluster, image, cpdbSecret.ResourceVersion)
	if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, dep, func(cur *appsv1.Deployment) bool {
		return !equality.Semantic.DeepDerivative(dep.Spec, cur.Spec)
	}); err != nil {
		return err
	}

	svc := pgbouncer.Service(cluster)
	return utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, svc, func(cur *corev1.Service) bool {
		return !equality.Semantic.DeepDerivative(svc.Spec, cur.Spec)
	})
}

// deletePgBouncer best-effort removes the pooler's Deployment/Service/ConfigMap when the cluster
// no longer declares a control-plane DB. NotFound is ignored (nothing to tear down).
func (r *ClusterReconciler) deletePgBouncer(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	name := pgbouncer.Name(cluster.Name)
	objs := []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cluster.Namespace}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cluster.Namespace}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: pgbouncer.ConfigMapName(cluster.Name), Namespace: cluster.Namespace}},
	}
	for _, o := range objs {
		if err := r.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (r *ClusterReconciler) reconcileStorageBroker(ctx context.Context, cluster *neonv1alpha1.Cluster) error {
	dep := storagebroker.Deployment(cluster)
	if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, dep, func(cur *appsv1.Deployment) bool {
		return !equality.Semantic.DeepDerivative(dep.Spec, cur.Spec)
	}); err != nil {
		return err
	}

	svc := storagebroker.Service(cluster)
	return utils.ReconcileSSA(ctx, r.Client, r.Scheme, cluster, svc, func(cur *corev1.Service) bool {
		return !equality.Semantic.DeepDerivative(svc.Spec, cur.Spec)
	})
}
