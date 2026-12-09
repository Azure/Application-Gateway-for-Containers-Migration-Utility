package nginx

import (
	"fmt"
	"testing"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testRedirectURL                = "https://example.com/"
	testSchemeHTTPS                = "https"
	testRedirectHost               = "example.com"
	testNewPath                    = "/new-path"
	testPath                       = "/path"
	testAppRootPath                = "/app"
	testRedirectBackendProtocolTLS = "HTTPS"
	testWWWBackend                 = "backend"
)

func TestNGINXRedirectStatusCodes(t *testing.T) {
	for _, temporal := range []bool{false, true} {
		targetKey, codeKey, defaultCode := AnnotationPermanentRedirect, AnnotationPermanentRedirectCode, 301
		if temporal {
			targetKey, codeKey, defaultCode = AnnotationTemporalRedirect, AnnotationTemporalRedirectCode, 302
		}
		for _, code := range []int{0, 301, 302, 303, 307, 308, 200, 299, 309, 999} {
			for _, codeFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/code-first=%t", targetKey, code, codeFirst), func(t *testing.T) {
					provider, graph, gateway, route, ingress, target := setupAnnotationHandlerInputs(targetKey, "https://example.com:8443/new-path")
					ingress.Annotations[targetKey] = target
					keys := []string{targetKey}
					if code != 0 {
						ingress.Annotations[codeKey] = resources.NewIngressAnnotationContext(codeKey, fmt.Sprint(code))
						if codeFirst {
							keys = []string{codeKey, targetKey}
						} else {
							keys = append(keys, codeKey)
						}
					}
					route.Spec.Rules = append(route.Spec.Rules, *route.Spec.Rules[0].DeepCopy())
					for _, key := range keys {
						if err := provider.GetAnnotationHandlers()[key](graph, gateway, route, ingress, ingress.Annotations[key]); err != nil {
							t.Fatal(err)
						}
					}
					maxCode := 308
					if temporal {
						maxCode = 307
					}
					want, defaulted := code, code != 0 && (code < 300 || code > maxCode)
					if want == 0 || defaulted {
						want = defaultCode
					}
					assertNGINXRedirectRules(t, route.Spec.Rules, want)
					for _, key := range keys {
						annotation := ingress.Annotations[key]
						if annotation.Status() != resources.MigrationStatusWarning ||
							!annotation.DestinationResources.Has(resources.NewK8sResourceID(route.HTTPRoute)) {
							t.Fatalf("missing destination/query-string warning: %+v", annotation)
						}
						if hasIssue(annotation, resources.IssueNGINXRedirectCodeDefaulted) != defaulted {
							t.Fatalf("expected defaulted-code warning=%t, got %+v", defaulted, annotation.Issues)
						}
					}
				})
			}
		}
	}
}

func assertNGINXRedirectRules(t *testing.T, rules []gatewayapi.HTTPRouteRule, want int) {
	t.Helper()
	for _, rule := range rules {
		if len(rule.Filters) != 1 {
			t.Fatalf("expected one redirect filter, got %+v", rule)
		}
		redirect := rule.Filters[0].RequestRedirect
		if redirect == nil || redirect.StatusCode == nil || *redirect.StatusCode != want {
			t.Fatalf("expected status %d, got %+v", want, redirect)
		}
		if redirect.Scheme == nil || *redirect.Scheme != testSchemeHTTPS ||
			redirect.Hostname == nil || *redirect.Hostname != testRedirectHost ||
			redirect.Port == nil || *redirect.Port != 8443 ||
			redirect.Path == nil || *redirect.Path.ReplaceFullPath != testNewPath {
			t.Fatalf("redirect target changed: %+v", redirect)
		}
	}
}

