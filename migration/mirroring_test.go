package migration

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
	"k8s.io/utils/ptr"
	fakectrl "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/aggregation"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion/providers/nginx"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const (
	mirrorTestNamespace = "demo"
	mirroredIngressName = "mirrored"
	mirrorPortName      = "http"
	primaryServiceName  = "primary"
	shadowServiceName   = "shadow"
	reasonSearchDomains = "search domains"
	testCanaryName      = "canary"
)

func TestMigrateMirrorFiles(t *testing.T) {
	opts := Options{ProviderName: ProviderNameNGINX, Aggregation: aggregation.Options{IngressClassName: ProviderNameNGINX}}
	graph, report, err := MigrateFiles(context.Background(), opts, filepath.Join("testdata", "request-mirroring.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	assertMirrorGraph(t, graph, true)
	if len(report.AGICResources.Ingresses) != 1 {
		t.Fatalf("unexpected report: %+v", report.AGICResources)
	}
	ingress := report.AGICResources.Ingresses[0]
	if len(ingress.Annotations.Completed) != 3 || len(ingress.Annotations.Failed) != 0 || len(ingress.Annotations.Unsupported) != 0 {
		t.Fatalf("mirroring annotations were not completed: %+v", ingress.Annotations)
	}
	routes := ingress.MigratedIngressResources.HTTPRoutes
	if len(routes) != 2 || routes[0] == routes[1] {
		t.Fatalf("expected two unique destination routes, got %v", routes)
	}
}

func TestMigrateMirrorReports(t *testing.T) {
	tests := []struct {
		name, key, value, reason string
		invalid                  bool
	}{
		{name: "default Host is not preserved", key: nginx.AnnotationMirrorHost, value: "", reason: "Host"},
		{name: "body omitted", key: nginx.AnnotationMirrorRequestBody, value: "off", reason: "body"},
		{name: "external target", key: nginx.AnnotationMirrorTarget, value: "http://external.example.org$request_uri", reason: "external"},
		{name: "path rewrite", key: nginx.AnnotationMirrorTarget, value: "http://shadow:8080/mirror", reason: "URI"},
		{name: "unresolved", key: nginx.AnnotationMirrorTarget, value: "http://missing.demo.svc.cluster.local:8080$request_uri", reason: "no input Service", invalid: true},
		{name: "invalid URL", key: nginx.AnnotationMirrorTarget, value: "not a URL", reason: "absolute URL", invalid: true},
		{name: "bare name", key: nginx.AnnotationMirrorTarget, value: "http://shadow:8080$request_uri", reason: reasonSearchDomains},
		{name: "namespace name", key: nginx.AnnotationMirrorTarget, value: "http://shadow.demo:8080$request_uri", reason: reasonSearchDomains},
		{name: "service name", key: nginx.AnnotationMirrorTarget, value: "http://shadow.demo.svc:8080$request_uri", reason: reasonSearchDomains},
		{name: "public-looking name", key: nginx.AnnotationMirrorTarget, value: "http://api.dev:8080$request_uri", reason: reasonSearchDomains},
		{name: "cross namespace", key: nginx.AnnotationMirrorTarget, value: "http://shadow.other.svc.cluster.local:8080$request_uri", reason: "ReferenceGrant"},
		{name: "rewrite sibling", key: nginx.AnnotationRewriteTarget, value: "/other", reason: "rewrite-target"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			for _, ingress := range input.IngressContexts {
				ingress.Annotations[tt.key] = resources.NewIngressAnnotationContext(tt.key, tt.value)
			}
			graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			assertMirrorGraph(t, graph, false)
			annotations := report.AGICResources.Ingresses[0].Annotations
			failed := annotations.Unsupported
			if tt.invalid {
				failed = annotations.Failed
			}
			if len(failed) != 3 {
				t.Fatalf("all mirror siblings must report failure, got %+v", annotations)
			}
			for _, annotation := range failed {
				if len(annotation.Issues) != 1 || !strings.Contains(annotation.Issues[0].Message, tt.reason) {
					t.Errorf("missing reason %q: %+v", tt.reason, annotation)
				}
			}
			for _, ingress := range input.IngressContexts {
				for _, key := range []string{nginx.AnnotationMirrorTarget, nginx.AnnotationMirrorHost, nginx.AnnotationMirrorRequestBody} {
					if len(ingress.Annotations[key].DestinationResources) != 0 {
						t.Fatal("unsupported mirror claims an output destination")
					}
				}
				if tt.invalid && ingress.Status != resources.MigrationStatusError {
					t.Fatal("invalid destination did not fail ingress migration")
				}
			}
		})
	}
}

func TestMigrateMirrorBodyValues(t *testing.T) {
	for _, body := range []string{"on", "", testFalse, "OFF", "anything"} {
		t.Run(body, func(t *testing.T) {
			input, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			for _, ingress := range input.IngressContexts {
				ingress.Annotations[nginx.AnnotationMirrorRequestBody].Value = body
				ingress.Annotations[nginx.AnnotationBackendProtocol] = resources.NewIngressAnnotationContext(nginx.AnnotationBackendProtocol, "http")
			}
			graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			assertMirrorGraph(t, graph, true)
			annotations := report.AGICResources.Ingresses[0].Annotations
			if len(annotations.Completed) != 4 || len(annotations.Failed) != 0 || len(annotations.Unsupported) != 0 {
				t.Fatalf("body %q with lowercase HTTP must migrate: %+v", body, annotations)
			}
		})
	}
}

func TestMigrateMirrorCanaries(t *testing.T) {
	for _, mirrorOnMain := range []bool{false, true} {
		for _, mirrorOnCanary := range []bool{false, true} {
			input, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			main := input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: mirroredIngressName}]
			canaryIngress := main.Ingress.DeepCopy()
			canaryIngress.Name = testCanaryName
			canaryIngress.Annotations = map[string]string{
				nginx.AnnotationCanary:              testTrue,
				nginx.AnnotationCanaryByHeader:      "X-Canary",
				nginx.AnnotationCanaryByHeaderValue: "always",
			}
			if mirrorOnCanary {
				canaryIngress.Annotations[nginx.AnnotationMirrorTarget] = "invalid ignored target"
				canaryIngress.Annotations[nginx.AnnotationMirrorHost] = "ignored"
				canaryIngress.Annotations[nginx.AnnotationMirrorRequestBody] = "off"
			}
			if !mirrorOnMain {
				for _, key := range []string{nginx.AnnotationMirrorTarget, nginx.AnnotationMirrorHost, nginx.AnnotationMirrorRequestBody} {
					delete(main.Annotations, key)
					delete(main.Ingress.Annotations, key)
				}
			}
			for i := range canaryIngress.Spec.Rules {
				for j := range canaryIngress.Spec.Rules[i].HTTP.Paths {
					canaryIngress.Spec.Rules[i].HTTP.Paths[j].Backend.Service.Name = testCanaryName
				}
			}
			canary := resources.NewIngressContext(*canaryIngress)
			input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: canaryIngress.Name}] = canary
			graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			if len(graph.HTTPRoutes) != 4 || len(report.AGICResources.Ingresses) != 2 {
				t.Fatal("main or canary primary routing was lost")
			}
			for _, route := range graph.HTTPRoutes {
				for _, rule := range route.Spec.Rules {
					if len(rule.BackendRefs) == 0 {
						t.Fatal("primary routing was lost")
					}
					for _, filter := range rule.Filters {
						if filter.Type == gatewayv1.HTTPRouteFilterRequestMirror {
							t.Fatal("main-plus-canary combination emitted a mirror")
						}
					}
				}
			}
			for _, ingress := range report.AGICResources.Ingresses {
				if len(ingress.Annotations.Failed) != 0 {
					t.Fatalf("ignored canary target must not fail validation: %+v", ingress.Annotations)
				}
				if ingress.Name == mirroredIngressName && mirrorOnMain && len(ingress.Annotations.Unsupported) != 3 {
					t.Fatalf("main mirror must report unsupported: %+v", ingress.Annotations)
				}
				if ingress.Name == canaryIngress.Name && mirrorOnCanary {
					if len(ingress.Annotations.Warnings) != 3 {
						t.Fatalf("canary mirror must report ignored: %+v", ingress.Annotations)
					}
					for _, warning := range ingress.Annotations.Warnings {
						if len(warning.Issues) != 1 || !strings.Contains(warning.Issues[0].Message, "ignored") {
							t.Fatalf("missing ignored reason: %+v", warning)
						}
					}
				}
			}
			assertNoMirrorDestinations(t, main, canary)
		}
	}
}

