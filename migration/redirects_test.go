package migration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/utils/ptr"
	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/aggregation"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/nginx"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/output"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testRedirectPath    = "/old"
	testRedirectAppRoot = "/app"
	testRedirectBackend = "backend"
)

func TestRedirectStatusCodesMigrateFiles(t *testing.T) {
	for _, temporal := range []bool{false, true} {
		targetKey, codeKey := nginx.AnnotationPermanentRedirect, nginx.AnnotationPermanentRedirectCode
		if temporal {
			targetKey, codeKey = nginx.AnnotationTemporalRedirect, nginx.AnnotationTemporalRedirectCode
		}
		for _, code := range []int{301, 302, 303, 307, 308} {
			if temporal && code == 308 {
				continue
			}
			t.Run(fmt.Sprintf("%s/%d", targetKey, code), func(t *testing.T) {
				ingress := testutil.MakeIngress("apps", "redirect", testutil.IngressOptions{
					Host: "redirect.example.com", Path: testRedirectPath, Service: testRedirectBackend, ServicePortNumber: 80,
				}, targetKey, "https://destination.example.com/", codeKey, fmt.Sprint(code))
				ingress.Spec.IngressClassName = ptr.To(testIngressClassName)
				ingress.Spec.Rules[0].HTTP.Paths = append(ingress.Spec.Rules[0].HTTP.Paths, ingress.Spec.Rules[0].HTTP.Paths[0])
				data, err := yaml.Marshal(ingress)
				if err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				input := filepath.Join(dir, "ingress.yaml")
				if err := os.WriteFile(input, data, 0600); err != nil {
					t.Fatal(err)
				}
				graph, report, err := MigrateFiles(t.Context(), Options{
					ProviderName: ProviderNameNGINX,
					Aggregation:  aggregation.Options{IngressClassName: testIngressClassName},
					Conversion:   conversion.Options{BYOResourceID: "test-agc"},
				}, input)
				if err != nil {
					t.Fatal(err)
				}
				if len(graph.HTTPRoutes) != 1 || len(report.AGCResources.HTTPRoutes) != 1 {
					t.Fatal("expected exactly one migrated HTTPRoute")
				}
				if len(report.AGICResources.Ingresses) != 1 ||
					len(report.AGICResources.Ingresses[0].MigratedIngressResources.HTTPRoutes) != 1 ||
					len(report.AGICResources.Ingresses[0].Annotations.Warnings) != 2 {
					t.Fatalf("expected deduplicated route and query-string warnings for both annotations: %+v", report.AGICResources)
				}
				outputDir := filepath.Join(dir, "output")
				if err := output.Write(output.Options{OutputDir: outputDir}, report, graph); err != nil {
					t.Fatal(err)
				}
				for _, route := range graph.HTTPRoutes {
					assertSerializedRedirectRoute(t, filepath.Join(outputDir, fmt.Sprintf("httproute-%s-%s.yaml", route.Namespace, route.Name)), code)
				}
			})
		}
	}
}

