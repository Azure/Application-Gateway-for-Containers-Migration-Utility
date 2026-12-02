package v1

import (
	"errors"
	"reflect"
	"sort"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type (
	// PolicyConditionType is the type of conditions used for different ALB related policy CRDs.
	PolicyConditionType string

	// PolicyConditionReason is the type of reason used for different ALB related policy CRDs.
	PolicyConditionReason string
)

// Policy Condition Types
const (
	PolicyConditionTypeAccepted     PolicyConditionType = "Accepted"
	PolicyConditionTypeResolvedRefs PolicyConditionType = "ResolvedRefs"
	PolicyConditionTypeProgrammed   PolicyConditionType = "Programmed"
	PolicyConditionTypeDeployment   PolicyConditionType = "Deployment"
)

// Reasons applicable to each condition type
const (
	PolicyReasonPending PolicyConditionReason = "Pending"
	PolicyReasonInvalid PolicyConditionReason = "Invalid"
)

// Accepted Condition Reasons
const (
	PolicyReasonAccepted             PolicyConditionReason = "Accepted"
	PolicyReasonOverrideNotSupported PolicyConditionReason = "OverrideNotSupported"
)

// ResolvedRefs Condition Reasons
const (
	PolicyReasonResolvedRefs               PolicyConditionReason = "ResolvedRefs"
	PolicyReasonConflicted                 PolicyConditionReason = "Conflicted"
	PolicyReasonRefNotPermitted            PolicyConditionReason = "RefNotPermitted"
	PolicyReasonInvalidCertificateRef      PolicyConditionReason = "InvalidCertificateRef"
	PolicyReasonNoTargetReference          PolicyConditionReason = "NoTargetReference"
	PolicyReasonInvalidGroup               PolicyConditionReason = "InvalidGroup"
	PolicyReasonInvalidKind                PolicyConditionReason = "InvalidKind"
	PolicyReasonInvalidName                PolicyConditionReason = "InvalidName"
	PolicyReasonInvalidTargetRef           PolicyConditionReason = "InvalidTargetReference"
	PolicyReasonPartiallyResolvedTargetRef PolicyConditionReason = "PartiallyResolvedTargetReference"
	PolicyReasonSectionNamesNotPermitted   PolicyConditionReason = "SectionNamesNotPermitted"
	PolicyReasonInvalidService             PolicyConditionReason = "InvalidService"
)

// Deployment Condition Reasons
const (
	PolicyReasonDeployed         PolicyConditionReason = "Deployed"
	PolicyReasonDeploymentFailed PolicyConditionReason = "DeploymentFailed"
	PolicyReasonNoDeployment     PolicyConditionReason = "NoDeployment"
)

// Programmed Condition Reasons
const (
	PolicyReasonProgrammed        PolicyConditionReason = "Programmed"
	PolicyReasonProgrammingFailed PolicyConditionReason = "ProgrammingFailed"
	PolicyReasonOperationFailed   PolicyConditionReason = "OperationFailed"
)

// ResolvedRefsAllowPartialTargetProgramming checks resolution for policies that opt into partial section targets.
// Acceptance and deployment must be checked separately.
func ResolvedRefsAllowPartialTargetProgramming(condition meta_v1.Condition) bool {
	return condition.Status == meta_v1.ConditionTrue ||
		(condition.Status == meta_v1.ConditionFalse && condition.Reason == string(PolicyReasonPartiallyResolvedTargetRef))
}

// PolicyRefStatus defines the status of a single target reference for a policy that supports multiple target references.
type PolicyRefStatus struct {
	// TargetRef is the reference to the target object that this policy applied to
	TargetRef CustomTargetRef `json:"targetRef"`

	// Conditions describe the current conditions of the policy as they relate
	// to a particular targetRef.
	// +optional
	// +listType=map
	// +listMapKey=type
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:default={{type: "Accepted", status: "Unknown", reason:"Pending", message:"Waiting for controller", lastTransitionTime: "1970-01-01T00:00:00Z"}}
	Conditions []meta_v1.Condition `json:"conditions,omitempty"`
}

// CopyFiltered copies the conditions from the source PolicyRefStatus, filtering them based on the provided filterCondition function.
func (p PolicyRefStatus) CopyFiltered(source PolicyRefStatus, filterCondition func(sourceCondition meta_v1.Condition, existing map[string]meta_v1.Condition) bool) PolicyRefStatus {
	// Copy the Deployment and Programmed conditions from the other PolicyRefStatus
	if p.TargetRef.Group != source.TargetRef.Group ||
		p.TargetRef.Kind != source.TargetRef.Kind ||
		p.TargetRef.Name != source.TargetRef.Name {
		p.TargetRef = source.TargetRef
		p.Conditions = source.Conditions
		return p
	}

	existingConditions := make(map[string]meta_v1.Condition, len(p.Conditions))
	for _, condition := range p.Conditions {
		existingConditions[condition.Type] = condition
	}

	for _, condition := range source.Conditions {
		if filterCondition(condition, existingConditions) {
			p.Conditions = setCondition(p.Conditions, condition)
		}
	}

	return p
}

// SetConditionForObservedGeneration sets the condition for the observed generation of a Kubernetes object.
func SetConditionForObservedGeneration(
	object client.Object,
	observedGeneration int64,
	conditionType PolicyConditionType,
	status meta_v1.ConditionStatus,
	reason PolicyConditionReason,
	message string,
	transitionTime meta_v1.Time,
) error {
	if object == nil {
		return errors.New("object is nil")
	}

	statusField := reflect.ValueOf(object).Elem().FieldByName("Status")
	if !statusField.IsValid() {
		return errors.New("object does not have a Status field")
	}

	conditionsField := statusField.FieldByName("Conditions")
	if !conditionsField.IsValid() {
		return errors.New("object status does not have a Conditions field")
	}

	conditions, ok := conditionsField.Interface().([]meta_v1.Condition)
	if !ok {
		return errors.New("object status Conditions field is not of type []metav1.Condition")
	}

	cond := meta_v1.Condition{
		Type:               string(conditionType),
		Status:             status,
		Reason:             string(reason),
		Message:            message,
		LastTransitionTime: transitionTime,
		ObservedGeneration: observedGeneration,
	}

	idx := -1
	for i, cond := range conditions {
		if cond.Type == string(conditionType) {
			idx = i
			break
		}
	}

	if idx > -1 {
		conditionsField.Index(idx).Set(reflect.ValueOf(cond))
	} else {
		conditionsField.Set(reflect.Append(conditionsField, reflect.ValueOf(cond)))
	}

	return nil
}

func setCondition(conditions []meta_v1.Condition, condition meta_v1.Condition) []meta_v1.Condition {
	for i, cond := range conditions {
		if cond.Type == condition.Type {
			conditions[i] = condition
			return conditions
		}
	}
	return append(conditions, condition)
}

// sortPolicyConditions sorts conditions in place into the canonical order defined by policyConditionRank.
func sortPolicyConditions(conditions []meta_v1.Condition) {
	sort.SliceStable(conditions, func(i, j int) bool {
		ri, rj := policyConditionRank(conditions[i].Type), policyConditionRank(conditions[j].Type)
		if ri != rj {
			return ri < rj
		}
		return conditions[i].Type < conditions[j].Type
	})
}

func policyConditionRank(conditionType string) int {
	switch PolicyConditionType(conditionType) {
	case PolicyConditionTypeAccepted:
		return 0
	case PolicyConditionTypeResolvedRefs:
		return 1
	case PolicyConditionTypeDeployment:
		return 2
	case PolicyConditionTypeProgrammed:
		return 3
	default:
		return 4
	}
}

func hasConditionOfType(conditions []meta_v1.Condition, conditionType string) bool {
	for _, condition := range conditions {
		if condition.Type == conditionType {
			return true
		}
	}
	return false
}
