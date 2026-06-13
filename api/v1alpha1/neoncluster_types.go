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

// NeonClusterImages pins the own-build image set (§2): images are built from an upstream commit and
// served from an internal registry.
type NeonClusterImages struct {
	// Registry is the internal registry that serves own-build images.
	// +kubebuilder:validation:MinLength:=1
	Registry string `json:"registry"`

	// UpstreamPin is the upstream commit SHA the images are built from; image digests are validated
	// against a compatibility matrix.
	// +kubebuilder:validation:MinLength:=1
	UpstreamPin string `json:"upstreamPin"`
}

// NeonObjectStorage references BYO S3-compatible object storage.
// +kubebuilder:validation:XValidation:rule="has(self.s3SecretRef.name) && size(self.s3SecretRef.name) > 0",message="objectStorage.s3SecretRef.name is required"
type NeonObjectStorage struct {
	// S3SecretRef references a Secret with object-storage credentials (BYO). Namespace-local.
	S3SecretRef *corev1.SecretReference `json:"s3SecretRef"`
}

// NeonControlPlane references the BYO control-plane database (PostgreSQL #2: catalog/auth/gate, §4.1).
// +kubebuilder:validation:XValidation:rule="has(self.databaseSecretRef.name) && size(self.databaseSecretRef.name) > 0",message="controlPlane.databaseSecretRef.name is required"
type NeonControlPlane struct {
	// DatabaseSecretRef references the BYO control-plane DB secret. Namespace-local.
	DatabaseSecretRef *corev1.SecretReference `json:"databaseSecretRef"`
}

// NeonStorageController references the BYO placement database (PostgreSQL #1) and HA replicas.
// +kubebuilder:validation:XValidation:rule="has(self.databaseSecretRef.name) && size(self.databaseSecretRef.name) > 0",message="storageController.databaseSecretRef.name is required"
type NeonStorageController struct {
	// DatabaseSecretRef references the BYO placement DB secret. Namespace-local.
	DatabaseSecretRef *corev1.SecretReference `json:"databaseSecretRef"`

	// Replicas is the storage-controller replica count (HA "brain", upstream leadership/step-down).
	// +kubebuilder:default:=2
	// +kubebuilder:validation:Minimum:=1
	Replicas int32 `json:"replicas,omitempty"`
}

// NeonProxyBus configures the Redis-compatible proxy bus (cache invalidation / cancellation, §4.1).
// Its state is loseable.
type NeonProxyBus struct {
	// +kubebuilder:default:=2
	// +kubebuilder:validation:Minimum:=1
	Replicas int32 `json:"replicas,omitempty"`
}

// NeonGateFleet configures the sharded gate fleet (§4.3). shards is fixed at install time: changing
// the shard count re-partitions the whole endpoint space and is a planned, drained operation.
// +kubebuilder:validation:XValidation:rule="self.leaseSeconds > self.heartbeatSeconds",message="leaseSeconds must be greater than heartbeatSeconds"
type NeonGateFleet struct {
	// Replicas is the gate-fleet replica count; ownership of K shards is distributed across replicas.
	// +kubebuilder:default:=3
	// +kubebuilder:validation:Minimum:=3
	Replicas int32 `json:"replicas,omitempty"`

	// Shards (K) is the number of endpoint shards. IMMUTABLE after creation (re-sharding is a
	// full-fleet drained operation per runbook, §4.3).
	// +kubebuilder:default:=256
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="shards is immutable after creation"
	Shards int32 `json:"shards,omitempty"`

	// +kubebuilder:default:=2
	// +kubebuilder:validation:Minimum:=1
	HeartbeatSeconds int32 `json:"heartbeatSeconds,omitempty"`

	// +kubebuilder:default:=6
	// +kubebuilder:validation:Minimum:=1
	LeaseSeconds int32 `json:"leaseSeconds,omitempty"`
}

