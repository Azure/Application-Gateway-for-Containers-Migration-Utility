package migration

import (
	"testing"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/utils/ptr"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/nginx"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

func TestMigrateNGINXRewriteAnnotationCombinations(t *testing.T) {
	for _, cors := range []bool{false, true} {
		for _, appRoot := range []bool{false, true} {
			for _, regex := range []bool{false, true} {
				name := "plain"
				if regex {
					name = "regex"
				}
				if appRoot {
					name += "/app-root"
				}
				if cors {
					name += "/cors"
				}
				t.Run(name, func(t *testing.T) {
					path, target, wantPath, wantTarget := "/old", "/new", "/old", "/new"
					if regex {
						path, target, wantPath, wantTarget = "/something(/|$)(.*)", "/$2", "/something", "/"
					}
					ingress := testutil.MakeIngress("default", "rewrite", testutil.IngressOptions{
						Path: path, Service: "backend", ServicePortNumber: 80,
					})
					ingress.Annotations[nginx.AnnotationRewriteTarget] = target
					if regex {
						ingress.Spec.Rules[0].HTTP.Paths[0].PathType = ptr.To(networking_v1.PathTypeImplementationSpecific)
						ingress.Annotations[nginx.AnnotationUseRegex] = "true"
					}
					if appRoot {
						ingress.Annotations[nginx.AnnotationAppRoot] = "/app"
					}
					if cors {
						ingress.Annotations[nginx.AnnotationEnableCORS] = "true"
						ingress.Annotations[nginx.AnnotationCORSAllowOrigin] = "https://rewrite.example"
					}
					graph, _, err := migrate(resources.NewAGICResources([]networking_v1.Ingress{ingress}, nil),
						"files", Options{ProviderName: ProviderNameNGINX})
					if err != nil {
						t.Fatal(err)
					}
					if len(graph.HTTPRoutes) != 1 {
						t.Fatalf("expected one route, got %d", len(graph.HTTPRoutes))
					}
					for _, route := range graph.HTTPRoutes {
						assertNGINXRewriteRoute(t, route, appRoot, cors, wantPath, wantTarget)
					}
				})
			}
		}
	}
}

func assertNGINXRewriteRoute(t *testing.T, route *gatewayapi_v1.HTTPRoute, appRoot, cors bool, wantPath, wantTarget string) {
	t.Helper()
	wantRules := 1
	if appRoot {
		wantRules++
	}
	if len(route.Spec.Rules) != wantRules {
		t.Fatalf("expected %d rules, got %d", wantRules, len(route.Spec.Rules))
	}
	for i, rule := range route.Spec.Rules {
		redirect, rewrite, corsCount := 0, 0, 0
		for _, filter := range rule.Filters {
			switch filter.Type {
			case gatewayapi_v1.HTTPRouteFilterRequestRedirect:
				redirect++
			case gatewayapi_v1.HTTPRouteFilterURLRewrite:
				rewrite++
				if filter.URLRewrite == nil || filter.URLRewrite.Path == nil ||
					filter.URLRewrite.Path.Type != gatewayapi_v1.PrefixMatchHTTPPathModifier ||
					ptr.Deref(filter.URLRewrite.Path.ReplacePrefixMatch, "") != wantTarget {
					t.Fatalf("incorrect rewrite: %#v", filter)
				}
			case gatewayapi_v1.HTTPRouteFilterCORS:
				corsCount++
			}
		}
		wantType, wantValue := gatewayapi_v1.PathMatchPathPrefix, wantPath
		if appRoot && i == 0 {
			wantType, wantValue = gatewayapi_v1.PathMatchExact, "/"
			if redirect != 1 || rewrite != 0 {
				t.Fatalf("redirect rule must not contain URLRewrite: %#v", rule.Filters)
			}
		} else if redirect != 0 || rewrite != 1 || len(rule.BackendRefs) != 1 {
			t.Fatalf("expected a backend rule with one rewrite: %#v", rule)
		}
		if len(rule.Matches) != 1 || rule.Matches[0].Path == nil ||
			ptr.Deref(rule.Matches[0].Path.Type, "") != wantType ||
			ptr.Deref(rule.Matches[0].Path.Value, "") != wantValue {
			t.Fatalf("incorrect match for rule %d: %#v", i, rule.Matches)
		}
		if (cors && corsCount != 1) || (!cors && corsCount != 0) {
			t.Fatalf("unexpected CORS filters: %d", corsCount)
		}
	}
}
