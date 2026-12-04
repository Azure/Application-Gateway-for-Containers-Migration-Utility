package migration

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core_v1 "k8s.io/api/core/v1"
	networking_v1 "k8s.io/api/networking/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	fake_ctrl "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/aggregation"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/nginx"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/output"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
)

const (
	testIngressClassName  = "nginx"
	testGatewayNamespace  = "gateway-system"
	testAppsNamespace     = "apps"
	testGRPCHost          = "grpc.example.com"
	testOtherHost         = "other.example.com"
	testWildcardHost      = "*.example.com"
	testFrontendCertName  = "frontend-tls"
	testProtocolGRPCS     = "GRPCS"
	testProtocolGRPC      = "GRPC"
	testProtocolHTTPS     = "HTTPS"
	testProtocolHTTP      = "HTTP"
	testAnnotationTrue    = "true"
	testAnnotationGoTrue  = "True"
	testAnnotationFalse   = "False"
	testOtherBackend      = "other-backend"
	testOutputModeDirFlag = "directory"
	testGRPCServiceName   = "greeter"
	testGRPCPortName      = "grpc"
)

func TestGRPCMigrationFilesAndOutput(t *testing.T) {
	graph, report, err := MigrateFiles(context.Background(), Options{
		ProviderName: ProviderNameNGINX,
		Aggregation:  aggregation.Options{IngressClassName: testIngressClassName},
		Conversion:   conversion.Options{GatewayNamespace: testGatewayNamespace},
	}, filepath.Join("testdata", "nginx-grpc.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.HTTPRoutes) != 0 || len(graph.GRPCRoutes) != 3 || len(graph.BackendTLSPolicies) != 1 || len(graph.ReferenceGrants) != 1 {
		t.Fatalf("unexpected resource counts: HTTP=%d GRPC=%d TLS=%d grants=%d", len(graph.HTTPRoutes), len(graph.GRPCRoutes), len(graph.BackendTLSPolicies), len(graph.ReferenceGrants))
	}
	listeners := assertGRPCListeners(t, graph)
	assertGRPCReferenceGrants(t, graph)
	assertGRPCRoutes(t, graph, listeners)
	assertGRPCBackendTLSPolicies(t, graph)
	assertGRPCMigrationReport(t, report)

	outDir := t.TempDir()
	for _, mode := range []string{testOutputModeDirFlag, "file"} {
		t.Run(mode, func(t *testing.T) {
			assertGRPCSerializedOutput(t, outDir, mode, report, graph)
		})
	}
}

func assertGRPCListeners(t *testing.T, graph resources.AGCResourceGraph) map[gatewayapi_v1.SectionName]bool {
	t.Helper()
	if len(graph.Gateway.Spec.Listeners) != 3 {
		t.Fatalf("expected 3 HTTPS listeners, got %d", len(graph.Gateway.Spec.Listeners))
	}
	listeners := map[gatewayapi_v1.SectionName]bool{}
	for _, listener := range graph.Gateway.Spec.Listeners {
		if listener.Protocol != gatewayapi_v1.HTTPSProtocolType || listener.Port != 443 ||
			listener.TLS == nil || ptr.Deref(listener.TLS.Mode, gatewayapi_v1.TLSModeTerminate) != gatewayapi_v1.TLSModeTerminate ||
			len(listener.TLS.CertificateRefs) != 1 || listener.TLS.CertificateRefs[0].Name != testFrontendCertName ||
			ptr.Deref(listener.TLS.CertificateRefs[0].Namespace, "") != testAppsNamespace ||
			listener.AllowedRoutes == nil || listener.AllowedRoutes.Namespaces == nil ||
			ptr.Deref(listener.AllowedRoutes.Namespaces.From, "") != gatewayapi_v1.NamespacesFromAll {
			t.Fatalf("invalid TLS listener or cross-namespace attachment: %#v", listener)
		}
		listeners[listener.Name] = true
	}
	return listeners
}

func assertGRPCReferenceGrants(t *testing.T, graph resources.AGCResourceGraph) {
	t.Helper()
	for _, grant := range graph.ReferenceGrants {
		if grant.Namespace != testAppsNamespace || len(grant.Spec.From) != 1 || grant.Spec.From[0].Kind != "Gateway" ||
			grant.Spec.From[0].Namespace != testGatewayNamespace || len(grant.Spec.To) != 1 || grant.Spec.To[0].Kind != "Secret" {
			t.Fatalf("invalid certificate ReferenceGrant: %#v", grant.Spec)
		}
	}
}

func assertGRPCRoutes(t *testing.T, graph resources.AGCResourceGraph, listeners map[gatewayapi_v1.SectionName]bool) {
	t.Helper()
	ruleCount := 0
	for _, route := range graph.GRPCRoutes {
		if route.Kind != k8snames.KindGRPCRoute || route.APIVersion != gatewayapi_v1.GroupVersion.String() ||
			len(route.Spec.ParentRefs) != 1 || ptr.Deref(route.Spec.ParentRefs[0].Namespace, "") != testGatewayNamespace ||
			!listeners[ptr.Deref(route.Spec.ParentRefs[0].SectionName, "")] {
			t.Fatalf("invalid GRPCRoute attachment: %#v", route)
		}
		ruleCount += len(route.Spec.Rules)
		assertGRPCRouteRules(t, route)
	}
	if ruleCount != 4 {
		t.Fatalf("expected 4 total gRPC rules, got %d", ruleCount)
	}
}

func assertGRPCRouteRules(t *testing.T, route *gatewayapi_v1.GRPCRoute) {
	t.Helper()
	host := string(route.Spec.Hostnames[0])
	switch host {
	case testGRPCHost:
		if len(route.Spec.Rules) != 2 {
			t.Fatalf("repeated host rules must be merged, got %d", len(route.Spec.Rules))
		}
		method := route.Spec.Rules[0].Matches[0].Method
		if method == nil || ptr.Deref(method.Service, "") != "hello.v1.Greeter" || ptr.Deref(method.Method, "") != "SayHello" {
			t.Fatalf("exact method match lost: %#v", method)
		}
		service := route.Spec.Rules[1].Matches[0].Method
		if service == nil || ptr.Deref(service.Service, "") != "health.v1.Health" || service.Method != nil {
			t.Fatalf("service prefix broadened: %#v", service)
		}
	case "other.grpc.example.com":
		if len(route.Spec.Rules) != 1 || route.Spec.Rules[0].Matches[0].Method != nil {
			t.Fatal("Prefix / must match all gRPC methods")
		}
	case "secure.grpc.example.com":
		backend := route.Spec.Rules[0].BackendRefs[0]
		if backend.Name != "secure-greeter" || ptr.Deref(backend.Port, 0) != 50053 {
			t.Fatalf("GRPCS backend lost: %#v", backend)
		}
	default:
		t.Fatalf("unexpected host %q", host)
	}
}

func assertGRPCBackendTLSPolicies(t *testing.T, graph resources.AGCResourceGraph) {
	t.Helper()
	for _, policy := range graph.BackendTLSPolicies {
		if policy.Spec.TargetRef.Kind != "Service" || policy.Spec.TargetRef.Name != "secure-greeter" ||
			policy.Namespace != testAppsNamespace || len(policy.Spec.Default.Ports) != 1 || policy.Spec.Default.Ports[0].Port != 50053 {
			t.Fatalf("invalid GRPCS BackendTLSPolicy: %#v", policy)
		}
	}
}

func assertGRPCMigrationReport(t *testing.T, report reporting.MigrationReport) {
	t.Helper()
	if len(report.AGCResources.GRPCRoutes) != 3 || len(report.AGCResources.HTTPRoutes) != 0 {
		t.Fatalf("incorrect report resource counts: %#v", report.AGCResources)
	}
	for _, ingress := range report.AGICResources.Ingresses {
		expected := 1
		if ingress.Name == "rpc" {
			expected = 2
		}
		if ingress.Result != resources.MigrationStatusCompleted || len(ingress.MigratedIngressResources.GRPCRoutes) != expected ||
			len(ingress.MigratedIngressResources.HTTPRoutes) != 0 || len(ingress.Annotations.Completed) != 1 ||
			len(ingress.Annotations.Failed)+len(ingress.Annotations.Warnings)+len(ingress.Annotations.Unsupported) != 0 {
			t.Fatalf("incorrect ingress report/destinations: %#v", ingress)
		}
	}
}

func assertGRPCSerializedOutput(t *testing.T, outDir, mode string, report reporting.MigrationReport, graph resources.AGCResourceGraph) {
	t.Helper()
	opts := output.Options{}
	if mode == testOutputModeDirFlag {
		opts.OutputDir = filepath.Join(outDir, mode)
	} else {
		opts.OutputFile = filepath.Join(outDir, "resources.yaml")
	}
	if err := output.Write(opts, report, graph); err != nil {
		t.Fatal(err)
	}
	files := []string{opts.OutputFile}
	if mode == testOutputModeDirFlag {
		var err error
		files, err = filepath.Glob(filepath.Join(opts.OutputDir, "*.yaml"))
		if err != nil || len(files) != 6 {
			t.Fatalf("expected 6 resource files: %v, %v", files, err)
		}
	}
	kinds := map[string]int{}
	for _, name := range files {
		countGRPCSerializedKinds(t, name, kinds)
	}
	if kinds["GRPCRoute"] != 3 || kinds["HTTPRoute"] != 0 || kinds["BackendTLSPolicy"] != 1 ||
		kinds["Gateway"] != 1 || kinds["ReferenceGrant"] != 1 {
		t.Fatalf("incorrect serialized output kinds: %v", kinds)
	}
}

func countGRPCSerializedKinds(t *testing.T, name string, kinds map[string]int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(name))
	if err != nil {
		t.Fatal(err)
	}
	decoder := k8syaml.NewYAMLOrJSONDecoder(strings.NewReader(string(data)), 4096)
	for {
		var object map[string]any
		if err := decoder.Decode(&object); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		kind, _ := object["kind"].(string)
		kinds[kind]++
		if kind != k8snames.KindGRPCRoute {
			continue
		}
		spec, ok := object["spec"].(map[string]any)
		if !ok {
			t.Fatalf("serialized GRPCRoute has invalid spec: %#v", object["spec"])
		}
		if _, ok := spec["rules"]; !ok {
			t.Fatal("serialized GRPCRoute has no rules")
		}
		if _, ok := object["status"]; ok {
			t.Fatal("output must omit empty status")
		}
	}
}

