package nginx

import (
	"testing"

	networking "k8s.io/api/networking/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	timeoutTestHost    = "example.com"
	timeoutTestBackend = "backend"
)

func TestTimeoutWithSessionAffinity(t *testing.T) {
	ingress := testutil.MakeIngress("default", "timeouts", testutil.IngressOptions{
		Host: timeoutTestHost, Service: timeoutTestBackend, ServicePortNumber: 80,
	}, AnnotationProxyReadTimeout, "120", AnnotationAffinity, "cookie")
	ingress.Spec.Rules[0].HTTP.Paths = append(ingress.Spec.Rules[0].HTTP.Paths, ingress.Spec.Rules[0].HTTP.Paths[0])
	input := resources.NewAGICResources([]networking.Ingress{ingress}, nil)
	graph, err := conversion.Convert(input, conversion.Options{Provider: NewProvider(input)})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.HTTPRoutes) != 1 || len(graph.RoutePolicies) != 1 {
		t.Fatalf("expected one route and one affinity policy, got %d routes and %d policies", len(graph.HTTPRoutes), len(graph.RoutePolicies))
	}
	for _, route := range graph.HTTPRoutes {
		if len(route.Spec.Rules) != 2 {
			t.Fatalf("expected two route rules, got %d", len(route.Spec.Rules))
		}
		for _, rule := range route.Spec.Rules {
			if rule.Timeouts == nil || rule.Timeouts.Request == nil || *rule.Timeouts.Request != "2m0s" {
				t.Fatalf("expected request timeout of 2m0s, got %+v", rule.Timeouts)
			}
		}
	}
	for _, policy := range graph.RoutePolicies {
		if policy.Spec.Default.RouteTimeouts != nil || policy.Spec.Default.SessionAffinity == nil {
			t.Fatal("RoutePolicy must contain only session affinity, not timeouts")
		}
	}
	report, err := reporting.NewReport(input, graph, reporting.AGICResourcesSourceFiles, conversion.Options{})
	if err != nil {
		t.Fatal(err)
	}
	migrated := report.AGICResources.Ingresses[0]
	if len(migrated.MigratedIngressResources.HTTPRoutes) != 1 || len(migrated.Annotations.Warnings) != 1 {
		t.Fatalf("expected one route and an idle-timeout warning in report, got %+v", migrated)
	}
}

func TestTimeoutWithAppRootAppliesToEveryRule(t *testing.T) {
	ingress := testutil.MakeIngress("default", "app-root-timeout", testutil.IngressOptions{
		Host: timeoutTestHost, Service: timeoutTestBackend, ServicePortNumber: 80,
	}, AnnotationProxyReadTimeout, "120", AnnotationAppRoot, "/app")
	input := resources.NewAGICResources([]networking.Ingress{ingress}, nil)
	for i := range 100 {
		graph, err := conversion.Convert(input, conversion.Options{Provider: NewProvider(input)})
		if err != nil {
			t.Fatal(err)
		}
		if len(graph.HTTPRoutes) != 1 {
			t.Fatalf("iteration %d: expected one route, got %d", i, len(graph.HTTPRoutes))
		}
		for _, route := range graph.HTTPRoutes {
			if len(route.Spec.Rules) != 2 {
				t.Fatalf("iteration %d: expected app-root redirect rule and backend rule, got %d rules", i, len(route.Spec.Rules))
			}
			for j, rule := range route.Spec.Rules {
				if rule.Timeouts == nil || rule.Timeouts.Request == nil || *rule.Timeouts.Request != "2m0s" {
					t.Fatalf("iteration %d: rule %d: expected request timeout of 2m0s, got %+v", i, j, rule.Timeouts)
				}
			}
		}
	}
}
