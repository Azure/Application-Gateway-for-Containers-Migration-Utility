package conversion

import (
	"time"

	"k8s.io/utils/ptr"
	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"
)

// MaxRequestTimeout is the largest whole-second duration representable as a Gateway API Duration
// (at most 5 digits per unit, so 99999h59m59s).
const MaxRequestTimeout = 99999*time.Hour + 59*time.Minute + 59*time.Second

// SetRequestTimeout records a request timeout that is applied to every rule of the route
// after all annotation handlers have run.
func (h *HTTPRouteContext) SetRequestTimeout(timeout time.Duration) {
	h.requestTimeout = ptr.To(timeout)
}

// ApplyRequestTimeout applies the recorded request timeout, if any, to every rule of the route.
func (h *HTTPRouteContext) ApplyRequestTimeout() {
	if h.requestTimeout == nil {
		return
	}

	SetRequestTimeout(h.HTTPRoute, *h.requestTimeout)
}

func SetRequestTimeout(route *gatewayapi.HTTPRoute, timeout time.Duration) {
	for i := range route.Spec.Rules {
		if route.Spec.Rules[i].Timeouts == nil {
			route.Spec.Rules[i].Timeouts = &gatewayapi.HTTPRouteTimeouts{}
		}
		route.Spec.Rules[i].Timeouts.Request = ptr.To(gatewayapi.Duration(timeout.String()))
	}
}
