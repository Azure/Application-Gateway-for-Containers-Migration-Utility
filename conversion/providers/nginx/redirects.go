package nginx

import (
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/kubernetes-sigs/ingress2gateway/pkg/i2gw/providers/common"
	networking_v1 "k8s.io/api/networking/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
)

func (p Provider) handlePermanentRedirect(
	output resources.AGCResourceGraph,
	gateway *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	return p.handleRedirectAnnotations(output, gateway, routeCtx, ingress, annotationCtx)
}

func (p Provider) handlePermanentRedirectCode(
	output resources.AGCResourceGraph,
	gateway *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	return p.handleRedirectAnnotations(output, gateway, routeCtx, ingress, annotationCtx)
}

func (p Provider) handleTemporalRedirect(
	output resources.AGCResourceGraph,
	gateway *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	return p.handleRedirectAnnotations(output, gateway, routeCtx, ingress, annotationCtx)
}

func (p Provider) handleTemporalRedirectCode(
	output resources.AGCResourceGraph,
	gateway *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	return p.handleRedirectAnnotations(output, gateway, routeCtx, ingress, annotationCtx)
}

func (p Provider) handleRedirectAnnotations(
	_ resources.AGCResourceGraph,
	_ *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	value := func(key string) string {
		if key == annotationCtx.Key {
			return strings.TrimSpace(annotationCtx.Value)
		}
		if ingress != nil && ingress.Annotations[key] != nil {
			return strings.TrimSpace(ingress.Annotations[key].Value)
		}
		return ""
	}

	targetKey, codeKey, code, maxCode := AnnotationPermanentRedirect, AnnotationPermanentRedirectCode,
		http.StatusMovedPermanently, http.StatusPermanentRedirect
	temporal := value(AnnotationTemporalRedirect) != ""
	if temporal {
		targetKey, codeKey, code, maxCode = AnnotationTemporalRedirect, AnnotationTemporalRedirectCode,
			http.StatusFound, http.StatusTemporaryRedirect
	}
	target := value(targetKey)
	if target == "" || (annotationCtx.Key != targetKey && annotationCtx.Key != codeKey) ||
		(annotationCtx.Key == codeKey && value(codeKey) == "") {
		annotationCtx.SetStatus(resources.MigrationStatusIgnored)
		return nil
	}

	var defaultedIssue *resources.Issue
	if codeValue := value(codeKey); codeValue != "" {
		parsed, err := strconv.Atoi(codeValue)
		switch {
		case err != nil:
			annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXRedirectCodeInvalid,
				fmt.Errorf("cannot parse %s=%q as an integer status code", codeKey, codeValue)))
			return nil
		case parsed < http.StatusMultipleChoices || parsed > maxCode:
			defaultedIssue = ptr.To(resources.NewIssue(resources.IssueNGINXRedirectCodeDefaulted,
				fmt.Errorf("%s=%q is outside NGINX's accepted range 300-%d; NGINX uses %d", codeKey, codeValue, maxCode, code)))
		case parsed != http.StatusMovedPermanently && parsed != http.StatusFound && parsed != http.StatusSeeOther &&
			parsed != http.StatusTemporaryRedirect && parsed != http.StatusPermanentRedirect:
			annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXRedirectCodeInvalid,
				fmt.Errorf("cannot preserve %s=%q: AGC supports 301, 302, 303, 307 and 308", codeKey, codeValue)))
			return nil
		default:
			code = parsed
		}
	}

	redirect, err := parseRedirectTarget(target)
	if err == nil && temporal && redirect.Scheme == nil {
		err = fmt.Errorf("temporal redirect URL %q must use the http or https scheme", target)
	}
	if err != nil {
		annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXRedirectURLInvalid, err))
		return nil
	}
	redirect.StatusCode = ptr.To(code)
	for i := range routeCtx.Spec.Rules {
		rule := &routeCtx.Spec.Rules[i]
		if isAppRootRedirectRule(rule, value(AnnotationAppRoot)) {
			continue
		}
		insertOrModifyHTTPRouteRuleFilter(rule, gatewayapi_v1.HTTPRouteFilterRequestRedirect, func(filter gatewayapi_v1.HTTPRouteFilter) gatewayapi_v1.HTTPRouteFilter {
			filter.RequestRedirect = redirect.DeepCopy()
			return filter
		})
	}
	annotationCtx.AddDestination(resources.NewK8sResourceID(routeCtx.HTTPRoute))
	annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXRedirectQueryPreserved, nil))
	if defaultedIssue != nil {
		annotationCtx.RegisterIssue(*defaultedIssue)
	}
	return nil
}