func assertNoMirrorDestinations(t *testing.T, sources ...*resources.IngressContext) {
	t.Helper()
	for _, source := range sources {
		for _, key := range []string{nginx.AnnotationMirrorTarget, nginx.AnnotationMirrorHost, nginx.AnnotationMirrorRequestBody} {
			if annotation := source.Annotations[key]; annotation != nil && len(annotation.DestinationResources) != 0 {
				t.Fatal("unsupported/ignored mirror claims a destination")
			}
		}
	}
}

func TestMigrateMirrorCluster(t *testing.T) {
	source, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	service := source.Services[types.NamespacedName{Namespace: mirrorTestNamespace, Name: shadowServiceName}].Service
	ingress := source.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: mirroredIngressName}].Ingress
	graph, report, err := MigrateCluster(context.Background(),
		fake.NewClientset(&service),
		fakectrl.NewClientBuilder().WithObjects(&ingress).Build(),
		Options{ProviderName: ProviderNameNGINX})
	if err != nil {
		t.Fatal(err)
	}
	assertMirrorGraph(t, graph, true)
	if len(report.AGICResources.Ingresses[0].Annotations.Completed) != 3 {
		t.Fatal("cluster migration did not collect the mirror Service")
	}
}

func TestMigrateMirrorNamedBackend(t *testing.T) {
	service := corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: mirrorTestNamespace, Name: shadowServiceName},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: mirrorPortName, Port: 8080}}}}
	ingress := networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: mirrorTestNamespace, Name: "source", Annotations: map[string]string{
		nginx.AnnotationMirrorTarget: "http://shadow.demo.svc.cluster.local:8080$request_uri",
		nginx.AnnotationMirrorHost:   "$http_host-shadow",
	}}, Spec: networkingv1.IngressSpec{
		IngressClassName: ptr.To(ProviderNameNGINX),
		DefaultBackend: &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
			Name: shadowServiceName, Port: networkingv1.ServiceBackendPort{Name: mirrorPortName},
		}},
		Rules: []networkingv1.IngressRule{{Host: "example.com", IngressRuleValue: networkingv1.IngressRuleValue{
			HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{
				Path: "/", PathType: ptr.To(networkingv1.PathTypePrefix), Backend: networkingv1.IngressBackend{
					Service: &networkingv1.IngressServiceBackend{Name: primaryServiceName, Port: networkingv1.ServiceBackendPort{Number: 80}},
				},
			}}},
		}}},
	}}
	graph, report, err := MigrateCluster(context.Background(), fake.NewClientset(&service),
		fakectrl.NewClientBuilder().WithObjects(&ingress).Build(), Options{ProviderName: ProviderNameNGINX})
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range graph.HTTPRoutes {
		mirror := route.Spec.Rules[0].Filters[0].RequestMirror
		if mirror == nil || mirror.BackendRef.Port == nil || *mirror.BackendRef.Port != 8080 {
			t.Fatal("named Service port was not resolved to its numeric Service port")
		}
	}
	if len(report.AGICResources.Ingresses[0].Annotations.Completed) != 2 {
		t.Fatal("named port mirror was not reported complete")
	}
}

