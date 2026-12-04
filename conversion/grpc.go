package conversion

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/kubernetes-sigs/ingress2gateway/pkg/i2gw/providers/common"
	networking_v1 "k8s.io/api/networking/v1"
	meta_v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
)

var (
	grpcServiceName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$`)
	grpcMethodName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func (c converter) validateGRPCIngress(ingress *resources.IngressContext) error {
	var errs error
	if ingress.Ingress.Spec.DefaultBackend != nil {
		errs = errors.Join(errs, errors.New("gRPC defaultBackend is not supported; use an explicit Prefix / rule"))
	}
	if len(ingress.Ingress.Spec.Rules) == 0 {
		errs = errors.Join(errs, errors.New("gRPC ingress has no routing rules"))
	}

	// Validate the entire ingress before creating any listener, policy or route.
	pathCounts := make(map[string]int)
	backendsByMatch := make(map[string]networking_v1.IngressServiceBackend)
	for _, rule := range ingress.Ingress.Spec.Rules {
		if _, ok := grpcTLSSecret(ingress, rule.Host); !ok {
			errs = errors.Join(errs, fmt.Errorf("gRPC host %q requires a matching TLS entry with a nonempty secretName; AGC does not support cleartext gRPC frontends", rule.Host))
		}
		if rule.HTTP == nil || len(rule.HTTP.Paths) == 0 {
			errs = errors.Join(errs, fmt.Errorf("gRPC host %q has no paths", rule.Host))
			continue
		}
		pathCounts[rule.Host] += len(rule.HTTP.Paths)
		if pathCounts[rule.Host] > 16 {
			errs = errors.Join(errs, fmt.Errorf("gRPC host %q exceeds the GRPCRoute limit of 16 rules", rule.Host))
		}
		for _, path := range rule.HTTP.Paths {
			match, matchErr := grpcPathMatch(path)
			if matchErr != nil {
				errs = errors.Join(errs, matchErr)
			}
			if path.Backend.Resource != nil || path.Backend.Service == nil || path.Backend.Service.Name == "" {
				errs = errors.Join(errs, fmt.Errorf("gRPC path %q requires a Service backend", path.Path))
				continue
			}
			port, portErr := c.resolveServicePort(ingress.Ingress.Namespace, path.Backend.Service)
			if portErr != nil {
				errs = errors.Join(errs, fmt.Errorf("gRPC path %q: %w", path.Path, portErr))
				continue
			}
			if port < 1 || port > 65535 {
				errs = errors.Join(errs, fmt.Errorf("gRPC path %q requires a Service backend port in 1..65535", path.Path))
				continue
			}
			backend := networking_v1.IngressServiceBackend{Name: path.Backend.Service.Name, Port: networking_v1.ServiceBackendPort{Number: port}}
			if matchErr == nil {
				key := rule.Host + ":"
				if match.Method != nil {
					key += ptr.Deref(match.Method.Service, "") + "/" + ptr.Deref(match.Method.Method, "")
				}
				if existing, exists := backendsByMatch[key]; exists && existing != backend {
					errs = errors.Join(errs, fmt.Errorf("gRPC host %q path %q normalizes to a match with conflicting backends", rule.Host, path.Path))
				}
				backendsByMatch[key] = backend
			}
		}
	}
	return errs
}

func (c converter) handleGRPCIngress(graph *resources.AGCResourceGraph, gw *GatewayContext, ingress *resources.IngressContext, provider GRPCProvider) error {
	if err := errors.Join(provider.ValidateGRPCIngress(ingress), c.validateGRPCIngress(ingress)); err != nil {
		return rejectGRPCIngress(ingress, err)
	}
	routes := make(map[string]*gatewayapi_v1.HTTPRoute)
	matches := make(map[string][]gatewayapi_v1.GRPCRouteMatch)
	var hosts []string
	for _, rule := range ingress.Ingress.Spec.Rules {
		route, exists := routes[rule.Host]
		if !exists {
			secret, _ := grpcTLSSecret(ingress, rule.Host)
			route = &gatewayapi_v1.HTTPRoute{
				ObjectMeta: meta_v1.ObjectMeta{
					Name: common.RouteName(ingress.Ingress.Name, rule.Host), Namespace: ingress.Ingress.Namespace,
				},
				Spec: gatewayapi_v1.HTTPRouteSpec{
					CommonRouteSpec: gatewayapi_v1.CommonRouteSpec{
						ParentRefs: []gatewayapi_v1.ParentReference{{
							Name:        gatewayapi_v1.ObjectName(gw.Name),
							SectionName: ptr.To(gw.EnsureHTTPSListener(graph, rule.Host, secret)),
						}},
					},
				},
			}
			if route.Namespace != gw.Namespace {
				route.Spec.ParentRefs[0].Namespace = ptr.To(gatewayapi_v1.Namespace(gw.Namespace))
			}
			if rule.Host != "" {
				route.Spec.Hostnames = []gatewayapi_v1.Hostname{gatewayapi_v1.Hostname(rule.Host)}
			}
			routes[rule.Host] = route
			hosts = append(hosts, rule.Host)
		}
		for _, path := range rule.HTTP.Paths {
			match, _ := grpcPathMatch(path)
			port, _ := c.resolveServicePort(ingress.Ingress.Namespace, path.Backend.Service)
			matches[rule.Host] = append(matches[rule.Host], match)
			route.Spec.Rules = append(route.Spec.Rules, gatewayapi_v1.HTTPRouteRule{
				BackendRefs: []gatewayapi_v1.HTTPBackendRef{{
					BackendRef: gatewayapi_v1.BackendRef{BackendObjectReference: gatewayapi_v1.BackendObjectReference{
						Name: gatewayapi_v1.ObjectName(path.Backend.Service.Name),
						Port: ptr.To(gatewayapi_v1.PortNumber(port)),
					}},
				}},
			})
		}
	}

	for _, host := range hosts {
		// Reuse backend/listener annotation handlers without publishing this HTTP-shaped adapter.
		route := routes[host]
		if err := c.handleIngressAnnotations(graph, gw, ingress, NewHTTPRouteContext(route)); err != nil {
			return rejectGRPCIngress(ingress, err)
		}
	}
	for _, host := range hosts {
		route := routes[host]
		grpc := &gatewayapi_v1.GRPCRoute{
			TypeMeta:   meta_v1.TypeMeta{Kind: k8snames.KindGRPCRoute, APIVersion: gatewayapi_v1.GroupVersion.String()},
			ObjectMeta: route.ObjectMeta,
			Spec: gatewayapi_v1.GRPCRouteSpec{
				CommonRouteSpec: route.Spec.CommonRouteSpec,
				Hostnames:       route.Spec.Hostnames,
			},
		}
		for i, rule := range route.Spec.Rules {
			grpcRule := gatewayapi_v1.GRPCRouteRule{Matches: []gatewayapi_v1.GRPCRouteMatch{matches[host][i]}}
			for _, backend := range rule.BackendRefs {
				grpcRule.BackendRefs = append(grpcRule.BackendRefs, gatewayapi_v1.GRPCBackendRef{BackendRef: backend.BackendRef})
			}
			grpc.Spec.Rules = append(grpc.Spec.Rules, grpcRule)
		}
		nn := k8snames.NamespacedName(grpc)
		graph.GRPCRoutes[nn] = grpc
		ingress.GRPCRoutes = append(ingress.GRPCRoutes, nn)
		for _, annotation := range ingress.Annotations {
			if annotation.Status() == resources.MigrationStatusCompleted {
				annotation.AddDestination(resources.NewK8sResourceID(grpc))
			}
		}
	}
	return nil
}

func rejectGRPCIngress(ingress *resources.IngressContext, err error) error {
	for key, annotation := range ingress.Annotations {
		if key != resources.LastAppliedConfiguration {
			annotation.RegisterIssue(resources.NewIssue(resources.IssueGRPCUnsupportedConfiguration, err))
		}
	}
	return err
}

func grpcTLSSecret(ingress *resources.IngressContext, host string) (types.NamespacedName, bool) {
	var fallback string
	for _, tls := range ingress.Ingress.Spec.TLS {
		if tls.SecretName == "" {
			continue
		}
		if slices.Contains(tls.Hosts, host) {
			return types.NamespacedName{Name: tls.SecretName, Namespace: ingress.Ingress.Namespace}, true
		}
		if len(tls.Hosts) == 0 {
			fallback = tls.SecretName
		}
		for _, tlsHost := range tls.Hosts {
			if strings.HasPrefix(tlsHost, "*.") && !strings.Contains(host, "*") {
				suffix := strings.TrimPrefix(tlsHost, "*")
				if strings.HasSuffix(host, suffix) && !strings.Contains(strings.TrimSuffix(host, suffix), ".") {
					fallback = tls.SecretName
				}
			}
		}
	}
	return types.NamespacedName{Name: fallback, Namespace: ingress.Ingress.Namespace}, fallback != ""
}

func grpcPathMatch(path networking_v1.HTTPIngressPath) (gatewayapi_v1.GRPCRouteMatch, error) {
	invalid := func() (gatewayapi_v1.GRPCRouteMatch, error) {
		return gatewayapi_v1.GRPCRouteMatch{}, fmt.Errorf("gRPC path %q cannot be represented without changing semantics: use Prefix /, Prefix /package.Service, or Exact/Prefix /package.Service/Method", path.Path)
	}
	if path.PathType == nil || !strings.HasPrefix(path.Path, "/") {
		return invalid()
	}
	if *path.PathType == networking_v1.PathTypePrefix && path.Path == "/" {
		return gatewayapi_v1.GRPCRouteMatch{}, nil
	}
	value := strings.TrimPrefix(path.Path, "/")
	if *path.PathType == networking_v1.PathTypePrefix {
		value = strings.TrimSuffix(value, "/")
		if len(value) <= 1024 && grpcServiceName.MatchString(value) {
			return gatewayapi_v1.GRPCRouteMatch{Method: &gatewayapi_v1.GRPCMethodMatch{
				Type: ptr.To(gatewayapi_v1.GRPCMethodMatchExact), Service: ptr.To(value),
			}}, nil
		}
	}
	if *path.PathType == networking_v1.PathTypeExact || *path.PathType == networking_v1.PathTypePrefix {
		parts := strings.Split(value, "/")
		if len(parts) == 2 && len(parts[0]) <= 1024 && len(parts[1]) <= 1024 &&
			grpcServiceName.MatchString(parts[0]) && grpcMethodName.MatchString(parts[1]) {
			return gatewayapi_v1.GRPCRouteMatch{Method: &gatewayapi_v1.GRPCMethodMatch{
				Type: ptr.To(gatewayapi_v1.GRPCMethodMatchExact), Service: ptr.To(parts[0]), Method: ptr.To(parts[1]),
			}}, nil
		}
	}
	return invalid()
}
