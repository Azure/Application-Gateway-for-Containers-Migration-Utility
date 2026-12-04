package conversion

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	namedPortTestNamespace = "apps"
	namedPortServiceName   = "backend"
	namedPortHTTP          = "web"
)

func TestResolveServicePort(t *testing.T) {
	tests := []struct {
		name      string
		namespace string
		change    func(*resources.AGICResources, *networkingv1.IngressServiceBackend)
		want      int32
		reason    string
	}{
		{name: "Service port not numeric targetPort", want: 8080},
		{name: "named targetPort", change: func(input *resources.AGICResources, _ *networkingv1.IngressServiceBackend) {
			input.Services[types.NamespacedName{Namespace: namedPortTestNamespace, Name: namedPortServiceName}].Spec.Ports[0].TargetPort = intstr.FromString("application")
		}, want: 8080},
		{name: "second named port", change: func(_ *resources.AGICResources, backend *networkingv1.IngressServiceBackend) {
			backend.Port.Name = "admin"
		}, want: 8443},
		{name: "numeric without Service", change: func(input *resources.AGICResources, backend *networkingv1.IngressServiceBackend) {
			input.Services = nil
			input.ServiceLookupErrors = map[string]error{namedPortTestNamespace: errors.New("access denied")}
			backend.Port = networkingv1.ServiceBackendPort{Number: 9090}
		}, want: 9090},
		{name: "missing Service", change: func(input *resources.AGICResources, _ *networkingv1.IngressServiceBackend) {
			input.Services = nil
		}, reason: "no input Service"},
		{name: "unknown name", change: func(_ *resources.AGICResources, backend *networkingv1.IngressServiceBackend) {
			backend.Port.Name = "missing"
		}, reason: "no port named"},
		{name: "same name in different namespace", namespace: "other", reason: "no input Service"},
		{name: "lookup failure", change: func(input *resources.AGICResources, _ *networkingv1.IngressServiceBackend) {
			input.ServiceLookupErrors = map[string]error{namedPortTestNamespace: errors.New("access denied")}
		}, reason: "access denied"},
		{name: "non-TCP port", change: func(input *resources.AGICResources, _ *networkingv1.IngressServiceBackend) {
			input.Services[types.NamespacedName{Namespace: namedPortTestNamespace, Name: namedPortServiceName}].Spec.Ports[0].Protocol = corev1.ProtocolUDP
		}, reason: "expected TCP"},
		{name: "invalid Service port", change: func(input *resources.AGICResources, _ *networkingv1.IngressServiceBackend) {
			input.Services[types.NamespacedName{Namespace: namedPortTestNamespace, Name: namedPortServiceName}].Spec.Ports[0].Port = 65536
		}, reason: "65535"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := resources.NewAGICResources(nil, nil)
			input.Services = map[types.NamespacedName]*resources.ServiceContext{
				{Namespace: namedPortTestNamespace, Name: namedPortServiceName}: {Service: corev1.Service{
					Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
						{Name: namedPortHTTP, Port: 8080, TargetPort: intstr.FromInt32(9080)},
						{Name: "admin", Port: 8443},
					}},
				}},
			}
			backend := &networkingv1.IngressServiceBackend{Name: namedPortServiceName, Port: networkingv1.ServiceBackendPort{Name: namedPortHTTP}}
			if tt.change != nil {
				tt.change(&input, backend)
			}
			namespace := tt.namespace
			if namespace == "" {
				namespace = namedPortTestNamespace
			}
			port, err := newConverter(input, DummyProvider{}).resolveServicePort(namespace, backend)
			if tt.reason != "" {
				if err == nil || !strings.Contains(err.Error(), tt.reason) {
					t.Fatalf("error = %v, want %q", err, tt.reason)
				}
			} else if err != nil || port != tt.want {
				t.Fatalf("port = %d, error = %v; want %d", port, err, tt.want)
			}
		})
	}
}

func TestNamedPortFailuresPreserveNumericPaths(t *testing.T) {
	for _, includeNumeric := range []bool{false, true} {
		graph, gw, converter := ingressTestSetup()
		ingress := testutil.MakeIngress(namedPortTestNamespace, "named-ports", testutil.IngressOptions{
			Host: "example.com", Service: namedPortServiceName, ServicePortNumber: 80,
		})
		if includeNumeric {
			numeric := *ingress.Spec.Rules[0].HTTP.Paths[0].DeepCopy()
			numeric.Path = "/numeric"
			ingress.Spec.Rules[0].HTTP.Paths = append(ingress.Spec.Rules[0].HTTP.Paths, numeric)
		}
		ingress.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Port = networkingv1.ServiceBackendPort{Name: namedPortHTTP}
		ctx := resources.NewIngressContext(ingress)
		err := converter.handleIngress(&graph, gw, ctx)
		ctx.MigrationComplete(err)
		if err == nil || ctx.Status != resources.MigrationStatusError || len(ctx.Issues) != 1 {
			t.Fatalf("missing Service must fail explicitly: error=%v, ingress=%+v", err, ctx)
		}
		if !includeNumeric {
			if len(graph.HTTPRoutes) != 0 || len(ctx.HTTPRoutes) != 0 {
				t.Fatal("failed named port produced an empty HTTPRoute")
			}
			continue
		}
		if len(graph.HTTPRoutes) != 1 {
			t.Fatal("numeric route was lost")
		}
		for _, route := range graph.HTTPRoutes {
			if len(route.Spec.Rules) != 1 || *route.Spec.Rules[0].BackendRefs[0].Port != 80 ||
				*route.Spec.Rules[0].Matches[0].Path.Value != "/numeric" {
				t.Fatal("numeric path changed on named-port resolution failure")
			}
		}
	}
}

func TestResolveServicePortDefaultNamespace(t *testing.T) {
	input := resources.NewAGICResources(nil, nil)
	input.Services = map[types.NamespacedName]*resources.ServiceContext{
		{Namespace: corev1.NamespaceDefault, Name: namedPortServiceName}: {Service: corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: namedPortServiceName},
			Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: namedPortHTTP, Port: 8080}}},
		}},
	}
	backend := &networkingv1.IngressServiceBackend{Name: namedPortServiceName, Port: networkingv1.ServiceBackendPort{Name: namedPortHTTP}}
	port, err := newConverter(input, DummyProvider{}).resolveServicePort("", backend)
	if err != nil || port != 8080 {
		t.Fatalf("default namespace port = %d, error = %v", port, err)
	}
}
