package nginx

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testCORSValueFalse = "false"
	testCORSNamespace  = "default"
	testCORSAppOrigin  = "https://app.example.com"
)

func TestCORSDefaultsAndAnnotationOrder(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprint(custom), func(t *testing.T) {
			provider, graph, gw, route, ingress, _ := setupAnnotationHandlerInputs(AnnotationEnableCORS, annotationValueTrue)
			settings := map[string]string{AnnotationEnableCORS: annotationValueTrue}
			if custom {
				settings[AnnotationCORSAllowOrigin] = "https://app.example.com, http://localhost:3000"
				settings[AnnotationCORSAllowMethods] = "GET, PATCH, GET"
				settings[AnnotationCORSAllowHeaders] = "Authorization, X-Custom, authorization"
				settings[AnnotationCORSExposeHeaders] = "X-Total, X-Next"
				settings[AnnotationCORSAllowCredentials] = testCORSValueFalse
				settings[AnnotationCORSMaxAge] = "60"
			}
			for key, value := range settings {
				ingress.Annotations[key] = resources.NewIngressAnnotationContext(key, value)
			}
			route.Spec.Rules = []gatewayapi_v1.HTTPRouteRule{
				{Filters: []gatewayapi_v1.HTTPRouteFilter{{Type: gatewayapi_v1.HTTPRouteFilterRequestHeaderModifier}}},
				{},
			}
			// Map iteration deliberately varies handler order; repeat invocations must be idempotent.
			for range 10 {
				for key, annotation := range ingress.Annotations {
					if err := provider.GetAnnotationHandlers()[key](graph, gw, route, ingress, annotation); err != nil {
						t.Fatal(err)
					}
					wantStatus := resources.MigrationStatusCompleted
					if !custom {
						wantStatus = resources.MigrationStatusWarning
					}
					if annotation.Status() != wantStatus || len(annotation.DestinationResources) != 1 {
						t.Fatalf("annotation %s: status=%s destinations=%v", key, annotation.Status(), annotation.DestinationResources)
					}
					if !annotation.DestinationResources.Has(resources.NewK8sResourceID(route.HTTPRoute)) {
						t.Fatalf("annotation %s does not reference its HTTPRoute", key)
					}
				}
			}
			if len(route.Spec.Rules[0].Filters) != 2 || len(route.Spec.Rules[1].Filters) != 1 {
				t.Fatal("CORS must preserve existing filters and appear exactly once per rule")
			}
			assertCORSDefaultsFilters(t, route, custom)
		})
	}
}

func assertCORSDefaultsFilters(t *testing.T, route *conversion.HTTPRouteContext, custom bool) {
	t.Helper()
	filter := route.Spec.Rules[0].Filters[1].CORS
	if !reflect.DeepEqual(filter, route.Spec.Rules[1].Filters[0].CORS) {
		t.Fatal("rules have different CORS settings")
	}
	if custom {
		if *filter.AllowCredentials || filter.MaxAge != 60 ||
			!reflect.DeepEqual(filter.AllowMethods, []gatewayapi_v1.HTTPMethodWithWildcard{"GET", "PATCH"}) ||
			len(filter.AllowOrigins) != 2 || len(filter.AllowHeaders) != 2 || len(filter.ExposeHeaders) != 2 {
			t.Fatalf("incorrect custom filter: %#v", filter)
		}
	} else {
		if *filter.AllowCredentials || filter.MaxAge != 1728000 ||
			!reflect.DeepEqual(filter.AllowOrigins, []gatewayapi_v1.CORSOrigin{"*"}) ||
			len(filter.AllowMethods) != 6 || len(filter.AllowHeaders) != 9 || len(filter.ExposeHeaders) != 0 {
			t.Fatalf("incorrect NGINX defaults: %#v", filter)
		}
		if filter.AllowMethods[0] != "GET" || filter.AllowMethods[5] != "OPTIONS" || filter.AllowHeaders[8] != "Authorization" {
			t.Fatalf("incorrect NGINX default methods/headers: %#v", filter)
		}
	}
	filter.AllowOrigins[0] = "https://changed.example"
	if route.Spec.Rules[1].Filters[0].CORS.AllowOrigins[0] == filter.AllowOrigins[0] {
		t.Fatal("rules share mutable filter state")
	}
}