// NeonPageserverDefaults is the default pageserver pool materialized by the operator.
type NeonPageserverDefaults struct {
	// +kubebuilder:default:=3
	// +kubebuilder:validation:Minimum:=1
	Replicas int32 `json:"replicas,omitempty"`

	// +optional
	StorageClass string `json:"storageClass,omitempty"`

	// Nvme512 requests local NVMe-backed scratch of 512Gi (own-build sizing default).
	// +optional
	Nvme512 bool `json:"nvme512,omitempty"`
}

// NeonSafekeeperDefaults is the default safekeeper pool materialized by the operator.
type NeonSafekeeperDefaults struct {
	// Safekeepers form a Paxos quorum, so at least 3 (matches SafekeeperSet, RFC §3.6).
	// +kubebuilder:default:=3
	// +kubebuilder:validation:Minimum:=3
	Replicas int32 `json:"replicas,omitempty"`

	// TopologySpread is the spread domain for safekeeper placement (e.g. zone).
	// +optional
	TopologySpread string `json:"topologySpread,omitempty"`

	// S3OutageSurvivalSeconds sizes WAL retention to survive an S3 outage of this duration (§3.6).
	// +kubebuilder:default:=3600
	// +kubebuilder:validation:Minimum:=0
	S3OutageSurvivalSeconds int32 `json:"s3OutageSurvivalSeconds,omitempty"`
}

// NeonClusterDefaults are the default storage pools the operator materializes for a NeonCluster.
type NeonClusterDefaults struct {
	// +optional
	// +kubebuilder:default:={}
	Pageservers NeonPageserverDefaults `json:"pageservers,omitempty"`
	// +optional
	// +kubebuilder:default:={}
	Safekeepers NeonSafekeeperDefaults `json:"safekeepers,omitempty"`
}

// NeonClusterSpec is the desired state of a NeonCluster — the root of the storage plane and shared
// services (§3.2). CRDs describe only infrastructure; the product catalog lives in the control-plane DB.
type NeonClusterSpec struct {
	// Profile selects the deployment profile: lite (NeonVM-less, default) or full (§4.5).
	// +kubebuilder:default:=lite
	// +kubebuilder:validation:Enum=lite;full
	Profile string `json:"profile,omitempty"`

	// Images pins the own-build image set (§2).
	Images NeonClusterImages `json:"images"`

	// ObjectStorage references BYO S3-compatible storage.
	ObjectStorage NeonObjectStorage `json:"objectStorage"`

	// ControlPlane references the BYO control-plane DB (#2).
	ControlPlane NeonControlPlane `json:"controlPlane"`

	// StorageController references the BYO placement DB (#1) and sets HA replicas.
	StorageController NeonStorageController `json:"storageController"`

	// +optional
	// +kubebuilder:default:={}
	ProxyBus NeonProxyBus `json:"proxyBus,omitempty"`

	// GateFleet configures the sharded gate fleet (§4.3).
	GateFleet NeonGateFleet `json:"gateFleet"`

	// Defaults are the default storage pools materialized by the operator.
	// +optional
	// +kubebuilder:default:={}
	Defaults NeonClusterDefaults `json:"defaults,omitempty"`
}

// NeonClusterStatus is the observed state of a NeonCluster.
type NeonClusterStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Profile",type=string,JSONPath=".spec.profile"
// +kubebuilder:printcolumn:name="Available",type=string,JSONPath=".status.conditions[?(@.type==\"Available\")].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// NeonCluster is the Schema for the neonclusters API — the infrastructure root (§3.2).
type NeonCluster struct {
	metav1.TypeMeta `json:",inline"`
	// metadata is a standard object metadata
	metav1.ObjectMeta `json:"metadata"`

	// +required
	Spec NeonClusterSpec `json:"spec"`

	// +optional
	Status NeonClusterStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// NeonClusterList contains a list of NeonCluster.
type NeonClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []NeonCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&NeonCluster{}, &NeonClusterList{})
}
