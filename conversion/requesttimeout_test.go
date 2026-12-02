package conversion

import (
	"testing"
	"time"

	"k8s.io/utils/ptr"
	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"
)

func TestSetRequestTimeout(t *testing.T) {
	for _, timeout := range []time.Duration{0, 30 * time.Second, 1337 * time.Second} {
		t.Run(timeout.String(), func(t *testing.T) {
			route := &gatewayapi.HTTPRoute{Spec: gatewayapi.HTTPRouteSpec{
				Rules: []gatewayapi.HTTPRouteRule{
					{},
					{Timeouts: &gatewayapi.HTTPRouteTimeouts{BackendRequest: ptr.To(gatewayapi.Duration("5s"))}},
				},
			}}
			SetRequestTimeout(route, timeout)
			for i, rule := range route.Spec.Rules {
				if rule.Timeouts == nil || rule.Timeouts.Request == nil || string(*rule.Timeouts.Request) != timeout.String() {
					t.Fatalf("rule %d: unexpected request timeout: %+v", i, rule.Timeouts)
				}
			}
			if *route.Spec.Rules[1].Timeouts.BackendRequest != "5s" {
				t.Fatal("backend request timeout was overwritten")
			}
		})
	}
}

func TestHTTPRouteContextApplyRequestTimeout(t *testing.T) {
	route := &gatewayapi.HTTPRoute{Spec: gatewayapi.HTTPRouteSpec{Rules: []gatewayapi.HTTPRouteRule{{}}}}
	routeCtx := NewHTTPRouteContext(route)
	routeCtx.ApplyRequestTimeout()
	if route.Spec.Rules[0].Timeouts != nil {
		t.Fatal("no timeout must be applied when none was recorded")
	}

	routeCtx.SetRequestTimeout(30 * time.Second)
	route.Spec.Rules = append([]gatewayapi.HTTPRouteRule{{}}, route.Spec.Rules...)
	routeCtx.ApplyRequestTimeout()
	for i, rule := range route.Spec.Rules {
		if rule.Timeouts == nil || rule.Timeouts.Request == nil || *rule.Timeouts.Request != "30s" {
			t.Fatalf("rule %d: expected request timeout of 30s, got %+v", i, rule.Timeouts)
		}
	}
}

func TestMaxRequestTimeoutIsGatewayDuration(t *testing.T) {
	if got := MaxRequestTimeout.String(); got != "99999h59m59s" {
		t.Fatalf("unexpected maximum request timeout %s", got)
	}
	if got := (MaxRequestTimeout + time.Second).String(); got != "100000h0m0s" {
		t.Fatalf("unexpected duration %s", got)
	}
}
