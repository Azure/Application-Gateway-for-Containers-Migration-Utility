package migration

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appgwrewrite "github.com/Azure/application-gateway-kubernetes-ingress/pkg/apis/azureapplicationgatewayrewrite/v1beta1"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	fakectrl "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/aggregation"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const (
	namedPortNamespace   = "apps"
	namedPortIngress     = "named-ports"
	namedPortService     = "backend"
	namedPortNumericPath = "/numeric"
	namedPortWebPath     = "/web"
	namedPortAdminPath   = "/admin"
)

func namedPortInput(t *testing.T) resources.AGICResources {
	t.Helper()
	input, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "named-ports.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return input
}

func assertNamedPortRoutes(t *testing.T, graph resources.AGCResourceGraph, want map[string]int32) {
	t.Helper()
	if len(graph.HTTPRoutes) != 1 {
		t.Fatalf("expected one HTTPRoute, got %d", len(graph.HTTPRoutes))
	}
	got := make(map[string]int32)
	for _, route := range graph.HTTPRoutes {
		for _, rule := range route.Spec.Rules {
			if len(rule.BackendRefs) != 1 || rule.BackendRefs[0].Port == nil || rule.BackendRefs[0].Name != namedPortService ||
				len(rule.Matches) != 1 || rule.Matches[0].Path == nil || rule.Matches[0].Path.Value == nil {
				t.Fatalf("unexpected rule: %+v", rule)
			}
			got[*rule.Matches[0].Path.Value] = int32(*rule.BackendRefs[0].Port)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("paths=%v, want=%v", got, want)
	}
	for path, port := range want {
		if got[path] != port {
			t.Errorf("path %q port=%d, want=%d", path, got[path], port)
		}
	}
}

func TestMigrateNamedPortFiles(t *testing.T) {
	for _, provider := range []string{ProviderNameAGIC, ProviderNameNGINX} {
		t.Run(provider, func(t *testing.T) {
			graph, report, err := MigrateFiles(t.Context(), Options{
				ProviderName: provider, Aggregation: aggregation.Options{IngressClassName: ProviderNameNGINX},
				Conversion: conversion.Options{Frontend: conversion.FrontendPublic},
			}, filepath.Join("testdata", "named-ports.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			assertNamedPortRoutes(t, graph, map[string]int32{namedPortWebPath: 8080, namedPortAdminPath: 8443, namedPortNumericPath: 80})
			if len(report.AGICResources.Ingresses) != 1 || report.AGICResources.Ingresses[0].Result != resources.MigrationStatusCompleted ||
				len(report.AGICResources.Ingresses[0].Issues) != 0 {
				t.Fatalf("named ports did not complete: %+v", report.AGICResources.Ingresses)
			}
		})
	}
}

func TestNamedPortFileNamespaceDefaults(t *testing.T) {
	for _, namespaces := range [][2]string{{"", ""}, {"", corev1.NamespaceDefault}, {corev1.NamespaceDefault, ""}} {
		input := namedPortInput(t)
		ingress := input.IngressContexts[types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortIngress}].Ingress
		service := input.Services[types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortService}].Service
		ingress.Namespace, service.Namespace = namespaces[0], namespaces[1]
		ingressData, err := json.Marshal(ingress)
		if err != nil {
			t.Fatal(err)
		}
		serviceData, err := json.Marshal(service)
		if err != nil {
			t.Fatal(err)
		}
		data := append(ingressData, []byte("\n---\n")...)
		data = append(data, serviceData...)
		path := filepath.Join(t.TempDir(), "input.yaml")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		graph, _, err := MigrateFiles(t.Context(), Options{
			ProviderName: ProviderNameNGINX, Aggregation: aggregation.Options{IngressClassName: ProviderNameNGINX},
		}, path)
		if err != nil {
			t.Fatal(err)
		}
		assertNamedPortRoutes(t, graph, map[string]int32{namedPortWebPath: 8080, namedPortAdminPath: 8443, namedPortNumericPath: 80})
	}
}

func TestMigrateNamedPortCluster(t *testing.T) {
	for _, provider := range []string{ProviderNameAGIC, ProviderNameNGINX} {
		t.Run(provider, func(t *testing.T) {
			input := namedPortInput(t)
			ingress := input.IngressContexts[types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortIngress}].Ingress
			service := input.Services[types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortService}].Service
			client := fake.NewClientset(&service, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "agic", Labels: map[string]string{"app": "ingress-azure"}},
				Data:       map[string]string{"APPGW_SKU": aggregation.SKUStandardv2},
			})
			scheme := runtime.NewScheme()
			if err := fake.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			if err := appgwrewrite.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			graph, report, err := MigrateCluster(t.Context(), client,
				fakectrl.NewClientBuilder().WithScheme(scheme).WithObjects(&ingress).Build(),
				Options{ProviderName: provider, Aggregation: aggregation.Options{
					IngressClassName: ProviderNameNGINX, ClusterLabel: "app=ingress-azure",
				}})
			if err != nil {
				t.Fatal(err)
			}
			assertNamedPortRoutes(t, graph, map[string]int32{namedPortWebPath: 8080, namedPortAdminPath: 8443, namedPortNumericPath: 80})
			if report.AGICResources.Ingresses[0].Result != resources.MigrationStatusCompleted {
				t.Fatal("cluster migration did not resolve named ports")
			}
		})
	}
}

