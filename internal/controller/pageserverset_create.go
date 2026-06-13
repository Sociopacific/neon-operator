package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/specs/pageserver"
	"oltp.molnett.org/neon-operator/specs/pageserverset"
	"oltp.molnett.org/neon-operator/utils"
)

// createPageserverSetResources materializes the pool's members: each member is a single-pod STS with a
// distinct pageserver ID, reusing the proven singular pageserver spec generators (ConfigMap + Service +
// StatefulSet). Child objects are owner-referenced to the Set. Returns the names of members whose disk
// could not be resized in place (immutable VolumeClaimTemplate) so the caller can surface a non-retrying
// condition instead of hot-looping (the §3.6 formula is absent here, but StorageConfig.Size is still a
// mutable input to an immutable template — the same wedge as SafekeeperSet).
func (r *PageserverSetReconciler) createPageserverSetResources(ctx context.Context, set *neonv1alpha1.PageserverSet) (resizeBlocked []string, err error) {
	log := logf.FromContext(ctx)

	var cluster neonv1alpha1.Cluster
	if err := r.Get(ctx, types.NamespacedName{Name: set.Spec.Cluster, Namespace: set.Namespace}, &cluster); err != nil {
		return nil, fmt.Errorf("failed to get parent cluster %q: %w", set.Spec.Cluster, err)
	}
	if set.Spec.BucketCredentialsSecret == nil {
		return nil, fmt.Errorf("bucketCredentialsSecret is required")
	}
	var bucketSecret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: set.Spec.BucketCredentialsSecret.Name, Namespace: set.Namespace}, &bucketSecret); err != nil {
		return nil, fmt.Errorf("failed to get bucket credentials secret: %w", err)
	}
	for _, key := range []string{"BUCKET_NAME", "AWS_REGION"} {
		if len(bucketSecret.Data[key]) == 0 {
			return nil, fmt.Errorf("bucket credentials secret %q: key %s is empty or missing", bucketSecret.Name, key)
		}
	}
	// Validate the requested PVC size up front and fail-closed on a malformed quantity, rather than
	// letting the singular generator's resource.MustParse panic the whole pool's reconcile.
	if _, err := resource.ParseQuantity(set.Spec.StorageConfig.Size); err != nil {
		return nil, fmt.Errorf("invalid storageConfig.size %q: %w", set.Spec.StorageConfig.Size, err)
	}

	expectedSTS := map[string]bool{}
	for idx := int32(0); idx < set.Spec.Replicas; idx++ {
		member := pageserverset.MemberPageserver(set, idx)
		stsName := pageserver.Name(member)
		expectedSTS[stsName] = true

		cm := pageserver.ConfigMap(member, &bucketSecret)
		if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, set, cm, func(cur *corev1.ConfigMap) bool {
			return !equality.Semantic.DeepDerivative(cm.Data, cur.Data)
		}); err != nil {
			return resizeBlocked, err
		}

		svc := pageserver.Service(member)
		if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, set, svc, func(cur *corev1.Service) bool {
			return !equality.Semantic.DeepDerivative(svc.Spec, cur.Spec)
		}); err != nil {
			return resizeBlocked, err
		}
		headless := pageserver.HeadlessService(member)
		if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, set, headless, func(cur *corev1.Service) bool {
			return !equality.Semantic.DeepDerivative(headless.Spec, cur.Spec)
		}); err != nil {
			return resizeBlocked, err
		}

		// VolumeClaimTemplates are immutable: if an EXISTING member STS differs from the freshly-built
		// one in an immutable volume field (the disk size, or an explicit storage class), do NOT attempt
		// the (forbidden) patch — that would hot-loop forever and falsely report ResourceCreateFailed.
		// Leave it serving at the old volume and surface a resize-pending condition; in-place PVC growth
		// is a follow-up.
		sts := pageserver.StatefulSet(member, cluster.Spec.NeonImage)
		var existing appsv1.StatefulSet
		if getErr := r.Get(ctx, types.NamespacedName{Name: stsName, Namespace: set.Namespace}, &existing); getErr == nil {
			if stsVolumeImmutableDiff(&existing, sts) {
				resizeBlocked = append(resizeBlocked, stsName)
				continue
			}
		}
		if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, set, sts, func(cur *appsv1.StatefulSet) bool {
			return !equality.Semantic.DeepDerivative(sts.Spec, cur.Spec)
		}); err != nil {
			return resizeBlocked, err
		}
	}

	if err := r.pruneOrphanMembers(ctx, set, expectedSTS); err != nil {
		return resizeBlocked, err
	}
	log.Info("Reconciled pageserver set members", "replicas", set.Spec.Replicas, "resizeBlocked", len(resizeBlocked))
	return resizeBlocked, nil
}

