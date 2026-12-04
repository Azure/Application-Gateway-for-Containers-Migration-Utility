package migration

import (
	"fmt"
	"strings"
	"testing"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/nginx"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const sharedHostMessage = `gRPC host "grpc.example.com" is also served by HTTP ingress apps/other; NGINX applies TLS per host, and AGC cannot attach an HTTPRoute and a GRPCRoute to the same HTTPS hostname. Move the gRPC service to a dedicated hostname`

const (
	testTLSPortScopeHost    = "host"
	testTLSPortScopeIngress = "ingress"
)

func TestGRPCConflictingIngresses(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, regex          string
		sharedHost, sharedPort, reject bool
		mutate                         func(*networking_v1.Ingress)
		mutateGRPC                     func(*networking_v1.Ingress)
		message                        string
	}{
		{name: "HTTP and GRPC same HTTPS host", protocol: testProtocolHTTP, sharedHost: true, reject: true, message: sharedHostMessage},
		{name: "HTTP without TLS and GRPC same host", protocol: testProtocolHTTP, sharedHost: true, reject: true, message: sharedHostMessage,
			mutate: func(i *networking_v1.Ingress) { i.Spec.TLS = nil }},
		{name: "HTTP without TLS and GRPC different hosts", protocol: testProtocolHTTP,
			mutate: func(i *networking_v1.Ingress) { i.Spec.TLS = nil }},
		{name: "hostless HTTP does not overlap named GRPC host", protocol: testProtocolHTTP, sharedHost: true,
			mutate: func(i *networking_v1.Ingress) { i.Spec.TLS = nil; i.Spec.Rules[0].Host = "" }},
		{name: "HTTP and GRPC different hosts", protocol: testProtocolHTTP},
		{name: "wildcard HTTP and exact GRPC use different listeners", protocol: testProtocolHTTP,
			mutate: func(i *networking_v1.Ingress) {
				i.Spec.Rules[0].Host = testWildcardHost
				i.Spec.TLS[0].Hosts = []string{testWildcardHost}
			}},
		{name: "wildcard HTTP regex does not affect exact GRPC", protocol: testProtocolHTTP, regex: testAnnotationTrue,
			mutate: func(i *networking_v1.Ingress) {
				i.Spec.Rules[0].Host = testWildcardHost
				i.Spec.TLS[0].Hosts = []string{testWildcardHost}
			}},
		{name: "wildcard GRPC and exact HTTP use different listeners", protocol: testProtocolHTTP,
			mutateGRPC: func(i *networking_v1.Ingress) {
				i.Spec.Rules[0].Host = testWildcardHost
				i.Spec.TLS[0].Hosts = []string{testWildcardHost}
			}},
		{name: "identical wildcard HTTP and GRPC hosts conflict", protocol: testProtocolHTTP, reject: true,
			mutateGRPC: func(i *networking_v1.Ingress) {
				i.Spec.Rules[0].Host = testWildcardHost
				i.Spec.TLS[0].Hosts = []string{testWildcardHost}
			},
			mutate: func(i *networking_v1.Ingress) {
				i.Spec.Rules[0].Host = testWildcardHost
				i.Spec.TLS[0].Hosts = []string{testWildcardHost}
			}},
		{name: "backend TLS conflict", protocol: testProtocolGRPC, sharedPort: true, reject: true},
		{name: "HTTP backend TLS conflict", protocol: testProtocolHTTP, sharedPort: true, reject: true},
		{name: "HTTPS same backend port", protocol: testProtocolHTTPS, sharedPort: true},
		{name: "same GRPCS protocol", protocol: testProtocolGRPCS, sharedHost: true, sharedPort: true},
		{name: "same method conflicting backends", protocol: testProtocolGRPCS, sharedHost: true, reject: true},
		{name: "host-wide regex", protocol: testProtocolGRPCS, sharedHost: true, regex: testAnnotationTrue, reject: true},
		{name: "host-wide regex True", protocol: testProtocolGRPCS, sharedHost: true, sharedPort: true, regex: testAnnotationGoTrue, reject: true},
		{name: "host-wide regex 1", protocol: testProtocolGRPCS, sharedHost: true, sharedPort: true, regex: "1", reject: true},
		{name: "host-wide regex invalid", protocol: testProtocolGRPCS, sharedHost: true, sharedPort: true, regex: "yes", reject: true},
		{name: "host-wide regex False", protocol: testProtocolGRPCS, sharedHost: true, sharedPort: true, regex: testAnnotationFalse},
		{name: "host-wide regex 0", protocol: testProtocolGRPCS, sharedHost: true, sharedPort: true, regex: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingress := testGRPCIngress()
			if tc.mutateGRPC != nil {
				tc.mutateGRPC(&ingress)
			}
			other := testGRPCIngress()
			other.Name = "other"
			other.Annotations[nginx.AnnotationBackendProtocol] = tc.protocol
			if !tc.sharedHost {
				other.Spec.Rules[0].Host = testOtherHost
				other.Spec.TLS[0].Hosts = []string{testOtherHost}
			}
			if !tc.sharedPort {
				other.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Name = testOtherBackend
			}
			if tc.regex != "" {
				other.Annotations[nginx.AnnotationUseRegex] = tc.regex
			}
			if tc.mutate != nil {
				tc.mutate(&other)
			}
			input := resources.NewAGICResources([]networking_v1.Ingress{ingress, other}, nil)
			graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			ctx := input.IngressContexts[types.NamespacedName{Name: ingress.Name, Namespace: ingress.Namespace}]
			if tc.reject {
				if ctx.Status != resources.MigrationStatusError || len(ctx.GRPCRoutes) != 0 ||
					ctx.Annotations[nginx.AnnotationBackendProtocol].Status() != resources.MigrationStatusError {
					t.Fatalf("conflicting gRPC ingress must fail without a route: %#v", ctx)
				}
				if tc.message != "" {
					found := false
					for _, issue := range ctx.Annotations[nginx.AnnotationBackendProtocol].Issues {
						found = found || issue.Code == resources.IssueGRPCUnsupportedConfiguration && strings.Contains(issue.Error.Error(), tc.message)
					}
					if !found {
						t.Fatalf("missing gRPC rejection issue %q: %#v", tc.message, ctx.Annotations[nginx.AnnotationBackendProtocol].Issues)
					}
				}
			} else if ctx.Status != resources.MigrationStatusCompleted || len(ctx.GRPCRoutes) != 1 {
				t.Fatalf("compatible gRPC ingress rejected: %#v, %#v, %#v", ctx, graph, report)
			}
		})
	}
}