func TestRedirectWithBackendProtocolAndRewrites(t *testing.T) {
	for _, targetKey := range []string{nginx.AnnotationPermanentRedirect, nginx.AnnotationTemporalRedirect} {
		wantCode := 301
		if targetKey == nginx.AnnotationTemporalRedirect {
			wantCode = 302
		}
		for _, appRoot := range []bool{false, true} {
			for iteration := range 20 {
				ingress := testutil.MakeIngress("apps", "redirect", testutil.IngressOptions{
					Host: "redirect.example.com", Path: testRedirectPath, Service: testRedirectBackend, ServicePortNumber: 443,
				}, targetKey, "https://destination.example.com/",
					nginx.AnnotationBackendProtocol, "HTTPS",
					nginx.AnnotationRewriteTarget, "/ignored",
					nginx.AnnotationUpstreamVhost, "backend.example.com")
				if appRoot {
					ingress.Annotations[nginx.AnnotationAppRoot] = testRedirectAppRoot
				}
				input := resources.NewAGICResources([]networking_v1.Ingress{ingress}, nil)
				graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
				if err != nil {
					t.Fatal(err)
				}
				if len(graph.HTTPRoutes) != 1 || len(graph.BackendTLSPolicies) != 0 {
					t.Fatalf("iteration %d: redirect-only Ingress must not create backend policies: %+v", iteration, graph)
				}
				for _, route := range graph.HTTPRoutes {
					assertRedirectRulesWithAppRoot(t, route.Spec.Rules, appRoot, wantCode)
				}
				reportIngress := report.AGICResources.Ingresses[0]
				if len(reportIngress.Annotations.Failed) != 0 || len(reportIngress.Annotations.Unsupported) != 0 ||
					len(reportIngress.Annotations.Warnings) != 4 {
					t.Fatalf("iteration %d: expected only redirect and ignored-setting warnings: %+v", iteration, reportIngress)
				}
				for _, ctx := range input.IngressContexts {
					if ctx.Annotations[nginx.AnnotationBackendProtocol].Status() != resources.MigrationStatusWarning {
						t.Fatalf("backend protocol must be ignored independently of handler order: %+v", ctx)
					}
				}
			}
		}
	}
}

func assertRedirectRulesWithAppRoot(t *testing.T, rules []gatewayapi.HTTPRouteRule, appRoot bool, wantCode int) {
	t.Helper()
	wantRules := 1
	if appRoot {
		wantRules++
	}
	if len(rules) != wantRules {
		t.Fatalf("expected %d rules, got %d", wantRules, len(rules))
	}
	for i, rule := range rules {
		if len(rule.BackendRefs) != 0 || len(rule.Filters) != 1 ||
			rule.Filters[0].Type != gatewayapi.HTTPRouteFilterRequestRedirect || rule.Filters[0].RequestRedirect == nil {
			t.Fatalf("redirect must not rewrite or forward traffic: %+v", rule)
		}
		redirect := rule.Filters[0].RequestRedirect
		if appRoot && i == 0 {
			if ptr.Deref(rule.Matches[0].Path.Type, "") != gatewayapi.PathMatchExact ||
				ptr.Deref(rule.Matches[0].Path.Value, "") != "/" || redirect.Path == nil ||
				ptr.Deref(redirect.Path.ReplaceFullPath, "") != testRedirectAppRoot ||
				ptr.Deref(redirect.StatusCode, 0) != 302 || redirect.Hostname != nil || redirect.Scheme != nil {
				t.Fatalf("app-root must retain its separate root redirect: %+v", rule)
			}
		} else if ptr.Deref(rule.Matches[0].Path.Value, "") != testRedirectPath ||
			ptr.Deref(redirect.Hostname, "") != "destination.example.com" ||
			ptr.Deref(redirect.StatusCode, 0) != wantCode {
			t.Fatalf("URL redirect or original path match was lost: %+v", rule)
		}
	}
}

func assertSerializedRedirectRoute(t *testing.T, path string, code int) {
	t.Helper()
	written, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	var decoded gatewayapi.HTTPRoute
	if err := yaml.Unmarshal(written, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Spec.Rules) != 2 {
		t.Fatal("redirect rule coverage changed")
	}
	for _, rule := range decoded.Spec.Rules {
		if len(rule.BackendRefs) != 0 || len(rule.Filters) != 1 {
			t.Fatalf("serialized redirect has invalid forwarding configuration: %+v", rule)
		}
		redirect := rule.Filters[0].RequestRedirect
		if redirect == nil || redirect.StatusCode == nil || *redirect.StatusCode != code ||
			redirect.Path == nil || *redirect.Path.ReplaceFullPath != "/" ||
			redirect.Hostname == nil || *redirect.Hostname != "destination.example.com" {
			t.Fatalf("serialized redirect changed code/target: %+v", redirect)
		}
		if rule.Matches[0].Path == nil || *rule.Matches[0].Path.Value != testRedirectPath {
			t.Fatal("original ingress match changed")
		}
	}
}
