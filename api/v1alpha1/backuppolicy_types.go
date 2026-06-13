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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ScrubberPolicy schedules storage_scrubber S3-vs-catalog reconciliation (§2). Dry-run (verify only)
// by default; deletion only with deleteEnabled, after a grace window between orphan detection and
// removal (§2/§8.11) — a component that treats the catalog as the delete authority must survive a
// catalog restore without false deletions.
// +kubebuilder:validation:XValidation:rule="!has(self.deleteEnabled) || !self.deleteEnabled || self.deleteGraceHours > 0",message="deleteGraceHours must be > 0 when deleteEnabled (no zero-grace orphan deletion, §2)"
type ScrubberPolicy struct {
	// Schedule is the scrubber cron schedule (validated for cron syntax by the reconciler, P2.5).
	// +kubebuilder:default:="0 3 * * *"
	// +kubebuilder:validation:MinLength:=1
	Schedule string `json:"schedule,omitempty"`

	// DeleteEnabled turns on actual orphan deletion; default false = dry-run verification only (§2).
	// +optional
	DeleteEnabled bool `json:"deleteEnabled,omitempty"`

	// DeleteGraceHours is the pause between orphan detection and deletion (§2/§8.11).
	// +kubebuilder:default:=24
	// +kubebuilder:validation:Minimum:=0
	// +kubebuilder:validation:Maximum:=8760
	DeleteGraceHours int32 `json:"deleteGraceHours,omitempty"`
}

// CatalogRetention configures the operations/audit partition retention (§4.4); detach+drop of old
// partitions is a background cron.
type CatalogRetention struct {
	// +kubebuilder:default:=90
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=36500
	OperationsDays int32 `json:"operationsDays,omitempty"`
	// +kubebuilder:default:=365
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=36500
	AuditDays int32 `json:"auditDays,omitempty"`
}

// ControlPlaneBackup declares the BYO control-plane DB backup (PITR mandatory, §4.4). The actual
// pg_dump/WAL backup is the user's responsibility; the operator validates this policy is present.
type ControlPlaneBackup struct {
	// Schedule is the expected CP-DB backup cron (cron syntax validated by the reconciler, P2.5).
	// +kubebuilder:default:="0 2 * * *"
	// +kubebuilder:validation:MinLength:=1
	Schedule string `json:"schedule,omitempty"`
	// RetentionDays is the expected PITR/backup retention.
	// +kubebuilder:default:=7
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=36500
	RetentionDays int32 `json:"retentionDays,omitempty"`
}

// BackupPolicySpec is the desired state of a BackupPolicy (§3.2): scrubber schedules + the CP-DB
// backup policy the operator validates. Restoring the CP-DB from backup auto-activates the GC
// restore-quarantine (§8.11).
type BackupPolicySpec struct {
	// Cluster is the NeonCluster this policy applies to.
	// +kubebuilder:validation:MinLength:=1
	Cluster string `json:"cluster"`

	// +optional
	// +kubebuilder:default:={}
	Scrubber ScrubberPolicy `json:"scrubber,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	Retention CatalogRetention `json:"retention,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	ControlPlaneBackup ControlPlaneBackup `json:"controlPlaneBackup,omitempty"`

	// RestoreQuarantineHours is the GC restore-quarantine window (§8.11): after a CP-DB restore from
	// backup, all destructive actions (branch GC, scrubber deletion) are blocked for this long while
	// only dry-run reconciliations run. Default 24h (§8.11, configurable).
	// +kubebuilder:default:=24
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=8760
	RestoreQuarantineHours int32 `json:"restoreQuarantineHours,omitempty"`
}

// BackupPolicyStatus is the observed state of a BackupPolicy.
type BackupPolicyStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=".spec.cluster"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// BackupPolicy is the Schema for the backuppolicies API (§3.2).
type BackupPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// +required
	Spec BackupPolicySpec `json:"spec"`

	// +optional
	Status BackupPolicyStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// BackupPolicyList contains a list of BackupPolicy.
type BackupPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []BackupPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&BackupPolicy{}, &BackupPolicyList{})
}
