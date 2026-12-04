package nginx

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const schemeHTTP = "http"

var mirrorAnnotations = []string{AnnotationMirrorTarget, AnnotationMirrorHost, AnnotationMirrorRequestBody}

// mirrorConflictingAnnotations change the request or add filters/rules to the
// generated HTTPRoutes. Annotation handlers run in map iteration order, so the
// mirror decision checks for these annotations (regardless of value) instead of
// inspecting filters that other handlers may not have added yet.
var mirrorConflictingAnnotations = []string{
	AnnotationRewriteTarget, AnnotationUpstreamVhost, AnnotationConfigurationSnippet,
	AnnotationServerSnippet, AnnotationCustomHeaders, AnnotationXForwardedPrefix,
	AnnotationConnectionProxyHeader, AnnotationAppRoot, AnnotationPermanentRedirect,
	AnnotationPermanentRedirectCode, AnnotationTemporalRedirect, AnnotationTemporalRedirectCode,
	AnnotationFromToWWWRedirect,
}

func (p Provider) handleMirrorOption(
	_ resources.AGCResourceGraph, _ *conversion.GatewayContext, _ *conversion.HTTPRouteContext,
	ingress *resources.IngressContext, annotation *resources.IngressAnnotationContext,
) error {
	if ignoreCanaryMirror(ingress, annotation) {
		return nil
	}
	if _, ok := ingress.Annotations[AnnotationMirrorTarget]; !ok {
		registerMirrorIssue(annotation, resources.IssueNGINXMirrorInvalid, fmt.Errorf("%s requires mirror-target", annotation.Key))
		return fmt.Errorf("%s requires mirror-target", annotation.Key)
	}
	return nil
}

// handleMirrorTarget runs once per HTTPRoute generated from the Ingress.
// Mirroring is applied all-or-nothing per Ingress: once any route fails
// validation, filters already added to other routes of the Ingress are removed
// and later invocations emit nothing.
func (p Provider) handleMirrorTarget(
	graph resources.AGCResourceGraph, _ *conversion.GatewayContext, route *conversion.HTTPRouteContext,
	ingress *resources.IngressContext, annotation *resources.IngressAnnotationContext,
) error {
	if ignoreCanaryMirror(ingress, annotation) {
		return nil
	}
	if ingress.Metadata[mirrorStateKey] == mirrorStateFailed {
		return nil
	}
	ref, code, err := p.resolveMirror(ingress, annotation.Value)
	if err == nil {
		code = resources.IssueNGINXMirrorUnsupported
		err = p.validateMirrorHosts(ingress)
	}
	if err == nil {
		err = validateMirrorRules(route)
	}
	if err != nil {
		failMirror(graph, route, ingress, ref, code, err)
		if code == resources.IssueNGINXMirrorInvalid {
			return err
		}
		return nil
	}

	for i := range route.Spec.Rules {
		rule := &route.Spec.Rules[i]
		found := false
		for _, filter := range rule.Filters {
			if filter.Type == gatewayv1.HTTPRouteFilterRequestMirror {
				found = true
			}
		}
		if !found {
			rule.Filters = append(rule.Filters, gatewayv1.HTTPRouteFilter{
				Type:          gatewayv1.HTTPRouteFilterRequestMirror,
				RequestMirror: &gatewayv1.HTTPRequestMirrorFilter{BackendRef: ref},
			})
		}
	}
	for _, key := range mirrorAnnotations {
		if sibling := ingress.Annotations[key]; sibling != nil {
			sibling.AddDestination(resources.NewK8sResourceID(route.HTTPRoute))
		}
	}
	return nil
}

const (
	mirrorStateKey    = "nginx.mirror.state"
	mirrorStateFailed = "failed"
)

