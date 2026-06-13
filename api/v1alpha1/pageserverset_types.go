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

// PageserverSetSpec is the desired state of a heterogeneous pageserver pool (§3.2). The default pool
// is materialized by NeonCluster; a PageserverSet adds an additional pool. The operator assigns
// per-member IDs and reconciles a StatefulSet (P2.5); members share this template.
// +kubebuilder:validation:XValidation:rule="has(self.bucketCredentialsSecret.name) && size(self.bucketCredentialsSecret.name) > 0",message="bucketCredentialsSecret.name is required"
type PageserverSetSpec struct {
	// Cluster is the NeonCluster this pool belongs to (storage controller / broker wiring).
	// +kubebuilder:validation:MinLength:=1
	Cluster string `json:"cluster"`

	// Replicas is the pool size. Pageservers do not form a quorum, so a single member is valid.
	// +kubebuilder:default:=3
	// +kubebuilder:validation:Minimum:=1
	Replicas int32 `json:"replicas,omitempty"`

	// BucketCredentialsSecret references the S3 credentials for the pool's pageservers. Namespace-local.
	BucketCredentialsSecret *corev1.SecretReference `json:"bucketCredentialsSecret"`

	// StorageConfig is the per-member PVC template.
	StorageConfig StorageConfig `json:"storageConfig"`

	// TopologySpread is the spread domain for member placement (e.g. zone).
	// +optional
	TopologySpread string `json:"topologySpread,omitempty"`
}

// PageserverSetStatus is the observed state of a PageserverSet.
type PageserverSetStatus struct {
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

// PageserverSet is the Schema for the pageserversets API — an additional pageserver pool (§3.2).
type PageserverSet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// +required
	Spec PageserverSetSpec `json:"spec"`

	// +optional
	Status PageserverSetStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// PageserverSetList contains a list of PageserverSet.
type PageserverSetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []PageserverSet `json:"items"`
}

func init() {
	SchemeBuilder.Register(&PageserverSet{}, &PageserverSetList{})
}
