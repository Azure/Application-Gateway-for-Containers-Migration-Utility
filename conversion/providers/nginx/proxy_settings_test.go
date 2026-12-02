package nginx

import (
	"regexp"
	"testing"
	"time"

	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

func TestNGINXHandleLoadBalanceRoundRobin(t *testing.T) {
	provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
		AnnotationLoadBalance, "round_robin",
	)

	err := provider.handleLoadBalance(graph, gwCtx, routeCtx, nil, annotationCtx)
	if err != nil {
		t.Errorf("handleLoadBalance returned error: %v", err)
	}

	if annotationCtx.Status() != resources.MigrationStatusIgnored {
		t.Errorf("expected status Ignored for round_robin, got %s", annotationCtx.Status())
	}
}

func TestNGINXHandleLoadBalanceUnsupported(t *testing.T) {
	provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
		AnnotationLoadBalance, "ip_hash",
	)

	err := provider.handleLoadBalance(graph, gwCtx, routeCtx, nil, annotationCtx)
	if err != nil {
		t.Errorf("handleLoadBalance returned error: %v", err)
	}

	if annotationCtx.Status() != resources.MigrationStatusNotSupported {
		t.Errorf("expected status NotSupported for ip_hash, got %s", annotationCtx.Status())
	}
}

var gatewayDurationPattern = regexp.MustCompile(`^([0-9]{1,5}(h|m|s|ms)){1,4}$`)

func TestNGINXHandleProxyReadTimeout(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		seconds int
	}{
		{"seconds with s suffix", "120s", 120},
		{"seconds without suffix", "60", 60},
		{"minutes with m suffix", "2m", 120},
		{"disabled timeout", "0", 0},
		{"maximum seconds", "359999999", 359999999},
		{"maximum seconds with s suffix", "359999999s", 359999999},
		{"maximum minutes", "5999999m", 359999940},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
				AnnotationProxyReadTimeout, tc.value,
			)
			routeCtx.Spec.Rules = []gatewayapi.HTTPRouteRule{{}, {}}

			err := provider.handleProxyReadTimeout(graph, gwCtx, routeCtx, nil, annotationCtx)
			if err != nil {
				t.Errorf("handleProxyReadTimeout returned error: %v", err)
			}
			routeCtx.ApplyRequestTimeout()

			if len(graph.RoutePolicies) != 0 {
				t.Fatal("timeout must not create a RoutePolicy")
			}
			want := (time.Duration(tc.seconds) * time.Second).String()
			for _, rule := range routeCtx.Spec.Rules {
				if rule.Timeouts == nil || rule.Timeouts.Request == nil || string(*rule.Timeouts.Request) != want || !gatewayDurationPattern.MatchString(want) {
					t.Fatalf("expected request timeout %s, got %+v", want, rule.Timeouts)
				}
			}
			if !annotationCtx.DestinationResources.Has(resources.NewK8sResourceID(routeCtx.HTTPRoute)) {
				t.Fatal("expected HTTPRoute destination")
			}
			if annotationCtx.Status() != resources.MigrationStatusWarning {
				t.Fatal("expected warning for read-idle versus whole-request timeout semantics")
			}
		})
	}
}

func TestNGINXHandleProxyConnectTimeout(t *testing.T) {
	provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
		AnnotationProxyConnectTimeout, "30s",
	)

	err := provider.handleProxyConnectTimeout(graph, gwCtx, routeCtx, nil, annotationCtx)
	if err != nil {
		t.Errorf("handleProxyConnectTimeout returned error: %v", err)
	}

	// Connect timeout is not directly supported in AGC, should return warning
	if annotationCtx.Status() != resources.MigrationStatusWarning {
		t.Errorf("expected status Warning, got %s", annotationCtx.Status())
	}

	if len(annotationCtx.Issues) == 0 {
		t.Error("expected issues to be registered for partial support")
	}
}

func TestNGINXHandleProxySendTimeout(t *testing.T) {
	provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
		AnnotationProxySendTimeout, "30s",
	)

	err := provider.handleProxySendTimeout(graph, gwCtx, routeCtx, nil, annotationCtx)
	if err != nil {
		t.Errorf("handleProxySendTimeout returned error: %v", err)
	}

	// Send timeout is not directly supported in AGC, should return warning
	if annotationCtx.Status() != resources.MigrationStatusWarning {
		t.Errorf("expected status Warning, got %s", annotationCtx.Status())
	}

	if len(annotationCtx.Issues) == 0 {
		t.Error("expected issues to be registered for partial support")
	}
}

func TestNGINXHandleProxyBodySize(t *testing.T) {
	provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
		AnnotationProxyBodySize, "100m",
	)

	err := provider.handleProxyBodySize(graph, gwCtx, routeCtx, nil, annotationCtx)
	if err != nil {
		t.Errorf("handleProxyBodySize returned error: %v", err)
	}

	// Body size is not fully supported in AGC, should return warning
	if annotationCtx.Status() != resources.MigrationStatusWarning {
		t.Errorf("expected status Warning, got %s", annotationCtx.Status())
	}

	if len(annotationCtx.Issues) == 0 {
		t.Error("expected issues to be registered")
	}
}

func TestNGINXHandleProxyBuffering(t *testing.T) {
	provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
		AnnotationProxyBuffering, "on",
	)

	err := provider.handleProxyBuffering(graph, gwCtx, routeCtx, nil, annotationCtx)
	if err != nil {
		t.Errorf("handleProxyBuffering returned error: %v", err)
	}

	// Buffering is not fully supported in AGC, should return warning
	if annotationCtx.Status() != resources.MigrationStatusWarning {
		t.Errorf("expected status Warning, got %s", annotationCtx.Status())
	}

	if len(annotationCtx.Issues) == 0 {
		t.Error("expected issues to be registered")
	}
}

func TestNGINXHandleProxyReadTimeoutInvalid(t *testing.T) {
	for _, value := range []string{"invalid", "", "-1", "-1s", "1.5", "360000000", "360000000s", "6000000m", "18446744073709551616"} {
		t.Run(value, func(t *testing.T) {
			provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
				AnnotationProxyReadTimeout, value,
			)
			routeCtx.Spec.Rules = []gatewayapi.HTTPRouteRule{{}}

			err := provider.handleProxyReadTimeout(graph, gwCtx, routeCtx, nil, annotationCtx)
			if err == nil {
				t.Error("expected error for invalid timeout value")
			}
			routeCtx.ApplyRequestTimeout()

			if len(annotationCtx.Issues) == 0 {
				t.Error("expected issue to be registered for invalid value")
			}
			if annotationCtx.Status() != resources.MigrationStatusError || routeCtx.Spec.Rules[0].Timeouts != nil || len(graph.RoutePolicies) != 0 {
				t.Fatal("invalid timeout must not generate timeout configuration")
			}
		})
	}
}

func TestNGINXHandleUpstreamVhostEmpty(t *testing.T) {
	provider, graph, gwCtx, routeCtx, _, annotationCtx := setupAnnotationHandlerInputs(
		AnnotationUpstreamVhost, "",
	)

	err := provider.handleUpstreamVhost(graph, gwCtx, routeCtx, nil, annotationCtx)
	if err != nil {
		t.Errorf("handleUpstreamVhost returned error: %v", err)
	}

	// Empty value should be ignored
	if annotationCtx.Status() != resources.MigrationStatusIgnored {
		t.Errorf("expected status Ignored for empty value, got %s", annotationCtx.Status())
	}
}