func TestNGINXRedirectPrecedence(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		provider, graph, gateway, route, ingress, _ := setupAnnotationHandlerInputs("", "")
		values := map[string]string{
			AnnotationPermanentRedirect:     "https://permanent.example.com/",
			AnnotationPermanentRedirectCode: "308",
			AnnotationTemporalRedirect:      "https://temporal.example.com/",
			AnnotationTemporalRedirectCode:  "303",
			AnnotationFromToWWWRedirect:     annotationValueTrue,
		}
		keys := []string{AnnotationPermanentRedirect, AnnotationPermanentRedirectCode, AnnotationTemporalRedirect, AnnotationTemporalRedirectCode}
		if reverse {
			keys = []string{AnnotationTemporalRedirectCode, AnnotationTemporalRedirect, AnnotationPermanentRedirectCode, AnnotationPermanentRedirect}
		}
		if reverse {
			keys = append(keys, AnnotationFromToWWWRedirect)
		} else {
			keys = append([]string{AnnotationFromToWWWRedirect}, keys...)
		}
		for key, value := range values {
			ingress.Annotations[key] = resources.NewIngressAnnotationContext(key, value)
		}
		for _, key := range keys {
			if err := provider.GetAnnotationHandlers()[key](graph, gateway, route, ingress, ingress.Annotations[key]); err != nil {
				t.Fatal(err)
			}
		}
		redirect := route.Spec.Rules[0].Filters[0].RequestRedirect
		if *redirect.Hostname != "temporal.example.com" || *redirect.StatusCode != 303 {
			t.Fatalf("temporal redirect precedence lost: %+v", redirect)
		}
		if ingress.Annotations[AnnotationPermanentRedirect].Status() != resources.MigrationStatusIgnored ||
			ingress.Annotations[AnnotationPermanentRedirectCode].Status() != resources.MigrationStatusIgnored {
			t.Fatal("shadowed permanent settings must be ignored")
		}
	}
}

func TestNGINXRedirectInvalidOrInactive(t *testing.T) {
	for _, tt := range []struct {
		name, target, code string
		want               resources.MigrationStatus
	}{
		{name: "empty", want: resources.MigrationStatusIgnored},
		{name: "code without URL", code: "308", want: resources.MigrationStatusIgnored},
		{name: "invalid code", target: testRedirectURL, code: "no", want: resources.MigrationStatusNotSupported},
		{name: "unsupported code", target: testRedirectURL, code: "304", want: resources.MigrationStatusNotSupported},
		{name: "unsupported code 300", target: testRedirectURL, code: "300", want: resources.MigrationStatusNotSupported},
		{name: "unsupported code 305", target: testRedirectURL, code: "305", want: resources.MigrationStatusNotSupported},
		{name: "unsupported code 306", target: testRedirectURL, code: "306", want: resources.MigrationStatusNotSupported},
		{name: "IPv4 host", target: "https://10.0.0.1/path", want: resources.MigrationStatusNotSupported},
		{name: "IPv6 host", target: "https://[2001:db8::1]/path", want: resources.MigrationStatusNotSupported},
		{name: "invalid URL", target: "://invalid", want: resources.MigrationStatusNotSupported},
		{name: "query URL", target: "https://example.com/?a=b", want: resources.MigrationStatusNotSupported},
	} {
		t.Run(tt.name, func(t *testing.T) {
			provider, graph, gateway, route, ingress, annotation := setupAnnotationHandlerInputs(AnnotationPermanentRedirect, tt.target)
			ingress.Annotations[annotation.Key] = annotation
			if tt.code != "" {
				ingress.Annotations[AnnotationPermanentRedirectCode] = resources.NewIngressAnnotationContext(AnnotationPermanentRedirectCode, tt.code)
			}
			if err := provider.handlePermanentRedirect(graph, gateway, route, ingress, annotation); err != nil {
				t.Fatal(err)
			}
			if annotation.Status() != tt.want || len(route.Spec.Rules[0].Filters) != 0 ||
				len(route.Spec.Rules[0].BackendRefs) == 0 || annotation.DestinationResources.Len() != 0 {
				t.Fatalf("invalid/inactive redirect modified output or has incorrect status: %+v", annotation)
			}
		})
	}
}