func TestGRPCClusterMigration(t *testing.T) {
	ingress := testGRPCIngress()
	ingress.Spec.IngressClassName = ptr.To(testIngressClassName)
	graph, report, err := MigrateCluster(context.Background(), fake.NewClientset(), fake_ctrl.NewClientBuilder().WithObjects(&ingress).Build(), Options{
		ProviderName: ProviderNameNGINX,
		Aggregation:  aggregation.Options{IngressClassName: testIngressClassName},
	})
	if err != nil || len(graph.GRPCRoutes) != 1 || len(graph.HTTPRoutes) != 0 ||
		len(graph.BackendTLSPolicies) != 1 || len(report.AGCResources.GRPCRoutes) != 1 {
		t.Fatalf("cluster gRPC migration failed: %v, %#v, %#v", err, graph, report)
	}
}

func testGRPCIngress() networking_v1.Ingress {
	return networking_v1.Ingress{
		ObjectMeta: meta_v1.ObjectMeta{Name: "rpc", Namespace: testAppsNamespace, Annotations: map[string]string{
			nginx.AnnotationBackendProtocol: testProtocolGRPCS,
		}},
		Spec: networking_v1.IngressSpec{
			TLS: []networking_v1.IngressTLS{{Hosts: []string{testGRPCHost}, SecretName: testFrontendCertName}},
			Rules: []networking_v1.IngressRule{{
				Host: testGRPCHost,
				IngressRuleValue: networking_v1.IngressRuleValue{HTTP: &networking_v1.HTTPIngressRuleValue{
					Paths: []networking_v1.HTTPIngressPath{{
						Path: "/hello.v1.Greeter/SayHello", PathType: ptr.To(networking_v1.PathTypeExact),
						Backend: networking_v1.IngressBackend{Service: &networking_v1.IngressServiceBackend{
							Name: testGRPCServiceName, Port: networking_v1.ServiceBackendPort{Number: 50051},
						}},
					}},
				}},
			}},
		},
	}
}

