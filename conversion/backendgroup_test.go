package conversion

import (
	"errors"
	"testing"

	core_v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testDefaultNamespace = "default"
	testFirstService     = "service-1"
	testSecondService    = "service-2"
	testFirstHost        = "host-1"
	testFirstSecret      = "secret-1"
	testFirstDomain      = "example-1.com"
	testSecondDomain     = "example-2.com"
)

func TestBackendGroupApplyEmpty(t *testing.T) {
	for _, group := range []BackendGroup{{}, {services: map[types.NamespacedName]ServiceDetails{}}} {
		err := group.Apply(func(ServiceDetails) error {
			t.Fatal("an empty backend group must not invoke the callback")
			return nil
		})
		if err == nil {
			t.Fatal("applying to an empty backend group must report that no policy was produced")
		}
	}
}

func TestBackendGroupApplyErrors(t *testing.T) {
	wantErr := errors.New("backend policy failed")
	group := BackendGroup{services: map[types.NamespacedName]ServiceDetails{
		{Name: "backend"}: {},
	}}
	for _, applyErr := range []error{nil, wantErr} {
		err := group.Apply(func(ServiceDetails) error { return applyErr })
		if !errors.Is(err, applyErr) {
			t.Fatalf("backend callback error must be preserved: got %v, want %v", err, applyErr)
		}
	}
}

func TestNewBackendGroup(t *testing.T) {
	agicResources := resources.NewAGICResources(nil, nil)
	svc := core_v1.Service{
		Spec: core_v1.ServiceSpec{
			Ports: []core_v1.ServicePort{
				{
					Name: "http",
					Port: 80,
				},
				{
					Name: "https",
					Port: 443,
				},
			},
		},
	}
	agicResources.Services = map[types.NamespacedName]*resources.ServiceContext{
		{Namespace: testDefaultNamespace, Name: testFirstService}: {
			Service: svc,
		},
		{Namespace: testDefaultNamespace, Name: testSecondService}: {
			Service: svc,
		},
	}

	t.Run("A group with a single backend", func(t *testing.T) {
		// conv := newConverter(agicResources, nil)
		routeCtx := &HTTPRouteContext{
			HTTPRoute: ptr.To(testutil.MakeHTTPRoute(testDefaultNamespace, "ingress-1", testutil.HTTPRouteOptions{})),
		}
		group := NewBackendGroup(routeCtx)

		if len(group.services) != 1 {
			t.Fatalf("expected 1 service in backend group, got %d", len(group.services))
		}

		expectedNN := types.NamespacedName{Namespace: testDefaultNamespace, Name: testFirstService}
		svcDetails, ok := group.services[expectedNN]

		if !ok {
			t.Fatalf("expected service %v in backend group, not found", expectedNN)
		}

		if svcDetails.Port == nil || *svcDetails.Port != 80 {
			t.Fatalf("expected port 80 for service %v, got %v", expectedNN, svcDetails.Port)
		}
	})

	t.Run("A group with multiple backends", func(t *testing.T) {
		// conv := newConverter(agicResources)
		// Just a note: I don't think we'll ever have a HTTPRoute with a backend in a different namespace,
		httpRouteContext := &HTTPRouteContext{
			HTTPRoute: ptr.To(testutil.MakeHTTPRoute(testDefaultNamespace, "ingress-1", testutil.HTTPRouteOptions{
				Paths: []testutil.HTTPRoutePathOption{
					{
						Path: "/path-1",
						Backends: []testutil.HTTPRoutePathBackendOption{
							{
								BackendName: testFirstService,
							},
						},
					},
					{
						Path: "/path-2",
						Backends: []testutil.HTTPRoutePathBackendOption{
							{
								BackendName:      testSecondService,
								BackendNamespace: "service-2-ns",
								BackendPort:      8080,
							},
							{
								BackendName:      "service-3",
								BackendNamespace: "service-3-ns",
								BackendPort:      8081,
							},
						},
					},
				},
			})),
		}

		group := NewBackendGroup(httpRouteContext)
		if len(group.services) != 3 {
			t.Fatalf("expected 3 services in backend group, got %d", len(group.services))
		}

		expectedNN1 := types.NamespacedName{Namespace: testDefaultNamespace, Name: testFirstService}
		svcDetails1, ok := group.services[expectedNN1]

		if !ok {
			t.Fatalf("expected service %v in backend group, not found", expectedNN1)
		}

		if svcDetails1.Port == nil || *svcDetails1.Port != 80 {
			t.Fatalf("expected port 80 for service %v, got %v", expectedNN1, svcDetails1.Port)
		}

		expectedNN2 := types.NamespacedName{Namespace: "service-2-ns", Name: testSecondService}
		svcDetails2, ok := group.services[expectedNN2]

		if !ok {
			t.Fatalf("expected service %v in backend group, not found", expectedNN2)
		}

		if svcDetails2.Port == nil || *svcDetails2.Port != 8080 {
			t.Fatalf("expected port 8080 for service %v, got %v", expectedNN2, svcDetails2.Port)
		}

		expectedNN3 := types.NamespacedName{Namespace: "service-3-ns", Name: "service-3"}
		svcDetails3, ok := group.services[expectedNN3]

		if !ok {
			t.Fatalf("expected service %v in backend group, not found", expectedNN3)
		}

		if svcDetails3.Port == nil || *svcDetails3.Port != 8081 {
			t.Fatalf("expected port 8081 for service %v, got %v", expectedNN3, svcDetails3.Port)
		}
	})
}
