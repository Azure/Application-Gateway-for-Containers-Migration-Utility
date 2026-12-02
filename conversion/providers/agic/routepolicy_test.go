package agic

import (
	"testing"

	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

func TestHandleRequestTimeout(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"1", "1s"},
		{"30", "30s"},
		{"86400", "24h0m0s"},
	} {
		t.Run("valid "+tc.value, func(t *testing.T) {
			provider, graph, gwCtx, routeCtx, ingressCtx, annoCtx := setupAnnotationHandlerInputs(AnnotationRequestTimeout, tc.value)
			routeCtx.Spec.Rules = []gatewayapi.HTTPRouteRule{{}, {}}
			if err := provider.handleRequestTimeout(graph, gwCtx, routeCtx, ingressCtx, annoCtx); err != nil {
				t.Fatal(err)
			}
			routeCtx.ApplyRequestTimeout()

			if len(graph.RoutePolicies) != 0 {
				t.Fatalf("expected no route policies, got %d", len(graph.RoutePolicies))
			}

			for _, rule := range routeCtx.Spec.Rules {
				if rule.Timeouts == nil || rule.Timeouts.Request == nil || string(*rule.Timeouts.Request) != tc.want {
					t.Fatalf("expected request timeout of %s, got %+v", tc.want, rule.Timeouts)
				}
			}
			if !annoCtx.DestinationResources.Has(resources.NewK8sResourceID(routeCtx.HTTPRoute)) {
				t.Fatal("expected HTTPRoute annotation destination")
			}
		})
	}

	t.Run("invalid timeout", func(t *testing.T) {
		provider, graph, gwCtx, routeCtx, ingressCtx, annoCtx := setupAnnotationHandlerInputs(AnnotationRequestTimeout, "not-a-number")
		if err := provider.handleRequestTimeout(graph, gwCtx, routeCtx, ingressCtx, annoCtx); err == nil {
			t.Fatal("expected an error but got nil")
		}

		if annoCtx.Status() != resources.MigrationStatusError {
			t.Fatalf("expected MigrationStatusError, got %v", annoCtx.Status())
		}
	})

	for _, value := range []string{"0", "86401", "-1", "1.5", "1s", "", "18446744073709551616"} {
		t.Run("invalid "+value, func(t *testing.T) {
			provider, graph, gwCtx, routeCtx, ingressCtx, annoCtx := setupAnnotationHandlerInputs(AnnotationRequestTimeout, value)
			routeCtx.Spec.Rules = []gatewayapi.HTTPRouteRule{{}}
			if err := provider.handleRequestTimeout(graph, gwCtx, routeCtx, ingressCtx, annoCtx); err == nil {
				t.Fatal("expected invalid timeout error")
			}
			routeCtx.ApplyRequestTimeout()
			if annoCtx.Status() != resources.MigrationStatusError || routeCtx.Spec.Rules[0].Timeouts != nil || len(graph.RoutePolicies) != 0 {
				t.Fatal("invalid timeout must be reported without generating timeout configuration")
			}
		})
	}
}

func TestHandleCookieBasedAffinity(t *testing.T) {
	t.Run("enabled", func(t *testing.T) {
		provider, graph, gwCtx, routeCtx, ingressCtx, annoCtx := setupAnnotationHandlerInputs(AnnotationCookieBasedAffinity, "true")
		if err := provider.handleCookieBasedAffinity(graph, gwCtx, routeCtx, ingressCtx, annoCtx); err != nil {
			t.Fatal(err)
		}

		if len(graph.RoutePolicies) != 1 {
			t.Fatalf("expected 1 route policy, got %d", len(graph.RoutePolicies))
		}

		for _, policy := range graph.RoutePolicies {
			if policy.Spec.Default == nil || policy.Spec.Default.SessionAffinity == nil {
				t.Fatal("expected SessionAffinity to be set")
			}
			if policy.Spec.Default.SessionAffinity.AffinityType != "managed-cookie" {
				t.Fatalf("expected AffinityType managed-cookie, got %v", policy.Spec.Default.SessionAffinity.AffinityType)
			}
		}
	})

	t.Run("disabled", func(t *testing.T) {
		provider, graph, gwCtx, routeCtx, ingressCtx, annoCtx := setupAnnotationHandlerInputs(AnnotationCookieBasedAffinity, "false")
		if err := provider.handleCookieBasedAffinity(graph, gwCtx, routeCtx, ingressCtx, annoCtx); err != nil {
			t.Fatal(err)
		}

		if len(graph.RoutePolicies) != 0 {
			t.Fatalf("expected 0 route policies, got %d", len(graph.RoutePolicies))
		}

		if annoCtx.Status() != resources.MigrationStatusCompleted {
			t.Fatalf("expected MigrationStatusCompleted, got %v", annoCtx.Status())
		}
	})

	t.Run("invalid value", func(t *testing.T) {
		provider, graph, gwCtx, routeCtx, ingressCtx, annoCtx := setupAnnotationHandlerInputs(AnnotationCookieBasedAffinity, "invalid")
		if err := provider.handleCookieBasedAffinity(graph, gwCtx, routeCtx, ingressCtx, annoCtx); err == nil {
			t.Fatal("expected an error but got nil")
		}

		if annoCtx.Status() != resources.MigrationStatusError {
			t.Fatalf("expected MigrationStatusError, got %v", annoCtx.Status())
		}
	})
}