func TestGRPCUnsupportedScenarios(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*networking_v1.Ingress)
	}{
		{"cleartext frontend", func(i *networking_v1.Ingress) { i.Spec.TLS = nil }},
		{"SSL redirect still requires frontend TLS", func(i *networking_v1.Ingress) {
			i.Spec.TLS = nil
			i.Annotations[nginx.AnnotationSSLRedirect] = testAnnotationTrue
		}},
		{"SSL redirect does not allow regex", func(i *networking_v1.Ingress) {
			i.Annotations[nginx.AnnotationSSLRedirect] = testAnnotationTrue
			i.Annotations[nginx.AnnotationUseRegex] = testAnnotationTrue
		}},
		{"mismatched TLS host", func(i *networking_v1.Ingress) { i.Spec.TLS[0].Hosts = []string{testOtherHost} }},
		{"missing TLS secret", func(i *networking_v1.Ingress) { i.Spec.TLS[0].SecretName = "" }},
		{"unresolved named backend port", func(i *networking_v1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Port = networking_v1.ServiceBackendPort{Name: testGRPCPortName}
		}},
		{"missing backend", func(i *networking_v1.Ingress) { i.Spec.Rules[0].HTTP.Paths[0].Backend.Service = nil }},
		{"invalid backend port", func(i *networking_v1.Ingress) { i.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Port.Number = 0 }},
		{"resource backend", func(i *networking_v1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].Backend.Resource = &core_v1.TypedLocalObjectReference{Kind: "Bucket", Name: "bucket"}
		}},
		{"default backend", func(i *networking_v1.Ingress) { i.Spec.DefaultBackend = &i.Spec.Rules[0].HTTP.Paths[0].Backend }},
		{"no rules", func(i *networking_v1.Ingress) { i.Spec.Rules = nil }},
		{"empty rule", func(i *networking_v1.Ingress) { i.Spec.Rules[0].HTTP = nil }},
		{"missing path type", func(i *networking_v1.Ingress) { i.Spec.Rules[0].HTTP.Paths[0].PathType = nil }},
		{"nested path prefix", func(i *networking_v1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].PathType = ptr.To(networking_v1.PathTypePrefix)
			i.Spec.Rules[0].HTTP.Paths[0].Path += "/extra"
		}},
		{"implementation specific", func(i *networking_v1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].PathType = ptr.To(networking_v1.PathTypeImplementationSpecific)
		}},
		{"mixed valid and invalid paths", func(i *networking_v1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths = append(i.Spec.Rules[0].HTTP.Paths, networking_v1.HTTPIngressPath{Path: "/bad"})
		}},
		{"too many rules", func(i *networking_v1.Ingress) {
			for len(i.Spec.Rules[0].HTTP.Paths) < 17 {
				i.Spec.Rules[0].HTTP.Paths = append(i.Spec.Rules[0].HTTP.Paths, i.Spec.Rules[0].HTTP.Paths[0])
			}
		}},
		{"conflicting normalized methods", func(i *networking_v1.Ingress) {
			duplicate := *i.Spec.Rules[0].HTTP.Paths[0].DeepCopy()
			duplicate.PathType = ptr.To(networking_v1.PathTypePrefix)
			duplicate.Backend.Service.Name = testOtherBackend
			i.Spec.Rules[0].HTTP.Paths = append(i.Spec.Rules[0].HTTP.Paths, duplicate)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingress := testGRPCIngress()
			tc.mutate(&ingress)
			assertGRPCRejected(t, ingress)
		})
	}
	for _, annotation := range []string{
		nginx.AnnotationRewriteTarget, nginx.AnnotationUseRegex, nginx.AnnotationAppRoot,
		nginx.AnnotationAffinity,
		nginx.AnnotationCanary, nginx.AnnotationProxyReadTimeout, nginx.AnnotationAuthTLSVerifyClient,
		nginx.AnnotationProxySSLVerify, nginx.AnnotationConfigurationSnippet,
		"nginx.ingress.kubernetes.io/enable-cors", "nginx.ingress.kubernetes.io/mirror-target",
	} {
		t.Run(annotation, func(t *testing.T) {
			ingress := testGRPCIngress()
			ingress.Annotations[annotation] = testAnnotationTrue
			assertGRPCRejected(t, ingress)
		})
	}
	for _, value := range []string{testAnnotationGoTrue, "1", " false ", "yes"} {
		for _, annotation := range []string{nginx.AnnotationUseRegex, nginx.AnnotationSSLRedirect, nginx.AnnotationForceSSLRedirect} {
			if annotation != nginx.AnnotationUseRegex && (value == testAnnotationGoTrue || value == "1") {
				continue
			}
			t.Run(annotation+"="+value, func(t *testing.T) {
				ingress := testGRPCIngress()
				ingress.Annotations[annotation] = value
				assertGRPCRejected(t, ingress)
			})
		}
	}
}

