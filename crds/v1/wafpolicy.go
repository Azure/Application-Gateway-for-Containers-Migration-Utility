package v1

import (
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=webapplicationfirewallpolicy,shortName=wafpolicy
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Deployment",type=string,JSONPath=`.status.conditions[?(@.type=="Deployment")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// WebApplicationFirewallPolicy is the schema for the Application Gateway for Containers Security Policy child resource.
type WebApplicationFirewallPolicy struct {
	// Object's type metadata.
	metav1.TypeMeta `json:",inline"`

	// Object's metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec is the specifications for Application Gateway for Containers Security Policy child resource.
	Spec WebApplicationFirewallPolicySpec `json:"spec,omitempty"`

	// Status defines the current state of Application Gateway for Containers Security Policy child resource.
	//
	// +kubebuilder:default={conditions: {{type: "Accepted", status: "Unknown", reason:"Pending", message:"Waiting for controller", lastTransitionTime: "1970-01-01T00:00:00Z"}}}
	Status WebApplicationFirewallPolicyStatus `json:"status,omitempty"`
}

// GetWAFPolicyID returns the ID of the WebApplicationFirewallPolicy
func (f WebApplicationFirewallPolicy) GetWAFPolicyID() (string, bool) {
	if f.Spec.WebApplicationFirewallPolicy == nil || f.Spec.WebApplicationFirewallPolicy.ID == "" {
		return "", false
	}
	return strings.ToLower(f.Spec.WebApplicationFirewallPolicy.ID), true
}

// WebApplicationFirewallPolicySpec defines the desired state of WebApplicationFirewallPolicy.
type WebApplicationFirewallPolicySpec struct {
	// TargetRef identifies an API object to apply policy to.
	TargetRef CustomTargetRef `json:"targetRef"`

	// WebApplicationFirewallPolicy is used to specify a WebApplicationPolicy resource
	WebApplicationFirewallPolicy *WebApplicationFirewallConfig `json:"webApplicationFirewall,omitempty"`
}

// WebApplicationFirewallConfig defines the web application firewall policy configuration for the Application Gateway for Containers Security Policy child resource.
type WebApplicationFirewallConfig struct {
	ID string `json:"id"`
}

// WebApplicationFirewallPolicyStatus defines the observed state of Application Gateway for Containers Security Policy child resource.
type WebApplicationFirewallPolicyStatus struct {
	// Conditions describe the current conditions of the Application Gateway for Containers Security Policy child resource.

	// Implementations should prefer to express Application Gateway for Containers Security Policy child resource conditions
	// using the `WAFPolicyConditionType` and `WAFPolicyConditionReason`
	// constants so that operators and tools can converge on a common
	// vocabulary to describe Application Gateway for Containers Security Policy child resource state.

	// +optional
	// Known condition types are:
	//
	// * "Accepted"
	// * "Deployment"
	// * "ResolvedRefs"
	// * "Programmed"
	//
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:default={{type: "Accepted", status: "Unknown", reason:"Pending", message:"Waiting for controller", lastTransitionTime: "1970-01-01T00:00:00Z"}}
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true

// WebApplicationFirewallPolicyList lists the WebApplicationFirewallPolicy objects.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type WebApplicationFirewallPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WebApplicationFirewallPolicy `json:"items"`
}

// CopyWithConditions Creates a deep copy of the policy and sets the given conditions. The Deployment and Programmed
// conditions are owned by the deployment and programming status paths, so any that already exist on the policy are
// preserved while the remaining (acceptance) conditions are replaced with the provided set. The merged conditions are
// returned in a stable, canonical order so repeated reconciles do not produce spurious status writes (the status
// equality check is slice-order sensitive).
func (f *WebApplicationFirewallPolicy) CopyWithConditions(conditions []metav1.Condition) client.Object {
	clone := f.DeepCopy()
	merged := append([]metav1.Condition{}, conditions...)
	for _, existing := range clone.Status.Conditions {
		switch PolicyConditionType(existing.Type) {
		case PolicyConditionTypeDeployment, PolicyConditionTypeProgrammed:
			if !hasConditionOfType(conditions, existing.Type) {
				merged = append(merged, existing)
			}
		}
	}
	sortPolicyConditions(merged)
	clone.Status.Conditions = merged
	return clone
}

// GetCreatedTimestamp returns a timestamp matching when the policy was created
func (f WebApplicationFirewallPolicy) GetCreatedTimestamp() time.Time {
	return f.GetCreationTimestamp().Time
}

// GetConditions returns the status conditions
func (f WebApplicationFirewallPolicy) GetConditions() []metav1.Condition {
	return f.Status.Conditions
}

// GetNamespacedName returns the policy's name
func (f WebApplicationFirewallPolicy) GetNamespacedName() types.NamespacedName {
	return types.NamespacedName{
		Namespace: f.Namespace,
		Name:      f.Name,
	}
}

// GetTargetRefs returns the target references for the policy.
func (f WebApplicationFirewallPolicy) GetTargetRefs() []*CustomTargetRef {
	return []*CustomTargetRef{&f.Spec.TargetRef}
}

// ResetConditions clears the status conditions.
func (f *WebApplicationFirewallPolicy) ResetConditions() {
	f.Status.Conditions = nil
}

// SetConditionForObservedGeneration sets one condition on the status of a WebApplicationFirewallPolicy object.
func (f *WebApplicationFirewallPolicy) SetConditionForObservedGeneration(
	observedGeneration int64,
	conditionType PolicyConditionType,
	status metav1.ConditionStatus,
	reason PolicyConditionReason,
	message string,
	transitionTime metav1.Time,
) error {
	return SetConditionForObservedGeneration(
		f,
		observedGeneration,
		conditionType,
		status,
		reason,
		message,
		transitionTime,
	)
}

// DoesPolicyMeetProgrammingPreconditions returns true if the policy status indicates that the policy is valid
// to be programmed.
func (f *WebApplicationFirewallPolicy) DoesPolicyMeetProgrammingPreconditions() bool {
	var accepted, resolved, deployed bool
	for _, condition := range f.GetConditions() {
		switch PolicyConditionType(condition.Type) {
		case PolicyConditionTypeAccepted:
			accepted = condition.Status == metav1.ConditionTrue
		case PolicyConditionTypeResolvedRefs:
			resolved = ResolvedRefsAllowPartialTargetProgramming(condition)
		case PolicyConditionTypeDeployment:
			deployed = condition.Status == metav1.ConditionTrue
		default:
			continue
		}
	}

	return accepted && resolved && deployed
}
