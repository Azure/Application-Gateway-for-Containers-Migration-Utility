package conversion_test

import (
	"strings"
	"testing"

	networking "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/agic"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/nginx"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testTrue          = "true"
	testFalse         = "false"
	testSubnet        = "subnet"
	testAGCID         = "agc-id"
	testInvalid       = "invalid"
	testNGINXProvider = "nginx"
	testPrivateFE     = "private-fe"
)

type privateFrontendCase struct {
	name        string
	provider    string
	annotations []string
	global      bool
	mixed       bool
	options     conversion.Options
	wantClass   string
	wantError   string
}

func TestPrivateFrontendSelection(t *testing.T) {
	tests := []privateFrontendCase{
		{name: "public default", wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "AGIC private managed", annotations: []string{agic.AnnotationUsePrivateIP, testTrue}, options: conversion.Options{ManagedSubnetID: testSubnet}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "AGIC public annotation", annotations: []string{agic.AnnotationUsePrivateIP, testFalse}, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "AGIC controller global private", global: true, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "AGIC global private overrides false annotation", global: true, annotations: []string{agic.AnnotationUsePrivateIP, testFalse}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "AGIC private BYO", annotations: []string{agic.AnnotationUsePrivateIP, testTrue}, options: conversion.Options{BYOResourceID: testAGCID, BYOFrontendName: testPrivateFE}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "AGIC invalid private annotation", annotations: []string{agic.AnnotationUsePrivateIP, testInvalid}, wantError: "cannot determine frontend"},
		{name: "mixed automatic exposure rejected", annotations: []string{agic.AnnotationUsePrivateIP, testTrue}, mixed: true, wantError: "mixed public and private"},
		{name: "explicit private overrides public input", mixed: true, options: conversion.Options{Frontend: conversion.FrontendPrivate}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "NGINX explicit private managed", provider: testNGINXProvider, options: conversion.Options{Frontend: conversion.FrontendPrivate, ManagedSubnetID: testSubnet}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "NGINX explicit private BYO", provider: testNGINXProvider, options: conversion.Options{Frontend: conversion.FrontendPrivate, BYOResourceID: testAGCID, BYOFrontendName: testPrivateFE}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "explicit public overrides AGIC private annotation", annotations: []string{agic.AnnotationUsePrivateIP, testTrue}, options: conversion.Options{Frontend: conversion.FrontendPublic}, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "explicit public overrides AGIC global private", global: true, mixed: true, options: conversion.Options{Frontend: conversion.FrontendPublic, BYOResourceID: testAGCID, BYOFrontendName: "public-fe"}, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "explicit private overrides AGIC public annotation", annotations: []string{agic.AnnotationUsePrivateIP, testFalse}, options: conversion.Options{Frontend: conversion.FrontendPrivate}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "explicit public ignores invalid AGIC annotation", annotations: []string{agic.AnnotationUsePrivateIP, testInvalid}, options: conversion.Options{Frontend: conversion.FrontendPublic}, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "explicit private ignores invalid AGIC annotation", annotations: []string{agic.AnnotationUsePrivateIP, testInvalid}, options: conversion.Options{Frontend: conversion.FrontendPrivate}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "explicit auto rejects invalid AGIC annotation", annotations: []string{agic.AnnotationUsePrivateIP, testInvalid}, options: conversion.Options{Frontend: conversion.FrontendAuto}, wantError: "cannot determine frontend"},
		{name: "explicit auto infers AGIC private", annotations: []string{agic.AnnotationUsePrivateIP, testTrue}, options: conversion.Options{Frontend: conversion.FrontendAuto}, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "NGINX explicit public", provider: testNGINXProvider, options: conversion.Options{Frontend: conversion.FrontendPublic}, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "invalid frontend mode", options: conversion.Options{Frontend: "internal"}, wantError: "invalid --frontend value"},
		{name: "mixed error suggests override", annotations: []string{agic.AnnotationUsePrivateIP, testTrue}, mixed: true, wantError: "--frontend public|private"},
		{name: "private BYO requires frontend name", annotations: []string{agic.AnnotationUsePrivateIP, testTrue}, options: conversion.Options{BYOResourceID: testAGCID}, wantError: "requires --byo-frontend-name"},
		{name: "BYO frontend name requires BYO", options: conversion.Options{ManagedSubnetID: testSubnet, BYOFrontendName: testPrivateFE}, wantError: "requires --byo-resource-id"},
		{name: "invalid frontend name", options: conversion.Options{BYOResourceID: testAGCID, BYOFrontendName: " "}, wantError: "whitespace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runPrivateFrontendCase(t, tt)
		})
	}
}

