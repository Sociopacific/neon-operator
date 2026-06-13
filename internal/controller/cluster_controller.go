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
	"context"
	"errors"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/internal/controlplane/cpdbprobe"
	"oltp.molnett.org/neon-operator/internal/controlplane/scdbprobe"
	"oltp.molnett.org/neon-operator/specs/pgbouncer"
	"oltp.molnett.org/neon-operator/specs/storagebroker"
	"oltp.molnett.org/neon-operator/specs/storagecontroller"
	"oltp.molnett.org/neon-operator/utils"
)

// This is not a proper error. It indicated we should return a empty requeue after an object has been changed.
var ErrRequeueAfterChange = errors.New("requeue after change")

// ClusterReconciler reconciles a Cluster object
type ClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=clusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=clusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=clusters/finalizers,verbs=update
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=projects,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=projects/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=projects/finalizers,verbs=update
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=branches,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=branches/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=neon.oltp.molnett.org,resources=branches/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete

func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	log.Info("Reconcile loop start", "request", req)
	defer func() {
		log.Info("Reconcile loop end", "request", req)
	}()

	cluster, err := r.getCluster(ctx, req)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cluster == nil {
		// Deleted: drop its probe gauge series so they don't leak / read stale-healthy.
		cpdbprobe.Delete(req.Name, req.Namespace)
		scdbprobe.Delete(req.Name, req.Namespace)
		return ctrl.Result{}, nil
	}
	if !cluster.DeletionTimestamp.IsZero() {
		// Being deleted: don't re-create child resources during the grace window (owner-ref GC
		// handles teardown). No finalizer is registered, so nothing else to do here.
		return ctrl.Result{}, nil
	}

	ctx = context.WithValue(ctx, utils.ClusterNameKey, cluster.Name)

	result, err := r.reconcile(ctx, cluster)
	if errors.Is(err, ErrRequeueAfterChange) {
		return result, nil
	} else if err != nil {
		log.Error(err, "Reconcile failed")
		return ctrl.Result{}, err
	}

	return result, nil
}

//nolint:unparam
func (r *ClusterReconciler) reconcile(ctx context.Context, cluster *neonv1alpha1.Cluster) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	createErr := r.createClusterResources(ctx, cluster)
	if createErr != nil {
		log.Error(createErr, "error while creating cluster resources")
	}

	if err := r.updateStatus(ctx, cluster, createErr); err != nil {
		log.Error(err, "failed to update cluster status")
		return ctrl.Result{}, err
	}

	if createErr != nil {
		return ctrl.Result{}, fmt.Errorf("not able to create cluster resources: %w", createErr)
	}
	// Requeue to keep the continuous conformance-probes running without spec changes: BOTH the CP-DB
	// (§4.4) and the storage-controller placement DB (§8.2). The placement DB is the required field, so
	// the canonical cluster (which may declare no CP-DB) must still requeue, or its placement probe
	// would run exactly once and then never re-evaluate.
	if probesActive(cluster) {
		return ctrl.Result{RequeueAfter: probeInterval}, nil
	}
	return ctrl.Result{}, nil
}

// probesActive reports whether any continuous DB conformance-probe should keep requeuing for this
// cluster — true when either BYO database is declared.
func probesActive(cluster *neonv1alpha1.Cluster) bool {
	return cluster.Spec.ControlPlaneDatabaseSecret != nil || cluster.Spec.StorageControllerDatabaseSecret != nil
}

