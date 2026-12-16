package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Annotations.
const (
	// AnnotationMaterialize names the Materialization a pod wants. The
	// webhook turns it into a CSI volume; it is a convenience only.
	AnnotationMaterialize = "c4.avalanche.io/materialize"
	// AnnotationMountPath is where the webhook mounts the volume.
	AnnotationMountPath = "c4.avalanche.io/mount-path"
	// AnnotationCapture turns changeset capture off ("false") for a
	// webhook-injected volume.
	AnnotationCapture = "c4.avalanche.io/capture"
	// AnnotationReadOnly makes a webhook-injected volume read-only ("true").
	AnnotationReadOnly = "c4.avalanche.io/read-only"

	// AnnotationOutputTree is written at capture: the output view's ID.
	AnnotationOutputTree = "c4.avalanche.io/output-tree"
	// AnnotationOutputBranch is a block's git branch as the host runner
	// records it at the end of each attempt: JSON {repo, dir, branch,
	// base, head, commits} (WorkUnitBranch).
	AnnotationOutputBranch = "c4.avalanche.io/output-branch"
	// AnnotationOutputChangeset is the ID of the changeset c4m (parent
	// view ID on the first line, then the changed entries).
	AnnotationOutputChangeset = "c4.avalanche.io/output-changeset"
	// AnnotationOutputChanges summarizes the capture:
	// "added=N modified=N deleted=N bytes=N reused=N", reused counting files
	// rewritten with the bytes they had. A captured unit that exits 0 with
	// no changeset, reused=0 and no control output has produced nothing,
	// and fails (the queue's no-output rule); one whose node does not say
	// reused is not judged.
	AnnotationOutputChanges = "c4.avalanche.io/output-changes"
	// AnnotationOutputProvenance is the C4 ID of the signed task record
	// (a DSSE envelope) the node daemon made for the capture.
	AnnotationOutputProvenance = "c4.avalanche.io/output-provenance"
	// AnnotationAIUsage on a WorkJob (copied to its unit pods) declares the
	// job's use of generative models, as JSON: {"generated": "none" |
	// "assisted" | "generated", "model": ..., "oversight": ...,
	// "consent": [...]}. Task records carry it (DESIGN.md section 9.4).
	AnnotationAIUsage = "c4.avalanche.io/ai-usage"
	// AnnotationSourceRecord on a Materialization names the signed record
	// of its source (an import or ingest record whose subject is the
	// source). The controller verifies it before resolving, refuses a
	// mismatch, and links it from its own resolution record; adding,
	// changing or removing it resolves again.
	AnnotationSourceRecord = "c4.avalanche.io/source-record"
	// AnnotationControlRecords on a WorkJob or CapacityRequest lists the
	// C4 IDs of the signed control records of the HUD and MCP actions that
	// changed it, oldest first (at most 16). The queue's job record
	// includes them.
	AnnotationControlRecords = "c4.avalanche.io/control-records"
	// AnnotationOutputPrefix is what the node daemon's admission policy
	// allows it to write on pods.
	AnnotationOutputPrefix = "c4.avalanche.io/output-"
)

// CSI driver name and volume attributes.
const (
	DriverName = "c4.avalanche.io"
	// VolumeAttrMaterialization names the Materialization, in the pod's
	// own namespace.
	VolumeAttrMaterialization = "materialization"
	// VolumeAttrCapture is "true" or "false" (default "true" for writable
	// volumes).
	VolumeAttrCapture = "capture"
	// VolumeAttrClass labels publish metrics with a work class.
	VolumeAttrClass = "class"
)

// Labels.
const (
	// LabelLocality is the default node label that groups nodes for peer
	// fetch.
	LabelLocality = "topology.kubernetes.io/zone"
)

// ManifestSource says where the c4m to materialize comes from: a
// description of a tree, or a patch over a base. Exactly one field is set.
// +kubebuilder:validation:XValidation:rule="has(self.configMapKeyRef) != has(self.id)",message="set exactly one of configMapKeyRef or id"
// +kubebuilder:validation:XValidation:rule="!has(self.configMapKeyRef) || !has(self.configMapKeyRef.optional) || !self.configMapKeyRef.optional",message="configMapKeyRef.optional cannot be true: a Materialization's source must exist"
type ManifestSource struct {
	// ConfigMapKeyRef selects a ConfigMap key holding c4m text, in the
	// Materialization's namespace. Its optional must not be true: a
	// Materialization with no description has nothing to materialize.
	// +optional
	ConfigMapKeyRef *corev1.ConfigMapKeySelector `json:"configMapKeyRef,omitempty"`

	// ID is the C4 ID of a c4m in the project's store: a description of a
	// tree (a c4m file, or a view or snapshot root record), or a patch over
	// a base (a changeset or a chain of them, a c4m whose first line names
	// the state it was made for). A patch over a base is a fragment: it
	// describes no tree by itself, and is materialized only once its base
	// chain is built in full, or refused, naming what is missing. It
	// resolves to a chain of views that nodes can mount as stacked layers.
	// +kubebuilder:validation:Pattern=`^c4[1-9A-HJ-NP-Za-km-z]{88}$`
	// +optional
	ID string `json:"id,omitempty"`
}

