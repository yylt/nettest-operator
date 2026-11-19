/*
Copyright 2026.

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
	"k8s.io/apimachinery/pkg/runtime"
)

// Reserved annotation keys. The operator stamps them onto every object it
// creates in a target cluster to record ownership. A template must not set them
// itself, otherwise the operator could be tricked into adopting or cleaning up
// an object it does not own.
const (
	// ManagedByAnnotation records the UID of the owning TestTarget.
	ManagedByAnnotation = "nettest.io/managed-by"

	// ResourceIDAnnotation records the resource template id within the target.
	ResourceIDAnnotation = "nettest.io/resource-id"
)

// ReservedAnnotationKeys are rejected when found in a resource manifest.
var ReservedAnnotationKeys = []string{ManagedByAnnotation, ResourceIDAnnotation}

// NamespaceMode selects how the test namespace is obtained.
// +kubebuilder:validation:Enum=Existing;Create
type NamespaceMode string

const (
	// NamespaceExisting reuses a namespace the user prepared in advance. The
	// operator never relabels, never annotates and never deletes it.
	NamespaceExisting NamespaceMode = "Existing"

	// NamespaceCreate creates a namespace dedicated to this target or source.
	// An existing namespace with the same name is an error, never adopted.
	NamespaceCreate NamespaceMode = "Create"
)

// ConnectionReference points at a kubeconfig Secret in the same namespace as
// the management custom resource.
type ConnectionReference struct {
	// name of the Secret holding the kubeconfig.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// key within the Secret data that holds the kubeconfig.
	// +kubebuilder:default=kubeconfig
	// +optional
	Key string `json:"key,omitempty"`
}

// NamespaceSpec describes the namespace used for provisioned resources.
type NamespaceSpec struct {
	// name of the namespace, existing or to be created.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// mode selects reuse or creation.
	// +kubebuilder:default=Existing
	// +optional
	Mode NamespaceMode `json:"mode,omitempty"`

	// dedicated marks a created namespace as used by exactly one target or
	// source. Shared execution space is not supported for created namespaces
	// because deleting one removes everything inside it.
	// +optional
	Dedicated bool `json:"dedicated,omitempty"`

	// labels applied when the namespace is created. Ignored in Existing mode.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// annotations applied when the namespace is created. Ignored in Existing
	// mode. Network annotations for the CNI must be supplied here.
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// Binding writes a CEL expression result into a JSON Pointer path of the
// resource manifest, preserving JSON types. Identity fields (apiVersion, kind,
// metadata.name, metadata.namespace) cannot be bound.
type Binding struct {
	// path is a JSON Pointer into the manifest, for example /data/nodePort.
	// +kubebuilder:validation:Pattern=`^/`
	Path string `json:"path"`

	// expression is a CEL expression evaluated in the field binding context.
	// +kubebuilder:validation:MinLength=1
	Expression string `json:"expression"`
}

// ResourceTemplate is one Kubernetes object created in the test namespace.
type ResourceTemplate struct {
	// id is a unique name for this resource within the target.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	ID string `json:"id"`

	// manifest is the raw object. Unknown fields are preserved. It must carry
	// an explicit metadata.name.
	// +kubebuilder:pruning:PreserveUnknownFields
	Manifest runtime.RawExtension `json:"manifest"`

	// dependsOn lists resource ids that must be ready first. Cross-resource
	// references are never inferred; they must be declared here.
	// +optional
	DependsOn []string `json:"dependsOn,omitempty"`

	// bindings fill manifest fields from earlier resources and observations.
	// +optional
	Bindings []Binding `json:"bindings,omitempty"`

	// readyWhen is a CEL expression over `object`. A resource without a
	// readiness check only has to be created successfully.
	// +optional
	ReadyWhen string `json:"readyWhen,omitempty"`
}

// ObservationSpec is a read-only view over namespace-scoped objects selected by
// name or label selector. Observed objects are never modified or deleted.
type ObservationSpec struct {
	// id is a unique name for this observation within the target.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	ID string `json:"id"`

	// apiVersion of the observed objects.
	// +kubebuilder:validation:MinLength=1
	APIVersion string `json:"apiVersion"`

	// kind of the observed objects.
	// +kubebuilder:validation:MinLength=1
	Kind string `json:"kind"`

	// name selects a single object.
	// +optional
	Name string `json:"name,omitempty"`

	// selector selects objects by label.
	// +optional
	Selector *metav1.LabelSelector `json:"selector,omitempty"`

	// minMatches is the minimum number of matching objects required. Defaults
	// to 1: an empty list is never treated as "everything is ready".
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=1
	// +optional
	MinMatches int `json:"minMatches,omitempty"`

	// readyWhen is a CEL expression over `objects`.
	// +optional
	ReadyWhen string `json:"readyWhen,omitempty"`
}

// OutputSpec is a named value exposed to test requests. Outputs may be pure
// literals, so a target with no resources and no observations can be ready
// immediately.
type OutputSpec struct {
	// expression is a CEL expression in the target outputs context.
	// +kubebuilder:validation:MinLength=1
	Expression string `json:"expression"`
}

// TestTargetSpec defines the desired state of TestTarget. The whole spec is
// immutable: revise a target by creating a new one.
type TestTargetSpec struct {
	// connection identifies the kubeconfig Secret for the target cluster.
	Connection ConnectionReference `json:"connection"`

	// namespace is the test namespace on the target cluster.
	Namespace NamespaceSpec `json:"namespace"`

	// provisionTimeout bounds first creation and readiness waiting together.
	// +optional
	ProvisionTimeout *metav1.Duration `json:"provisionTimeout,omitempty"`

	// resources are the objects to create, in dependency order.
	// +kubebuilder:validation:MaxItems=50
	// +optional
	Resources []ResourceTemplate `json:"resources,omitempty"`

	// observations are read-only views over existing namespace objects.
	// +kubebuilder:validation:MaxItems=50
	// +optional
	Observations []ObservationSpec `json:"observations,omitempty"`

	// outputs are named CEL expressions, either literals or object fields.
	// +optional
	Outputs map[string]OutputSpec `json:"outputs,omitempty"`
}

// ResourcePhase reports how far a single template got.
// +kubebuilder:validation:Enum=Pending;Created;Ready;Blocked;Missing;Modified
type ResourcePhase string

const (
	// ResourcePending means the resource has not been created yet.
	ResourcePending ResourcePhase = "Pending"
	// ResourceCreated means the object exists and no readiness check was declared.
	ResourceCreated ResourcePhase = "Created"
	// ResourceReady means the object exists and its readiness check passed.
	ResourceReady ResourcePhase = "Ready"
	// ResourceBlocked means creation or readiness failed, or a dependency did.
	ResourceBlocked ResourcePhase = "Blocked"
	// ResourceMissing means an object the operator created no longer exists.
	ResourceMissing ResourcePhase = "Missing"
	// ResourceModified means an object the operator created changed in a way
	// that fails its readiness check. Drift is reported, never repaired.
	ResourceModified ResourcePhase = "Modified"
)

// ResourceState is the observed state of one resource template.
type ResourceState struct {
	// id matches ResourceTemplate.id.
	ID string `json:"id"`

	// apiVersion of the object.
	// +optional
	APIVersion string `json:"apiVersion,omitempty"`

	// kind of the object.
	// +optional
	Kind string `json:"kind,omitempty"`

	// namespace of the object.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// name of the object.
	// +optional
	Name string `json:"name,omitempty"`

	// uid of the object as recorded when it was created.
	// +optional
	UID string `json:"uid,omitempty"`

	// phase is the current lifecycle phase.
	// +optional
	Phase ResourcePhase `json:"phase,omitempty"`

	// message carries the most recent error, if any. It is sanitized and never
	// contains Secret contents.
	// +optional
	Message string `json:"message,omitempty"`
}

// ObservationState is the observed summary of one observation.
type ObservationState struct {
	// id matches ObservationSpec.id.
	ID string `json:"id"`

	// matched is the number of matching objects.
	// +optional
	Matched int `json:"matched,omitempty"`

	// ready reports whether the readiness check passed.
	// +optional
	Ready bool `json:"ready,omitempty"`

	// message carries the most recent error, if any.
	// +optional
	Message string `json:"message,omitempty"`
}

// TestTargetStatus defines the observed state of TestTarget.
type TestTargetStatus struct {
	// observedGeneration is the target generation this status reflects.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions represent the current state of the TestTarget. Ready is True
	// only once every resource was created, every declared readiness check
	// passed and all outputs resolved.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// environmentDigest is the digest of the create-time immutable fields. A
	// change is rejected at reconciliation time, which is why no admission
	// webhook is needed.
	// +optional
	EnvironmentDigest string `json:"environmentDigest,omitempty"`

	// namespaceReady reports whether the test namespace exists.
	// +optional
	NamespaceReady bool `json:"namespaceReady,omitempty"`

	// resources is the per-template state, in creation order.
	// +optional
	Resources []ResourceState `json:"resources,omitempty"`

	// observations is the per-observation summary.
	// +optional
	Observations []ObservationState `json:"observations,omitempty"`

	// outputs holds the resolved output values. Only non-sensitive data is
	// ever written here.
	// +optional
	Outputs map[string]string `json:"outputs,omitempty"`
}

// Condition types reported by the operator.
const (
	// ConditionReady summarises the whole object.
	ConditionReady = "Ready"
	// ConditionResourcesCreated reports provisioning progress.
	ConditionResourcesCreated = "ResourcesCreated"
	// ConditionOutputsResolved reports whether every output evaluated.
	ConditionOutputsResolved = "OutputsResolved"
	// ConditionDeleting is set while the finalizer is draining the target.
	ConditionDeleting = "Deleting"
)

// Condition reasons.
const (
	ReasonProvisioning       = "Provisioning"
	ReasonProvisioned        = "Provisioned"
	ReasonProvisionFailed    = "ProvisionFailed"
	ReasonProvisionTimeout   = "ProvisionTimeout"
	ReasonOutputsResolved    = "OutputsResolved"
	ReasonOutputsFailed      = "OutputsFailed"
	ReasonEnvironmentChanged = "EnvironmentImmutable"
	ReasonLedgerMissing      = "LedgerMissing"
	ReasonAlreadyExists      = "AlreadyExists"
	ReasonAPINotFound        = "APINotFound"
	ReasonForbidden          = "Forbidden"
	ReasonInvalid            = "Invalid"
	ReasonReservedAnnotation = "ReservedAnnotation"
	ReasonDependencyCycle    = "DependencyCycle"
	ReasonUnknownBinding     = "UnknownBinding"
	ReasonResourceMissing    = "ResourceMissing"
	ReasonCleanupBlocked     = "CleanupBlocked"
	ReasonCleanupFailed      = "CleanupFailed"
	ReasonReferenced         = "ReferencedBySource"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// TestTarget is the Schema for the testtargets API
type TestTarget struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of TestTarget
	// +required
	Spec TestTargetSpec `json:"spec"`

	// status defines the observed state of TestTarget
	// +optional
	Status TestTargetStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// TestTargetList contains a list of TestTarget
type TestTargetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []TestTarget `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &TestTarget{}, &TestTargetList{})
		return nil
	})
}