func runPrivateFrontendCase(t *testing.T, tt privateFrontendCase) {
	t.Helper()
	ingress := testutil.MakeIngress("apps", "ingress", testutil.IngressOptions{
		Host: "example.com", Service: "backend", ServicePortNumber: 80,
	}, tt.annotations...)
	ingresses := []networking.Ingress{ingress}
	if tt.mixed {
		ingresses = append(ingresses, testutil.MakeIngress("apps", "public-ingress", testutil.IngressOptions{}))
	}
	input := resources.NewAGICResources(ingresses, nil)
	input.UsePrivateIP = tt.global
	opts := tt.options
	opts.GatewayNamespace = "infra"
	if tt.provider == testNGINXProvider {
		opts.Provider = nginx.NewProvider(input)
	} else {
		opts.Provider = agic.NewProvider(input)
	}
	graph, err := conversion.Convert(input, opts)
	if tt.wantError != "" {
		if err == nil || !strings.Contains(err.Error(), tt.wantError) {
			t.Fatalf("expected error containing %q, got %v", tt.wantError, err)
		}
		if graph.Gateway != nil || len(graph.HTTPRoutes) != 0 {
			t.Fatal("invalid/mixed exposure must not produce a fallback Gateway or routes")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	assertPrivateFrontendGraph(t, tt, opts, graph)
	ctx := input.IngressContexts[types.NamespacedName{Namespace: "apps", Name: "ingress"}]
	assertPrivateFrontendAnnotation(t, tt, opts, graph, ctx)
	assertPrivateFrontendReport(t, tt, opts, input, graph, ctx)
}

func assertPrivateFrontendGraph(t *testing.T, tt privateFrontendCase, opts conversion.Options, graph resources.AGCResourceGraph) {
	t.Helper()
	if string(graph.Gateway.Spec.GatewayClassName) != tt.wantClass {
		t.Fatalf("expected GatewayClass %s, got %s", tt.wantClass, graph.Gateway.Spec.GatewayClassName)
	}
	if opts.BYOFrontendName != "" {
		addresses := graph.Gateway.Spec.Addresses
		if len(addresses) != 1 || addresses[0].Type == nil || *addresses[0].Type != k8snames.ALBFrontendAddressType || addresses[0].Value != opts.BYOFrontendName {
			t.Fatalf("unexpected BYO frontend address: %+v", addresses)
		}
	} else if len(graph.Gateway.Spec.Addresses) != 0 {
		t.Fatal("managed/default frontend must not have a fabricated BYO address")
	}
	if opts.ManagedSubnetID != "" && (graph.ApplicationLoadBalancer == nil || graph.ApplicationLoadBalancer.Spec.Associations[0] != opts.ManagedSubnetID) {
		t.Fatal("managed ALB subnet association missing")
	}
	for _, route := range graph.HTTPRoutes {
		if len(route.Spec.ParentRefs) == 0 || route.Spec.ParentRefs[0].Namespace == nil || *route.Spec.ParentRefs[0].Namespace != "infra" {
			t.Fatal("cross-namespace Gateway parent reference missing")
		}
	}
}

func assertPrivateFrontendAnnotation(t *testing.T, tt privateFrontendCase, opts conversion.Options, graph resources.AGCResourceGraph, ctx *resources.IngressContext) {
	t.Helper()
	annotation, ok := ctx.Annotations[agic.AnnotationUsePrivateIP]
	if !ok || tt.provider == testNGINXProvider {
		return
	}
	if opts.Frontend.Overridden() {
		if annotation.Status() != resources.MigrationStatusWarning || len(annotation.Issues) != 1 ||
			annotation.Issues[0].Code != resources.IssueFrontendOverridden || !strings.Contains(annotation.Issues[0].Error.Error(), "--frontend "+string(opts.Frontend)) {
			t.Fatalf("overridden annotation must be reported as ignored: %+v", annotation)
		}
	} else if annotation.Status() != resources.MigrationStatusCompleted || !annotation.DestinationResources.Has(resources.NewK8sResourceID(graph.Gateway)) {
		t.Fatalf("private annotation not associated with Gateway: %+v", annotation)
	}
}

func assertPrivateFrontendReport(t *testing.T, tt privateFrontendCase, opts conversion.Options, input resources.AGICResources, graph resources.AGCResourceGraph, ctx *resources.IngressContext) {
	t.Helper()
	report, err := reporting.NewReport(input, graph, reporting.AGICResourcesSourceFiles, opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.PrivateFrontend != (tt.wantClass == k8snames.ALBInternalGatewayClassName) || report.BYOFrontendName != opts.BYOFrontendName {
		t.Fatalf("report does not describe selected frontend: %+v", report.Metadata)
	}
	if _, ok := ctx.Annotations[agic.AnnotationUsePrivateIP]; !ok || !opts.Frontend.Overridden() {
		return
	}
	found := false
	for _, ingress := range report.AGICResources.Ingresses {
		for _, warning := range ingress.Annotations.Warnings {
			found = found || (strings.HasPrefix(warning.KeyValue, agic.AnnotationUsePrivateIP+"=") && len(warning.Issues) == 1 &&
				strings.Contains(warning.Issues[0].Message, "--frontend "+string(opts.Frontend)))
		}
	}
	if !found {
		t.Fatalf("report must list the overridden annotation as a warning: %+v", report.AGICResources.Ingresses)
	}
}

func TestParseFrontendMode(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  conversion.FrontendMode
		err   bool
	}{
		{value: "", want: conversion.FrontendAuto},
		{value: "auto", want: conversion.FrontendAuto},
		{value: "public", want: conversion.FrontendPublic},
		{value: "private", want: conversion.FrontendPrivate},
		{value: "Private", err: true},
		{value: "internal", err: true},
	} {
		t.Run(tt.value, func(t *testing.T) {
			got, err := conversion.ParseFrontendMode(tt.value)
			if tt.err {
				if err == nil || !strings.Contains(err.Error(), "auto, public, private") {
					t.Fatalf("expected validation error, got %q, %v", got, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("expected %q, got %q, %v", tt.want, got, err)
			}
			if got.Overridden() != (tt.want != conversion.FrontendAuto) {
				t.Fatalf("unexpected override for %q", got)
			}
		})
	}
}