func TestNGINXTemporalRedirectRequiresHTTPScheme(t *testing.T) {
	for _, target := range []string{testPath, "//other.example.com/x", "ftp://example.com/"} {
		t.Run(target, func(t *testing.T) {
			provider, graph, gateway, route, ingress, annotation := setupAnnotationHandlerInputs(AnnotationTemporalRedirect, target)
			ingress.Annotations[annotation.Key] = annotation
			if err := provider.handleTemporalRedirect(graph, gateway, route, ingress, annotation); err != nil {
				t.Fatal(err)
			}
			if annotation.Status() != resources.MigrationStatusNotSupported ||
				!hasIssue(annotation, resources.IssueNGINXRedirectURLInvalid) ||
				len(route.Spec.Rules[0].Filters) != 0 || len(route.Spec.Rules[0].BackendRefs) == 0 {
				t.Fatalf("temporal redirect without http(s) scheme must not be migrated: %+v", annotation)
			}
		})
	}

	provider, graph, gateway, route, ingress, annotation := setupAnnotationHandlerInputs(AnnotationPermanentRedirect, testPath)
	ingress.Annotations[annotation.Key] = annotation
	if err := provider.handlePermanentRedirect(graph, gateway, route, ingress, annotation); err != nil {
		t.Fatal(err)
	}
	redirect := route.Spec.Rules[0].Filters[0].RequestRedirect
	if redirect == nil || redirect.Scheme != nil || *redirect.Path.ReplaceFullPath != testPath {
		t.Fatalf("permanent redirect must accept relative targets: %+v", redirect)
	}
}

func TestNGINXRedirectIgnoresRewritesOrderIndependent(t *testing.T) {
	for _, ignoredKey := range []string{AnnotationRewriteTarget, AnnotationUpstreamVhost} {
		for _, redirectFirst := range []bool{false, true} {
			for _, targetKey := range []string{AnnotationPermanentRedirect, AnnotationTemporalRedirect} {
				provider, graph, gateway, route, ingress, _ := setupAnnotationHandlerInputs("", "")
				ingress.Annotations[targetKey] = resources.NewIngressAnnotationContext(targetKey, testRedirectURL)
				ingress.Annotations[ignoredKey] = resources.NewIngressAnnotationContext(ignoredKey, testNewPath)
				originalMatch := *route.Spec.Rules[0].Matches[0].Path.DeepCopy()
				keys := []string{ignoredKey, targetKey}
				if redirectFirst {
					keys = []string{targetKey, ignoredKey}
				}
				for _, key := range keys {
					if err := provider.GetAnnotationHandlers()[key](graph, gateway, route, ingress, ingress.Annotations[key]); err != nil {
						t.Fatal(err)
					}
				}
				for _, rule := range route.Spec.Rules {
					hasRedirect, hasRewrite := false, false
					for _, filter := range rule.Filters {
						hasRedirect = hasRedirect || filter.Type == gatewayapi.HTTPRouteFilterRequestRedirect
						hasRewrite = hasRewrite || filter.Type == gatewayapi.HTTPRouteFilterURLRewrite
					}
					if !hasRedirect || hasRewrite {
						t.Fatalf("%s redirect-first=%t: redirect must take precedence over %s: %+v", targetKey, redirectFirst, ignoredKey, rule)
					}
					path := rule.Matches[0].Path
					wantType := *originalMatch.Type
					if ignoredKey == AnnotationRewriteTarget {
						wantType = gatewayapi.PathMatchRegularExpression
					}
					if *path.Type != wantType || *path.Value != *originalMatch.Value {
						t.Fatalf("ignored %s changed route matching: %+v", ignoredKey, path)
					}
				}
				ignored := ingress.Annotations[ignoredKey]
				if ignored.Status() != resources.MigrationStatusWarning || !hasIssue(ignored, resources.IssueNGINXAnnotationIgnoredByRedirect) {
					t.Fatalf("expected a dedicated ignored-setting warning: %+v", ignored)
				}
				if ingress.Annotations[targetKey].Status() != resources.MigrationStatusWarning ||
					hasIssue(ingress.Annotations[targetKey], resources.IssueNGINXRedirectURLInvalid) {
					t.Fatalf("valid redirect was incorrectly rejected: %+v", ingress.Annotations[targetKey])
				}
			}
		}
	}
}

