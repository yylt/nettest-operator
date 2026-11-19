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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ExecutorContainerName is the fixed name of the container that runs the HTTP
// executor. The operator owns this container's command, args, config volume and
// mounts, and rejects templates that conflict with them.
const ExecutorContainerName = "executor"

// ExecutorConfigPath is the in-container path of the per-run configuration.
const ExecutorConfigPath = "/etc/nettest/run.json"

// HTTPSourceEnvironment is the immutable execution environment.
type HTTPSourceEnvironment struct {
	// connection identifies the kubeconfig Secret for the source cluster. It
	// is named `connection`, mirroring TestTarget.spec.connection.
	Connection ConnectionReference `json:"connection"`

	// namespace is where the execution Job and its ConfigMap live.
	Namespace NamespaceSpec `json:"namespace"`

	// jobTemplate supplies Job metadata and the Pod template. The executor
	// container's command, args, config volume and mounts are reserved by the
	// operator; conflicting fields are rejected, never silently overridden.
	// +optional
	JobTemplate *JobTemplate `json:"jobTemplate,omitempty"`
}

// JobTemplate is the user-controlled part of the execution Job.
type JobTemplate struct {
	// metadata labels and annotations for the Job.
	// +optional
	Metadata MetadataTemplate `json:"metadata,omitempty"`

	// spec holds the Pod template.
	// +optional
	Spec JobTemplateSpec `json:"spec,omitempty"`
}