func TestCORSDisabled(t *testing.T) {
	for _, enable := range []string{"absent", testCORSValueFalse, "0"} {
		t.Run(enable, func(t *testing.T) {
			provider, graph, gw, route, ingress, _ := setupAnnotationHandlerInputs("", "")
			ingress.Annotations[AnnotationCORSMaxAge] = resources.NewIngressAnnotationContext(AnnotationCORSMaxAge, "not-valid-but-inactive")
			if enable != "absent" {
				ingress.Annotations[AnnotationEnableCORS] = resources.NewIngressAnnotationContext(AnnotationEnableCORS, enable)
			}
			route.Spec.Rules = []gatewayapi_v1.HTTPRouteRule{{}}
			for key, annotation := range ingress.Annotations {
				if err := provider.GetAnnotationHandlers()[key](graph, gw, route, ingress, annotation); err != nil {
					t.Fatal(err)
				}
				if annotation.Status() != resources.MigrationStatusIgnored || len(annotation.DestinationResources) != 0 {
					t.Fatalf("inactive setting not ignored: %#v", annotation)
				}
			}
			if len(route.Spec.Rules[0].Filters) != 0 {
				t.Fatal("disabled CORS generated a filter")
			}
		})
	}
}

func TestCORSInvalidSettingsAreAtomic(t *testing.T) {
	cases := []struct{ key, value string }{
		{AnnotationEnableCORS, "yes"},
		{AnnotationCORSAllowCredentials, "yes"},
		{AnnotationCORSAllowOrigin, ""},
		{AnnotationCORSAllowOrigin, "https://a.example,"},
		{AnnotationCORSAllowOrigin, "https://a.example, *"},
		{AnnotationCORSAllowOrigin, "https://*.example.com"},
		{AnnotationCORSAllowOrigin, "null"},
		{AnnotationCORSAllowOrigin, "custom://example.com"},
		{AnnotationCORSAllowOrigin, "https://user@example.com"},
		{AnnotationCORSAllowOrigin, "https://example.com/"},
		{AnnotationCORSAllowOrigin, "https://example.com?x=y"},
		{AnnotationCORSAllowOrigin, "https://example.com#fragment"},
		{AnnotationCORSAllowOrigin, "https://example.com:0"},
		{AnnotationCORSAllowOrigin, "https://example.com:65536"},
		{AnnotationCORSAllowOrigin, "https://example.com\r\nX-Injected:yes"},
		{AnnotationCORSAllowMethods, "get"},
		{AnnotationCORSAllowMethods, "PROPFIND"},
		{AnnotationCORSAllowMethods, "*"},
		{AnnotationCORSAllowMethods, "GET,,POST"},
		{AnnotationCORSAllowHeaders, "*"},
		{AnnotationCORSAllowHeaders, "$request_headers"},
		{AnnotationCORSAllowHeaders, "Content-Type\r\nInjected"},
		{AnnotationCORSAllowHeaders, strings.Repeat("x", 257)},
		{AnnotationCORSExposeHeaders, "bad header"},
		{AnnotationCORSMaxAge, "0"},
		{AnnotationCORSMaxAge, "-1"},
		{AnnotationCORSMaxAge, "60s"},
		{AnnotationCORSMaxAge, "2147483648"},
		{AnnotationCORSMaxAge, ""},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			provider, graph, gw, route, ingress, _ := setupAnnotationHandlerInputs("", "")
			ingress.Annotations[AnnotationEnableCORS] = resources.NewIngressAnnotationContext(AnnotationEnableCORS, annotationValueTrue)
			ingress.Annotations[tc.key] = resources.NewIngressAnnotationContext(tc.key, tc.value)
			route.Spec.Rules = []gatewayapi_v1.HTTPRouteRule{{}, {}}
			for key, annotation := range ingress.Annotations {
				if err := provider.GetAnnotationHandlers()[key](graph, gw, route, ingress, annotation); err == nil {
					t.Fatal("invalid group succeeded")
				}
				if annotation.Status() != resources.MigrationStatusError || len(annotation.DestinationResources) != 0 || len(annotation.Issues) == 0 {
					t.Fatalf("invalid group has success-shaped reporting: %#v", annotation)
				}
			}
			for _, rule := range route.Spec.Rules {
				if len(rule.Filters) != 0 {
					t.Fatal("invalid group emitted a partial filter")
				}
			}
		})
	}
}

