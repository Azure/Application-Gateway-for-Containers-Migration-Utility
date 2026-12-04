package aggregation

import (
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/kubernetes"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const annotationMirrorTarget = "nginx.ingress.kubernetes.io/mirror-target"

func ingressNamespace(ingress *resources.IngressContext) string {
	if ingress.Ingress.Namespace == "" {
		return corev1.NamespaceDefault
	}
	return ingress.Ingress.Namespace
}

func hasMirrorTarget(ingress *resources.IngressContext) bool {
	_, ok := ingress.Annotations[annotationMirrorTarget]
	return ok
}

func hasMirrorTargets(input resources.AGICResources) bool {
	for _, ingress := range input.IngressContexts {
		if hasMirrorTarget(ingress) {
			return true
		}
	}
	return false
}

// serviceLookupNamespaces returns the sorted namespaces whose Services are needed to
// resolve named backend ports and, when includeMirrors is set, NGINX request mirror targets.
func serviceLookupNamespaces(input resources.AGICResources, includeMirrors bool) []string {
	namespaces := sets.New(namedPortNamespaces(input)...)
	if includeMirrors {
		for _, ingress := range input.IngressContexts {
			if hasMirrorTarget(ingress) {
				namespaces.Insert(ingressNamespace(ingress))
			}
		}
	}
	ordered := namespaces.UnsortedList()
	slices.Sort(ordered)
	return ordered
}

func namedPortNamespaces(input resources.AGICResources) []string {
	namespaces := sets.New[string]()
	for _, ingress := range input.IngressContexts {
		for _, rule := range ingress.Ingress.Spec.Rules {
			if rule.HTTP == nil {
				continue
			}
			for _, path := range rule.HTTP.Paths {
				if service := path.Backend.Service; service != nil && service.Port.Name != "" {
					namespaces.Insert(ingressNamespace(ingress))
				}
			}
		}
	}
	ordered := namespaces.UnsortedList()
	slices.Sort(ordered)
	return ordered
}

func (a Aggregator) collectServicesFromFiles(paths ...string) (map[types.NamespacedName]*resources.ServiceContext, error) {
	services := make(map[types.NamespacedName]*resources.ServiceContext)
	for _, path := range paths {
		objects, err := a.readUnstructuredFromFile(path)
		if err != nil {
			return nil, err
		}
		for _, obj := range objects {
			if obj.GetKind() != "Service" || obj.GetAPIVersion() != "v1" {
				continue
			}
			var service corev1.Service
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &service); err != nil {
				return nil, fmt.Errorf("failed to decode Service in %q: %w", path, err)
			}
			namespace := service.Namespace
			if namespace == "" {
				namespace = corev1.NamespaceDefault
			}
			services[types.NamespacedName{Namespace: namespace, Name: service.Name}] = &resources.ServiceContext{Service: service}
		}
	}
	return services, nil
}

// collectServicesFromCluster lists Services only in the given namespaces. List failures
// are returned per namespace so unaffected routing can still be migrated.
func collectServicesFromCluster(ctx context.Context, client kubernetes.Interface, namespaces []string) (map[types.NamespacedName]*resources.ServiceContext, map[string]error) {
	services := make(map[types.NamespacedName]*resources.ServiceContext)
	lookupErrors := make(map[string]error)
	for _, namespace := range namespaces {
		list, err := client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			lookupErrors[namespace] = err
			continue
		}
		for _, service := range list.Items {
			services[types.NamespacedName{Namespace: service.Namespace, Name: service.Name}] = &resources.ServiceContext{Service: service}
		}
	}
	return services, lookupErrors
}