func assertMirrorGraph(t *testing.T, graph resources.AGCResourceGraph, mirrored bool) {
	t.Helper()
	if len(graph.HTTPRoutes) != 2 || len(graph.ReferenceGrants) != 0 || len(graph.BackendTLSPolicies) != 0 {
		t.Fatalf("unexpected graph destinations/policies: %+v", graph)
	}
	rules := 0
	for _, route := range graph.HTTPRoutes {
		for _, rule := range route.Spec.Rules {
			rules++
			want := []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{
				Name: primaryServiceName, Port: ptr.To(gatewayv1.PortNumber(80)),
			}}}}
			if !reflect.DeepEqual(rule.BackendRefs, want) {
				t.Fatal("primary destination changed")
			}
			count := 0
			for _, filter := range rule.Filters {
				if filter.Type == gatewayv1.HTTPRouteFilterRequestMirror {
					count++
					mirror := filter.RequestMirror
					if mirror == nil || mirror.BackendRef.Name != shadowServiceName || mirror.BackendRef.Port == nil ||
						*mirror.BackendRef.Port != 8080 || mirror.BackendRef.Namespace != nil || mirror.Percent != nil || mirror.Fraction != nil {
						t.Fatalf("wrong mirror behavior: %+v", mirror)
					}
				}
			}
			if (mirrored && count != 1) || (!mirrored && count != 0) {
				t.Fatalf("mirror count = %d, mirrored = %v", count, mirrored)
			}
		}
	}
	if rules != 4 {
		t.Fatalf("lost HTTP rules: %d", rules)
	}
}