func TestGRPCSSLRedirects(t *testing.T) {
	for _, protocol := range []string{testProtocolGRPC, testProtocolGRPCS} {
		for _, annotation := range []string{nginx.AnnotationSSLRedirect, nginx.AnnotationForceSSLRedirect} {
			for _, value := range []string{testAnnotationTrue, testAnnotationGoTrue, "1"} {
				t.Run(protocol+"/"+annotation+"="+value, func(t *testing.T) {
					ingress := testGRPCIngress()
					ingress.Annotations[nginx.AnnotationBackendProtocol] = protocol
					ingress.Annotations[annotation] = value
					input := resources.NewAGICResources([]networking_v1.Ingress{ingress}, nil)
					graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{
						ProviderName: ProviderNameNGINX, Conversion: conversion.Options{GatewayNamespace: testGatewayNamespace},
					})
					if err != nil {
						t.Fatal(err)
					}
					ctx := input.IngressContexts[types.NamespacedName{Namespace: ingress.Namespace, Name: ingress.Name}]
					if ctx.Status != resources.MigrationStatusCompleted || ctx.Annotations[annotation].Status() != resources.MigrationStatusCompleted ||
						len(graph.GRPCRoutes) != 1 || len(graph.HTTPRoutes) != 1 {
						t.Fatalf("gRPC HTTPS redirect migration failed: %#v, %#v", ctx, report)
					}
					listeners := make(map[gatewayapi_v1.SectionName]gatewayapi_v1.Listener)
					for _, listener := range graph.Gateway.Spec.Listeners {
						listeners[listener.Name] = listener
					}
					for _, route := range graph.HTTPRoutes {
						if len(route.Spec.ParentRefs) != 1 || len(route.Spec.Rules) != 1 || len(route.Spec.Rules[0].Filters) != 1 {
							t.Fatalf("invalid redirect route: %#v", route.Spec)
						}
						listener := listeners[ptr.Deref(route.Spec.ParentRefs[0].SectionName, "")]
						redirect := route.Spec.Rules[0].Filters[0].RequestRedirect
						if listener.Protocol != gatewayapi_v1.HTTPProtocolType || listener.Port != 80 ||
							redirect == nil || ptr.Deref(redirect.Scheme, "") != "https" || len(route.Spec.Rules[0].BackendRefs) != 0 {
							t.Fatalf("redirect must only attach to port 80 and redirect to HTTPS: %#v", route.Spec)
						}
					}
					for _, route := range graph.GRPCRoutes {
						listener := listeners[ptr.Deref(route.Spec.ParentRefs[0].SectionName, "")]
						if listener.Protocol != gatewayapi_v1.HTTPSProtocolType || listener.Port != 443 {
							t.Fatalf("gRPC route must remain on HTTPS: %#v", route.Spec)
						}
					}
					reportIngress := report.AGICResources.Ingresses[0]
					if len(reportIngress.MigratedIngressResources.HTTPRoutes) != 1 || len(reportIngress.MigratedIngressResources.GRPCRoutes) != 1 {
						t.Fatalf("report must include both redirect and gRPC route: %#v", reportIngress)
					}
				})
			}
		}
	}
}

