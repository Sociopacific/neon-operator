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

// ComputeWarmTarget controls the warm pool fill (§3.7). Pools are kept per (CU class × PG major × AZ);
// the static/max maps are keyed by "<CU>-pg<major>" (e.g. "0.25cu-pg17"), split across AZs by the
// operator. mode=static uses static{} as the target; mode=auto sizes the target by the §3.7 additive
// formula max(static_floor>=2, ceil(λT + safetyCoefficient·√(λT))) using static{} as the floor and
// max{} as the ceiling.
// +kubebuilder:validation:XValidation:rule="!has(self.static) || self.static.all(k, self.static[k] >= 0)",message="warmTarget.static counts must be non-negative"
// +kubebuilder:validation:XValidation:rule="!has(self.max) || self.max.all(k, self.max[k] >= 0)",message="warmTarget.max counts must be non-negative"
// +kubebuilder:validation:XValidation:rule="(!has(self.static) || !has(self.max)) || self.static.all(k, !(k in self.max) || self.max[k] >= self.static[k])",message="warmTarget.max[k] must be >= warmTarget.static[k] (ceiling below floor)"
type ComputeWarmTarget struct {
	// +kubebuilder:default:=auto
	// +kubebuilder:validation:Enum=auto;static
	Mode string `json:"mode,omitempty"`

	// Static is the per-class warm count (mode=static target, or mode=auto floor). The §3.7 floor of
	// >=2 is materialized by the auto-sizer (reconciler, P2.5), not enforced here.
	// +optional
	// +kubebuilder:validation:MaxProperties:=1000
	Static map[string]int32 `json:"static,omitempty"`

	// EwmaWindowSeconds is the wake-rate estimation window for mode=auto.
	// +kubebuilder:default:=600
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=86400
	EwmaWindowSeconds int32 `json:"ewmaWindowSeconds,omitempty"`

	// SafetyCoefficient is c in the §3.7 ADDITIVE spike buffer λT + c·√(λT) (an M/M/∞-style reserve on
	// the √(λT) std-dev term — NOT a multiplier on the target). Default 2 (§3.7); the multiplicative
	// ×1.5 form was retracted by measurement D.13/P1.8. NB: the §3.6 SafekeeperSet safety_factor is a
	// different, genuinely multiplicative quantity.
	// +kubebuilder:default:=2
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=10
	SafetyCoefficient int32 `json:"safetyCoefficient,omitempty"`

	// Max is the per-class ceiling for mode=auto. When omitted, the auto-sizer applies its own default
	// ceiling (reconciler, P2.5) — an omitted max does not mean unbounded in deployment.
	// +optional
	// +kubebuilder:validation:MaxProperties:=1000
	Max map[string]int32 `json:"max,omitempty"`
}

// ComputeHeadroom reserves capacity for in-place resize (§3.7): balloon pods at a negative priority.
type ComputeHeadroom struct {
	// +kubebuilder:default:=15
	// +kubebuilder:validation:Minimum:=0
	// +kubebuilder:validation:Maximum:=100
	ProportionalPercent int32 `json:"proportionalPercent,omitempty"`
	// +kubebuilder:default:="neon-balloon"
	// +kubebuilder:validation:MinLength:=1
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

// ComputePoolSpec is the desired state of a warm compute pool (§3.2/§3.7).
type ComputePoolSpec struct {
	// Cluster is the NeonCluster this pool belongs to.
	// +kubebuilder:validation:MinLength:=1
	Cluster string `json:"cluster"`

	// +optional
	// +kubebuilder:default:={}
	WarmTarget ComputeWarmTarget `json:"warmTarget,omitempty"`

	// Prepull pre-pulls compute images onto the pool's nodes (daemonSet) or not (none).
	// +kubebuilder:default:=daemonSet
	// +kubebuilder:validation:Enum=daemonSet;none
	Prepull string `json:"prepull,omitempty"`

	// MaxIdleSeconds recycles unbound pooled computes after this idle time (§3.7).
	// +kubebuilder:default:=1800
	// +kubebuilder:validation:Minimum:=1
	// +kubebuilder:validation:Maximum:=86400
	MaxIdleSeconds int32 `json:"maxIdleSeconds,omitempty"`

	// +optional
	// +kubebuilder:default:={}
	Headroom ComputeHeadroom `json:"headroom,omitempty"`
}

// ComputePoolStatus is the observed state of a ComputePool.
type ComputePoolStatus struct {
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
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=".spec.warmTarget.mode"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// ComputePool is the Schema for the computepools API — a warm compute pool (§3.2/§3.7).
type ComputePool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata"`

	// +required
	Spec ComputePoolSpec `json:"spec"`

	// +optional
	Status ComputePoolStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// ComputePoolList contains a list of ComputePool.
type ComputePoolList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []ComputePool `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ComputePool{}, &ComputePoolList{})
}