func isAppRootRedirectRule(rule *gatewayapi_v1.HTTPRouteRule, appRoot string) bool {
	if appRoot == "" || len(rule.BackendRefs) != 0 || len(rule.Matches) != 1 {
		return false
	}
	path := rule.Matches[0].Path
	if path == nil || ptr.Deref(path.Type, "") != gatewayapi_v1.PathMatchExact || ptr.Deref(path.Value, "") != "/" {
		return false
	}
	for _, filter := range rule.Filters {
		redirect := filter.RequestRedirect
		if filter.Type == gatewayapi_v1.HTTPRouteFilterRequestRedirect && redirect != nil &&
			redirect.Scheme == nil && redirect.Hostname == nil && redirect.Path != nil &&
			ptr.Deref(redirect.StatusCode, 0) == http.StatusFound &&
			redirect.Path.Type == gatewayapi_v1.FullPathHTTPPathModifier &&
			ptr.Deref(redirect.Path.ReplaceFullPath, "") == appRoot {
			return true
		}
	}
	return false
}

func ignoreAnnotationForURLRedirect(ingress *resources.IngressContext, annotation *resources.IngressAnnotationContext) bool {
	if ingress == nil {
		return false
	}
	for _, key := range []string{AnnotationTemporalRedirect, AnnotationPermanentRedirect} {
		if target := ingress.Annotations[key]; target != nil && strings.TrimSpace(target.Value) != "" {
			annotation.RegisterIssue(resources.NewIssue(resources.IssueNGINXAnnotationIgnoredByRedirect,
				fmt.Errorf("%s has no effect because %s is configured", annotation.Key, key)))
			return true
		}
	}
	return false
}

func parseRedirectTarget(target string) (*gatewayapi_v1.HTTPRequestRedirectFilter, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("invalid redirect URL %q: %w", target, err)
	}
	if strings.Contains(target, "$") || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery ||
		strings.Contains(target, "#") || (parsed.Scheme != "" && parsed.Scheme != "http" && parsed.Scheme != "https") ||
		(parsed.Host == "" && !strings.HasPrefix(target, "/")) {
		return nil, fmt.Errorf("redirect URL %q cannot be represented without changing its destination", target)
	}
	redirect := &gatewayapi_v1.HTTPRequestRedirectFilter{}
	if parsed.Scheme != "" {
		redirect.Scheme = ptr.To(parsed.Scheme)
	}
	if parsed.Host != "" {
		hostname := strings.ToLower(parsed.Hostname())
		if net.ParseIP(hostname) != nil {
			return nil, fmt.Errorf("redirect hostname %q is an IP address; AGC requires a DNS hostname", hostname)
		}
		if errors := validation.IsDNS1123Subdomain(hostname); len(errors) != 0 {
			return nil, fmt.Errorf("invalid redirect hostname %q: %s", hostname, strings.Join(errors, "; "))
		}
		redirect.Hostname = ptr.To(gatewayapi_v1.PreciseHostname(hostname))
	}
	if parsed.Port() != "" {
		port, err := strconv.Atoi(parsed.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid redirect port in %q: expected 1-65535", target)
		}
		redirect.Port = ptr.To(gatewayapi_v1.PortNumber(port))
	} else if strings.HasSuffix(parsed.Host, ":") {
		return nil, fmt.Errorf("missing redirect port in %q", target)
	}
	path := parsed.EscapedPath()
	if path == "" && parsed.Host != "" {
		path = "/"
	}
	if path != "" {
		redirect.Path = &gatewayapi_v1.HTTPPathModifier{
			Type: gatewayapi_v1.FullPathHTTPPathModifier, ReplaceFullPath: ptr.To(path),
		}
	}
	return redirect, nil
}

