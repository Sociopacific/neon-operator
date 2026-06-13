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

// PoolerPerTenant holds the three §5 per-tenant cutoffs (PgBouncer per-instance, single-tenant tier).
type PoolerPerTenant struct {
	// MaxDbClientConnections maps to PgBouncer max_db_client_connections (the per-DB cap, correct for
	// single-tenant micro-instances) — NOT the global max_client_conn. Default 1000 is an operator
	// pick (PgBouncer's own default is 100), unlike the E.1-pinned RouterFleet numbers.
	// +kubebuilder:default:=1000
	// +kubebuilder:validation:Minimum:=1
	MaxDbClientConnections int32 `json:"maxDbClientConnections,omitempty"`
	// +kubebuilder:default:=20
	// +kubebuilder:validation:Minimum:=1
	DefaultPoolSize int32 `json:"defaultPoolSize,omitempty"`
	// ReservePoolSize maps to PgBouncer reserve_pool_size; 0 (disabled) is a legal value.
	// +kubebuilder:default:=0
	// +kubebuilder:validation:Minimum:=0
	ReservePoolSize int32 `json:"reservePoolSize,omitempty"`
}

// PoolerFleetSpec is the desired state of the pooler fleet (§3.2/§5). The pooled front (SNI suffix
// -pooler, TLS) lives on the RouterFleet; this fleet manages only the pooling micro-instances.
type PoolerFleetSpec struct {
	// Cluster is the NeonCluster this pooler fleet belongs to.
	// +kubebuilder:validation:MinLength:=1
	Cluster string `json:"cluster"`

	// Tier selects the pooling topology: shared (single-tenant micro-instances) or dedicated (§5).
	// +kubebuilder:default:=shared
	// +kubebuilder:validation:Enum=shared;dedicated
	Tier string `json:"tier,omitempty"`

	// Provider selects the pooler implementation behind the PoolerProvider abstraction (§5).
	// +kubebuilder:default:=PgBouncer
	// +kubebuilder:validation:Enum=PgBouncer;PgDog;Supavisor
	Provider string `json:"provider,omitempty"`

	// MaxInstancesPerNode caps the density of pooler micro-instances per node (§5 capacity). Only
	// meaningful for tier=shared (dedicated runs dedicated pods). 100 is a deliberately conservative
	// starting cap; the RFC's designed density target is ~10³/node pending the D.6 bench.
	// +kubebuilder:default:=100
	// +kubebuilder:validation:Minimum:=1
	MaxInstancesPerNode int32 `json:"maxInstancesPerNode,omitempty"`

	// ClientIdleTimeoutSeconds maps to PgBouncer client_idle_timeout — the §5 regulator that bounds
	// the long-idle client tail (the dominant shared-tier cost driver). On by default at 24h (a
	// documented session-contract tradeoff, App. A).
	// +kubebuilder:default:=86400
	// +kubebuilder:validation:Minimum:=1
	ClientIdleTimeoutSeconds int32 `json:"clientIdleTimeoutSeconds,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	PerTenant PoolerPerTenant `json:"perTenant,omitempty"`
}

// PoolerFleetStatus is the observed state of a PoolerFleet.
type PoolerFleetStatus struct {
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
// +kubebuilder:printcolumn:name="Tier",type=string,JSONPath=".spec.tier"
// +kubebuilder:printcolumn:name="Provider",type=string,JSONPath=".spec.provider"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// PoolerFleet is the Schema for the poolerfleets API — the pooler fleet (§3.2/§5).
type PoolerFleet struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// +required
	Spec PoolerFleetSpec `json:"spec"`

	// +optional
	Status PoolerFleetStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// PoolerFleetList contains a list of PoolerFleet.
type PoolerFleetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []PoolerFleet `json:"items"`
}

func init() {
	SchemeBuilder.Register(&PoolerFleet{}, &PoolerFleetList{})
}