func (r *ClusterReconciler) updateStatus(ctx context.Context, cluster *neonv1alpha1.Cluster, reconcileErr error) error {
	scAvailable, scReason, scMessage := r.deploymentState(ctx, cluster, storagecontroller.Name(cluster.Name), "Storage controller")
	sbAvailable, sbReason, sbMessage := r.deploymentState(ctx, cluster, storagebroker.Name(cluster.Name), "Storage broker")

	// PgBouncer is only relevant once a control-plane DB is declared; otherwise it is not part of
	// the readiness aggregate (no condition set).
	pgbConfigured := cluster.Spec.ControlPlaneDatabaseSecret != nil
	pgbAvailable, pgbReason, pgbMessage := metav1.ConditionTrue, "", ""
	if pgbConfigured {
		pgbAvailable, pgbReason, pgbMessage = r.deploymentState(ctx, cluster, pgbouncer.Name(cluster.Name), "PgBouncer")
	}

	// Colocation warning (§3.1): does NOT gate Available — surfaces a failure-domain risk.
	coloEval, coloated, coloMsg := r.evaluateColocation(ctx, cluster)

	// Storage-plane NetworkPolicy opt-out warning (§3.1/§6): also non-gating.
	npDisabled := cluster.NetworkPoliciesDisabled()

	// Continuous conformance-probe (§4.4): reflected as its own condition, also not gating Available
	// (the BYO DB is the customer's contour; we surface, not block).
	probeStatus, probeRes := r.probeControlPlaneDB(ctx, cluster)
	if probeStatus == probeNotConfigured {
		cpdbprobe.Delete(cluster.Name, cluster.Namespace) // clear stale gauge series
	}

	// Same durability/HA conformance-probe against the storage-controller placement DB (§8.2): it holds
	// pageserver generation numbers that must survive a crash/restore (§8 mode 13). Non-gating.
	scProbeStatus, scProbeRes := r.probeStorageControllerDB(ctx, cluster)
	if scProbeStatus == probeNotConfigured {
		scdbprobe.Delete(cluster.Name, cluster.Namespace)
	}

	return utils.PatchStatus(ctx, r.Client, cluster, func(c *neonv1alpha1.Cluster) {
		c.Status.ObservedGeneration = c.Generation
		conds := &c.Status.Conditions

		utils.SetCondition(c, conds, utils.ConditionStorageControllerAvailable, scAvailable, scReason, scMessage)
		utils.SetCondition(c, conds, utils.ConditionStorageBrokerAvailable, sbAvailable, sbReason, sbMessage)
		if pgbConfigured {
			utils.SetCondition(c, conds, utils.ConditionPgBouncerAvailable, pgbAvailable, pgbReason, pgbMessage)
		} else {
			// CP-DB undeclared: drop any stale condition from a prior configured state so the
			// aggregate Available does not keep reporting a pooler that no longer exists.
			meta.RemoveStatusCondition(conds, utils.ConditionPgBouncerAvailable)
		}

		switch {
		case !coloEval:
			meta.RemoveStatusCondition(conds, utils.ConditionDatabaseColocated)
		case coloated:
			utils.SetCondition(c, conds, utils.ConditionDatabaseColocated, metav1.ConditionTrue, utils.ReasonDatabasesColocated, coloMsg)
		default:
			utils.SetCondition(c, conds, utils.ConditionDatabaseColocated, metav1.ConditionFalse, utils.ReasonDatabasesSeparate, coloMsg)
		}

		switch {
		case probeStatus == probeNotConfigured:
			meta.RemoveStatusCondition(conds, utils.ConditionControlPlaneDBConformant)
		case probeStatus == probeSecretUnavailable:
			// transient: hold Unknown rather than dropping the condition (no flap on apiserver blips)
			utils.SetCondition(c, conds, utils.ConditionControlPlaneDBConformant, metav1.ConditionUnknown, utils.ReasonProbeFailed, "control-plane DB secret not readable yet")
		case probeRes.Conformant:
			utils.SetCondition(c, conds, utils.ConditionControlPlaneDBConformant, metav1.ConditionTrue, probeRes.Reason, probeRes.Message)
		default:
			utils.SetCondition(c, conds, utils.ConditionControlPlaneDBConformant, metav1.ConditionFalse, probeRes.Reason, probeRes.Message)
		}

		switch {
		case scProbeStatus == probeNotConfigured:
			meta.RemoveStatusCondition(conds, utils.ConditionStorageControllerDBConformant)
		case scProbeStatus == probeSecretUnavailable:
			utils.SetCondition(c, conds, utils.ConditionStorageControllerDBConformant, metav1.ConditionUnknown, utils.ReasonProbeFailed, "storage-controller placement DB secret not readable yet")
		case scProbeRes.Conformant:
			utils.SetCondition(c, conds, utils.ConditionStorageControllerDBConformant, metav1.ConditionTrue, scProbeRes.Reason, scProbeRes.Message)
		default:
			utils.SetCondition(c, conds, utils.ConditionStorageControllerDBConformant, metav1.ConditionFalse, scProbeRes.Reason, scProbeRes.Message)
		}

		switch {
		case npDisabled:
			utils.SetCondition(c, conds, utils.ConditionNetworkPoliciesEnforced, metav1.ConditionFalse, utils.ReasonOptedOut,
				"storage-plane NetworkPolicies are disabled via spec.networkPolicy.disabled (§3.1/§6 security invariant opted out)")
		case reconcileErr != nil:
			// The reconcile (which includes generating the policies) failed; don't claim the allowlist
			// is in place. (Actual packet enforcement still depends on the cluster's CNI.)
			utils.SetCondition(c, conds, utils.ConditionNetworkPoliciesEnforced, metav1.ConditionUnknown, utils.ReasonReconciling,
				"storage-plane NetworkPolicy generation has not completed (reconcile error)")
		default:
			utils.SetCondition(c, conds, utils.ConditionNetworkPoliciesEnforced, metav1.ConditionTrue, utils.ReasonAsExpected,
				"storage-plane NetworkPolicy allowlist generated (packet enforcement depends on the CNI)")
		}

		if reconcileErr != nil {
			utils.SetCondition(c, conds, utils.ConditionAvailable, metav1.ConditionFalse, utils.ReasonResourceCreateFailed, reconcileErr.Error())
			utils.SetCondition(c, conds, utils.ConditionProgressing, metav1.ConditionTrue, utils.ReasonReconciling, "Retrying after resource creation failure")
			return
		}

		switch {
		case scAvailable == metav1.ConditionTrue && sbAvailable == metav1.ConditionTrue && pgbAvailable == metav1.ConditionTrue:
			utils.SetCondition(c, conds, utils.ConditionAvailable, metav1.ConditionTrue, utils.ReasonAsExpected, "Cluster components are Available")
			utils.SetCondition(c, conds, utils.ConditionProgressing, metav1.ConditionFalse, utils.ReasonAsExpected, "Cluster is at desired state")
		default:
			utils.SetCondition(c, conds, utils.ConditionAvailable, metav1.ConditionFalse, utils.ReasonChildDeploymentNotAvailable, "One or more cluster components are not Available")
			utils.SetCondition(c, conds, utils.ConditionProgressing, metav1.ConditionTrue, utils.ReasonReconciling, "Waiting for child Deployments to become Available")
		}
	})
}

