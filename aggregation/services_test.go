package aggregation

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

func TestCollectNamedPortServicesFromCluster(t *testing.T) {
	const serviceName = "backend"
	const alphaNamespace = "alpha"
	makeIngress := func(namespace, name string, named bool) networkingv1.Ingress {
		ingress := testutil.MakeIngress(namespace, name, testutil.IngressOptions{Service: serviceName, ServicePortNumber: 80})
		if named {
			ingress.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Port = networkingv1.ServiceBackendPort{Name: "web"}
		}
		return ingress
	}
	input := resources.NewAGICResources([]networkingv1.Ingress{
		makeIngress("zulu", "named", true),
		makeIngress(alphaNamespace, "first", true),
		makeIngress(alphaNamespace, "second", true),
		makeIngress("numeric", "numeric", false),
	}, nil)
	client := fake.NewClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: serviceName, Namespace: alphaNamespace}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: serviceName, Namespace: "zulu"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: serviceName, Namespace: "numeric"}},
	)
	services, lookupErrors := collectServicesFromCluster(t.Context(), client, serviceLookupNamespaces(input, true))
	if len(lookupErrors) != 0 || len(services) != 2 {
		t.Fatalf("services=%v, lookupErrors=%v", services, lookupErrors)
	}
	var namespaces []string
	for _, action := range client.Actions() {
		namespaces = append(namespaces, action.GetNamespace())
	}
	if !reflect.DeepEqual(namespaces, []string{alphaNamespace, "zulu"}) {
		t.Fatalf("expected one sorted lookup per named-port namespace, got %v", namespaces)
	}
	client.PrependReactor("list", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetNamespace() == alphaNamespace {
			return true, nil, errors.New("access denied")
		}
		return false, nil, nil
	})
	services, lookupErrors = collectServicesFromCluster(t.Context(), client, serviceLookupNamespaces(input, true))
	if len(services) != 1 || lookupErrors[alphaNamespace] == nil {
		t.Fatalf("lookup failure must preserve other namespaces: services=%v, errors=%v", services, lookupErrors)
	}
}

func TestNumericPortsDoNotLookupServices(t *testing.T) {
	ingress := testutil.MakeIngress("numeric", "numeric", testutil.IngressOptions{ServicePortNumber: 80})
	client := fake.NewClientset()
	services, lookupErrors := collectServicesFromCluster(t.Context(), client, serviceLookupNamespaces(resources.NewAGICResources([]networkingv1.Ingress{ingress}, nil), true))
	if len(services) != 0 || len(lookupErrors) != 0 || len(client.Actions()) != 0 {
		t.Fatal("numeric-only input performed Service lookups")
	}
}

func TestCollectNamedPortServicesFromFiles(t *testing.T) {
	input, err := NewAggregator(Options{IngressClassName: "nginx"}).AggregateFromFiles(filepath.Join("..", "migration", "testdata", "named-ports.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(input.Services) != 1 || input.Services[types.NamespacedName{Namespace: "apps", Name: "backend"}] == nil {
		t.Fatalf("Service manifest was not collected: %v", input.Services)
	}
}

const mirrorTestNamespace = "demo"

func TestCollectMirrorServicesFromCluster(t *testing.T) {
	input := resources.NewAGICResources([]networkingv1.Ingress{
		{ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: mirrorTestNamespace, Annotations: map[string]string{
			annotationMirrorTarget: "http://shadow:8080$request_uri",
		}}},
	}, nil)
	t.Run("namespace scoped existing Services", func(t *testing.T) {
		client := fake.NewClientset(
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "shadow", Namespace: mirrorTestNamespace}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "unrelated"}},
		)
		services, lookupErrors := collectServicesFromCluster(t.Context(), client, serviceLookupNamespaces(input, true))
		if len(lookupErrors) != 0 {
			t.Fatal(lookupErrors)
		}
		if len(services) != 1 || services[types.NamespacedName{Namespace: mirrorTestNamespace, Name: "shadow"}] == nil {
			t.Fatalf("unexpected Service collection: %+v", services)
		}
		if len(client.Actions()) != 1 || client.Actions()[0].GetNamespace() != mirrorTestNamespace {
			t.Fatal("Services were listed outside the source namespace")
		}
	})
	t.Run("list failure is recorded per namespace", func(t *testing.T) {
		client := fake.NewClientset()
		client.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "", fmt.Errorf("access denied"))
		})
		services, lookupErrors := collectServicesFromCluster(t.Context(), client, serviceLookupNamespaces(input, true))
		if len(services) != 0 || !apierrors.IsForbidden(lookupErrors[mirrorTestNamespace]) {
			t.Fatalf("Service list failure must be recorded for the namespace: %v", lookupErrors)
		}
	})
	t.Run("no mirror requires no additional Service access", func(t *testing.T) {
		client := fake.NewClientset()
		services, lookupErrors := collectServicesFromCluster(t.Context(), client, serviceLookupNamespaces(resources.NewAGICResources(nil, nil), true))
		if len(lookupErrors) != 0 || len(services) != 0 || len(client.Actions()) != 0 {
			t.Fatal("non-mirrored input must not list Services")
		}
	})
	t.Run("mirrors are ignored when not requested", func(t *testing.T) {
		if namespaces := serviceLookupNamespaces(input, false); len(namespaces) != 0 {
			t.Fatalf("AGIC must not list Services for mirror annotations: %v", namespaces)
		}
	})
}
