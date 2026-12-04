package output

import (
	"bytes"
	"strings"
	"testing"

	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

func TestGRPCStdoutAndDryRun(t *testing.T) {
	graph := resources.NewAGCResourceGraph()
	graph.Gateway = ptr.To(testutil.MakeGateway("apps", "gateway"))
	nn := types.NamespacedName{Namespace: "apps", Name: "rpc"}
	graph.GRPCRoutes[nn] = &gatewayapi_v1.GRPCRoute{
		TypeMeta:   meta_v1.TypeMeta{APIVersion: gatewayapi_v1.GroupVersion.String(), Kind: k8snames.KindGRPCRoute},
		ObjectMeta: meta_v1.ObjectMeta{Name: nn.Name, Namespace: nn.Namespace},
		Spec: gatewayapi_v1.GRPCRouteSpec{Rules: []gatewayapi_v1.GRPCRouteRule{{
			Matches: []gatewayapi_v1.GRPCRouteMatch{{Method: &gatewayapi_v1.GRPCMethodMatch{
				Service: ptr.To("hello.Greeter"), Method: ptr.To("Hello"),
			}}},
			BackendRefs: []gatewayapi_v1.GRPCBackendRef{{BackendRef: gatewayapi_v1.BackendRef{
				BackendObjectReference: gatewayapi_v1.BackendObjectReference{Name: "greeter", Port: ptr.To(gatewayapi_v1.PortNumber(50051))},
			}}},
		}}},
	}
	for _, dryRun := range []bool{false, true} {
		var buffer bytes.Buffer
		if err := Write(Options{DryRun: dryRun, writer: stdoutWriter{writer: &buffer}}, reporting.MigrationReport{}, graph); err != nil {
			t.Fatal(err)
		}
		if dryRun {
			if buffer.Len() != 0 {
				t.Fatal("dry-run must not emit resources")
			}
			continue
		}
		for _, want := range []string{"# grpcroute-apps-rpc.yaml", "apiVersion: gateway.networking.k8s.io/v1", "kind: GRPCRoute", "service: hello.Greeter", "method: Hello", "port: 50051"} {
			if !strings.Contains(buffer.String(), want) {
				t.Fatalf("stdout output missing %q:\n%s", want, buffer.String())
			}
		}
		if strings.Contains(buffer.String(), "kind: HTTPRoute") {
			t.Fatal("gRPC route serialized as HTTPRoute")
		}
	}
}