func TestCORSRouteAndListLimits(t *testing.T) {
	for _, count := range []int{0, 16} {
		provider, graph, gw, route, ingress, annotation := setupAnnotationHandlerInputs(AnnotationEnableCORS, annotationValueTrue)
		ingress.Annotations[AnnotationEnableCORS] = annotation
		route.Spec.Rules = nil
		if count > 0 {
			route.Spec.Rules = []gatewayapi_v1.HTTPRouteRule{{Filters: make([]gatewayapi_v1.HTTPRouteFilter, count)}, {}}
		}
		if err := provider.handleCORS(graph, gw, route, ingress, annotation); err == nil {
			t.Fatalf("expected error for route configuration %d", count)
		}
	}
	for _, key := range []string{AnnotationCORSAllowOrigin, AnnotationCORSAllowHeaders, AnnotationCORSExposeHeaders} {
		_, _, _, _, ingress, _ := setupAnnotationHandlerInputs("", "")
		values := make([]string, 65)
		for i := range values {
			values[i] = fmt.Sprintf("X-%d", i)
			if key == AnnotationCORSAllowOrigin {
				values[i] = fmt.Sprintf("https://host%d.example", i)
			}
		}
		ingress.Annotations[key] = resources.NewIngressAnnotationContext(key, strings.Join(values, ","))
		if _, _, err := parseCORS(ingress); err == nil {
			t.Fatalf("expected list limit error for %s", key)
		}
	}
}

func TestCORSBoundaryValues(t *testing.T) {
	for _, age := range []string{"1", "2147483647"} {
		_, _, _, _, ingress, _ := setupAnnotationHandlerInputs("", "")
		ingress.Annotations[AnnotationCORSMaxAge] = resources.NewIngressAnnotationContext(AnnotationCORSMaxAge, age)
		ingress.Annotations[AnnotationCORSExposeHeaders] = resources.NewIngressAnnotationContext(AnnotationCORSExposeHeaders, "*")
		ingress.Annotations[AnnotationCORSAllowOrigin] = resources.NewIngressAnnotationContext(AnnotationCORSAllowOrigin, "http://LocalHost:65535")
		filter, _, err := parseCORS(ingress)
		if err != nil || len(filter.ExposeHeaders) != 1 || filter.ExposeHeaders[0] != "*" {
			t.Fatalf("valid boundary configuration failed: filter=%v err=%v", filter, err)
		}
		if filter.AllowOrigins[0] != "http://localhost:65535" {
			t.Fatal("origin host was not canonicalized")
		}
	}
}

