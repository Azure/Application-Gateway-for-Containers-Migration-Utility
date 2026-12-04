package nginx

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	networking "k8s.io/api/networking/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testBackendService = "backend"
	testHost           = "example.com"
)

func TestNGINXInferredFrontendSelection(t *testing.T) {
	for _, tt := range []struct {
		name          string
		private       bool
		unknown       bool
		unknownReason string
		legacy        bool
		mixed         bool
		override      conversion.FrontendMode
		inferError    bool
		wantPrivate   bool
		err           string
	}{
		{name: "private", private: true, wantPrivate: true},
		{name: "public"},
		{name: "legacy class", private: true, legacy: true, wantPrivate: true},
		{name: "no inference preserves public default", unknown: true},
		{name: "mixed rejected", private: true, mixed: true, err: "mixed public and private"},
		{name: "unknown and private rejected", private: true, mixed: true, unknown: true, err: "mixed public and private"},
		{name: "invalid inference rejected", inferError: true, err: "cannot determine frontend"},
		{name: "explicit private override", mixed: true, private: true, override: conversion.FrontendPrivate, wantPrivate: true},
		{name: "explicit public override", private: true, override: conversion.FrontendPublic},
		{name: "explicit public override bypasses invalid inference", private: true, inferError: true, override: conversion.FrontendPublic},
		{name: "unknown exposure keeps public default", private: true, unknownReason: "both public and internal exposures exist"},
		{name: "explicit private override bypasses inference error", inferError: true, override: conversion.FrontendPrivate, wantPrivate: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			class := "nginx-private"
			ingress := testutil.MakeIngress("apps", "example", testutil.IngressOptions{
				Host: testHost, Path: "/", Service: testBackendService, ServicePortNumber: 80,
			})
			if tt.legacy {
				ingress.Spec.IngressClassName = nil
				ingress.Annotations[resources.IngressClassAnnotation] = class
			} else {
				ingress.Spec.IngressClassName = &class
			}
			ingresses := []networking.Ingress{ingress}
			if tt.mixed {
				public := ingress.DeepCopy()
				public.Name = "public"
				publicClass := "nginx-public"
				public.Spec.IngressClassName = &publicClass
				ingresses = append(ingresses, *public)
			}
			input := resources.NewAGICResources(ingresses, nil)
			input.NGINXFrontends = map[string]resources.NGINXFrontend{
				class: {Private: tt.private, Source: "Service/system/nginx"},
			}
			if tt.unknownReason != "" {
				input.NGINXFrontends[class] = resources.NGINXFrontend{Private: tt.private, Unknown: tt.unknownReason}
			}
			if tt.inferError {
				input.NGINXFrontends[class] = resources.NGINXFrontend{Err: fmt.Errorf("conflicting exposure")}
			}
			if tt.unknown {
				if !tt.mixed {
					delete(input.NGINXFrontends, class)
				}
			} else {
				input.NGINXFrontends["nginx-public"] = resources.NGINXFrontend{Source: "Service/system/public"}
			}
			graph, err := conversion.Convert(input, conversion.Options{
				Provider: NewProvider(input), Frontend: tt.override, ManagedSubnetID: "subnet",
			})
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("expected error %q, got %v", tt.err, err)
				}
				if graph.Gateway != nil {
					t.Fatal("invalid inference must not emit a fallback Gateway")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if private := graph.Gateway.Spec.GatewayClassName == k8snames.ALBInternalGatewayClassName; private != tt.wantPrivate {
				t.Fatalf("expected private=%t, got %s", tt.wantPrivate, graph.Gateway.Spec.GatewayClassName)
			}
			for _, ingress := range input.IngressContexts {
				if !tt.override.Overridden() && (tt.unknown || tt.unknownReason != "") {
					if len(ingress.Issues) != 1 || ingress.Issues[0].Code != resources.IssueFrontendInferenceUnknown {
						t.Fatalf("fallback must be reported for every affected Ingress: %+v", ingress.Issues)
					}
				} else if len(ingress.Issues) != 0 {
					t.Fatalf("no fallback expected: %+v", ingress.Issues)
				}
			}
		})
	}
}

func TestNGINXInferredFrontendDecisionLoggedOncePerClass(t *testing.T) {
	class := "nginx-internal"
	var ingresses []networking.Ingress
	for _, name := range []string{"first", "second"} {
		ingress := testutil.MakeIngress("apps", name, testutil.IngressOptions{
			Host: name + ".example.com", Path: "/", Service: testBackendService, ServicePortNumber: 80,
		})
		ingress.Spec.IngressClassName = &class
		ingresses = append(ingresses, ingress)
	}
	input := resources.NewAGICResources(ingresses, nil)
	input.NGINXFrontends = map[string]resources.NGINXFrontend{
		class: {Private: true, Source: "Service ingress-nginx/ingress-nginx-controller"},
	}
	var logs bytes.Buffer
	provider := NewProvider(input)
	provider.log = slog.New(slog.NewTextHandler(&logs, nil))
	if _, err := conversion.Convert(input, conversion.Options{Provider: provider, ManagedSubnetID: "subnet"}); err != nil {
		t.Fatal(err)
	}
	want := `level=INFO msg="Inferred NGINX frontend exposure" ingress-class=nginx-internal exposure=private source="Service ingress-nginx/ingress-nginx-controller"`
	if count := strings.Count(logs.String(), want); count != 1 {
		t.Fatalf("expected the decision to be logged once, got %d:\n%s", count, logs.String())
	}
}
