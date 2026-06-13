package controller

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	neonv1alpha1 "oltp.molnett.org/neon-operator/api/v1alpha1"
	"oltp.molnett.org/neon-operator/specs/safekeeper"
	"oltp.molnett.org/neon-operator/specs/safekeeperset"
	"oltp.molnett.org/neon-operator/utils"
)

// createSafekeeperSetResources materializes the pool's members: each member is a single-pod STS with
// a distinct safekeeper ID (quorum) and the §3.6 formula-computed PVC size. The proven singular
// safekeeper spec generators are reused per member; child objects are owner-referenced to the Set.
// Returns the names of members whose disk could not be resized in place (immutable VolumeClaimTemplate)
// so the caller can surface a non-retrying condition instead of hot-looping.
func (r *SafekeeperSetReconciler) createSafekeeperSetResources(ctx context.Context, set *neonv1alpha1.SafekeeperSet) (resizeBlocked []string, err error) {
	log := logf.FromContext(ctx)

	var cluster neonv1alpha1.Cluster
	if err := r.Get(ctx, types.NamespacedName{Name: set.Spec.Cluster, Namespace: set.Namespace}, &cluster); err != nil {
		return nil, fmt.Errorf("failed to get parent cluster %q: %w", set.Spec.Cluster, err)
	}
	if set.Spec.BucketCredentialsSecret == nil {
		return nil, fmt.Errorf("bucketCredentialsSecret is required: without remote storage a safekeeper never truncates local WAL")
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
	if bytes := safekeeperset.DiskBytes(set.Spec); bytes <= 0 {
		return nil, fmt.Errorf("computed safekeeper disk size is non-positive (%d bytes); check sizing inputs", bytes)
	}

	expectedSTS := map[string]bool{}
	for idx := int32(0); idx < set.Spec.Replicas; idx++ {
		member := safekeeperset.MemberSafekeeper(set, idx)
		stsName := safekeeper.Name(member)
		expectedSTS[stsName] = true

		svc := safekeeper.Service(member)
		if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, set, svc, func(cur *corev1.Service) bool {
			return !equality.Semantic.DeepDerivative(svc.Spec, cur.Spec)
		}); err != nil {
			return resizeBlocked, err
		}
		headless := safekeeper.HeadlessService(member)
		if err := utils.ReconcileSSA(ctx, r.Client, r.Scheme, set, headless, func(cur *corev1.Service) bool {
			return !equality.Semantic.DeepDerivative(headless.Spec, cur.Spec)
		}); err != nil {
			return resizeBlocked, err
		}

		// VolumeClaimTemplates are immutable: if an EXISTING member STS differs from the freshly-built
		// one in an immutable volume field (the §3.6 disk size, or an explicit storage class), do NOT
		// attempt the (forbidden) patch — that would hot-loop forever and falsely report
		// ResourceCreateFailed. Leave it serving at the old volume and surface a resize-pending
		// condition; in-place PVC growth is a follow-up (P2.5/later).
		sts := safekeeper.StatefulSet(member, cluster.Spec.NeonImage, &bucketSecret)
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
	log.Info("Reconciled safekeeper set members", "replicas", set.Spec.Replicas, "resizeBlocked", len(resizeBlocked))
	return resizeBlocked, nil
}

// stsVolumeImmutableDiff reports whether an existing member STS's PVC template differs from the intended
// one in a field a StatefulSet treats as IMMUTABLE — the storage request size or an explicitly-set
// storage class. When it does, the reconciler must NOT attempt the (forbidden) in-place Apply, which
// would hot-loop forever and falsely report ResourceCreateFailed; the member keeps serving at the old
// volume and the caller surfaces a non-retrying ResizeNotApplied condition instead. Shared by both the
// SafekeeperSet and PageserverSet reconcilers.
//
// A nil intended StorageClassName means "cluster default": the live PVC carries the API-defaulted class
// name, which cannot be meaningfully compared to nil, so a class change is only flagged when the intended
// class is explicitly set — otherwise every reconcile would falsely wedge on the defaulted value.
func stsVolumeImmutableDiff(existing, intended *appsv1.StatefulSet) bool {
	ex := vct0(existing)
	in := vct0(intended)
	if ex == nil || in == nil {
		return false
	}
	exSize := ex.Spec.Resources.Requests[corev1.ResourceStorage]
	inSize := in.Spec.Resources.Requests[corev1.ResourceStorage]
	if !exSize.Equal(inSize) {
		return true
	}
	if in.Spec.StorageClassName != nil {
		if ex.Spec.StorageClassName == nil || *ex.Spec.StorageClassName != *in.Spec.StorageClassName {
			return true
		}
	}
	return false
}

// vct0 returns a member STS's first VolumeClaimTemplate, or nil when it has none.
func vct0(sts *appsv1.StatefulSet) *corev1.PersistentVolumeClaim {
	if len(sts.Spec.VolumeClaimTemplates) == 0 {
		return nil
	}
	return &sts.Spec.VolumeClaimTemplates[0]
}

// pruneOrphanMembers deletes member StatefulSets (and their Services + PVCs) that belong to this Set
// but are no longer in the desired member range — i.e. on a scale-down. Without this, removed members
// leak STS/Service/PVC and keep running as stale quorum participants.
func (r *SafekeeperSetReconciler) pruneOrphanMembers(ctx context.Context, set *neonv1alpha1.SafekeeperSet, expectedSTS map[string]bool) error {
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
		log.Info("Pruning orphaned safekeeper member (scale-down)", "statefulset", sts.Name)
		if err := r.Delete(ctx, sts); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		// STS deletion does not reclaim its PVC; delete it explicitly to free the disk.
		pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "safekeeper-storage-" + sts.Name + "-0", Namespace: set.Namespace}}
		if err := r.Delete(ctx, pvc); err != nil && !apierrors.IsNotFound(err) {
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
		log.Info("Pruning orphaned safekeeper member service (scale-down)", "service", svc.Name)
		if err := r.Delete(ctx, svc); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func ownedBy(refs []metav1.OwnerReference, uid types.UID) bool {
	for _, ref := range refs {
		if ref.UID == uid {
			return true
		}
	}
	return false
}

// updateSafekeeperSetStatus aggregates member-STS readiness into the Set's conditions.
func (r *SafekeeperSetReconciler) updateSafekeeperSetStatus(ctx context.Context, set *neonv1alpha1.SafekeeperSet, resizeBlocked []string, reconcileErr error) error {
	ready := int32(0)
	for idx := int32(0); idx < set.Spec.Replicas; idx++ {
		member := safekeeperset.MemberSafekeeper(set, idx)
		var sts appsv1.StatefulSet
		if err := r.Get(ctx, types.NamespacedName{Name: safekeeper.Name(member), Namespace: set.Namespace}, &sts); err == nil {
			if ownedBy(sts.OwnerReferences, set.UID) && utils.IsStatefulSetReady(&sts) {
				ready++
			}
		}
	}
	total := set.Spec.Replicas

	return utils.PatchStatus(ctx, r.Client, set, func(s *neonv1alpha1.SafekeeperSet) {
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
			utils.SetCondition(s, conds, utils.ConditionAvailable, metav1.ConditionTrue, utils.ReasonAsExpected, fmt.Sprintf("All %d safekeeper members are Ready", total))
			utils.SetCondition(s, conds, utils.ConditionProgressing, metav1.ConditionFalse, utils.ReasonAsExpected, "Pool at desired state")
		} else {
			utils.SetCondition(s, conds, utils.ConditionAvailable, metav1.ConditionFalse, utils.ReasonChildDeploymentNotAvailable, fmt.Sprintf("%d/%d safekeeper members Ready", ready, total))
			utils.SetCondition(s, conds, utils.ConditionProgressing, metav1.ConditionTrue, utils.ReasonReconciling, "Waiting for member StatefulSets to become Ready")
		}
	})
}