// failMirror removes the RequestMirror filters this handler added to every HTTPRoute of the Ingress
// and reports the issue on all mirror annotations.
func failMirror(
	graph resources.AGCResourceGraph, route *conversion.HTTPRouteContext,
	ingress *resources.IngressContext, ref gatewayv1.BackendObjectReference, code resources.IssueCode, err error,
) {
	ingress.Metadata[mirrorStateKey] = mirrorStateFailed
	mirror := &gatewayv1.HTTPRequestMirrorFilter{BackendRef: ref}
	routes := []*gatewayv1.HTTPRoute{route.HTTPRoute}
	for _, nn := range ingress.HTTPRoutes {
		if existing := graph.HTTPRoutes[nn]; existing != nil {
			routes = append(routes, existing)
		}
	}
	for _, r := range routes {
		for i := range r.Spec.Rules {
			rule := &r.Spec.Rules[i]
			rule.Filters = slices.DeleteFunc(rule.Filters, func(filter gatewayv1.HTTPRouteFilter) bool {
				return filter.Type == gatewayv1.HTTPRouteFilterRequestMirror && reflect.DeepEqual(filter.RequestMirror, mirror)
			})
		}
	}
	for _, key := range mirrorAnnotations {
		if sibling := ingress.Annotations[key]; sibling != nil {
			sibling.DestinationResources = sets.New[resources.K8sResourceID]()
			registerMirrorIssue(sibling, code, err)
		}
	}
}

// validateMirrorHosts checks every host of the Ingress, including hosts whose
// HTTPRoutes have not been generated yet, so that mirroring is not applied to
// some hosts while others cannot be mirrored.
func (p Provider) validateMirrorHosts(ingress *resources.IngressContext) error {
	forwarding := make(map[string]bool)
	var hosts []string
	for _, rule := range ingress.Ingress.Spec.Rules {
		if _, seen := forwarding[rule.Host]; !seen {
			forwarding[rule.Host] = false
			hosts = append(hosts, rule.Host)
		}
		if rule.HTTP == nil {
			continue
		}
		for _, path := range rule.HTTP.Paths {
			service := path.Backend.Service
			if path.Backend.Resource != nil || service == nil {
				continue
			}
			if _, err := conversion.ResolveServicePort(p.input, ingress.Ingress.Namespace, service); err == nil {
				forwarding[rule.Host] = true
			}
		}
	}
	for _, host := range hosts {
		if !forwarding[host] {
			return fmt.Errorf("host %q has no HTTPRoute forwarding rules with resolvable Service backends; mirroring is not applied to any host of the Ingress", host)
		}
	}
	return nil
}

func registerMirrorIssue(annotation *resources.IngressAnnotationContext, code resources.IssueCode, err error) {
	for _, issue := range annotation.Issues {
		if issue.Code == code && issue.Error != nil && issue.Error.Error() == err.Error() {
			return
		}
	}
	annotation.RegisterIssue(resources.NewIssue(code, err))
}

func isMirrorCanary(ingress networkingv1.Ingress) bool {
	enabled, _ := strconv.ParseBool(ingress.Annotations[AnnotationCanary])
	return enabled
}

func ignoreCanaryMirror(ingress *resources.IngressContext, annotation *resources.IngressAnnotationContext) bool {
	if !isMirrorCanary(ingress.Ingress) {
		return false
	}
	registerMirrorIssue(annotation, resources.IssueNGINXMirrorCanaryIgnored,
		errors.New("mirror annotations on a canary Ingress are ignored by ingress-nginx; no mirror filter was emitted"))
	return true
}

func (p Provider) validateMirrorCanaries(ingress networkingv1.Ingress) error {
	for _, other := range p.input.Ingresses() {
		if !isMirrorCanary(other) {
			continue
		}
		if mirrorCanarySharesLocation(ingress, other) {
			return fmt.Errorf("canary Ingress %s/%s shares a host and path; mirroring inherited from the main Ingress cannot be preserved on independent canary HTTPRoutes",
				other.Namespace, other.Name)
		}
	}
	return nil
}

func mirrorCanarySharesLocation(main, canary networkingv1.Ingress) bool {
	if main.Spec.DefaultBackend != nil && canary.Spec.DefaultBackend != nil {
		return true
	}
	// ingress-nginx merges canaries by exact host, path and path type, even
	// across namespaces. API-defaulted paths use Prefix when pathType is absent.
	for _, rule := range main.Spec.Rules {
		if rule.HTTP == nil {
			continue
		}
		for _, other := range canary.Spec.Rules {
			if rule.Host != other.Host || other.HTTP == nil {
				continue
			}
			for _, path := range rule.HTTP.Paths {
				for _, alternative := range other.HTTP.Paths {
					if path.Backend.Service != nil && alternative.Backend.Service != nil &&
						path.Path == alternative.Path &&
						ptr.Deref(path.PathType, networkingv1.PathTypePrefix) == ptr.Deref(alternative.PathType, networkingv1.PathTypePrefix) {
						return true
					}
				}
			}
		}
	}
	return false
}