func TestNGINXRedirectWithAppRootOrderIndependent(t *testing.T) {
	for _, targetKey := range []string{AnnotationPermanentRedirect, AnnotationTemporalRedirect} {
		codeKey := AnnotationPermanentRedirectCode
		if targetKey == AnnotationTemporalRedirect {
			codeKey = AnnotationTemporalRedirectCode
		}
		for _, appRootFirst := range []bool{false, true} {
			provider, graph, gateway, route, ingress, _ := setupAnnotationHandlerInputs("", "")
			values := map[string]string{targetKey: testRedirectURL, codeKey: "307", AnnotationAppRoot: testAppRootPath}
			for key, value := range values {
				ingress.Annotations[key] = resources.NewIngressAnnotationContext(key, value)
			}
			keys := []string{targetKey, AnnotationAppRoot, codeKey}
			if appRootFirst {
				keys = []string{AnnotationAppRoot, targetKey, codeKey}
			}
			for _, key := range keys {
				if err := provider.GetAnnotationHandlers()[key](graph, gateway, route, ingress, ingress.Annotations[key]); err != nil {
					t.Fatal(err)
				}
			}
			if len(route.Spec.Rules) != 2 || !isAppRootRedirectRule(&route.Spec.Rules[0], testAppRootPath) {
				t.Fatalf("app-root redirect must remain a separate root rule: %+v", route.Spec.Rules)
			}
			redirect := route.Spec.Rules[1].Filters[0].RequestRedirect
			if redirect == nil || *redirect.Hostname != testRedirectHost || *redirect.StatusCode != 307 {
				t.Fatalf("URL redirect was lost: %+v", redirect)
			}
			if ingress.Annotations[AnnotationAppRoot].Status() != resources.MigrationStatusCompleted {
				t.Fatal("app-root should remain completed")
			}
		}
	}
}

func TestNGINXRedirectWithAppRootAndRegex(t *testing.T) {
	for _, keys := range [][]string{
		{AnnotationAppRoot, AnnotationUseRegex, AnnotationPermanentRedirect},
		{AnnotationPermanentRedirect, AnnotationUseRegex, AnnotationAppRoot},
		{AnnotationAppRoot, AnnotationPermanentRedirect, AnnotationUseRegex},
	} {
		provider, graph, gateway, route, ingress, _ := setupAnnotationHandlerInputs("", "")
		values := map[string]string{
			AnnotationAppRoot: testAppRootPath, AnnotationUseRegex: annotationValueTrue, AnnotationPermanentRedirect: testRedirectURL,
		}
		for key, value := range values {
			ingress.Annotations[key] = resources.NewIngressAnnotationContext(key, value)
		}
		for _, key := range keys {
			if err := provider.GetAnnotationHandlers()[key](graph, gateway, route, ingress, ingress.Annotations[key]); err != nil {
				t.Fatal(err)
			}
		}
		if len(route.Spec.Rules) != 2 || !isAppRootRedirectRule(&route.Spec.Rules[0], testAppRootPath) {
			t.Fatalf("regex must not alter the separate app-root redirect: %+v", route.Spec.Rules)
		}
		if *route.Spec.Rules[1].Matches[0].Path.Type != gatewayapi.PathMatchRegularExpression ||
			route.Spec.Rules[1].Filters[0].RequestRedirect == nil {
			t.Fatal("URL redirect must retain the requested regex matching on other rules")
		}
	}
}

func TestNGINXRedirectBackendProtocolOrderIndependent(t *testing.T) {
	for _, protocol := range []string{testRedirectBackendProtocolTLS, "GRPCS"} {
		for _, redirectFirst := range []bool{false, true} {
			provider, graph, gateway, route, ingress, _ := setupAnnotationHandlerInputs("", "")
			ingress.Annotations[AnnotationPermanentRedirect] = resources.NewIngressAnnotationContext(AnnotationPermanentRedirect, testRedirectURL)
			ingress.Annotations[AnnotationBackendProtocol] = resources.NewIngressAnnotationContext(AnnotationBackendProtocol, protocol)
			keys := []string{AnnotationBackendProtocol, AnnotationPermanentRedirect}
			if redirectFirst {
				keys = []string{AnnotationPermanentRedirect, AnnotationBackendProtocol}
			}
			for _, key := range keys {
				if err := provider.GetAnnotationHandlers()[key](graph, gateway, route, ingress, ingress.Annotations[key]); err != nil {
					t.Fatalf("%s redirect-first=%t: %v", protocol, redirectFirst, err)
				}
			}
			annotation := ingress.Annotations[AnnotationBackendProtocol]
			if len(graph.BackendTLSPolicies) != 0 || annotation.Status() != resources.MigrationStatusWarning ||
				!hasIssue(annotation, resources.IssueNGINXAnnotationIgnoredByRedirect) {
				t.Fatalf("redirect-only Ingress must not create a Service-scoped backend TLS policy: %+v", annotation)
			}
			if len(route.Spec.Rules[0].BackendRefs) == 0 {
				t.Fatal("backend removal must be deferred until all annotation handlers have run")
			}
		}
	}
}

