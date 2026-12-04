package nginx

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const (
	nginxAnnotationPrefix = "nginx.ingress.kubernetes.io/"
	backendProtocolGRPCS  = "GRPCS"
)

func (Provider) IsGRPCIngress(ingress *resources.IngressContext) bool {
	protocol := strings.ToUpper(ingress.Ingress.Annotations[AnnotationBackendProtocol])
	return protocol == "GRPC" || protocol == backendProtocolGRPCS
}

func (p Provider) ValidateGRPCIngress(ingress *resources.IngressContext) error {
	var errs error
	for _, key := range slices.Sorted(maps.Keys(ingress.Annotations)) {
		annotation := ingress.Annotations[key]
		// Non-NGINX metadata follows the HTTP path: reported as unsupported by the generic handler, not fatal.
		if !strings.HasPrefix(key, nginxAnnotationPrefix) {
			continue
		}
		switch key {
		case AnnotationBackendProtocol, AnnotationSSLCiphers:
			continue
		case AnnotationUseRegex, AnnotationSSLRedirect, AnnotationForceSSLRedirect:
			enabled, err := strconv.ParseBool(annotation.Value)
			if err != nil {
				annotation.RegisterIssue(resources.NewIssue(resources.IssueInvalidAnnotationValue, err))
				errs = errors.Join(errs, fmt.Errorf("annotation %s=%q is invalid: %w", key, annotation.Value, err))
				continue
			}
			if !enabled {
				annotation.SetStatus(resources.MigrationStatusIgnored)
				continue
			}
			if key != AnnotationUseRegex {
				continue
			}
		}
		err := fmt.Errorf("annotation %s=%q is not supported when backend-protocol is GRPC/GRPCS", key, annotation.Value)
		annotation.RegisterIssue(resources.NewIssue(resources.IssueGRPCAnnotationNotSupported, err))
		errs = errors.Join(errs, err)
	}
	grpcTLS := strings.EqualFold(ingress.Ingress.Annotations[AnnotationBackendProtocol], backendProtocolGRPCS)
	ingressKeys := slices.SortedFunc(maps.Keys(p.input.IngressContexts), func(a, b types.NamespacedName) int {
		if a.Namespace != b.Namespace {
			return strings.Compare(a.Namespace, b.Namespace)
		}
		return strings.Compare(a.Name, b.Name)
	})
	for _, key := range ingressKeys {
		other := p.input.IngressContexts[key]
		if other.Ingress.Namespace == ingress.Ingress.Namespace && other.Ingress.Name == ingress.Ingress.Name {
			continue
		}
		for _, rule := range ingress.Ingress.Spec.Rules {
			for _, otherRule := range other.Ingress.Spec.Rules {
				if rule.Host != otherRule.Host {
					continue
				}
				if grpcRegexEnabled(other) || other.Ingress.Annotations[AnnotationRewriteTarget] != "" {
					errs = errors.Join(errs, fmt.Errorf("ingress %s/%s enables host-wide NGINX regex/rewrite semantics for gRPC host %q", other.Ingress.Namespace, other.Ingress.Name, rule.Host))
				}
				if !p.IsGRPCIngress(other) {
					errs = errors.Join(errs, fmt.Errorf("gRPC host %q is also served by HTTP ingress %s/%s; NGINX applies TLS per host, and AGC cannot attach an HTTPRoute and a GRPCRoute to the same HTTPS hostname. Move the gRPC service to a dedicated hostname", rule.Host, other.Ingress.Namespace, other.Ingress.Name))
				}
				if p.IsGRPCIngress(other) && p.grpcRulesConflict(ingress.Ingress.Namespace, rule, other.Ingress.Namespace, otherRule) {
					errs = errors.Join(errs, fmt.Errorf("gRPC host %q has conflicting method/service backends in ingress %s/%s", rule.Host, other.Ingress.Namespace, other.Ingress.Name))
				}
			}
		}
		protocol := strings.ToUpper(other.Ingress.Annotations[AnnotationBackendProtocol])
		otherTLS := protocol == "HTTPS" || protocol == backendProtocolGRPCS
		if other.Ingress.Namespace == ingress.Ingress.Namespace && otherTLS != grpcTLS {
			for _, backend := range p.grpcServiceBackends(ingress.Ingress) {
				for _, otherBackend := range p.grpcServiceBackends(other.Ingress) {
					if backend == otherBackend {
						errs = errors.Join(errs, fmt.Errorf("backend Service %s/%s port %d is used with conflicting TLS protocols by ingress %s/%s", ingress.Ingress.Namespace, backend.Name, backend.Port.Number, other.Ingress.Namespace, other.Ingress.Name))
					}
				}
			}
		}
	}
	return errors.Join(errs, p.validateGRPCBackendTLSPorts(ingress))
}