func TestCORSWildcardOriginCredentials(t *testing.T) {
	cases := []struct {
		name, origin, credentials string
		wantCredentials, wantWarn bool
	}{
		{"wildcard default credentials", "", "", false, true},
		{"wildcard explicit credentials", "*", annotationValueTrue, false, true},
		{"explicit origins with credentials", "https://app.example.com, http://localhost:3000", annotationValueTrue, true, false},
		{"explicit origins default credentials", testCORSAppOrigin, "", true, false},
		{"wildcard credentials false", "*", testCORSValueFalse, false, false},
		{"explicit origins credentials false", testCORSAppOrigin, testCORSValueFalse, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, graph, gw, route, ingress, annotation := setupAnnotationHandlerInputs(AnnotationEnableCORS, annotationValueTrue)
			ingress.Annotations[AnnotationEnableCORS] = annotation
			if tc.origin != "" {
				ingress.Annotations[AnnotationCORSAllowOrigin] = resources.NewIngressAnnotationContext(AnnotationCORSAllowOrigin, tc.origin)
			}
			if tc.credentials != "" {
				ingress.Annotations[AnnotationCORSAllowCredentials] = resources.NewIngressAnnotationContext(AnnotationCORSAllowCredentials, tc.credentials)
			}
			route.Spec.Rules = []gatewayapi_v1.HTTPRouteRule{{}}
			if err := provider.handleCORS(graph, gw, route, ingress, annotation); err != nil {
				t.Fatal(err)
			}
			filter := route.Spec.Rules[0].Filters[0].CORS
			if filter.AllowCredentials == nil || *filter.AllowCredentials != tc.wantCredentials {
				t.Fatalf("allowCredentials = %v, want %v", filter.AllowCredentials, tc.wantCredentials)
			}
			warned := slices.ContainsFunc(annotation.Issues, func(issue resources.Issue) bool {
				return issue.Code == resources.IssueNGINXCORSWildcardCredentials
			})
			if warned != tc.wantWarn {
				t.Fatalf("credentials warning = %v, want %v (issues %v)", warned, tc.wantWarn, annotation.Issues)
			}
			if tc.wantWarn && annotation.Status() != resources.MigrationStatusWarning {
				t.Fatalf("status = %s, want warning", annotation.Status())
			}
		})
	}
}

func TestCORSCanaryAnnotationsIgnored(t *testing.T) {
	for _, tc := range []struct {
		canary  string
		ignored bool
	}{
		{annotationValueTrue, true}, {"True", true}, {"1", true},
		{testCORSValueFalse, false}, {"0", false}, {"invalid", false},
	} {
		t.Run(tc.canary, func(t *testing.T) {
			provider, graph, gw, route, ingress, _ := setupAnnotationHandlerInputs("", "")
			for key, value := range map[string]string{
				AnnotationCanary:          tc.canary,
				AnnotationEnableCORS:      annotationValueTrue,
				AnnotationCORSAllowOrigin: testCORSAppOrigin,
			} {
				ingress.Annotations[key] = resources.NewIngressAnnotationContext(key, value)
			}
			route.Spec.Rules = []gatewayapi_v1.HTTPRouteRule{{}}
			for _, key := range []string{AnnotationEnableCORS, AnnotationCORSAllowOrigin} {
				annotation := ingress.Annotations[key]
				if err := provider.handleCORS(graph, gw, route, ingress, annotation); err != nil {
					t.Fatal(err)
				}
				warned := slices.ContainsFunc(annotation.Issues, func(issue resources.Issue) bool {
					return issue.Code == resources.IssueNGINXCORSCanaryInherited
				})
				if warned != tc.ignored {
					t.Fatalf("%s: canary warning = %v, want %v", key, warned, tc.ignored)
				}
				wantStatus := resources.MigrationStatusCompleted
				if tc.ignored {
					wantStatus = resources.MigrationStatusWarning
				}
				if annotation.Status() != wantStatus || (len(annotation.DestinationResources) == 0) != tc.ignored {
					t.Fatalf("%s: status=%s destinations=%v", key, annotation.Status(), annotation.DestinationResources)
				}
			}
			if hasCORS := len(route.Spec.Rules[0].Filters) != 0; hasCORS == tc.ignored {
				t.Fatalf("canary=%s: CORS filter generated = %v", tc.canary, hasCORS)
			}
		})
	}
}