func TestMigrateMirrorPartialHostFailure(t *testing.T) {
	named := networkingv1.IngressRule{Host: "named.example.com", IngressRuleValue: networkingv1.IngressRuleValue{
		HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{
			Path: "/", PathType: ptr.To(networkingv1.PathTypePrefix), Backend: networkingv1.IngressBackend{
				Service: &networkingv1.IngressServiceBackend{Name: primaryServiceName, Port: networkingv1.ServiceBackendPort{Name: mirrorPortName}},
			},
		}}},
	}}
	for _, failingFirst := range []bool{true, false} {
		for i := 0; i < 10; i++ {
			input, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			ingress := input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: mirroredIngressName}]
			if failingFirst {
				ingress.Ingress.Spec.Rules = append([]networkingv1.IngressRule{named}, ingress.Ingress.Spec.Rules...)
			} else {
				ingress.Ingress.Spec.Rules = append(ingress.Ingress.Spec.Rules, named)
			}
			graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
			if err != nil {
				t.Fatal(err)
			}
			// The unresolvable named-port host emits no HTTPRoute.
			if len(graph.HTTPRoutes) != 2 {
				t.Fatalf("expected two HTTPRoutes, got %d", len(graph.HTTPRoutes))
			}
			for _, route := range graph.HTTPRoutes {
				for _, rule := range route.Spec.Rules {
					if len(rule.BackendRefs) == 0 {
						t.Fatal("primary routing was not migrated")
					}
					for _, filter := range rule.Filters {
						if filter.Type == gatewayv1.HTTPRouteFilterRequestMirror {
							t.Fatalf("failingFirst=%v: route %s has a mirror filter", failingFirst, route.Name)
						}
					}
				}
			}
			annotations := report.AGICResources.Ingresses[0].Annotations
			if len(annotations.Completed) != 0 || len(annotations.Unsupported) != 3 {
				t.Fatalf("failingFirst=%v: mirror annotations must all be unsupported: %+v", failingFirst, annotations)
			}
			for _, key := range []string{nginx.AnnotationMirrorTarget, nginx.AnnotationMirrorHost, nginx.AnnotationMirrorRequestBody} {
				annotation := ingress.Annotations[key]
				if annotation.Status() == resources.MigrationStatusCompleted || len(annotation.DestinationResources) != 0 {
					t.Fatalf("failingFirst=%v: %s was reported as migrated", failingFirst, key)
				}
			}
		}
	}
}

func TestMigrateMirrorResolvedNamedPortHost(t *testing.T) {
	input, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ingress := input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: mirroredIngressName}]
	ingress.Ingress.Spec.Rules = append(ingress.Ingress.Spec.Rules, networkingv1.IngressRule{Host: "named.example.com", IngressRuleValue: networkingv1.IngressRuleValue{
		HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{
			Path: "/", PathType: ptr.To(networkingv1.PathTypePrefix), Backend: networkingv1.IngressBackend{
				Service: &networkingv1.IngressServiceBackend{Name: primaryServiceName, Port: networkingv1.ServiceBackendPort{Name: mirrorPortName}},
			},
		}}},
	}})
	input.Services[types.NamespacedName{Namespace: mirrorTestNamespace, Name: primaryServiceName}] = &resources.ServiceContext{Service: corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: primaryServiceName, Namespace: mirrorTestNamespace},
		Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: mirrorPortName, Port: 80}}},
	}}
	graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.HTTPRoutes) != 3 {
		t.Fatalf("expected three HTTPRoutes, got %d", len(graph.HTTPRoutes))
	}
	for _, route := range graph.HTTPRoutes {
		for _, rule := range route.Spec.Rules {
			if !slices.ContainsFunc(rule.Filters, func(filter gatewayv1.HTTPRouteFilter) bool {
				return filter.Type == gatewayv1.HTTPRouteFilterRequestMirror
			}) {
				t.Fatalf("route %s lacks a mirror filter", route.Name)
			}
		}
	}
	if annotations := report.AGICResources.Ingresses[0].Annotations; len(annotations.Completed) != 3 {
		t.Fatalf("mirror annotations must complete: %+v", annotations)
	}
}