func TestMigrateNamedPortFailures(t *testing.T) {
	tests := []struct {
		name   string
		change func(resources.AGICResources)
		reason string
	}{
		{name: "missing Service", change: func(input resources.AGICResources) {
			delete(input.Services, types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortService})
		}, reason: "no input Service"},
		{name: "unknown names", change: func(input resources.AGICResources) {
			input.Services[types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortService}].Spec.Ports = nil
		}, reason: "no port named"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := namedPortInput(t)
			tt.change(input)
			graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{
				ProviderName: ProviderNameNGINX,
				Conversion:   conversion.Options{Frontend: conversion.FrontendPublic},
			})
			if err != nil {
				t.Fatal(err)
			}
			assertNamedPortRoutes(t, graph, map[string]int32{namedPortNumericPath: 80})
			assertNamedPortIssues(t, report, tt.reason)
		})
	}
}

func assertNamedPortIssues(t *testing.T, report reporting.MigrationReport, reason string) {
	t.Helper()
	ingress := report.AGICResources.Ingresses[0]
	if ingress.Result != resources.MigrationStatusError || len(ingress.Issues) != 2 {
		t.Fatalf("expected errors for both named-port paths: %+v", ingress)
	}
	for _, issue := range ingress.Issues {
		if !strings.Contains(issue.Message, reason) || !strings.Contains(issue.Message, namedPortService) ||
			issue.Description == "" || issue.Recommendation == "" {
			t.Fatalf("missing actionable failure details: %+v", issue)
		}
	}
	data, err := yaml.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := reporting.NewReportFromYAML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.AGICResources.Ingresses[0].Issues) != 2 {
		t.Fatal("Ingress issues were lost during report serialization")
	}
}

func TestMigrateNamedPortClusterForbidden(t *testing.T) {
	input := namedPortInput(t)
	ingress := input.IngressContexts[types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortIngress}].Ingress
	client := fake.NewClientset()
	client.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "", errors.New("access denied"))
	})
	graph, report, err := MigrateCluster(t.Context(), client, fakectrl.NewClientBuilder().WithObjects(&ingress).Build(),
		Options{ProviderName: ProviderNameNGINX, Conversion: conversion.Options{Frontend: conversion.FrontendPublic}})
	if err != nil {
		t.Fatal(err)
	}
	assertNamedPortRoutes(t, graph, map[string]int32{namedPortNumericPath: 80})
	assertNamedPortIssues(t, report, "access denied")
}

func TestNamedPortsReachBackendTLSHandlers(t *testing.T) {
	for provider, annotation := range map[string]string{
		ProviderNameAGIC:  "appgw.ingress.kubernetes.io/backend-protocol",
		ProviderNameNGINX: "nginx.ingress.kubernetes.io/backend-protocol",
	} {
		t.Run(provider, func(t *testing.T) {
			input := namedPortInput(t)
			ingress := input.IngressContexts[types.NamespacedName{Namespace: namedPortNamespace, Name: namedPortIngress}]
			ingress.Ingress.Spec.Rules[0].HTTP.Paths = ingress.Ingress.Spec.Rules[0].HTTP.Paths[:1]
			protocol := "https"
			if provider == ProviderNameNGINX {
				protocol = "HTTPS"
			}
			ingress.Annotations[annotation] = resources.NewIngressAnnotationContext(annotation, protocol)
			graph, _, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: provider})
			if err != nil {
				t.Fatal(err)
			}
			assertNamedPortRoutes(t, graph, map[string]int32{namedPortWebPath: 8080})
			if len(graph.BackendTLSPolicies) != 1 {
				t.Fatal("named-port backend did not receive a TLS policy")
			}
			for _, policy := range graph.BackendTLSPolicies {
				if len(policy.Spec.Default.Ports) != 1 || policy.Spec.Default.Ports[0].Port != 8080 {
					t.Fatalf("TLS policy did not target the numeric Service port: %+v", policy.Spec.Default.Ports)
				}
			}
		})
	}
}