// MaterializationSpec declares the tree a pod needs. The store and its
// credentials come from the Project that owns the namespace.
type MaterializationSpec struct {
	// Source of the description.
	Source ManifestSource `json:"source"`

	// Include limits the tree to these paths (sparse materialization).
	// Each pattern matches a path or any of its ancestors, component by
	// component, with path.Match. Empty means the whole tree. A project's
	// grant paths further limit it.
	// +optional
	Include []string `json:"include,omitempty"`
}

// Phases.
const (
	PhasePending = "Pending"
	PhaseReady   = "Ready"
	PhaseFailed  = "Failed"
)

// The one condition type. Its reason says why a Materialization is not
// ready: SourceUnavailable or ResolveFailed when its source didn't resolve,
// ContentMissing when the store lacks objects of the view, and others
// (NoProject, NotGranted, InvalidInclude, StoreUnavailable,
// SourceRecordInvalid, SigningFailed).
const ConditionReady = "Ready"

// MaterializationStatus is written by the controller only, once per
// generation. Per-node behavior is exported as metrics, not here. The
// fields from SourceID to SourceRecord belong to one resolution: written
// together by it, and empty when the latest one ended before reaching a
// view or the source couldn't be read.
type MaterializationStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	Phase string `json:"phase,omitempty"`
	// Project that owns this Materialization's namespace.
	// +optional
	Project string `json:"project,omitempty"`
	// ProjectGeneration is the generation of the Project the status was
	// resolved under; a change to the Project's store or grants resolves
	// again.
	// +optional
	ProjectGeneration int64 `json:"projectGeneration,omitempty"`
	// SourceID identifies the exact description resolved.
	// +optional
	SourceID string `json:"sourceID,omitempty"`
	// ViewID is the C4 ID of the view pods mount: the operator's form of
	// the tree (times null, a mode kept only for the executable bit and
	// links), narrowed by include and grant paths. It is not the C4 ID of
	// the source's description: a c4m that states dates or modes, or an
	// include that narrows, gives a different value. Only a whole view
	// named by its C4 ID has the same ID as its source.
	// +optional
	ViewID string `json:"viewID,omitempty"`
	// Layers are the view IDs of the source's changeset chain, base first.
	// The last is ViewID. Nodes use them as candidates to stack on.
	// +optional
	Layers []string `json:"layers,omitempty"`
	// +optional
	Files int64 `json:"files,omitempty"`
	// +optional
	Dirs int64 `json:"dirs,omitempty"`
	// +optional
	Bytes int64 `json:"bytes,omitempty"`
	// UniqueObjects and UniqueBytes are what a cold node fetches.
	// +optional
	UniqueObjects int64 `json:"uniqueObjects,omitempty"`
	// +optional
	UniqueBytes int64 `json:"uniqueBytes,omitempty"`
	// Missing counts unique objects the store does not have.
	// +optional
	Missing int64 `json:"missing,omitempty"`
	// +optional
	MissingPaths []string `json:"missingPaths,omitempty"`
	// Record is the C4 ID of the resolution record the controller signed:
	// which view this resolved to, under which grant, with every object
	// present (DESIGN.md section 9.2).
	// +optional
	Record string `json:"record,omitempty"`
	// SourceRecord is the verified record of where the source came from
	// (an import or ingest), named by the annotation
	// c4.avalanche.io/source-record.
	// +optional
	SourceRecord string `json:"sourceRecord,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Materialization is a tree, by C4 ID, that pods mount through the c4 CSI
// driver.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=mat
// +kubebuilder:printcolumn:name="Project",type=string,JSONPath=`.status.project`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Files",type=integer,JSONPath=`.status.files`
// +kubebuilder:printcolumn:name="Bytes",type=integer,JSONPath=`.status.bytes`
// +kubebuilder:printcolumn:name="View",type=string,JSONPath=`.status.viewID`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Materialization struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   MaterializationSpec   `json:"spec,omitempty"`
	Status MaterializationStatus `json:"status,omitempty"`
}

// MaterializationList is a list of Materializations.
// +kubebuilder:object:root=true
type MaterializationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Materialization `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Materialization{}, &MaterializationList{})
}