func (p Provider) validateGRPCBackendTLSPorts(ingress *resources.IngressContext) error {
	if !strings.EqualFold(ingress.Ingress.Annotations[AnnotationBackendProtocol], backendProtocolGRPCS) {
		return nil
	}
	tlsPorts := make(map[string]sets.Set[int32])
	for _, backend := range p.grpcServiceBackends(ingress.Ingress) {
		if tlsPorts[backend.Name] == nil {
			tlsPorts[backend.Name] = sets.New[int32]()
		}
		tlsPorts[backend.Name].Insert(backend.Port.Number)
	}
	for _, other := range p.input.Ingresses() {
		protocol := strings.ToUpper(other.Annotations[AnnotationBackendProtocol])
		if other.Namespace != ingress.Ingress.Namespace || (protocol != "HTTPS" && protocol != backendProtocolGRPCS) {
			continue
		}
		for _, backend := range p.grpcServiceBackends(other) {
			if ports := tlsPorts[backend.Name]; ports != nil && backend.Port.Number != 0 {
				ports.Insert(backend.Port.Number)
			}
		}
	}
	var errs error
	for _, service := range slices.Sorted(maps.Keys(tlsPorts)) {
		if ports := tlsPorts[service]; ports.Len() > 1 {
			errs = errors.Join(errs, fmt.Errorf(
				"backend Service %s/%s requires TLS on multiple ports %v; GRPCS migration supports only one TLS port per Service",
				ingress.Ingress.Namespace, service, sets.List(ports),
			))
		}
	}
	return errs
}

// grpcRegexEnabled fails closed: invalid values fail HTTP migration, so regex cannot be assumed inactive.
func grpcRegexEnabled(ingress *resources.IngressContext) bool {
	value, exists := ingress.Ingress.Annotations[AnnotationUseRegex]
	if !exists {
		return false
	}
	enabled, err := strconv.ParseBool(value)
	return err != nil || enabled
}

func (p Provider) grpcRulesConflict(namespace string, a networking_v1.IngressRule, otherNamespace string, b networking_v1.IngressRule) bool {
	if a.HTTP == nil || b.HTTP == nil {
		return false
	}
	for _, path := range a.HTTP.Paths {
		for _, otherPath := range b.HTTP.Paths {
			if path.Backend.Service != nil && otherPath.Backend.Service != nil &&
				strings.TrimSuffix(path.Path, "/") == strings.TrimSuffix(otherPath.Path, "/") &&
				p.grpcServiceBackend(namespace, *path.Backend.Service) != p.grpcServiceBackend(otherNamespace, *otherPath.Backend.Service) {
				return true
			}
		}
	}
	return false
}

// grpcServiceBackend normalizes resolvable named ports to their numeric Service port so equivalent backends compare equal.
func (p Provider) grpcServiceBackend(namespace string, backend networking_v1.IngressServiceBackend) networking_v1.IngressServiceBackend {
	if port, err := conversion.ResolveServicePort(p.input, namespace, &backend); err == nil {
		return networking_v1.IngressServiceBackend{Name: backend.Name, Port: networking_v1.ServiceBackendPort{Number: port}}
	}
	return backend
}

func (p Provider) grpcServiceBackends(ingress networking_v1.Ingress) []networking_v1.IngressServiceBackend {
	var backends []networking_v1.IngressServiceBackend
	if ingress.Spec.DefaultBackend != nil && ingress.Spec.DefaultBackend.Service != nil {
		backends = append(backends, p.grpcServiceBackend(ingress.Namespace, *ingress.Spec.DefaultBackend.Service))
	}
	for _, rule := range ingress.Spec.Rules {
		if rule.HTTP == nil {
			continue
		}
		for _, path := range rule.HTTP.Paths {
			if path.Backend.Service != nil {
				backends = append(backends, p.grpcServiceBackend(ingress.Namespace, *path.Backend.Service))
			}
		}
	}
	return backends
}