func (r *ClusterReconciler) deploymentState(ctx context.Context, cluster *neonv1alpha1.Cluster, name, label string) (metav1.ConditionStatus, string, string) {
	dep := &appsv1.Deployment{}
	err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: cluster.Namespace}, dep)
	switch {
	case apierrors.IsNotFound(err):
		return metav1.ConditionFalse, utils.ReasonChildResourceMissing, fmt.Sprintf("%s Deployment has not been observed yet", label)
	case err != nil:
		return metav1.ConditionUnknown, utils.ReasonChildResourceMissing, err.Error()
	case utils.IsDeploymentAvailable(dep):
		return metav1.ConditionTrue, utils.ReasonAsExpected, fmt.Sprintf("%s Deployment is Available", label)
	default:
		return metav1.ConditionFalse, utils.ReasonChildDeploymentNotAvailable, fmt.Sprintf("%s Deployment is not yet Available", label)
	}
}

func (r *ClusterReconciler) getCluster(ctx context.Context, req ctrl.Request) (*neonv1alpha1.Cluster, error) {
	log := logf.FromContext(ctx)
	cluster := &neonv1alpha1.Cluster{}
	if err := r.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			log.Info("Cluster has been deleted")
			return nil, nil
		}

		return nil, fmt.Errorf("cannot get the resource: %w", err)
	}
	return cluster, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&neonv1alpha1.Cluster{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		// Owned Secrets (internal CA, JWT keys) self-heal on deletion/change.
		Owns(&corev1.Secret{}).
		// Storage-plane NetworkPolicies (§3.1/§6) self-heal on deletion/change.
		Owns(&networkingv1.NetworkPolicy{}).
		// Watch the BYO DB Secrets (not owned) so credential rotation triggers an immediate
		// reconcile — the pooler rollout (resourceVersion annotation) and conformance-probe must
		// not depend solely on the periodic probe requeue.
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.clustersForSecret)).
		Named("cluster").
		Complete(r)
}

// clustersForSecret maps a Secret to the Cluster(s) that reference it (CP-DB or placement-DB), so a
// secret change enqueues those clusters.
func (r *ClusterReconciler) clustersForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	var clusters neonv1alpha1.ClusterList
	if err := r.List(ctx, &clusters, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for i := range clusters.Items {
		c := &clusters.Items[i]
		cp := c.Spec.ControlPlaneDatabaseSecret
		sc := c.Spec.StorageControllerDatabaseSecret
		if (cp != nil && cp.Name == obj.GetName()) || (sc != nil && sc.Name == obj.GetName()) {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: c.Name, Namespace: c.Namespace}})
		}
	}
	return reqs
}