func TestMigrateMirrorClusterServiceListForbidden(t *testing.T) {
	source, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	ingress := source.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: mirroredIngressName}].Ingress
	client := fake.NewClientset()
	client.PrependReactor("list", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "services"}, "", errors.New("access denied"))
	})
	graph, report, err := MigrateCluster(context.Background(), client,
		fakectrl.NewClientBuilder().WithObjects(&ingress).Build(), Options{ProviderName: ProviderNameNGINX})
	if err != nil {
		t.Fatalf("Service list failure must not abort migration: %v", err)
	}
	assertMirrorGraph(t, graph, false)
	annotations := report.AGICResources.Ingresses[0].Annotations
	if len(annotations.Failed) != 3 || len(annotations.Completed) != 0 {
		t.Fatalf("mirror annotations must fail: %+v", annotations)
	}
	for _, annotation := range annotations.Failed {
		if len(annotation.Issues) != 1 || !strings.Contains(annotation.Issues[0].Message, "Service lookup") {
			t.Errorf("missing Service lookup reason: %+v", annotation)
		}
	}
}

// Annotation handlers run in map iteration order, so redirect code annotations
// must reject mirroring regardless of whether their filters were added first.
func TestMigrateMirrorRedirectCodeDeterministic(t *testing.T) {
	for _, code := range []struct{ key, value string }{
		{nginx.AnnotationPermanentRedirectCode, "308"},
		{nginx.AnnotationTemporalRedirectCode, "307"},
	} {
		t.Run(code.key, func(t *testing.T) {
			var firstGraph resources.AGCResourceGraph
			var firstReport any
			for i := 0; i < 50; i++ {
				input, err := aggregation.NewAggregator(aggregation.Options{IngressClassName: ProviderNameNGINX}).AggregateFromFiles(filepath.Join("testdata", "request-mirroring.yaml"))
				if err != nil {
					t.Fatal(err)
				}
				ingress := input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: mirroredIngressName}]
				ingress.Annotations[code.key] = resources.NewIngressAnnotationContext(code.key, code.value)
				graph, report, err := migrate(input, reporting.AGICResourcesSourceFiles, Options{ProviderName: ProviderNameNGINX})
				if err != nil {
					t.Fatal(err)
				}
				for _, route := range graph.HTTPRoutes {
					for _, rule := range route.Spec.Rules {
						for _, filter := range rule.Filters {
							if filter.Type == gatewayv1.HTTPRouteFilterRequestMirror {
								t.Fatalf("run %d: route %s has a mirror filter", i, route.Name)
							}
						}
					}
				}
				annotations := report.AGICResources.Ingresses[0].Annotations
				unsupported := 0
				for _, annotation := range annotations.Unsupported {
					if strings.Contains(annotation.Issues[0].Message, code.key) {
						unsupported++
					}
				}
				if unsupported != 3 || len(annotations.Failed) != 0 {
					t.Fatalf("run %d: mirror annotations must be unsupported because of %s: %+v", i, code.key, annotations)
				}
				for _, key := range []string{nginx.AnnotationMirrorTarget, nginx.AnnotationMirrorHost, nginx.AnnotationMirrorRequestBody} {
					if ingress.Annotations[key].Status() != resources.MigrationStatusNotSupported {
						t.Fatalf("run %d: %s status = %s", i, key, ingress.Annotations[key].Status())
					}
				}
				if i == 0 {
					firstGraph, firstReport = graph, report.AGICResources
				} else if !reflect.DeepEqual(firstGraph, graph) || !reflect.DeepEqual(firstReport, report.AGICResources) {
					t.Fatalf("run %d produced different output", i)
				}
			}
		})
	}
}