func assertGRPCRejected(t *testing.T, ingress networking_v1.Ingress) {
	t.Helper()
	input := resources.NewAGICResources([]networking_v1.Ingress{ingress}, nil)
	graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{
		ProviderName: ProviderNameNGINX, Conversion: conversion.Options{GatewayNamespace: testGatewayNamespace},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.GRPCRoutes)+len(graph.HTTPRoutes)+len(graph.BackendTLSPolicies)+len(graph.ReferenceGrants)+len(graph.Gateway.Spec.Listeners) != 0 {
		t.Fatalf("rejected ingress generated resources: %#v", graph)
	}
	ctx := input.IngressContexts[types.NamespacedName{Name: ingress.Name, Namespace: ingress.Namespace}]
	if ctx.Status != resources.MigrationStatusError || ctx.Annotations[nginx.AnnotationBackendProtocol].Status() != resources.MigrationStatusError {
		t.Fatalf("rejected gRPC ingress must not be completed: %#v", ctx)
	}
	if len(ctx.Annotations[nginx.AnnotationBackendProtocol].DestinationResources) != 0 ||
		len(report.AGCResources.GRPCRoutes)+len(report.AGCResources.HTTPRoutes) != 0 ||
		len(report.AGICResources.Ingresses) != 1 || len(report.AGICResources.Ingresses[0].Annotations.Failed) == 0 {
		t.Fatalf("rejected ingress has false destinations or missing errors: %#v", report)
	}
}