func (p Provider) resolveMirror(ingress *resources.IngressContext, target string) (gatewayv1.BackendObjectReference, resources.IssueCode, error) {
	unsupported := resources.IssueNGINXMirrorUnsupported
	fail := func(code resources.IssueCode, reason string) (gatewayv1.BackendObjectReference, resources.IssueCode, error) {
		return gatewayv1.BackendObjectReference{}, code, fmt.Errorf("mirror-target %q: %s", target, reason)
	}
	ref, code, err := parseMirrorTarget(target, ingress.Ingress.Namespace)
	if err != nil {
		return fail(code, err.Error())
	}
	nn := types.NamespacedName{Namespace: ingress.Ingress.Namespace, Name: string(ref.Name)}
	if code, err := p.validateMirrorService(nn, *ref.Port); err != nil {
		return fail(code, err.Error())
	}
	if body := ingress.Annotations[AnnotationMirrorRequestBody]; body != nil && body.Value == "off" {
		return fail(unsupported, "mirror-request-body=off cannot be represented; RequestMirror copies the request body")
	}
	if err := p.validateMirrorCanaries(ingress.Ingress); err != nil {
		return fail(unsupported, err.Error())
	}
	// The checked AGC implementation uses Envoy's default -shadow Host suffix.
	// Neither RequestMirror nor rule-wide header rewrites can set a mirror-only
	// Host without also changing primary traffic.
	if mirrorHost := ingress.Annotations[AnnotationMirrorHost]; mirrorHost == nil || mirrorHost.Value != "$http_host-shadow" {
		return fail(unsupported, "AGC appends -shadow to the original Host; only mirror-host=$http_host-shadow preserves this behavior (NGINX defaults to the target hostname)")
	}
	for _, key := range mirrorConflictingAnnotations {
		if ingress.Annotations[key] != nil {
			return fail(unsupported, "cannot safely combine mirroring with "+key)
		}
	}
	if protocol := ingress.Annotations[AnnotationBackendProtocol]; protocol != nil && !strings.EqualFold(protocol.Value, "HTTP") {
		return fail(unsupported, "non-HTTP backend-protocol cannot be combined safely with an HTTP mirror")
	}
	return ref, 0, nil
}