func TestNGINXFromToWWWRedirectWithRejectedURLRedirect(t *testing.T) {
	ingress := testutil.MakeIngress("default", "www", testutil.IngressOptions{
		Host: testRedirectHost, Path: testPath, Service: testWWWBackend, ServicePortNumber: 80,
	}, AnnotationPermanentRedirect, "://invalid", AnnotationFromToWWWRedirect, annotationValueTrue)
	graph, ingressCtx := convertWWWIngresses(t, ingress)
	main, alias := wwwRoutes(t, graph, "www."+testRedirectHost)
	if len(main.Spec.Rules[0].Filters) != 0 || len(main.Spec.Rules[0].BackendRefs) != 1 ||
		!hasIssue(ingressCtx.Annotations[AnnotationPermanentRedirect], resources.IssueNGINXRedirectURLInvalid) {
		t.Fatalf("unrepresentable URL redirect must remain explicitly unsupported: %+v", main.Spec.Rules)
	}
	assertWWWAliasRoute(t, alias, testRedirectHost, "http")
}

func hasIssue(annotation *resources.IngressAnnotationContext, code resources.IssueCode) bool {
	for _, issue := range annotation.Issues {
		if issue.Code == code {
			return true
		}
	}
	return false
}

func TestParseRedirectTarget(t *testing.T) {
	for _, tt := range []struct{ target, path string }{
		{"https://example.com", "/"},
		{testRedirectURL, "/"},
		{"https://example.com/a%2Fb", "/a%2Fb"},
		{testNewPath, testNewPath},
		{"https://example.com:1/path", testPath},
		{"https://example.com:65535/path", testPath},
	} {
		t.Run(tt.target, func(t *testing.T) {
			redirect, err := parseRedirectTarget(tt.target)
			if err != nil {
				t.Fatal(err)
			}
			if redirect.Path == nil || *redirect.Path.ReplaceFullPath != tt.path {
				t.Fatalf("expected full path %s, got %+v", tt.path, redirect)
			}
		})
	}
	for _, target := range []string{
		"https://example.com:0/", "https://example.com:65536/", "https://example.com:999999999999999999999/",
		"https://example.com:/", "https://example.com:abc/", "https://example.com/?", "https://example.com/#fragment",
		"https://user:password@example.com/", "https://example.com/$request_uri", "ftp://example.com/", "https:///path",
		"https://10.0.0.1/path", "http://192.168.1.1", "https://[::1]/path",
	} {
		t.Run("invalid "+target, func(t *testing.T) {
			if _, err := parseRedirectTarget(target); err == nil {
				t.Fatal("expected an explicit unrepresentable target error")
			}
		})
	}
}

func TestNGINXHandleFromToWWWRedirect(t *testing.T) {
	for _, tt := range []struct {
		name, host, alias string
	}{
		{"bare host", testRedirectHost, "www." + testRedirectHost},
		{"www host", "www." + testRedirectHost, testRedirectHost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ingress := testutil.MakeIngress("default", "www", testutil.IngressOptions{
				Host: tt.host, Path: testPath, Service: testWWWBackend, ServicePortNumber: 80,
			}, AnnotationFromToWWWRedirect, annotationValueTrue)
			graph, ingressCtx := convertWWWIngresses(t, ingress)
			main, alias := wwwRoutes(t, graph, tt.alias)
			if len(main.Spec.Rules) != 1 || len(main.Spec.Rules[0].Filters) != 0 || len(main.Spec.Rules[0].BackendRefs) != 1 {
				t.Fatalf("the Ingress host must keep serving traffic: %+v", main.Spec.Rules)
			}
			assertWWWAliasRoute(t, alias, tt.host, "http")
			if status := ingressCtx.Annotations[AnnotationFromToWWWRedirect].Status(); status != resources.MigrationStatusCompleted {
				t.Fatalf("expected Completed, got %s", status)
			}
		})
	}
}

