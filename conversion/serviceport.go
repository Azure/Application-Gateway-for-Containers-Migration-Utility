package conversion

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

func (c converter) resolveServicePort(namespace string, backend *networkingv1.IngressServiceBackend) (int32, error) {
	return ResolveServicePort(c.input, namespace, backend)
}

// ResolveServicePort returns the numeric Service port for an Ingress backend, resolving
// named ports through the Service's spec.ports[].port (never targetPort).
func ResolveServicePort(input resources.AGICResources, namespace string, backend *networkingv1.IngressServiceBackend) (int32, error) {
	if backend == nil {
		return 0, fmt.Errorf("backend has no Service reference")
	}
	if backend.Port.Name == "" {
		return backend.Port.Number, nil
	}
	if namespace == "" {
		namespace = corev1.NamespaceDefault
	}
	nn := types.NamespacedName{Namespace: namespace, Name: backend.Name}
	if lookupErr := input.ServiceLookupErrors[namespace]; lookupErr != nil {
		return 0, fmt.Errorf("cannot resolve Service %s port %q: Service lookup failed: %w", nn, backend.Port.Name, lookupErr)
	}
	service := input.Services[nn]
	if service == nil {
		return 0, fmt.Errorf("cannot resolve Service %s port %q: no input Service was provided", nn, backend.Port.Name)
	}
	for _, port := range service.Spec.Ports {
		if port.Name != backend.Port.Name {
			continue
		}
		if port.Protocol != "" && port.Protocol != corev1.ProtocolTCP {
			return 0, fmt.Errorf("service %s port %q uses unsupported protocol %s; expected TCP", nn, port.Name, port.Protocol)
		}
		if port.Port < 1 || port.Port > 65535 {
			return 0, fmt.Errorf("service %s port %q must be between 1 and 65535", nn, port.Name)
		}
		return port.Port, nil
	}
	return 0, fmt.Errorf("service %s has no port named %q", nn, backend.Port.Name)
}