func TestGRPCNamedBackendPort(t *testing.T) {
	ingress := testGRPCIngress()
	ingress.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Port = networking_v1.ServiceBackendPort{Name: testGRPCPortName}
	numeric := testGRPCIngress()
	numeric.Name = "rpc-numeric"
	input := resources.NewAGICResources([]networking_v1.Ingress{ingress, numeric}, nil)
	input.Services = map[types.NamespacedName]*resources.ServiceContext{
		{Namespace: testAppsNamespace, Name: testGRPCServiceName}: {Service: core_v1.Service{
			ObjectMeta: meta_v1.ObjectMeta{Name: testGRPCServiceName, Namespace: testAppsNamespace},
			Spec:       core_v1.ServiceSpec{Ports: []core_v1.ServicePort{{Name: testGRPCPortName, Port: 50051, TargetPort: intstr.FromInt32(9000)}}},
		}},
	}
	graph, _, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{
		ProviderName: ProviderNameNGINX, Conversion: conversion.Options{GatewayNamespace: testGatewayNamespace},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The named port resolves to the same backend as the numeric Ingress, so the shared host does not conflict.
	if len(graph.GRPCRoutes) != 2 {
		t.Fatalf("expected two GRPCRoutes, got %d", len(graph.GRPCRoutes))
	}
	for _, route := range graph.GRPCRoutes {
		if port := ptr.Deref(route.Spec.Rules[0].BackendRefs[0].Port, 0); port != 50051 {
			t.Fatalf("route %s backend port = %d, want Service port 50051", route.Name, port)
		}
	}
	for _, policy := range graph.BackendTLSPolicies {
		if len(policy.Spec.Default.Ports) != 1 || policy.Spec.Default.Ports[0].Port != 50051 {
			t.Fatalf("BackendTLSPolicy ports = %#v, want [50051]", policy.Spec.Default.Ports)
		}
	}
	if len(graph.BackendTLSPolicies) != 1 {
		t.Fatalf("expected one BackendTLSPolicy, got %d", len(graph.BackendTLSPolicies))
	}
}

func TestGRPCDestinationsAndTLSVariants(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*networking_v1.Ingress)
	}{
		{"exact TLS host", func(*networking_v1.Ingress) {}},
		{"wildcard TLS host", func(i *networking_v1.Ingress) { i.Spec.TLS[0].Hosts = []string{testWildcardHost} }},
		{"default TLS certificate", func(i *networking_v1.Ingress) { i.Spec.TLS[0].Hosts = nil }},
		{"hostless TLS listener", func(i *networking_v1.Ingress) { i.Spec.Rules[0].Host = ""; i.Spec.TLS[0].Hosts = nil }},
		{"HTTP-only options explicitly disabled", func(i *networking_v1.Ingress) {
			i.Annotations[nginx.AnnotationUseRegex] = testFalse
			i.Annotations[nginx.AnnotationSSLRedirect] = testFalse
		}},
		{"HTTP-only options disabled with False", func(i *networking_v1.Ingress) {
			i.Annotations[nginx.AnnotationUseRegex] = testAnnotationFalse
			i.Annotations[nginx.AnnotationForceSSLRedirect] = testAnnotationFalse
		}},
		{"HTTP-only options disabled with 0", func(i *networking_v1.Ingress) {
			i.Annotations[nginx.AnnotationUseRegex] = "0"
			i.Annotations[nginx.AnnotationSSLRedirect] = "0"
		}},
		{"non-NGINX metadata annotations", func(i *networking_v1.Ingress) {
			i.Annotations["cert-manager.io/cluster-issuer"] = "letsencrypt"
			i.Annotations["meta.helm.sh/release-name"] = testGRPCServiceName
			i.Annotations["external-dns.alpha.kubernetes.io/hostname"] = "grpc.example.com"
			i.Annotations["argocd.argoproj.io/sync-wave"] = "1"
		}},
		{"frontend TLS policy", func(i *networking_v1.Ingress) {
			i.Annotations[nginx.AnnotationSSLCiphers] = "ECDHE-RSA-AES128-GCM-SHA256"
		}},
		{"method Prefix matches a whole path segment", func(i *networking_v1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].PathType = ptr.To(networking_v1.PathTypePrefix)
		}},
		{"sixteen rules", func(i *networking_v1.Ingress) {
			for len(i.Spec.Rules[0].HTTP.Paths) < 16 {
				i.Spec.Rules[0].HTTP.Paths = append(i.Spec.Rules[0].HTTP.Paths, i.Spec.Rules[0].HTTP.Paths[0])
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ingress := testGRPCIngress()
			tc.mutate(&ingress)
			input := resources.NewAGICResources([]networking_v1.Ingress{ingress}, nil)
			graph, _, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
			if err != nil || len(graph.GRPCRoutes) != 1 || len(graph.HTTPRoutes) != 0 {
				t.Fatalf("gRPC migration failed: %v, %#v", err, graph)
			}

			ctx := input.IngressContexts[types.NamespacedName{Name: ingress.Name, Namespace: ingress.Namespace}]
			protocol := ctx.Annotations[nginx.AnnotationBackendProtocol]
			kinds := map[string]int{}
			for destination := range protocol.DestinationResources {
				kinds[destination.Kind]++
			}
			if protocol.Status() != resources.MigrationStatusCompleted || kinds["GRPCRoute"] != 1 || kinds["BackendTLSPolicy"] != 1 || len(kinds) != 2 {
				t.Fatalf("incorrect protocol status/destinations: %v %v", protocol.Status(), kinds)
			}
			for _, issue := range protocol.Issues {
				if issue.Code == resources.IssueGRPCUnsupportedConfiguration || issue.Code == resources.IssueGRPCAnnotationNotSupported {
					t.Fatalf("supported gRPC route must not emit gRPC rejection issue %d", issue.Code)
				}
			}
			if tc.name == "hostless TLS listener" && graph.Gateway.Spec.Listeners[0].Hostname != nil {
				t.Fatal("hostless listener must omit hostname, not serialize an invalid empty hostname")
			}
			for key, annotation := range ctx.Annotations {
				if strings.HasPrefix(key, "nginx.ingress.kubernetes.io/") {
					continue
				}
				if len(annotation.Issues) != 1 || annotation.Issues[0].Code != resources.IssueUnsupportedAnnotationGeneric {
					t.Fatalf("non-NGINX annotation %s must be reported like the HTTP path: %#v", key, annotation.Issues)
				}
			}
			if tc.name == "frontend TLS policy" && len(graph.FrontendTLSPolicies) != 1 {
				t.Fatal("frontend TLS policy was not preserved")
			}
		})
	}
}