func TestNGINXFromToWWWRedirectTLS(t *testing.T) {
	ingress := testutil.MakeIngress("default", "www", testutil.IngressOptions{
		Host: testRedirectHost, Path: testPath, Service: testWWWBackend, ServicePortNumber: 80,
	}, AnnotationFromToWWWRedirect, annotationValueTrue)
	ingress.Spec.TLS = []networking_v1.IngressTLS{{Hosts: []string{testRedirectHost}, SecretName: "tls-cert"}}
	graph, _ := convertWWWIngresses(t, ingress)
	_, alias := wwwRoutes(t, graph, "www."+testRedirectHost)
	assertWWWAliasRoute(t, alias, testRedirectHost, "https-www-example-com")
	for _, listener := range graph.Gateway.Spec.Listeners {
		if listener.Name == "https-www-example-com" {
			if ptr.Deref(listener.Hostname, "") != "www."+testRedirectHost || listener.TLS == nil ||
				len(listener.TLS.CertificateRefs) != 1 || listener.TLS.CertificateRefs[0].Name != "tls-cert" {
				t.Fatalf("alias HTTPS listener must reuse the host certificate: %+v", listener)
			}
			return
		}
	}
	t.Fatalf("missing alias HTTPS listener: %+v", graph.Gateway.Spec.Listeners)
}

func TestNGINXFromToWWWRedirectWithAppRootAndURLRedirect(t *testing.T) {
	ingress := testutil.MakeIngress("default", "www", testutil.IngressOptions{
		Host: testRedirectHost, Path: testPath, Service: testWWWBackend, ServicePortNumber: 80,
	}, AnnotationFromToWWWRedirect, annotationValueTrue, AnnotationAppRoot, testAppRootPath,
		AnnotationPermanentRedirect, "https://destination.example.com/")
	graph, _ := convertWWWIngresses(t, ingress)
	main, alias := wwwRoutes(t, graph, "www."+testRedirectHost)
	if len(main.Spec.Rules) != 2 {
		t.Fatalf("expected app-root and URL redirect rules, got %+v", main.Spec.Rules)
	}
	for _, rule := range main.Spec.Rules {
		redirect := rule.Filters[0].RequestRedirect
		if redirect.Hostname != nil && *redirect.Hostname != "destination.example.com" {
			t.Fatalf("www redirect must not modify the Ingress host route: %+v", redirect)
		}
	}
	assertWWWAliasRoute(t, alias, testRedirectHost, "http")
}

func TestNGINXFromToWWWRedirectNotApplied(t *testing.T) {
	for _, tt := range []struct {
		name, value, host string
		aliasIngress      bool
		status            resources.MigrationStatus
		issue             resources.IssueCode
	}{
		{name: "disabled", value: "false", host: testRedirectHost, status: resources.MigrationStatusIgnored},
		{name: "wildcard host", value: annotationValueTrue, host: "*." + testRedirectHost,
			status: resources.MigrationStatusNotSupported, issue: resources.IssueNGINXFromToWWWRedirectNoHost},
		{name: "alias defined", value: annotationValueTrue, host: testRedirectHost, aliasIngress: true,
			status: resources.MigrationStatusWarning, issue: resources.IssueNGINXFromToWWWRedirectAliasDefined},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ingresses := []networking_v1.Ingress{testutil.MakeIngress("default", "www", testutil.IngressOptions{
				Host: tt.host, Path: testPath, Service: testWWWBackend, ServicePortNumber: 80,
			}, AnnotationFromToWWWRedirect, tt.value)}
			if tt.aliasIngress {
				ingresses = append(ingresses, testutil.MakeIngress("default", "alias", testutil.IngressOptions{
					Host: "www." + testRedirectHost, Path: testPath, Service: testWWWBackend, ServicePortNumber: 80,
				}))
			}
			graph, ingressCtx := convertWWWIngresses(t, ingresses...)
			if len(graph.HTTPRoutes) != len(ingresses) {
				t.Fatalf("no alias redirect route expected, got %d routes", len(graph.HTTPRoutes))
			}
			annotation := ingressCtx.Annotations[AnnotationFromToWWWRedirect]
			if annotation.Status() != tt.status || (tt.issue != 0 && !hasIssue(annotation, tt.issue)) {
				t.Fatalf("expected %s with issue %d, got %+v", tt.status, tt.issue, annotation)
			}
		})
	}
}