// pruneOrphanMembers deletes member StatefulSets (and their Services, ConfigMaps and PVCs) that belong to
// this Set but are no longer in the desired member range — i.e. on a scale-down. Without this, removed
// members leak STS/Service/ConfigMap/PVC and keep registering with the storage controller.
func (r *PageserverSetReconciler) pruneOrphanMembers(ctx context.Context, set *neonv1alpha1.PageserverSet, expectedSTS map[string]bool) error {
	log := logf.FromContext(ctx)

	var stsList appsv1.StatefulSetList
	if err := r.List(ctx, &stsList, client.InNamespace(set.Namespace)); err != nil {
		return err
	}
	for i := range stsList.Items {
		sts := &stsList.Items[i]
		if !ownedBy(sts.OwnerReferences, set.UID) || expectedSTS[sts.Name] {
			continue
		}
		log.Info("Pruning orphaned pageserver member (scale-down)", "statefulset", sts.Name)
		if err := r.Delete(ctx, sts); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		// STS deletion does not reclaim its PVC; delete it explicitly to free the disk.
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "pageserver-storage-" + sts.Name + "-0", Namespace: set.Namespace}}
		if err := r.Delete(ctx, pvc); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}

	// ConfigMaps are named after the member STS (one pageserver.toml per member).
	var cmList corev1.ConfigMapList
	if err := r.List(ctx, &cmList, client.InNamespace(set.Namespace)); err != nil {
		return err
	}
	for i := range cmList.Items {
		cm := &cmList.Items[i]
		if !ownedBy(cm.OwnerReferences, set.UID) || expectedSTS[cm.Name] {
			continue
		}
		log.Info("Pruning orphaned pageserver member ConfigMap (scale-down)", "configmap", cm.Name)
		if err := r.Delete(ctx, cm); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}

	var svcList corev1.ServiceList
	if err := r.List(ctx, &svcList, client.InNamespace(set.Namespace)); err != nil {
		return err
	}
	for i := range svcList.Items {
		svc := &svcList.Items[i]
		if !ownedBy(svc.OwnerReferences, set.UID) {
			continue
		}
		// services are named <stsName> and <stsName>-headless; keep those whose base STS is expected.
		base := svc.Name
		if len(base) > len("-headless") && base[len(base)-len("-headless"):] == "-headless" {
			base = base[:len(base)-len("-headless")]
		}
		if expectedSTS[base] {
			continue
		}
		log.Info("Pruning orphaned pageserver member service (scale-down)", "service", svc.Name)
		if err := r.Delete(ctx, svc); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// updatePageserverSetStatus aggregates member-STS readiness into the Set's conditions.
func (r *PageserverSetReconciler) updatePageserverSetStatus(ctx context.Context, set *neonv1alpha1.PageserverSet, resizeBlocked []string, reconcileErr error) error {
	ready := int32(0)
	for idx := int32(0); idx < set.Spec.Replicas; idx++ {
		member := pageserverset.MemberPageserver(set, idx)
		var sts appsv1.StatefulSet
		if err := r.Get(ctx, types.NamespacedName{Name: pageserver.Name(member), Namespace: set.Namespace}, &sts); err == nil {
			if ownedBy(sts.OwnerReferences, set.UID) && utils.IsStatefulSetReady(&sts) {
				ready++
			}
		}
	}
	total := set.Spec.Replicas

	return utils.PatchStatus(ctx, r.Client, set, func(s *neonv1alpha1.PageserverSet) {
		s.Status.ObservedGeneration = s.Generation
		conds := &s.Status.Conditions

		if reconcileErr != nil {
			utils.SetCondition(s, conds, utils.ConditionAvailable, metav1.ConditionFalse, utils.ReasonResourceCreateFailed, reconcileErr.Error())
			utils.SetCondition(s, conds, utils.ConditionProgressing, metav1.ConditionTrue, utils.ReasonReconciling, "Retrying after member reconcile failure")
			return
		}

		if len(resizeBlocked) > 0 {
			// not retried (would hot-loop on the immutable VolumeClaimTemplate); members keep serving.
			utils.SetCondition(s, conds, utils.ConditionResourcesReady, metav1.ConditionFalse, utils.ReasonResizeNotApplied,
				fmt.Sprintf("disk resize for %d member(s) not applied in place (immutable StatefulSet volume); recreate or expand the PVC manually", len(resizeBlocked)))
		} else {
			utils.SetCondition(s, conds, utils.ConditionResourcesReady, metav1.ConditionTrue, utils.ReasonAsExpected, "Member resources reconciled")
		}

		if ready == total {
			utils.SetCondition(s, conds, utils.ConditionAvailable, metav1.ConditionTrue, utils.ReasonAsExpected, fmt.Sprintf("All %d pageserver members are Ready", total))
			utils.SetCondition(s, conds, utils.ConditionProgressing, metav1.ConditionFalse, utils.ReasonAsExpected, "Pool at desired state")
		} else {
			utils.SetCondition(s, conds, utils.ConditionAvailable, metav1.ConditionFalse, utils.ReasonChildDeploymentNotAvailable, fmt.Sprintf("%d/%d pageserver members Ready", ready, total))
			utils.SetCondition(s, conds, utils.ConditionProgressing, metav1.ConditionTrue, utils.ReasonReconciling, "Waiting for member StatefulSets to become Ready")
		}
	})
}
