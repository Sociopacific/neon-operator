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

// RouterTLS configures the proxy fleet's wildcard TLS (per-endpoint SNI, §3.8). Today only the BYO
// path (CertSecretRef) is wired; cert-manager (ACME DNS-01) issuance — which also needs a wildcard
// domain/issuerRef, likely NeonCluster-global per §4.5 — is a follow-up (P2.4/P2.5), not modelled here.
// +kubebuilder:validation:XValidation:rule="!has(self.certSecretRef) || (has(self.certSecretRef.name) && size(self.certSecretRef.name) > 0)",message="tls.certSecretRef.name must be non-empty when certSecretRef is set"
type RouterTLS struct {
	// CertSecretRef references a BYO wildcard TLS secret in the cluster's namespace.
	// +optional
	CertSecretRef *corev1.SecretReference `json:"certSecretRef,omitempty"`
}

// ProjectInfoCache sizes the proxy's project_info cache (auth/verifier resolution, §4.1). Defaults
// are the upstream pin's (E.1: size 10000, ttl 4m, max_roles 10). Maximums are typo/units backstops.
type ProjectInfoCache struct {
	// +kubebuilder:default:=10000
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=10000000
	Size int32 `json:"size,omitempty"`
	// +kubebuilder:default:=240
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=86400
	TTLSeconds int32 `json:"ttlSeconds,omitempty"`
	// +kubebuilder:default:=10
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=100000
	MaxRoles int32 `json:"maxRoles,omitempty"`
}

// NodeInfoCache sizes the proxy's node_info cache (compute address resolution, §4.1/§4.4). Defaults
// are the upstream pin's (E.1: size 4000, idle_ttl 4m). NOTE (§4.4): 4000 is the pin literal but is
// BELOW the active set (~2×10⁴); production must raise Size to >= the active set per cluster.
// idleTtlSeconds must stay below the catalog's scaleToZero.afterSeconds — enforced by the reconciler,
// not CEL (the sides live in different stores, §3.2).
type NodeInfoCache struct {
	// +kubebuilder:default:=4000
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=10000000
	Size int32 `json:"size,omitempty"`
	// +kubebuilder:default:=240
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=86400
	IdleTTLSeconds int32 `json:"idleTtlSeconds,omitempty"`
}

// ConnectComputeLock mirrors the upstream proxy connect_compute_lock (§2/E.1): shards 64, permits
// 100, epoch 10m, timeout 10ms. The other upstream lock (wake_compute_lock, permits=0 = off) and the
// retry-wake schedule (8×100ms×1.6) are intentionally left upstream-fixed for this iteration.
type ConnectComputeLock struct {
	// +kubebuilder:default:=64
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=65536
	Shards int32 `json:"shards,omitempty"`
	// +kubebuilder:default:=100
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=1000000
	Permits int32 `json:"permits,omitempty"`
	// +kubebuilder:default:=600
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=86400
	EpochSeconds int32 `json:"epochSeconds,omitempty"`
	// +kubebuilder:default:=10
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=60000
	TimeoutMillis int32 `json:"timeoutMillis,omitempty"`
}

// RouterFleetSpec is the desired state of the proxy fleet (§3.2/§3.8): upstream Neon proxy replicas
// behind an L4 LB. SNI and non-SNI routing are inherent upstream behaviors (not configured here); the
// configurable surface is replicas, the per-endpoint TLS, the project_info/node_info caches, the
// connect_compute_lock, and the control-plane request timeout. The per-source-IP rate-limiter is an
// L4/CP-sourced layer (§4.1) and is intentionally not a fleet field.
type RouterFleetSpec struct {
	// Cluster is the NeonCluster this fleet fronts.
	// +kubebuilder:validation:MinLength:=1
	Cluster string `json:"cluster"`

	// +kubebuilder:default:=2
	// +kubebuilder:validation:Minimum:=1
	Replicas int32 `json:"replicas,omitempty"`

	// DirectRoutingEnabled turns on the end-to-end channel-binding listener (§3.8). Per-endpoint
	// alwaysOn vs scale-to-zero is a catalog (control-plane DB) policy, not a fleet-wide switch — this
	// flag only enables the listener capability on the fleet.
	// +optional
	DirectRoutingEnabled bool `json:"directRoutingEnabled,omitempty"`

	// CplaneRequestTimeoutMillis bounds the per-request control-plane client timeout T (§4.3в). With
	// the retry-wake schedule it defines the client-visible wake deadline W (the §7 SLO p999 ceiling);
	// without it the proxy inherits the ~60s upstream per-request wall. Default ~1s; the T <= failover
	// (~6s) coordination is a cross-store reconciler invariant (not CEL).
	// +kubebuilder:default:=1000
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=60000
	CplaneRequestTimeoutMillis int32 `json:"cplaneRequestTimeoutMillis,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	TLS RouterTLS `json:"tls,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	ProjectInfoCache ProjectInfoCache `json:"projectInfoCache,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	NodeInfoCache NodeInfoCache `json:"nodeInfoCache,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	ConnectComputeLock ConnectComputeLock `json:"connectComputeLock,omitempty"`
}

// RouterFleetStatus is the observed state of a RouterFleet.
type RouterFleetStatus struct {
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

// RouterFleet is the Schema for the routerfleets API — the proxy fleet (§3.2/§3.8).
type RouterFleet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// +required
	Spec RouterFleetSpec `json:"spec"`

	// +optional
	Status RouterFleetStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// RouterFleetList contains a list of RouterFleet.
type RouterFleetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []RouterFleet `json:"items"`
}

func init() {
	SchemeBuilder.Register(&RouterFleet{}, &RouterFleetList{})
}