// MetadataTemplate carries labels and annotations.
type MetadataTemplate struct {
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// JobTemplateSpec is the user-controllable slice of a Job spec. Job retry and
// deadline behaviour stay with the operator: restartPolicy is Never and
// backoffLimit is 0.
type JobTemplateSpec struct {
	// template is the Pod template. The executor container is added or merged
	// by the operator.
	// +optional
	Template *PodTemplate `json:"template,omitempty"`
}

// PodTemplate is the user-controllable slice of a Pod template.
type PodTemplate struct {
	// metadata labels and annotations for the Pod.
	// +optional
	Metadata MetadataTemplate `json:"metadata,omitempty"`

	// spec is the Pod spec. The operator reserves the executor container's
	// command, args, volume mounts and the run config volume.
	// +optional
	Spec PodSpecTemplate `json:"spec,omitempty"`
}

// PodSpecTemplate is a restricted Pod spec: only the fields the design document
// allows users to set are accepted. The executor container itself is owned by
// the operator, so there is no free-form container list; use
// ExecutorResources to size it and initContainers to wait for dependencies.
type PodSpecTemplate struct {
	// executorResources are the resource requests and limits of the executor
	// container. The operator owns everything else about that container.
	// +optional
	ExecutorResources *corev1.ResourceRequirements `json:"executorResources,omitempty"`
	// +optional
	InitContainers []corev1.Container `json:"initContainers,omitempty"`
	// +optional
	HostNetwork bool `json:"hostNetwork,omitempty"`
	// +optional
	DNSPolicy corev1.DNSPolicy `json:"dnsPolicy,omitempty"`
	// +optional
	DNSConfig *corev1.PodDNSConfig `json:"dnsConfig,omitempty"`
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	// +optional
	Affinity *corev1.Affinity `json:"affinity,omitempty"`
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`
	// +optional
	Volumes []corev1.Volume `json:"volumes,omitempty"`
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
	// +optional
	SecurityContext *corev1.PodSecurityContext `json:"securityContext,omitempty"`
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
	// +optional
	TerminationGracePeriodSeconds *int64 `json:"terminationGracePeriodSeconds,omitempty"`
}

// HTTPTestSpec is the runnable test configuration. Changing any of these fields
// (or runToken) requests a new run.
type HTTPTestSpec struct {
	// targetRef names a single TestTarget in the same management namespace.
	TargetRef LocalObjectReference `json:"targetRef"`

	// prepareTimeout bounds dependency readiness, outputs resolution and
	// configuration preparation.
	// +optional
	PrepareTimeout *metav1.Duration `json:"prepareTimeout,omitempty"`

	// executionTimeout bounds everything from Job creation, including
	// scheduling and image pull.
	// +optional
	ExecutionTimeout *metav1.Duration `json:"executionTimeout,omitempty"`

	// cases run sequentially in one Job. A failing case does not stop the rest.
	// +kubebuilder:validation:MaxItems=50
	Cases []HTTPCase `json:"cases"`
}

// LocalObjectReference names an object in the same namespace.
type LocalObjectReference struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// HTTPCase is one request definition plus its assertions.
type HTTPCase struct {
	// name identifies the case in results.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// request configures the HTTP request.
	Request HTTPRequest `json:"request"`

	// repeat runs the request more than once. No concurrency, no automatic
	// retry of failed requests.
	// +optional
	Repeat *RepeatSpec `json:"repeat,omitempty"`

	// assertions are evaluated after every request; all must hold.
	// +optional
	Assertions []string `json:"assertions,omitempty"`

	// aggregateAssertions are evaluated once per case over `results`.
	// +optional
	AggregateAssertions []string `json:"aggregateAssertions,omitempty"`
}

// RepeatSpec bounds the repeated requests of one case.
type RepeatSpec struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=1
	// +optional
	Count int `json:"count,omitempty"`

	// interval between requests.
	// +optional
	Interval *metav1.Duration `json:"interval,omitempty"`
}

// HTTPRequest is one HTTP or HTTPS request.
type HTTPRequest struct {
	// method defaults to GET.
	// +kubebuilder:default=GET
	// +optional
	Method string `json:"method,omitempty"`

	// url is the request URL. Its host decides the Host header, TLS SNI and
	// certificate verification name.
	// +kubebuilder:validation:MinLength=1
	URL string `json:"url"`

	// query parameters appended to the URL.
	// +optional
	Query map[string][]string `json:"query,omitempty"`

	// headers sent with the request. Not a place for credentials.
	// +optional
	Headers map[string][]string `json:"headers,omitempty"`

	// body is a text body. Mutually exclusive with json.
	// +optional
	Body string `json:"body,omitempty"`

	// json is a JSON body. Mutually exclusive with body.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	JSON *runtime.RawExtension `json:"json,omitempty"`

	// bindings fill the request from target outputs, evaluated once when the
	// run is prepared and reused for the whole run.
	// +optional
	Bindings []Binding `json:"bindings,omitempty"`

	// connectTo overrides the dialled host and port for the whole request
	// lifetime. The URL host still decides Host, SNI and certificate
	// verification. Implicit environment proxies are disabled.
	// +optional
	ConnectTo *ConnectTo `json:"connectTo,omitempty"`

	// timeout is the total per-request timeout.
	// +optional
	Timeout *metav1.Duration `json:"timeout,omitempty"`

	// insecureSkipVerify disables server certificate verification. Off by
	// default.
	// +optional
	InsecureSkipVerify bool `json:"insecureSkipVerify,omitempty"`

	// followRedirects follows at most 5 redirects. Off by default. Cross-origin
	// redirects drop every user-supplied header.
	// +optional
	FollowRedirects bool `json:"followRedirects,omitempty"`

	// parseJSON populates response.json.
	// +optional
	ParseJSON bool `json:"parseJSON,omitempty"`
}

// ConnectTo overrides the dialled address.
type ConnectTo struct {
	// +kubebuilder:validation:MinLength=1
	Host string `json:"host"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int `json:"port"`
}

// TTLDuration is a Go duration string where the literal "0s" means "keep
// forever". The leading-digit pattern is what makes a negative value a schema
// error rather than a silently accepted field: an omitted value already means
// the 24h default, so a negative one can only be a mistake.
// +kubebuilder:validation:Pattern=`^[0-9].*$`
// +kubebuilder:validation:MaxLength=32
type TTLDuration string

// HTTPSourceRetention controls how long execution resources are kept.
type HTTPSourceRetention struct {
	// executionResourcesTTL is how long the Job, its Pods and the run
	// ConfigMap are kept after completion. The literal value "0s" keeps them
	// forever; omitted means 24h.
	// +optional
	ExecutionResourcesTTL *TTLDuration `json:"executionResourcesTTL,omitempty"`
}

// RunPhase is the lifecycle of one execution round.
// +kubebuilder:validation:Enum=Pending;Preparing;Running;Succeeded;Failed;Error
type RunPhase string

const (
	// RunPending means the round is recorded but the Job does not exist yet.
	RunPending RunPhase = "Pending"
	// RunPreparing means dependencies and outputs are being resolved.
	RunPreparing RunPhase = "Preparing"
	// RunRunning means the Job is executing.
	RunRunning RunPhase = "Running"
	// RunSucceeded means every case passed.
	RunSucceeded RunPhase = "Succeeded"
	// RunFailed means at least one assertion was false.
	RunFailed RunPhase = "Failed"
	// RunError means preparation, protocol or executor failure.
	RunError RunPhase = "Error"
)

// CasePhase is the result of a single case.
// +kubebuilder:validation:Enum=Succeeded;Failed;Error;Skipped
type CasePhase string

const (
	// CaseSucceeded means every assertion held.
	CaseSucceeded CasePhase = "Succeeded"
	// CaseFailed means at least one assertion was false.
	CaseFailed CasePhase = "Failed"
	// CaseError means an expression or executor error.
	CaseError CasePhase = "Error"
	// CaseSkipped means the case never ran.
	CaseSkipped CasePhase = "Skipped"
)

// CaseResult is the bounded summary of one case accepted into status.
type CaseResult struct {
	// name matches HTTPCase.name.
	Name string `json:"name"`

	// phase is the case outcome.
	Phase CasePhase `json:"phase"`

	// requestCount is how many requests were actually sent.
	// +optional
	RequestCount int `json:"requestCount,omitempty"`

	// statusCounts maps HTTP status codes to occurrence counts. Requests
	// without an HTTP response are counted under "-1".
	// +optional
	StatusCounts map[string]int `json:"statusCounts,omitempty"`

	// assertionsPassed is the number of single-request assertions that held.
	// +optional
	AssertionsPassed int `json:"assertionsPassed,omitempty"`

	// assertionsFailed is the number of single-request assertions that failed.
	// +optional
	AssertionsFailed int `json:"assertionsFailed,omitempty"`

	// aggregateAssertionsPassed counts aggregate assertions that held.
	// +optional
	AggregateAssertionsPassed int `json:"aggregateAssertionsPassed,omitempty"`

	// aggregateAssertionsFailed counts aggregate assertions that failed.
	// +optional
	AggregateAssertionsFailed int `json:"aggregateAssertionsFailed,omitempty"`

	// durationMs is the wall-clock duration of the case.
	// +optional
	DurationMs int64 `json:"durationMs,omitempty"`

	// errorKinds counts error.kind values seen in this case, for diagnostics.
	// Messages are never included.
	// +optional
	ErrorKinds map[string]int `json:"errorKinds,omitempty"`

	// message is a bounded, sanitized error summary.
	// +optional
	Message string `json:"message,omitempty"`
}

// HTTPSourceStatus defines the observed state of HTTPSource.
type HTTPSourceStatus struct {
	// observedGeneration is the source generation this status reflects. It is
	// not itself an execution trigger.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions represent the current state of the HTTPSource.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// namespaceUID records the UID of the execution namespace this source
	// created. It is what distinguishes "the namespace I made last time" from
	// "a namespace that was deleted and recreated underneath me".
	// +optional
	NamespaceUID string `json:"namespaceUID,omitempty"`

	// environmentDigest is the digest of the immutable environment fields.
	// A mismatch is reported rather than applied.
	// +optional
	EnvironmentDigest string `json:"environmentDigest,omitempty"`

	// dispatchedDigest is the digest of the configuration that produced
	// currentRun or the newest history entry. A different digest means a new
	// run is warranted.
	// +optional
	DispatchedDigest string `json:"dispatchedDigest,omitempty"`

	// currentRun describes the round that is in flight, if any.
	// +optional
	CurrentRun *RunStatus `json:"currentRun,omitempty"`

	// history holds completed rounds, newest first, bounded by historyLimit and
	// by the status size cap.
	// +optional
	History []RunStatus `json:"history,omitempty"`

	// executionResources indexes the objects this source owns on the source
	// cluster, so cleanup responsibility survives history trimming.
	// +optional
	ExecutionResources []ExecutionResource `json:"executionResources,omitempty"`
}

// RunStatus is the recorded state of one execution round.
type RunStatus struct {
	// runID is unique per round.
	RunID string `json:"runID"`

	// generation is the HTTPSource generation that was executed.
	// +optional
	Generation int64 `json:"generation,omitempty"`

	// configDigest is the digest of the executed configuration.
	// +optional
	ConfigDigest string `json:"configDigest,omitempty"`

	// targetUID is the UID of the TestTarget the round was bound to. A target
	// rebuilt under the same name cannot silently replace it.
	// +optional
	TargetUID string `json:"targetUID,omitempty"`

	// outputs is the frozen snapshot of target outputs for this round.
	// +optional
	Outputs map[string]string `json:"outputs,omitempty"`

	// phase is the round phase.
	Phase RunPhase `json:"phase"`

	// startedAt is when preparation began.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// finishedAt is when the round reached a terminal phase.
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// cases holds per-case summaries, bounded in size.
	// +optional
	Cases []CaseResult `json:"cases,omitempty"`

	// message is a bounded, sanitized summary.
	// +optional
	Message string `json:"message,omitempty"`
}

// ExecutionResource records one object owned on the source cluster.
type ExecutionResource struct {
	// runID is the round that created it.
	RunID string `json:"runID"`

	// kind of the object.
	Kind string `json:"kind"`

	// name of the object.
	Name string `json:"name"`

	// uid recorded at creation time.
	// +optional
	UID string `json:"uid,omitempty"`

	// createdAt is when the object was created.
	// +optional
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`
}

// Source condition types.
const (
	// ConditionSourceReady summarises the source.
	ConditionSourceReady = "Ready"
	// ConditionRunInProgress reports whether a Job is in flight.
	ConditionRunInProgress = "RunInProgress"
)

// Source condition reasons.
const (
	ReasonIdle                = "Idle"
	ReasonRunSucceeded        = "RunSucceeded"
	ReasonRunFailed           = "AssertionsFailed"
	ReasonRunError            = "RunError"
	ReasonPrepareFailed       = "PrepareFailed"
	ReasonPrepareTimeout      = "PrepareTimeout"
	ReasonTargetNotReady      = "TargetNotReady"
	ReasonResultsUnavailable  = "ResultsUnavailable"
	ReasonProtocolInvalid     = "ProtocolInvalid"
	ReasonResultsTooLarge     = "ResultsTooLarge"
	ReasonEnvironmentConflict = "EnvironmentConflict"
	ReasonTargetDeleting      = "TargetDeleting"
	ReasonCasesInvalid        = "CasesInvalid"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.currentRun.phase`
// +kubebuilder:printcolumn:name="Target",type=string,JSONPath=`.spec.test.targetRef.name`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// HTTPSource is the Schema for the httpsources API
type HTTPSource struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of HTTPSource
	// +required
	Spec HTTPSourceSpec `json:"spec"`

	// status defines the observed state of HTTPSource
	// +optional
	Status HTTPSourceStatus `json:"status,omitzero"`
}

// HTTPSourceSpec defines the desired state of HTTPSource.
type HTTPSourceSpec struct {
	// environment is immutable: the execution environment is create-once.
	Environment HTTPSourceEnvironment `json:"environment"`

	// test is mutable and triggers execution.
	Test HTTPTestSpec `json:"test"`

	// runToken forces a re-run when the test configuration itself is unchanged.
	// +optional
	RunToken string `json:"runToken,omitempty"`

	// historyLimit is how many completed rounds are kept. Changing it never
	// triggers a run.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=20
	// +kubebuilder:default=3
	// +optional
	HistoryLimit *int `json:"historyLimit,omitempty"`

	// retention controls how long execution resources are kept. Changing it
	// never triggers a run.
	// +optional
	Retention *HTTPSourceRetention `json:"retention,omitempty"`
}

// +kubebuilder:object:root=true

// HTTPSourceList contains a list of HTTPSource
type HTTPSourceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []HTTPSource `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &HTTPSource{}, &HTTPSourceList{})
		return nil
	})
}