func TestGRPCSMultipleTLSPorts(t *testing.T) {
	for _, tc := range []struct {
		name, scope, protocol, namespace, service string
		port                                      int32
		reject                                    bool
	}{
		{name: "one host multiple ports", port: 50052, reject: true},
		{name: "multiple hosts multiple ports", scope: testTLSPortScopeHost, port: 50052, reject: true},
		{name: "multiple ingresses multiple ports", scope: testTLSPortScopeIngress, port: 50052, reject: true},
		{name: "HTTPS ingress needs another TLS port", scope: testTLSPortScopeIngress, protocol: testProtocolHTTPS, port: 50052, reject: true},
		{name: "same port repeated", port: 50051},
		{name: "same port across hosts", scope: testTLSPortScopeHost, port: 50051},
		{name: "same port across ingresses", scope: testTLSPortScopeIngress, port: 50051},
		{name: "different Services", port: 50052, service: testOtherBackend},
		{name: "different namespaces", scope: testTLSPortScopeIngress, namespace: "other-apps", port: 50052},
		{name: "cleartext backend on another port", scope: testTLSPortScopeIngress, protocol: testProtocolGRPC, port: 50052},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingress := testGRPCIngress()
			other := testGRPCIngress()
			backend := other.Spec.Rules[0].HTTP.Paths[0].Backend.Service
			backend.Port.Number = tc.port
			if tc.service != "" {
				backend.Name = tc.service
			}
			// Different methods avoid triggering the independent conflicting-backend validation.
			other.Spec.Rules[0].HTTP.Paths[0].Path = "/hello.v1.Greeter/Other"
			ingresses := []networking_v1.Ingress{}
			switch tc.scope {
			case testTLSPortScopeIngress:
				other.Name = "other"
				other.Spec.Rules[0].Host = testOtherHost
				other.Spec.TLS[0].Hosts = []string{testOtherHost}
				if tc.protocol != "" {
					other.Annotations[nginx.AnnotationBackendProtocol] = tc.protocol
				}
				if tc.namespace != "" {
					other.Namespace = tc.namespace
				}
				ingresses = append(ingresses, other)
			case testTLSPortScopeHost:
				other.Spec.Rules[0].Host = testOtherHost
				ingress.Spec.TLS[0].Hosts = append(ingress.Spec.TLS[0].Hosts, testOtherHost)
				ingress.Spec.Rules = append(ingress.Spec.Rules, other.Spec.Rules[0])
			default:
				ingress.Spec.Rules[0].HTTP.Paths = append(ingress.Spec.Rules[0].HTTP.Paths, other.Spec.Rules[0].HTTP.Paths[0])
			}
			ingresses = append(ingresses, ingress)
			input := resources.NewAGICResources(ingresses, nil)
			graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			ctx := input.IngressContexts[types.NamespacedName{Namespace: ingress.Namespace, Name: ingress.Name}]
			annotation := ctx.Annotations[nginx.AnnotationBackendProtocol]
			if tc.reject {
				if ctx.Status != resources.MigrationStatusError || annotation.Status() != resources.MigrationStatusError ||
					len(ctx.GRPCRoutes) != 0 || len(annotation.DestinationResources) != 0 {
					t.Fatalf("multi-port GRPCS ingress must fail without destinations: %#v", ctx)
				}
				found := false
				for _, issue := range annotation.Issues {
					found = found || issue.Code == resources.IssueGRPCUnsupportedConfiguration &&
						strings.Contains(issue.Error.Error(), "backend Service apps/greeter requires TLS on multiple ports [50051 50052]")
				}
				if !found {
					t.Fatalf("missing explicit multi-port rejection: %#v", annotation.Issues)
				}
				if tc.protocol != testProtocolHTTPS && len(graph.BackendTLSPolicies) != 0 {
					t.Fatalf("rejected GRPCS ingress generated TLS policies: %#v", graph.BackendTLSPolicies)
				}
			} else {
				wantRoutes := 1
				if tc.scope == testTLSPortScopeHost {
					wantRoutes = 2
				}
				if ctx.Status != resources.MigrationStatusCompleted || len(ctx.GRPCRoutes) != wantRoutes {
					t.Fatalf("supported single-port GRPCS configuration rejected: %#v, %#v", ctx, report)
				}
				for _, policy := range graph.BackendTLSPolicies {
					if len(policy.Spec.Default.Ports) != 1 {
						t.Fatalf("GRPCS policy must have exactly one port: %#v", policy.Spec)
					}
				}
			}
		})
	}
}

