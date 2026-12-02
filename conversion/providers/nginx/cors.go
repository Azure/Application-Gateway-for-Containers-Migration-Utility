package nginx

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const (
	defaultCORSMethods = "GET, PUT, POST, DELETE, PATCH, OPTIONS"
	defaultCORSHeaders = "DNT,Keep-Alive,User-Agent,X-Requested-With,If-Modified-Since,Cache-Control,Content-Type,Range,Authorization"
)

var (
	corsExactOrigin = regexp.MustCompile(`^https?://[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*(?::([0-9]{1,5}))?$`)
	corsHeader      = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

var corsAnnotations = []string{
	AnnotationEnableCORS,
	AnnotationCORSAllowOrigin,
	AnnotationCORSAllowMethods,
	AnnotationCORSAllowHeaders,
	AnnotationCORSExposeHeaders,
	AnnotationCORSAllowCredentials,
	AnnotationCORSMaxAge,
}

func isCanaryIngress(ingress *networking_v1.Ingress) bool {
	canary, err := strconv.ParseBool(ingress.Annotations[AnnotationCanary])
	return err == nil && canary
}

func ingressHostPaths(ingress *networking_v1.Ingress) sets.Set[string] {
	result := sets.New[string]()
	for _, rule := range ingress.Spec.Rules {
		if rule.HTTP == nil {
			continue
		}
		for _, path := range rule.HTTP.Paths {
			result.Insert(rule.Host + "\x00" + path.Path)
		}
	}
	return result
}

// warnCanaryMainCORS warns when a canary Ingress without CORS annotations shares a host and path
// with a main Ingress that enables CORS: ingress-nginx applies the main Ingress's CORS settings
// to canary traffic, but the canary HTTPRoute gets no CORS filter.
func (p Provider) warnCanaryMainCORS(ingress *resources.IngressContext, annotation *resources.IngressAnnotationContext) {
	if !isCanaryIngress(&ingress.Ingress) ||
		slices.ContainsFunc(annotation.Issues, func(issue resources.Issue) bool {
			return issue.Code == resources.IssueNGINXCORSCanaryMainCORS
		}) {
		return
	}
	for _, key := range corsAnnotations {
		if _, ok := ingress.Ingress.Annotations[key]; ok {
			return
		}
	}
	canaryPaths := ingressHostPaths(&ingress.Ingress)
	var mains []string
	for _, candidate := range p.input.IngressContexts {
		main := &candidate.Ingress
		if main.Namespace != ingress.Ingress.Namespace || main.Name == ingress.Ingress.Name || isCanaryIngress(main) {
			continue
		}
		if enabled, err := strconv.ParseBool(main.Annotations[AnnotationEnableCORS]); err != nil || !enabled {
			continue
		}
		if ingressHostPaths(main).HasAny(canaryPaths.UnsortedList()...) {
			mains = append(mains, main.Namespace+"/"+main.Name)
		}
	}
	if len(mains) == 0 {
		return
	}
	slices.Sort(mains)
	names := strings.Join(mains, ", ")
	annotation.RegisterIssue(resources.NewIssue(resources.IssueNGINXCORSCanaryMainCORS,
		fmt.Errorf("main Ingress %s enables CORS; the canary HTTPRoute has no CORS filter", names)))
	if p.log != nil {
		p.log.Warn("canary Ingress inherits CORS from main Ingress in NGINX, but the canary HTTPRoute has no CORS filter",
			"canary", ingress.Ingress.Namespace+"/"+ingress.Ingress.Name, "main", names)
	}
}

func (Provider) handleCORS(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	route *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotation *resources.IngressAnnotationContext,
) error {
	fail := func(err error) error {
		annotation.RegisterIssue(resources.NewIssue(resources.IssueNGINXCORSNotRepresentable, err))
		return err
	}
	// ingress-nginx ignores CORS annotations on canary Ingresses; canary traffic uses the main Ingress's CORS settings.
	if setting, ok := ingress.Annotations[AnnotationCanary]; ok {
		if canary, err := strconv.ParseBool(setting.Value); err == nil && canary {
			annotation.SetStatus(resources.MigrationStatusIgnored)
			annotation.RegisterIssue(resources.NewIssue(resources.IssueNGINXCORSCanaryInherited, nil))
			return nil
		}
	}
	enabled := false
	if setting, ok := ingress.Annotations[AnnotationEnableCORS]; ok {
		var err error
		enabled, err = strconv.ParseBool(setting.Value)
		if err != nil {
			return fail(fmt.Errorf("%s must be a boolean: %w", AnnotationEnableCORS, err))
		}
	}
	if !enabled {
		annotation.SetStatus(resources.MigrationStatusIgnored)
		return nil
	}

	filter, credentialsDisabled, err := parseCORS(ingress)
	if err != nil {
		return fail(err)
	}
	if len(route.Spec.Rules) == 0 {
		return fail(fmt.Errorf("no HTTPRoute rules are available for CORS"))
	}
	for _, rule := range route.Spec.Rules {
		hasCORS := slices.ContainsFunc(rule.Filters, func(f gatewayapi_v1.HTTPRouteFilter) bool {
			return f.Type == gatewayapi_v1.HTTPRouteFilterCORS
		})
		if !hasCORS && len(rule.Filters) >= 16 {
			return fail(fmt.Errorf("adding CORS would exceed the HTTPRoute rule limit of 16 filters"))
		}
	}
	for i := range route.Spec.Rules {
		rule := &route.Spec.Rules[i]
		// Each annotation sees the complete group; replace rather than append on repeat.
		rule.Filters = slices.DeleteFunc(rule.Filters, func(f gatewayapi_v1.HTTPRouteFilter) bool {
			return f.Type == gatewayapi_v1.HTTPRouteFilterCORS
		})
		rule.Filters = append(rule.Filters, gatewayapi_v1.HTTPRouteFilter{
			Type: gatewayapi_v1.HTTPRouteFilterCORS,
			CORS: filter.DeepCopy(),
		})
	}
	annotation.AddDestination(resources.NewK8sResourceID(route.HTTPRoute))
	if slices.Contains(filter.AllowOrigins, gatewayapi_v1.CORSOrigin("*")) {
		annotation.RegisterIssue(resources.NewIssue(resources.IssueNGINXCORSWildcardOrigin, nil))
	}
	if credentialsDisabled {
		annotation.RegisterIssue(resources.NewIssue(resources.IssueNGINXCORSWildcardCredentials, nil))
	}
	return nil
}

// parseCORS also reports whether requested credentials were disabled because the only allowed origin is '*'.
func parseCORS(ingress *resources.IngressContext) (*gatewayapi_v1.HTTPCORSFilter, bool, error) {
	value := func(key, fallback string) string {
		if setting, ok := ingress.Annotations[key]; ok {
			return setting.Value
		}
		return fallback
	}
	credentials, err := strconv.ParseBool(value(AnnotationCORSAllowCredentials, "true"))
	if err != nil {
		return nil, false, fmt.Errorf("%s must be a boolean: %w", AnnotationCORSAllowCredentials, err)
	}
	maxAge, err := strconv.ParseInt(value(AnnotationCORSMaxAge, "1728000"), 10, 32)
	if err != nil || maxAge < 1 {
		return nil, false, fmt.Errorf("%s must be between 1 and 2147483647 seconds; AGC cannot represent zero/negative cache durations", AnnotationCORSMaxAge)
	}
	origins, err := corsList(value(AnnotationCORSAllowOrigin, "*"), 64, false)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", AnnotationCORSAllowOrigin, err)
	}
	filter := &gatewayapi_v1.HTTPCORSFilter{AllowCredentials: &credentials, MaxAge: int32(maxAge)}
	for _, origin := range origins {
		if origin != "*" {
			if strings.Contains(origin, "*") {
				return nil, false, fmt.Errorf("%s: subdomain wildcards are not migrated because AGC matches multiple DNS labels while NGINX matches one", AnnotationCORSAllowOrigin)
			}
			match := corsExactOrigin.FindStringSubmatch(origin)
			if len(origin) > 253 || match == nil {
				return nil, false, fmt.Errorf("%s: %q is not an AGC HTTP(S) origin without path, query, fragment or user info; null/custom schemes are unsupported", AnnotationCORSAllowOrigin, origin)
			}
			if match[1] != "" {
				port, _ := strconv.Atoi(match[1])
				if port < 1 || port > 65535 {
					return nil, false, fmt.Errorf("%s: origin port must be between 1 and 65535", AnnotationCORSAllowOrigin)
				}
			}
		}
		// Browser origins use lowercase hosts; NGINX origin matching is case-insensitive.
		normalized := gatewayapi_v1.CORSOrigin(strings.ToLower(origin))
		if !slices.Contains(filter.AllowOrigins, normalized) {
			filter.AllowOrigins = append(filter.AllowOrigins, normalized)
		}
	}
	methods, err := corsList(value(AnnotationCORSAllowMethods, defaultCORSMethods), 9, false)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", AnnotationCORSAllowMethods, err)
	}
	for _, method := range methods {
		switch method {
		case "GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH":
			filter.AllowMethods = append(filter.AllowMethods, gatewayapi_v1.HTTPMethodWithWildcard(method))
		default:
			return nil, false, fmt.Errorf("%s: method %q is unsupported; AGC requires an RFC 9110 method and NGINX does not support '*'", AnnotationCORSAllowMethods, method)
		}
	}
	headers, err := corsHeaders(value(AnnotationCORSAllowHeaders, defaultCORSHeaders), false)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", AnnotationCORSAllowHeaders, err)
	}
	filter.AllowHeaders = headers
	filter.ExposeHeaders, err = corsHeaders(value(AnnotationCORSExposeHeaders, ""), true)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", AnnotationCORSExposeHeaders, err)
	}
	// AGC would reflect any origin with credentials; NGINX sends a literal '*' that browsers reject for credentialed requests.
	credentialsDisabled := credentials && slices.Equal(filter.AllowOrigins, []gatewayapi_v1.CORSOrigin{"*"})
	if credentialsDisabled {
		*filter.AllowCredentials = false
	}
	return filter, credentialsDisabled, nil
}