func parseMirrorTarget(target, namespace string) (gatewayv1.BackendObjectReference, resources.IssueCode, error) {
	invalid := resources.IssueNGINXMirrorInvalid
	unsupported := resources.IssueNGINXMirrorUnsupported
	fail := func(code resources.IssueCode, reason string) (gatewayv1.BackendObjectReference, resources.IssueCode, error) {
		return gatewayv1.BackendObjectReference{}, code, errors.New(reason)
	}
	if target == "" {
		return fail(invalid, "target is empty")
	}
	// NGINX mirrors an internal subrequest URI unless $request_uri is explicitly
	// forwarded. RequestMirror instead copies the original URI and query string.
	base, originalURI := strings.CutSuffix(target, "$request_uri")
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.Scheme == "" || u.User != nil || u.Fragment != "" || strings.ContainsAny(base, " \t\r\n") {
		return fail(invalid, "expected an absolute URL without credentials or fragments")
	}
	if u.Scheme != schemeHTTP {
		return fail(unsupported, "only HTTP targets are supported; HTTPS requires independent backend TLS configuration")
	}
	if !originalURI || u.Path != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(base, "$") {
		return fail(unsupported, "target must end in $request_uri with no other path, query, or variables; mirror-only URI rewriting is unavailable")
	}
	name, code, err := mirrorServiceName(u.Hostname(), namespace)
	if err != nil {
		return fail(code, err.Error())
	}
	port := int64(80)
	if u.Port() != "" {
		port, err = strconv.ParseInt(u.Port(), 10, 32)
		if err != nil || port < 1 || port > 65535 {
			return fail(invalid, "target port must be between 1 and 65535")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return fail(invalid, "target port is empty")
	}
	return gatewayv1.BackendObjectReference{
		Name: gatewayv1.ObjectName(name),
		Port: ptr.To(gatewayv1.PortNumber(port)),
	}, 0, nil
}

func mirrorServiceName(host, sourceNamespace string) (string, resources.IssueCode, error) {
	invalid := resources.IssueNGINXMirrorInvalid
	unsupported := resources.IssueNGINXMirrorUnsupported
	fail := func(code resources.IssueCode, reason string) (string, resources.IssueCode, error) {
		return "", code, errors.New(reason)
	}
	parts := strings.Split(strings.TrimSuffix(host, "."), ".")
	if len(parts) != 5 || strings.Join(parts[2:], ".") != "svc.cluster.local" {
		return fail(unsupported, "only service.namespace.svc.cluster.local targets are supported; NGINX runtime DNS ignores search domains, and short names may be external DNS targets")
	}
	namespace := parts[1]
	if len(validation.IsDNS1035Label(parts[0])) != 0 || len(validation.IsDNS1123Label(namespace)) != 0 {
		return fail(invalid, "target is not a valid Kubernetes Service DNS name")
	}
	if namespace != sourceNamespace {
		return fail(unsupported, "cross-namespace mirrors require a ReferenceGrant and are not migrated")
	}
	return parts[0], 0, nil
}

func (p Provider) validateMirrorService(nn types.NamespacedName, port gatewayv1.PortNumber) (resources.IssueCode, error) {
	invalid := resources.IssueNGINXMirrorInvalid
	unsupported := resources.IssueNGINXMirrorUnsupported
	fail := func(code resources.IssueCode, reason string) (resources.IssueCode, error) {
		return code, errors.New(reason)
	}
	if lookupErr := p.input.ServiceLookupErrors[nn.Namespace]; lookupErr != nil {
		return fail(invalid, fmt.Sprintf("Service lookup in namespace %q failed: %v", nn.Namespace, lookupErr))
	}
	if service := p.input.Services[nn]; service != nil {
		if service.Spec.Type == corev1.ServiceTypeExternalName {
			return fail(unsupported, "ExternalName Services are unsupported")
		}
		found := false
		for _, servicePort := range service.Spec.Ports {
			// BackendRef.port is the numeric Service port, never targetPort (which
			// may itself be named). Named Ingress ports resolve through this list.
			if servicePort.Port == int32(port) {
				if servicePort.Protocol != "" && servicePort.Protocol != corev1.ProtocolTCP {
					return fail(unsupported, "mirror Service port must use TCP")
				}
				if servicePort.AppProtocol != nil && *servicePort.AppProtocol != schemeHTTP {
					return fail(unsupported, "mirror Service appProtocol is not HTTP")
				}
				found = true
			}
		}
		if !found {
			return fail(invalid, "target port does not exist on the input Service (targetPort is not a Service port)")
		}
	} else if !p.hasMirrorBackend(nn, int32(port)) {
		return fail(invalid, "no input Service or matching numeric Ingress backend reference resolves the target")
	}
	for _, source := range p.input.IngressContexts {
		protocol := source.Annotations[AnnotationBackendProtocol]
		if protocol != nil && !strings.EqualFold(protocol.Value, "HTTP") && ingressReferencesMirror(source, nn, 0) {
			return fail(unsupported, "another input Ingress configures a non-HTTP backend protocol on the mirror Service")
		}
	}
	return 0, nil
}

func (p Provider) hasMirrorBackend(nn types.NamespacedName, port int32) bool {
	for _, ingress := range p.input.IngressContexts {
		if ingressReferencesMirror(ingress, nn, port) {
			return true
		}
	}
	return false
}

func ingressReferencesMirror(ingress *resources.IngressContext, nn types.NamespacedName, port int32) bool {
	if ingress.Ingress.Namespace != nn.Namespace {
		return false
	}
	matches := func(backend *networkingv1.IngressServiceBackend) bool {
		return backend != nil && backend.Name == nn.Name && (port == 0 || backend.Port.Number == port)
	}
	for _, rule := range ingress.Ingress.Spec.Rules {
		if rule.HTTP == nil {
			continue
		}
		for _, path := range rule.HTTP.Paths {
			if matches(path.Backend.Service) {
				return true
			}
		}
	}
	return ingress.Ingress.Spec.DefaultBackend != nil && matches(ingress.Ingress.Spec.DefaultBackend.Service)
}

// validateMirrorRules only inspects state created before annotation handlers
// run (rules and primary backendRefs). Filters and rules added by other
// handlers are excluded through mirrorConflictingAnnotations.
func validateMirrorRules(route *conversion.HTTPRouteContext) error {
	if len(route.Spec.Rules) == 0 {
		return fmt.Errorf("no HTTPRoute forwarding rules are available for mirroring")
	}
	for _, rule := range route.Spec.Rules {
		if len(rule.BackendRefs) == 0 {
			return fmt.Errorf("mirroring requires forwarding rules with primary backendRefs")
		}
	}
	return nil
}
