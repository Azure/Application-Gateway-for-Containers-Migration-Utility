package privatefrontend

import (
	"path/filepath"
	"testing"

	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/e2e/framework"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
)

func TestAppRoutingPrivateFrontend(t *testing.T) {
	testCase := framework.TestCase{InputFiles: []string{filepath.Join("input", "ingress.yaml")}}
	for _, tt := range []struct {
		name     string
		byo      bool
		frontend string
		want     gatewayapi.ObjectName
	}{
		{name: "managed inferred", want: k8snames.ALBInternalGatewayClassName},
		{name: "byo inferred", byo: true, want: k8snames.ALBInternalGatewayClassName},
		{name: "managed explicit private", frontend: "private", want: k8snames.ALBInternalGatewayClassName},
		{name: "byo explicit private", byo: true, frontend: "private", want: k8snames.ALBInternalGatewayClassName},
		{name: "managed explicit public", frontend: "public", want: k8snames.ALBExternalGatewayClassName},
		{name: "byo explicit public", byo: true, frontend: "public", want: k8snames.ALBExternalGatewayClassName},
	} {
		t.Run(tt.name, func(t *testing.T) {
			flags := []string{"--provider", "nginx", "--ingress-class", "webapprouting.kubernetes.azure.com"}
			if tt.frontend != "" {
				flags = append(flags, "--frontend", tt.frontend)
			}
			if !tt.byo {
				flags = append(flags, "--managed-subnet-id", framework.ManagedSubnet)
			} else {
				flags = append(flags, "--byo-resource-id", framework.BYOAGC, "--byo-frontend-name", "private-frontend")
			}
			report, graph, _ := testCase.RunMigration(t, flags...)
			if graph.Gateway.Spec.GatewayClassName != tt.want || len(graph.HTTPRoutes) != 1 ||
				report.PrivateFrontend != (tt.want == k8snames.ALBInternalGatewayClassName) {
				t.Fatalf("expected %s, got %s", tt.want, graph.Gateway.Spec.GatewayClassName)
			}
			if !tt.byo {
				if graph.ApplicationLoadBalancer == nil || graph.ApplicationLoadBalancer.Spec.Associations[0] != framework.ManagedSubnet ||
					len(graph.Gateway.Spec.Addresses) != 0 {
					t.Fatal("managed frontend configuration changed")
				}
			} else if graph.ApplicationLoadBalancer != nil || len(graph.Gateway.Spec.Addresses) != 1 ||
				graph.Gateway.Spec.Addresses[0].Type == nil || *graph.Gateway.Spec.Addresses[0].Type != k8snames.ALBFrontendAddressType ||
				graph.Gateway.Spec.Addresses[0].Value != "private-frontend" {
				t.Fatal("BYO frontend reference changed")
			}
		})
	}
}
