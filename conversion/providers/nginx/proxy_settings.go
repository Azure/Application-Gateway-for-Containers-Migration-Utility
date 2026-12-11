package nginx

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

// ========== Proxy Settings Handlers ==========

func (p Provider) handleProxyConnectTimeout(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	_ *conversion.HTTPRouteContext,
	_ *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	// AGC doesn't have connect timeout - only route timeout
	annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXProxySettingsPartialSupport, nil))
	annotationCtx.SetStatus(resources.MigrationStatusWarning)

	return nil
}

func (p Provider) handleProxySendTimeout(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	_ *conversion.HTTPRouteContext,
	_ *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	// AGC doesn't have send timeout - only route timeout
	annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXProxySettingsPartialSupport, nil))
	annotationCtx.SetStatus(resources.MigrationStatusWarning)

	return nil
}

var proxyReadTimeoutPattern = regexp.MustCompile(`^[0-9]+[sm]?$`)

func (p Provider) handleProxyReadTimeout(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	_ *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	value := annotationCtx.Value
	if !proxyReadTimeoutPattern.MatchString(value) {
		err := fmt.Errorf("invalid proxy-read-timeout %q: expected non-negative integer seconds, optionally suffixed with s or m", value)
		annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueInvalidAnnotationValue, err))
		return err
	}

	unit := time.Second
	digits := value
	switch value[len(value)-1] {
	case 's':
		digits = value[:len(value)-1]
	case 'm':
		unit = time.Minute
		digits = value[:len(value)-1]
	}

	maxValue := uint64(conversion.MaxRequestTimeout / unit)
	n, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || n > maxValue {
		err := fmt.Errorf(
			"invalid proxy-read-timeout %q: must not exceed %d seconds",
			value, uint64(conversion.MaxRequestTimeout/time.Second),
		)
		annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueInvalidAnnotationValue, err))
		return err
	}

	routeCtx.SetRequestTimeout(time.Duration(n) * unit)
	annotationCtx.AddDestination(resources.NewK8sResourceID(routeCtx.HTTPRoute))
	annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXReadTimeoutSemantics, nil))

	return nil
}

func (p Provider) handleProxyBodySize(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	_ *conversion.HTTPRouteContext,
	_ *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	// AGC doesn't have direct support for request body size limits
	annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXProxySettingsPartialSupport, nil))
	annotationCtx.SetStatus(resources.MigrationStatusNotSupported)

	return nil
}

func (p Provider) handleProxyBuffering(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	_ *conversion.HTTPRouteContext,
	_ *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	// AGC doesn't have direct support for proxy buffering settings
	annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXProxySettingsPartialSupport, nil))
	annotationCtx.SetStatus(resources.MigrationStatusNotSupported)

	return nil
}

// ========== Load Balancing Handlers ==========

// handleLoadBalance handles the load-balance annotation.
// AGC uses round-robin by default, so if the annotation is set to round_robin,
// we can safely ignore it. Other algorithms are not supported.
func (p Provider) handleLoadBalance(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	_ *conversion.HTTPRouteContext,
	_ *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	algorithm := strings.ToLower(strings.TrimSpace(annotationCtx.Value))

	// round_robin is the default in AGC, so we can safely ignore this annotation
	if algorithm == "round_robin" {
		p.log.Info("Load balance algorithm 'round_robin' is the default in AGC; annotation ignored")
		annotationCtx.SetStatus(resources.MigrationStatusIgnored)

		return nil
	}

	// Other algorithms are not supported
	annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXLoadBalanceNotSupported, nil))
	annotationCtx.SetStatus(resources.MigrationStatusNotSupported)

	return nil
}

// handleUpstreamVhost handles the upstream-vhost annotation.
// This sets the Host header sent to the backend, which maps to Gateway API's
// URLRewrite filter with Hostname field.
func (p Provider) handleUpstreamVhost(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	if ignoreAnnotationForURLRedirect(ingress, annotationCtx) {
		return nil
	}

	hostname := strings.TrimSpace(annotationCtx.Value)
	if hostname == "" {
		annotationCtx.SetStatus(resources.MigrationStatusIgnored)
		return nil
	}

	// Use URLRewrite filter to set the Host header to the backend
	insertHostRewrite := func(filter gatewayapi_v1.HTTPRouteFilter) gatewayapi_v1.HTTPRouteFilter {
		if filter.URLRewrite == nil {
			filter.URLRewrite = &gatewayapi_v1.HTTPURLRewriteFilter{}
		}

		hostnameValue := gatewayapi_v1.PreciseHostname(hostname)
		filter.URLRewrite.Hostname = &hostnameValue

		return filter
	}

	InsertOrModifyHTTPRouteFilter(routeCtx, gatewayapi_v1.HTTPRouteFilterURLRewrite, insertHostRewrite)
	annotationCtx.SetStatus(resources.MigrationStatusCompleted)

	return nil
}