func corsList(value string, limit int, allowEmpty bool) ([]string, error) {
	if value == "" && allowEmpty {
		return nil, nil
	}
	var result []string
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			return nil, fmt.Errorf("empty list items are not supported")
		}
		if !slices.Contains(result, item) {
			result = append(result, item)
		}
	}
	if len(result) > limit {
		return nil, fmt.Errorf("at most %d distinct values are supported", limit)
	}
	if slices.Contains(result, "*") && len(result) > 1 {
		return nil, fmt.Errorf("'*' cannot be combined with other values")
	}
	return result, nil
}

func corsHeaders(value string, expose bool) ([]gatewayapi_v1.HTTPHeaderName, error) {
	items, err := corsList(value, 64, expose)
	if err != nil {
		return nil, err
	}
	var headers []gatewayapi_v1.HTTPHeaderName
	for _, item := range items {
		if len(item) > 256 || (!corsHeader.MatchString(item) && (!expose || item != "*")) {
			return nil, fmt.Errorf("header %q cannot be migrated safely from NGINX", item)
		}
		if !slices.ContainsFunc(headers, func(header gatewayapi_v1.HTTPHeaderName) bool {
			return strings.EqualFold(string(header), item)
		}) {
			headers = append(headers, gatewayapi_v1.HTTPHeaderName(item))
		}
	}
	return headers, nil
}
