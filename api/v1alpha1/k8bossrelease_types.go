package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

type K8BossReleaseSpec struct {
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{40}$`
	Commit string `json:"commit"`
	// +kubebuilder:validation:Pattern=`^sha256:[a-f0-9]{64}$`
	BackendDigest string `json:"backendDigest"`
	// +kubebuilder:validation:Pattern=`^sha256:[a-f0-9]{64}$`
	FrontendDigest string `json:"frontendDigest"`
	// WorkerDigest overrides the backend image digest for the worker only.
	// +kubebuilder:validation:Pattern=`^sha256:[a-f0-9]{64}$`
	WorkerDigest string `json:"workerDigest,omitempty"`
	// +kubebuilder:default=true
	Paused *bool `json:"paused,omitempty"`
	// Increment to retry a failed Helm attempt for the same images.
	// +kubebuilder:validation:Minimum=0
	RetryNonce int64 `json:"retryNonce,omitempty"`
}

type K8BossReleaseStatus struct {
	// AttemptedGeneration is recorded before Helm runs to avoid repeated upgrades after a crash.
	AttemptedGeneration int64 `json:"attemptedGeneration,omitempty"`
	HelmRevision        int   `json:"helmRevision,omitempty"`
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Commit",type=string,JSONPath=`.spec.commit`
type K8BossRelease struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              K8BossReleaseSpec   `json:"spec"`
	Status            K8BossReleaseStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type K8BossReleaseList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []K8BossRelease `json:"items"`
}

func init() {
	SchemeBuilder.Register(&K8BossRelease{}, &K8BossReleaseList{})
}