// handleFromToWWWRedirect handles the from-to-www-redirect annotation.
// Like NGINX, it serves the Ingress host unchanged and adds a separate HTTPRoute for the
// www alias (www.example.com <-> example.com) that redirects to the Ingress host.
func (p Provider) handleFromToWWWRedirect(
	output resources.AGCResourceGraph,
	gwCtx *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	ingressCtx *resources.IngressContext,
	annotationCtx *resources.IngressAnnotationContext,
) error {
	enabled := strings.ToLower(strings.TrimSpace(annotationCtx.Value))
	if enabled != "true" {
		annotationCtx.SetStatus(resources.MigrationStatusIgnored)
		return nil
	}

	if len(routeCtx.Spec.Hostnames) == 0 {
		// A host-less route of an Ingress that also has hosts is not an NGINX server with an alias.
		if !slices.ContainsFunc(ingressCtx.Ingress.Spec.Rules, func(rule networking_v1.IngressRule) bool { return rule.Host != "" }) {
			annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXFromToWWWRedirectNoHost, nil))
		}

		return nil
	}

	host := string(routeCtx.Spec.Hostnames[0])
	if strings.HasPrefix(host, "*") {
		annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXFromToWWWRedirectNoHost,
			fmt.Errorf("wildcard host %s has no www alias", host)))

		return nil
	}

	alias := "www." + host
	if trimmed, ok := strings.CutPrefix(host, "www."); ok {
		alias = trimmed
	}

	for _, key := range slices.SortedFunc(maps.Keys(p.input.IngressContexts), compareNamespacedNames) {
		if slices.ContainsFunc(p.input.IngressContexts[key].Ingress.Spec.Rules, func(rule networking_v1.IngressRule) bool { return rule.Host == alias }) {
			annotationCtx.RegisterIssue(resources.NewIssue(resources.IssueNGINXFromToWWWRedirectAliasDefined,
				fmt.Errorf("host %s is defined by Ingress %s", alias, key)))

			return nil
		}
	}

	aliasRoute := &gatewayapi_v1.HTTPRoute{
		TypeMeta: meta_v1.TypeMeta{
			Kind:       k8snames.KindHTTPRoute,
			APIVersion: gatewayapi_v1.GroupVersion.String(),
		},
		ObjectMeta: meta_v1.ObjectMeta{
			Name:      common.RouteName(ingressCtx.Ingress.Name, alias),
			Namespace: ingressCtx.Ingress.Namespace,
		},
		Spec: gatewayapi_v1.HTTPRouteSpec{
			CommonRouteSpec: gatewayapi_v1.CommonRouteSpec{
				ParentRefs: wwwAliasParentRefs(&output, gwCtx, routeCtx, alias),
			},
			Hostnames: []gatewayapi_v1.Hostname{gatewayapi_v1.Hostname(alias)},
			Rules: []gatewayapi_v1.HTTPRouteRule{{
				Matches: []gatewayapi_v1.HTTPRouteMatch{{
					Path: &gatewayapi_v1.HTTPPathMatch{
						Type:  ptr.To(gatewayapi_v1.PathMatchPathPrefix),
						Value: ptr.To("/"),
					},
				}},
				Filters: []gatewayapi_v1.HTTPRouteFilter{{
					Type: gatewayapi_v1.HTTPRouteFilterRequestRedirect,
					RequestRedirect: &gatewayapi_v1.HTTPRequestRedirectFilter{
						Hostname: ptr.To(gatewayapi_v1.PreciseHostname(host)),
						// NGINX uses the http-redirect-code ConfigMap setting, which defaults to 308.
						StatusCode: ptr.To(http.StatusPermanentRedirect),
					},
				}},
			}},
		},
	}

	output.HTTPRoutes[k8snames.NamespacedName(aliasRoute)] = aliasRoute
	annotationCtx.AddDestination(resources.NewK8sResourceID(aliasRoute))

	return nil
}

// wwwAliasParentRefs attaches the alias route to the same listener types as the Ingress host route,
// adding an HTTPS listener for the alias with the host's certificates where needed.
func wwwAliasParentRefs(
	graph *resources.AGCResourceGraph,
	gwCtx *conversion.GatewayContext,
	routeCtx *conversion.HTTPRouteContext,
	alias string,
) []gatewayapi_v1.ParentReference {
	httpsListeners := make(map[gatewayapi_v1.SectionName]conversion.HTTPSListener, len(gwCtx.HTTPSListeners))
	for _, listener := range gwCtx.HTTPSListeners {
		httpsListeners[listener.Name] = listener
	}

	var parentRefs []gatewayapi_v1.ParentReference

	addParentRef := func(parentRef gatewayapi_v1.ParentReference) {
		if !slices.ContainsFunc(parentRefs, func(existing gatewayapi_v1.ParentReference) bool {
			return reflect.DeepEqual(existing, parentRef)
		}) {
			parentRefs = append(parentRefs, parentRef)
		}
	}

	for _, parentRef := range routeCtx.Spec.ParentRefs {
		listener, ok := httpsListeners[ptr.Deref(parentRef.SectionName, "")]
		if parentRef.SectionName == nil || !ok {
			addParentRef(*parentRef.DeepCopy())
			continue
		}

		for _, secretNN := range slices.SortedFunc(maps.Keys(listener.Secrets), compareNamespacedNames) {
			aliasRef := *parentRef.DeepCopy()
			aliasRef.SectionName = ptr.To(gwCtx.EnsureHTTPSListener(graph, alias, secretNN))
			addParentRef(aliasRef)
		}
	}

	return parentRefs
}

func compareNamespacedNames(a, b types.NamespacedName) int {
	return strings.Compare(a.String(), b.String())
}
