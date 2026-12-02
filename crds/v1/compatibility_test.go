package v1

import (
	"encoding/json"
	"testing"

	"k8s.io/utils/ptr"
	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"
)

const compatibilityTestSectionName = "grpc"

func TestTargetReferenceCompatibility(t *testing.T) {
	ref := CustomTargetRef{
		NamespacedPolicyTargetReference: gatewayapi.NamespacedPolicyTargetReference{
			Group:     gatewayapi.GroupName,
			Kind:      "GRPCRoute",
			Name:      "grpc-route",
			Namespace: ptr.To(gatewayapi.Namespace("apps")),
		},
		SectionNames: []string{compatibilityTestSectionName},
	}
	data, err := json.Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"group":"gateway.networking.k8s.io","kind":"GRPCRoute","name":"grpc-route","namespace":"apps","sectionNames":["grpc"]}`
	if string(data) != want {
		t.Fatalf("target reference wire format changed: got %s, want %s", data, want)
	}

	clone := ref.DeepCopy()
	*clone.Namespace = "other"
	clone.SectionNames[0] = "other"
	if *ref.Namespace != "apps" || ref.SectionNames[0] != compatibilityTestSectionName {
		t.Fatal("deep copy modified the original target reference")
	}
}

func TestBackendLoadBalancingPolicyDeepCopy(t *testing.T) {
	policy := &BackendLoadBalancingPolicy{
		Spec: BackendLoadBalancingPolicySpec{
			TargetRefs: []BackendLoadBalancingPolicyTargetRef{{
				TargetRef: CustomTargetRef{
					NamespacedPolicyTargetReference: gatewayapi.NamespacedPolicyTargetReference{
						Kind: "Service",
						Name: "backend",
					},
					SectionNames: []string{compatibilityTestSectionName},
				},
				Ports: []BackendLoadBalancingPolicyPort{{Port: 50051}},
			}},
		},
	}
	clone := policy.DeepCopy()
	clone.Spec.TargetRefs[0].TargetRef.SectionNames[0] = "http"
	clone.Spec.TargetRefs[0].Ports[0].Port = 80
	if policy.Spec.TargetRefs[0].TargetRef.SectionNames[0] != compatibilityTestSectionName || policy.Spec.TargetRefs[0].Ports[0].Port != 50051 {
		t.Fatal("deep copy modified the original backend target")
	}
}