func TestCORSCanaryMainIngressWarning(t *testing.T) {
	const host = "app.example.com"
	canaryIngress := func(annotations ...string) networking_v1.Ingress {
		return testutil.MakeIngress(testCORSNamespace, "canary", testutil.IngressOptions{Host: host, Path: "/api"},
			append([]string{AnnotationCanary, annotationValueTrue}, annotations...)...)
	}
	mainIngress := func(name, ns, h, path string, annotations ...string) networking_v1.Ingress {
		return testutil.MakeIngress(ns, name, testutil.IngressOptions{Host: h, Path: path}, annotations...)
	}
	cors := []string{AnnotationEnableCORS, annotationValueTrue}
	for _, tc := range []struct {
		name     string
		canary   networking_v1.Ingress
		others   []networking_v1.Ingress
		wantMain string
	}{
		{"main with CORS", canaryIngress(), []networking_v1.Ingress{mainIngress("main", testCORSNamespace, host, "/api", cors...)}, "default/main"},
		{"multiple mains sorted", canaryIngress(), []networking_v1.Ingress{
			mainIngress("zeta", testCORSNamespace, host, "/api", cors...),
			mainIngress("alpha", testCORSNamespace, host, "/api", AnnotationEnableCORS, "1"),
			mainIngress("beta", testCORSNamespace, host, "/api"),
		}, "default/alpha, default/zeta"},
		{"main without CORS", canaryIngress(), []networking_v1.Ingress{mainIngress("main", testCORSNamespace, host, "/api", AnnotationEnableCORS, testCORSValueFalse)}, ""},
		{"different host", canaryIngress(), []networking_v1.Ingress{mainIngress("main", testCORSNamespace, "other.example.com", "/api", cors...)}, ""},
		{"different path", canaryIngress(), []networking_v1.Ingress{mainIngress("main", testCORSNamespace, host, "/web", cors...)}, ""},
		{"different namespace", canaryIngress(), []networking_v1.Ingress{mainIngress("main", "other", host, "/api", cors...)}, ""},
		{"other canary with CORS", canaryIngress(), []networking_v1.Ingress{mainIngress("main", testCORSNamespace, host, "/api", append([]string{AnnotationCanary, annotationValueTrue}, cors...)...)}, ""},
		{"canary with own CORS", canaryIngress(cors...), []networking_v1.Ingress{mainIngress("main", testCORSNamespace, host, "/api", cors...)}, ""},
		{"not canary", mainIngress("canary", testCORSNamespace, host, "/api", AnnotationCanary, testCORSValueFalse), []networking_v1.Ingress{mainIngress("main", testCORSNamespace, host, "/api", cors...)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 5 {
				provider := NewProvider(resources.NewAGICResources(append([]networking_v1.Ingress{tc.canary}, tc.others...), nil))
				ingress := provider.input.IngressContexts[types.NamespacedName{Namespace: testCORSNamespace, Name: "canary"}]
				annotation := ingress.Annotations[AnnotationCanary]
				route := conversion.NewHTTPRouteContext(ptr.To(testutil.MakeHTTPRoute(testCORSNamespace, "route-1", testutil.HTTPRouteOptions{})))
				for range 2 {
					if err := provider.handleCanary(resources.NewAGCResourceGraph(), nil, route, ingress, annotation); err != nil {
						t.Fatal(err)
					}
				}
				var got []resources.Issue
				for _, issue := range annotation.Issues {
					if issue.Code == resources.IssueNGINXCORSCanaryMainCORS {
						got = append(got, issue)
					}
				}
				if tc.wantMain == "" {
					if len(got) != 0 {
						t.Fatalf("unexpected warning: %v", got)
					}
					continue
				}
				if len(got) != 1 || !strings.Contains(got[0].Error.Error(), "main Ingress "+tc.wantMain+" enables CORS") {
					t.Fatalf("issues = %v, want one warning naming %s", got, tc.wantMain)
				}
				if annotation.Status() != resources.MigrationStatusWarning {
					t.Fatalf("status = %s, want warning", annotation.Status())
				}
			}
		})
	}
}
