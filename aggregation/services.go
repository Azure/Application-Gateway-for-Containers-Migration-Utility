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

func namedPortNamespaces(input resources.AGICResources) []string {
	namespaces := sets.New[string]()
	for _, ingress := range input.IngressContexts {
		for _, rule := range ingress.Ingress.Spec.Rules {
			if rule.HTTP == nil {
				continue
			}
			for _, path := range rule.HTTP.Paths {
				if service := path.Backend.Service; service != nil && service.Port.Name != "" {
					namespace := ingress.Ingress.Namespace
					if namespace == "" {
						namespace = corev1.NamespaceDefault
					}
					namespaces.Insert(namespace)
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

func collectNamedPortServicesFromCluster(ctx context.Context, client kubernetes.Interface, input resources.AGICResources) (map[types.NamespacedName]*resources.ServiceContext, map[string]error) {
	services := make(map[types.NamespacedName]*resources.ServiceContext)
	lookupErrors := make(map[string]error)
	for _, namespace := range namedPortNamespaces(input) {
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