func TestNGINXFromToWWWRedirectNoHost(t *testing.T) {
	provider, graph, gateway, route, _, annotation := setupAnnotationHandlerInputs(AnnotationFromToWWWRedirect, annotationValueTrue)
	ingress := resources.NewIngressContext(testutil.MakeIngress("default", "ingress", testutil.IngressOptions{}))
	if err := provider.handleFromToWWWRedirect(graph, gateway, route, ingress, annotation); err != nil {
		t.Fatal(err)
	}
	if annotation.Status() != resources.MigrationStatusNotSupported || len(graph.HTTPRoutes) != 0 {
		t.Fatalf("expected NotSupported without routes, got %+v", annotation)
	}
}

// convertWWWIngresses converts the Ingresses and returns the context of the first one.
func convertWWWIngresses(t *testing.T, ingresses ...networking_v1.Ingress) (resources.AGCResourceGraph, *resources.IngressContext) {
	t.Helper()
	input := resources.NewAGICResources(ingresses, nil)
	graph, err := conversion.Convert(input, conversion.Options{Provider: NewProvider(input)})
	if err != nil {
		t.Fatal(err)
	}
	return graph, input.IngressContexts[types.NamespacedName{Namespace: ingresses[0].Namespace, Name: ingresses[0].Name}]
}

func wwwRoutes(t *testing.T, graph resources.AGCResourceGraph, alias string) (main, aliasRoute *gatewayapi.HTTPRoute) {
	t.Helper()
	if len(graph.HTTPRoutes) != 2 {
		t.Fatalf("expected the Ingress host route and the alias route, got %d routes", len(graph.HTTPRoutes))
	}
	for _, route := range graph.HTTPRoutes {
		if len(route.Spec.Hostnames) == 1 && string(route.Spec.Hostnames[0]) == alias {
			aliasRoute = route
		} else {
			main = route
		}
	}
	if aliasRoute == nil {
		t.Fatalf("missing alias route for %s", alias)
	}
	return main, aliasRoute
}

func assertWWWAliasRoute(t *testing.T, route *gatewayapi.HTTPRoute, host string, section gatewayapi.SectionName) {
	t.Helper()
	if len(route.Spec.ParentRefs) != 1 || ptr.Deref(route.Spec.ParentRefs[0].SectionName, "") != section {
		t.Fatalf("expected alias route on listener %s: %+v", section, route.Spec.ParentRefs)
	}
	if len(route.Spec.Rules) != 1 || len(route.Spec.Rules[0].BackendRefs) != 0 || len(route.Spec.Rules[0].Filters) != 1 {
		t.Fatalf("alias route must only redirect: %+v", route.Spec.Rules)
	}
	match := route.Spec.Rules[0].Matches[0].Path
	redirect := route.Spec.Rules[0].Filters[0].RequestRedirect
	if ptr.Deref(match.Type, "") != gatewayapi.PathMatchPathPrefix || ptr.Deref(match.Value, "") != "/" ||
		redirect == nil || ptr.Deref(redirect.Hostname, "") != gatewayapi.PreciseHostname(host) ||
		ptr.Deref(redirect.StatusCode, 0) != 308 || redirect.Scheme != nil || redirect.Path != nil || redirect.Port != nil {
		t.Fatalf("alias route must redirect every path to %s with 308: %+v", host, route.Spec.Rules[0])
	}
}
