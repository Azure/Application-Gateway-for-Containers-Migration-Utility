package migration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	networking "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/aggregation"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/agic"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

func TestAGICFilesFrontendUnknownReported(t *testing.T) {
	for _, tt := range []struct {
		name        string
		annotation  string
		mode        conversion.FrontendMode
		wantPrivate bool
		wantWarning bool
	}{
		{name: "missing controller configuration", wantWarning: true},
		{name: "false annotation cannot override unknown global setting", annotation: testFalse, wantWarning: true},
		{name: "true annotation establishes private exposure", annotation: testTrue, wantPrivate: true},
		{name: "explicit public avoids inference", mode: conversion.FrontendPublic},
		{name: "explicit private avoids inference", mode: conversion.FrontendPrivate, wantPrivate: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ingress := testutil.MakeIngress(testFrontendNamespace, testFrontendIngressName, testutil.IngressOptions{
				Host: testFrontendHost, Service: testFrontendBackend, ServicePortNumber: 80,
			})
			if tt.annotation != "" {
				ingress.Annotations[agic.AnnotationUsePrivateIP] = tt.annotation
			}
			data, err := yaml.Marshal(ingress)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "ingress.yaml")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			graph, report, err := MigrateFiles(t.Context(), Options{
				ProviderName: ProviderNameAGIC,
				Aggregation:  aggregation.Options{IngressClassName: *ingress.Spec.IngressClassName},
				Conversion:   conversion.Options{Frontend: tt.mode, ManagedSubnetID: testSubnet},
			}, path)
			if err != nil {
				t.Fatal(err)
			}
			if report.PrivateFrontend != tt.wantPrivate ||
				(graph.Gateway.Spec.GatewayClassName == k8snames.ALBInternalGatewayClassName) != tt.wantPrivate {
				t.Fatalf("unexpected exposure: %s", graph.Gateway.Spec.GatewayClassName)
			}
			issues := report.AGICResources.Ingresses[0].Issues
			if tt.wantWarning {
				if len(issues) != 1 || !strings.Contains(issues[0].Message, "USE_PRIVATE_IP") ||
					!strings.Contains(issues[0].Recommendation, "--frontend") {
					t.Fatalf("file-mode assumption must be actionable in the report: %+v", issues)
				}
			} else if len(issues) != 0 {
				t.Fatalf("no automatic fallback was used, got %+v", issues)
			}
			assertFrontendIssuesSerialize(t, report)
		})
	}
}

func TestAGICGlobalPrivateOverrideReported(t *testing.T) {
	ingress := testutil.MakeIngress(testFrontendNamespace, testFrontendIngressName, testutil.IngressOptions{
		Host: testFrontendHost, Service: testFrontendBackend, ServicePortNumber: 80,
	})
	input := resources.NewAGICResources([]networking.Ingress{ingress}, nil)
	input.UsePrivateIP = true
	graph, report, err := migrate(input, reporting.AGICResourcesSourceCluster, Options{
		ProviderName: ProviderNameAGIC,
		Conversion:   conversion.Options{Frontend: conversion.FrontendPublic, ManagedSubnetID: testSubnet},
	})
	if err != nil {
		t.Fatal(err)
	}
	if graph.Gateway.Spec.GatewayClassName != k8snames.ALBExternalGatewayClassName {
		t.Fatal("explicit public override was not applied")
	}
	issues := report.AGICResources.Ingresses[0].Issues
	if len(issues) != 1 || !strings.Contains(issues[0].Message, "--frontend public overrides AGIC USE_PRIVATE_IP=true") {
		t.Fatalf("global override was not reported without an Ingress annotation: %+v", issues)
	}
	ctx := input.IngressContexts[types.NamespacedName{Namespace: ingress.Namespace, Name: ingress.Name}]
	if len(ctx.Annotations) != 0 || len(ctx.Issues) != 1 {
		t.Fatal("global override must not fabricate an Ingress annotation")
	}
	assertFrontendIssuesSerialize(t, report)
}
