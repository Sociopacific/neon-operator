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

// ClusterSpec defines the desired state of Cluster
type ClusterSpec struct {
	// Decides how many safekeepers to run in the cluster.
	// +kubebuilder:default:=3
	// +kubebuilder:validation:Minimum:=3
	NumSafekeepers uint8 `json:"numSafekeepers"`

	// Default PostgreSQL version to use if no version is specified in projects.
	// +kubebuilder:validation:Enum=14;15;16;17
	DefaultPGVersion int `json:"defaultPGVersion"`

	// The default Neon image to use for all neon-specific resources.
	// +kubebuilder:default:="neondatabase/neon:8463"
	NeonImage string `json:"neonImage"`

	// The compute-node image template; %d is substituted with the branch's PostgreSQL major version.
	// Pin to the same registry+tag as NeonImage when using your own builds.
	// Must contain exactly one %d verb and no other % verbs.
	// +kubebuilder:default:="neondatabase/compute-node-v%d"
	// +kubebuilder:validation:Pattern=`^[^%]*%d[^%]*$`
	// +optional
	ComputeImage string `json:"computeImage,omitempty"`

	// Reference to a Secret containing credentials for accessing a storage bucket.
	BucketCredentialsSecret *corev1.SecretReference `json:"bucketCredentialsSecret"`

	// Reference to a Secret containing credentials for accessing a storage bucket.
	// Must have a field named "uri"
	StorageControllerDatabaseSecret *corev1.SecretKeySelector `json:"storageControllerDatabaseSecret"`

	// Reference to a Secret describing the BYO control-plane database (separate from the storage
	// controller's placement DB, §4.4). When set, the operator runs a PgBouncer (transaction mode)
	// in front of it for transaction-mode consumers; gate replicas connect to the DB directly,
	// bypassing the pooler (§4.4). The Secret must contain keys: host, port, dbname, user, password,
	// and must reside in the Cluster's namespace (the namespace field is ignored — the secret is
	// consumed namespace-locally, matching BucketCredentialsSecret).
	// +optional
	ControlPlaneDatabaseSecret *corev1.SecretReference `json:"controlPlaneDatabaseSecret,omitempty"`

	// NetworkPolicy controls the operator-generated storage-plane NetworkPolicy allowlist (§3.1/§6).
	// Generation is ON by default (the policies are part of the §3.1 security invariant); set
	// disabled=true as an explicit opt-out, which the operator surfaces as a warning condition.
	// +optional
	NetworkPolicy *NetworkPolicyConfig `json:"networkPolicy,omitempty"`
}

// NetworkPolicyConfig configures generation of the storage-plane NetworkPolicy allowlist (§3.1/§6).
type NetworkPolicyConfig struct {
	// Disabled turns OFF operator-generated storage-plane NetworkPolicies. This is an explicit opt-out
	// of a §3.1 security invariant; while disabled the operator removes any policies it created and
	// surfaces a NetworkPoliciesEnforced=False warning condition.
	// +optional
	Disabled bool `json:"disabled,omitempty"`
}

// NetworkPoliciesDisabled reports whether storage-plane NetworkPolicy generation has been opted out.
// Absent config means enabled (default-on), matching the §6 "mandatory, explicit opt-out" contract.
func (c *Cluster) NetworkPoliciesDisabled() bool {
	return c.Spec.NetworkPolicy != nil && c.Spec.NetworkPolicy.Disabled
}

// ClusterStatus defines the observed state of Cluster.
type ClusterStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Available",type=string,JSONPath=".status.conditions[?(@.type==\"Available\")].status"
// +kubebuilder:printcolumn:name="Progressing",type=string,JSONPath=".status.conditions[?(@.type==\"Progressing\")].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// Cluster is the Schema for the clusters API
type Cluster struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	metav1.ObjectMeta `json:"metadata"`

	// spec defines the desired state of Cluster
	// +required
	Spec ClusterSpec `json:"spec"`

	// status defines the observed state of Cluster
	// ReadOnly
	// +optional
	Status ClusterStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// ClusterList contains a list of Cluster
type ClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Cluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Cluster{}, &ClusterList{})
}
