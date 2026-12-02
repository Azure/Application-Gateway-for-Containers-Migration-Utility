package migration

import (
	"context"
	"slices"
	"strings"
	"testing"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fake_ctrl "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/nginx"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const testCORSValueTrue = "true"

func TestMigrateClusterNGINXCORS(t *testing.T) {
	tests := []struct {
		name        string
		settings    map[string]string
		wantFilters bool
		wantFailed  int
		wantWarning int
		wantDone    int
		wantCreds   bool
	}{
		{
			name: "explicit origins with credentials",
			settings: map[string]string{
				nginx.AnnotationEnableCORS: testCORSValueTrue, nginx.AnnotationCORSAllowOrigin: "https://app.example",
				nginx.AnnotationCORSAllowCredentials: testCORSValueTrue, nginx.AnnotationCORSMaxAge: "3600",
			},
			wantFilters: true, wantDone: 4, wantCreds: true,
		},
		{
			name:        "NGINX defaults keep wildcard and disable credentials",
			settings:    map[string]string{nginx.AnnotationEnableCORS: testCORSValueTrue},
			wantFilters: true, wantWarning: 1,
		},
		{
			name:     "explicit disabled ignores otherwise invalid setting",
			settings: map[string]string{nginx.AnnotationEnableCORS: "false", nginx.AnnotationCORSMaxAge: "-1"},
		},
		{
			name:     "absent enable ignores CORS settings",
			settings: map[string]string{nginx.AnnotationCORSAllowOrigin: "null", nginx.AnnotationCORSMaxAge: "invalid"},
		},
		{
			name:       "invalid active settings fail the entire group",
			settings:   map[string]string{nginx.AnnotationEnableCORS: testCORSValueTrue, nginx.AnnotationCORSMaxAge: "0"},
			wantFailed: 2,
		},
		{
			name:       "single label wildcard must not broaden to multiple labels",
			settings:   map[string]string{nginx.AnnotationEnableCORS: testCORSValueTrue, nginx.AnnotationCORSAllowOrigin: "https://*.example"},
			wantFailed: 2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ingress := testutil.MakeIngress("default", "cors", testutil.IngressOptions{
				Host: "one.example", Service: "backend", ServicePortNumber: 80,
			})
			ingress.Spec.IngressClassName = ptr.To("nginx")
			ingress.Annotations = tc.settings
			second := *ingress.Spec.Rules[0].DeepCopy()
			second.Host = "two.example"
			third := *ingress.Spec.Rules[0].DeepCopy()
			third.HTTP.Paths[0].Path = "/another"
			ingress.Spec.Rules = append(ingress.Spec.Rules, second, third)
			client := fake_ctrl.NewClientBuilder().WithObjects(&ingress).Build()
			graph, report, err := MigrateCluster(context.Background(), fake.NewClientset(), client, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			if len(graph.HTTPRoutes) != 2 || len(report.AGICResources.Ingresses) != 1 {
				t.Fatalf("unexpected migration graph/report: routes=%d ingresses=%d", len(graph.HTTPRoutes), len(report.AGICResources.Ingresses))
			}
			rules := 0
			for _, route := range graph.HTTPRoutes {
				for _, rule := range route.Spec.Rules {
					rules++
					corsCount := 0
					for _, filter := range rule.Filters {
						if filter.Type != gatewayapi_v1.HTTPRouteFilterCORS {
							continue
						}
						corsCount++
						if filter.CORS == nil || filter.CORS.AllowCredentials == nil || *filter.CORS.AllowCredentials != tc.wantCreds {
							t.Fatalf("want allowCredentials %v, got %#v", tc.wantCreds, filter.CORS)
						}
						if tc.wantWarning > 0 && (filter.CORS.AllowOrigins[0] != "*" || filter.CORS.MaxAge != 1728000) {
							t.Fatalf("NGINX defaults lost: %#v", filter.CORS)
						}
					}
					wantCount := 0
					if tc.wantFilters {
						wantCount = 1
					}
					if corsCount != wantCount {
						t.Fatalf("want %d CORS filters per rule, got %d", wantCount, corsCount)
					}
				}
			}
			if rules != 3 {
				t.Fatalf("want three rules across two hosts, got %d", rules)
			}
			ingressReport := report.AGICResources.Ingresses[0]
			if len(ingressReport.MigratedIngressResources.HTTPRoutes) != 2 {
				t.Fatalf("duplicate/missing destination routes: %v", ingressReport.MigratedIngressResources.HTTPRoutes)
			}
			annotations := ingressReport.Annotations
			if len(annotations.Completed) != tc.wantDone || len(annotations.Warnings) != tc.wantWarning ||
				len(annotations.Failed) != tc.wantFailed || len(annotations.Unsupported) != 0 {
				t.Fatalf("incorrect annotation results: %#v", annotations)
			}
			wantResult := resources.MigrationStatusCompleted
			if tc.wantFailed > 0 {
				wantResult = resources.MigrationStatusError
				for _, failed := range annotations.Failed {
					if len(failed.Issues) == 0 || !strings.Contains(failed.Issues[0].Description, "No CORS filter was generated") || failed.Issues[0].Message == "" {
						t.Fatalf("missing actionable CORS error: %#v", failed)
					}
				}
			}
			if ingressReport.Result != wantResult {
				t.Fatalf("want ingress result %s, got %s", wantResult, ingressReport.Result)
			}
		})
	}
}

func TestMigrateAGICDoesNotInventCORS(t *testing.T) {
	ingress := testutil.MakeIngress("default", "cors", testutil.IngressOptions{})
	ingress.Annotations = map[string]string{nginx.AnnotationEnableCORS: testCORSValueTrue}
	input := resources.NewAGICResources([]networking_v1.Ingress{ingress}, nil)
	graph, report, err := migrate(input, "files", Options{ProviderName: ProviderNameAGIC})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range graph.HTTPRoutes {
		for _, rule := range route.Spec.Rules {
			for _, filter := range rule.Filters {
				if filter.Type == gatewayapi_v1.HTTPRouteFilterCORS {
					t.Fatal("AGIC unexpectedly generated CORS support")
				}
			}
		}
	}
	if len(report.AGICResources.Ingresses[0].Annotations.Unsupported) != 1 {
		t.Fatal("AGIC should report NGINX CORS annotation as unsupported")
	}
}

func TestMigrateClusterNGINXCORSCanary(t *testing.T) {
	cors := map[string]string{nginx.AnnotationEnableCORS: testCORSValueTrue, nginx.AnnotationCORSAllowOrigin: "https://app.example"}
	tests := []struct {
		name                         string
		main, canary                 map[string]string
		wantMainCORS, wantCanaryCORS bool
		wantCanaryWarnings           int
		wantMainCORSWarning          bool
	}{
		{
			name:               "canary CORS annotations are ignored",
			main:               map[string]string{},
			canary:             map[string]string{nginx.AnnotationCanary: testCORSValueTrue, nginx.AnnotationEnableCORS: testCORSValueTrue, nginx.AnnotationCORSAllowOrigin: "https://other.example"},
			wantCanaryWarnings: 2,
		},
		{
			name:                "canary does not receive main CORS filter",
			main:                cors,
			canary:              map[string]string{nginx.AnnotationCanary: testCORSValueTrue},
			wantMainCORS:        true,
			wantMainCORSWarning: true,
		},
		{
			name:           "canary false is not a canary",
			main:           map[string]string{},
			canary:         map[string]string{nginx.AnnotationCanary: "false", nginx.AnnotationEnableCORS: testCORSValueTrue, nginx.AnnotationCORSAllowOrigin: "https://other.example"},
			wantCanaryCORS: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var objects []client.Object
			for name, annotations := range map[string]map[string]string{"main": tc.main, "canary": tc.canary} {
				ingress := testutil.MakeIngress("default", name, testutil.IngressOptions{
					Host: "app.example", Service: name, ServicePortNumber: 80,
				})
				ingress.Spec.IngressClassName = ptr.To("nginx")
				ingress.Annotations = annotations
				objects = append(objects, &ingress)
			}
			kube := fake_ctrl.NewClientBuilder().WithObjects(objects...).Build()
			graph, report, err := MigrateCluster(context.Background(), fake.NewClientset(), kube, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			hasCORS := map[string]bool{}
			for _, route := range graph.HTTPRoutes {
				for _, rule := range route.Spec.Rules {
					for _, filter := range rule.Filters {
						if filter.Type == gatewayapi_v1.HTTPRouteFilterCORS {
							hasCORS[string(rule.BackendRefs[0].Name)] = true
						}
					}
				}
			}
			if hasCORS["main"] != tc.wantMainCORS || hasCORS["canary"] != tc.wantCanaryCORS {
				t.Fatalf("CORS filters by backend = %v", hasCORS)
			}
			for _, ingressReport := range report.AGICResources.Ingresses {
				if ingressReport.Name != "canary" {
					continue
				}
				warnings := 0
				mainCORSWarning := false
				for _, warning := range ingressReport.Annotations.Warnings {
					if len(warning.Issues) == 1 && strings.Contains(warning.Issues[0].Description, "canary Ingress are ignored") {
						warnings++
					}
					if warning.KeyValue == nginx.AnnotationCanary+"=true" && slices.ContainsFunc(warning.Issues, func(issue reporting.Issue) bool {
						return strings.Contains(issue.Message, "main Ingress default/main enables CORS")
					}) {
						mainCORSWarning = true
					}
				}
				if warnings != tc.wantCanaryWarnings || mainCORSWarning != tc.wantMainCORSWarning || len(ingressReport.Annotations.Failed) != 0 {
					t.Fatalf("incorrect canary annotation results: %#v", ingressReport.Annotations)
				}
			}
		})
	}
}
