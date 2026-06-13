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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// SafekeeperSetSpec is the desired state of a heterogeneous safekeeper pool (§3.2). It also carries
// WAL-retention sizing (§3.6). The default pool is materialized by NeonCluster; a SafekeeperSet adds
// an additional pool. The operator assigns per-member IDs and reconciles a StatefulSet (P2.5).
// +kubebuilder:validation:XValidation:rule="has(self.bucketCredentialsSecret.name) && size(self.bucketCredentialsSecret.name) > 0",message="bucketCredentialsSecret.name is required"
type SafekeeperSetSpec struct {
	// Cluster is the NeonCluster this pool belongs to.
	// +kubebuilder:validation:MinLength:=1
	Cluster string `json:"cluster"`

	// Replicas is the pool size. Safekeepers form a Paxos quorum, so at least 3 are required.
	// +kubebuilder:default:=3
	// +kubebuilder:validation:Minimum:=3
	Replicas int32 `json:"replicas,omitempty"`

	// BucketCredentialsSecret references the S3 credentials for WAL offload (--remote-storage).
	// Namespace-local. Without remote storage a safekeeper never advances backup_lsn / truncates WAL.
	BucketCredentialsSecret *corev1.SecretReference `json:"bucketCredentialsSecret"`

	// StorageConfig is the per-member PVC template.
	StorageConfig StorageConfig `json:"storageConfig"`

	// MaxTimelineDiskUsageBytes is the hard per-timeline WAL disk limit
	// (--max-timeline-disk-usage-bytes); a last-resort fuse behind compute backpressure (§3.6, D.5).
	// Unset/0 = disabled.
	// +optional
	// +kubebuilder:validation:Minimum:=0
	MaxTimelineDiskUsageBytes *int64 `json:"maxTimelineDiskUsageBytes,omitempty"`

	// WAL-retention disk sizing (§3.6): disk_per_safekeeper >= peakWriteRate × s3OutageSurvivalSeconds
	// × safetyFactor. The three inputs below let the operator compute/validate the PVC size from the
	// spec; the actual computation + the open SK floor calibration land in P2.5 (RFC §3.6 / P1.6).

	// S3OutageSurvivalSeconds sizes WAL retention so the pool survives an object-storage outage of
	// this duration before local WAL disks fill (§3.6). Maximum bounds it well under int32 so a value
	// the API accepts cannot overflow the typed decode in the reconciler.
	// +kubebuilder:default:=3600
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=31536000
	S3OutageSurvivalSeconds int32 `json:"s3OutageSurvivalSeconds,omitempty"`

	// SafetyFactorPercent is the §3.6 safety_factor expressed as an integer percent (150 = 1.5×).
	// +kubebuilder:default:=150
	// +kubebuilder:validation:Minimum:=100
	// +kubebuilder:validation:Maximum:=1000
	SafetyFactorPercent int32 `json:"safetyFactorPercent,omitempty"`

	// PeakWriteRateBytesPerSecond is the expected peak WAL write rate per safekeeper — the third
	// §3.6 sizing input. When unset the operator falls back to a measured/configured rate (P2.5).
	// Maximum bounds it so rate × survival × safetyFactor cannot overflow int64 in the sizing formula
	// (1 TB/s is far above any real WAL rate).
	// +optional
	// +kubebuilder:validation:Minimum:=0
	// +kubebuilder:validation:Maximum:=1099511627776
	PeakWriteRateBytesPerSecond *int64 `json:"peakWriteRateBytesPerSecond,omitempty"`

	// TopologySpread is the spread domain for member placement (e.g. zone).
	// +optional
	TopologySpread string `json:"topologySpread,omitempty"`
}

// SafekeeperSetStatus is the observed state of a SafekeeperSet.
type SafekeeperSetStatus struct {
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
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=".spec.replicas"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// SafekeeperSet is the Schema for the safekeepersets API — an additional safekeeper pool (§3.2/§3.6).
type SafekeeperSet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// +required
	Spec SafekeeperSetSpec `json:"spec"`

	// +optional
	Status SafekeeperSetStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// SafekeeperSetList contains a list of SafekeeperSet.
type SafekeeperSetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []SafekeeperSet `json:"items"`
}

func init() {
	SchemeBuilder.Register(&SafekeeperSet{}, &SafekeeperSetList{})
}