func TestGRPCValidationErrorOrder(t *testing.T) {
	ingress := testGRPCIngress()
	ingress.Annotations[nginx.AnnotationAffinity] = "cookie"
	ingress.Annotations[nginx.AnnotationProxyReadTimeout] = "60"
	first := testGRPCIngress()
	first.Name = "a-peer"
	first.Annotations[nginx.AnnotationBackendProtocol] = testProtocolHTTP
	first.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Name = "first-backend"
	last := *first.DeepCopy()
	last.Name = "z-peer"
	want := strings.Join([]string{
		fmt.Sprintf("annotation %s=%q is not supported when backend-protocol is GRPC/GRPCS", nginx.AnnotationAffinity, "cookie"),
		fmt.Sprintf("annotation %s=%q is not supported when backend-protocol is GRPC/GRPCS", nginx.AnnotationProxyReadTimeout, "60"),
		strings.Replace(sharedHostMessage, "apps/other", "apps/a-peer", 1),
		strings.Replace(sharedHostMessage, "apps/other", "apps/z-peer", 1),
	}, "\n")
	for iteration := range 50 {
		ingresses := []networking_v1.Ingress{last, ingress, first}
		if iteration%2 == 0 {
			ingresses[0], ingresses[2] = ingresses[2], ingresses[0]
		}
		input := resources.NewAGICResources(ingresses, nil)
		ctx := input.IngressContexts[types.NamespacedName{Namespace: ingress.Namespace, Name: ingress.Name}]
		err := nginx.NewProvider(input).ValidateGRPCIngress(ctx)
		if err == nil || err.Error() != want {
			t.Fatalf("iteration %d: error order changed: got %v, want %s", iteration, err, want)
		}
	}
}
