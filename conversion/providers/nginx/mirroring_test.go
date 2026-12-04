package nginx

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const (
	mirrorTestNamespace  = "default"
	shadowServiceName    = "shadow"
	mirrorPortName       = "http"
	reasonURIRewriting   = "URI rewriting"
	backendProtocolHTTPS = "HTTPS"
	existingIngressName  = "existing"
	reasonSearchDomains  = "search domains"
	reasonExternalDNS    = "external"
	mirrorProtocolHTTPS  = "https"
	testMirrorCanaryName = "canary"
)

func mirrorInputs() (Provider, *resources.IngressContext, *conversion.HTTPRouteContext) {
	ingress := resources.NewIngressContext(networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: mirrorTestNamespace, Annotations: map[string]string{
			AnnotationMirrorTarget:      "http://shadow.default.svc.cluster.local:8080$request_uri",
			AnnotationMirrorHost:        "$http_host-shadow",
			AnnotationMirrorRequestBody: "on",
		}},
	})
	input := resources.NewAGICResources(nil, nil)
	input.Services = map[types.NamespacedName]*resources.ServiceContext{
		{Namespace: mirrorTestNamespace, Name: shadowServiceName}: {Service: corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: shadowServiceName, Namespace: mirrorTestNamespace},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
				{Name: mirrorPortName, Port: 8080, TargetPort: intstr.FromString("application"), Protocol: corev1.ProtocolTCP},
				{Name: "web", Port: 80, TargetPort: intstr.FromInt32(9080)},
			}},
		}},
	}
	rule := gatewayv1.HTTPRouteRule{
		Matches: []gatewayv1.HTTPRouteMatch{{Path: &gatewayv1.HTTPPathMatch{
			Type: ptr.To(gatewayv1.PathMatchPathPrefix), Value: ptr.To("/api"),
		}}},
		BackendRefs: []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{
			Name: "primary", Port: ptr.To(gatewayv1.PortNumber(80)),
		}}}},
	}
	route := conversion.NewHTTPRouteContext(&gatewayv1.HTTPRoute{
		TypeMeta:   metav1.TypeMeta{Kind: "HTTPRoute", APIVersion: gatewayv1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: "route", Namespace: mirrorTestNamespace},
		Spec:       gatewayv1.HTTPRouteSpec{Rules: []gatewayv1.HTTPRouteRule{rule, *rule.DeepCopy()}},
	})
	return NewProvider(input), ingress, route
}

func TestMirrorTarget(t *testing.T) {
	tests := []struct {
		name   string
		change func(Provider, *resources.IngressContext, *conversion.HTTPRouteContext)
		status resources.MigrationStatus
		reason string
	}{
		{name: "numeric Service port with named targetPort", status: resources.MigrationStatusCompleted},
		{name: "default HTTP port", change: func(_ Provider, i *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			i.Annotations[AnnotationMirrorTarget].Value = "http://shadow.default.svc.cluster.local$request_uri"
		}, status: resources.MigrationStatusCompleted},
		{name: "default body on", change: func(_ Provider, i *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			delete(i.Annotations, AnnotationMirrorRequestBody)
		}, status: resources.MigrationStatusCompleted},
		{name: "namespace DNS", change: func(_ Provider, i *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			i.Annotations[AnnotationMirrorTarget].Value = "http://shadow.default:8080$request_uri"
		}, status: resources.MigrationStatusNotSupported, reason: reasonSearchDomains},
		{name: "service DNS", change: func(_ Provider, i *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			i.Annotations[AnnotationMirrorTarget].Value = "http://shadow.default.svc:8080$request_uri"
		}, status: resources.MigrationStatusNotSupported, reason: reasonSearchDomains},
		{name: "full DNS", change: func(_ Provider, i *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			i.Annotations[AnnotationMirrorTarget].Value = "http://shadow.default.svc.cluster.local:8080$request_uri"
		}, status: resources.MigrationStatusCompleted},
		{name: "absolute DNS", change: mirrorTarget("http://shadow.default.svc.cluster.local.:8080$request_uri"),
			status: resources.MigrationStatusCompleted},
		{name: "unqualified DNS is ambiguous", change: mirrorTarget("http://shadow:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: reasonSearchDomains},
		{name: "two-label public-looking DNS", change: mirrorTarget("http://api.dev:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: reasonSearchDomains},
		{name: "no URI forwards NGINX internal mirror path", change: mirrorTarget("http://shadow:8080"),
			status: resources.MigrationStatusNotSupported, reason: "$request_uri"},
		{name: "literal path", change: mirrorTarget("http://shadow:8080/copy"),
			status: resources.MigrationStatusNotSupported, reason: reasonURIRewriting},
		{name: "prefix path", change: mirrorTarget("http://shadow:8080/copy$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: reasonURIRewriting},
		{name: "query rewrite", change: mirrorTarget("http://shadow:8080?debug=1$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: reasonURIRewriting},
		{name: "other variable", change: mirrorTarget("http://$service:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: "variables"},
		{name: backendProtocolHTTPS, change: mirrorTarget("https://shadow:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: "TLS"},
		{name: "external URL", change: mirrorTarget("http://example.org:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: reasonExternalDNS},
		{name: "cross namespace", change: mirrorTarget("http://shadow.other.svc.cluster.local:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: "ReferenceGrant"},
		{name: "IP target", change: mirrorTarget("http://10.0.0.1:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: reasonExternalDNS},
		{name: "custom cluster domain", change: mirrorTarget("http://shadow.default.svc.custom.local:8080$request_uri"),
			status: resources.MigrationStatusNotSupported, reason: reasonExternalDNS},
		{name: "unknown Service", change: mirrorTarget("http://missing.default.svc.cluster.local:8080$request_uri"),
			status: resources.MigrationStatusError, reason: "no input Service"},
		{name: "targetPort is not Service port", change: mirrorTarget("http://shadow.default.svc.cluster.local:9080$request_uri"),
			status: resources.MigrationStatusError, reason: "targetPort"},
		{name: "named URL port is invalid", change: mirrorTarget("http://shadow:http$request_uri"),
			status: resources.MigrationStatusError, reason: "absolute URL"},
		{name: "port range", change: mirrorTarget("http://shadow.default.svc.cluster.local:65536$request_uri"),
			status: resources.MigrationStatusError, reason: "65535"},
		{name: "empty port", change: mirrorTarget("http://shadow.default.svc.cluster.local:$request_uri"),
			status: resources.MigrationStatusError, reason: "port is empty"},
		{name: "empty target", change: mirrorTarget(""), status: resources.MigrationStatusError, reason: "empty"},
		{name: "relative URL", change: mirrorTarget("shadow:8080$request_uri"),
			status: resources.MigrationStatusError, reason: "absolute URL"},
		{name: "credentials", change: mirrorTarget("http://user:password@shadow:8080$request_uri"),
			status: resources.MigrationStatusError, reason: "credentials"},
		{name: "fragment", change: mirrorTarget("http://shadow:8080#fragment$request_uri"),
			status: resources.MigrationStatusError, reason: "fragments"},
		{name: "default NGINX Host differs", change: func(_ Provider, i *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			delete(i.Annotations, AnnotationMirrorHost)
		}, status: resources.MigrationStatusNotSupported, reason: "target hostname"},
		{name: "custom mirror Host", change: mirrorOption(AnnotationMirrorHost, "shadow.internal"),
			status: resources.MigrationStatusNotSupported, reason: "Host"},
		{name: "original Host without suffix", change: mirrorOption(AnnotationMirrorHost, "$http_host"),
			status: resources.MigrationStatusNotSupported, reason: "-shadow"},
		{name: "body disabled", change: mirrorOption(AnnotationMirrorRequestBody, "off"),
			status: resources.MigrationStatusNotSupported, reason: "body"},
		{name: "body boolean means on", change: mirrorOption(AnnotationMirrorRequestBody, "false"),
			status: resources.MigrationStatusCompleted},
		{name: "empty body means on", change: mirrorOption(AnnotationMirrorRequestBody, ""),
			status: resources.MigrationStatusCompleted},
		{name: "uppercase OFF means on", change: mirrorOption(AnnotationMirrorRequestBody, "OFF"),
			status: resources.MigrationStatusCompleted},
		{name: "arbitrary body means on", change: mirrorOption(AnnotationMirrorRequestBody, "anything"),
			status: resources.MigrationStatusCompleted},
		{name: "lowercase HTTP backend", change: mirrorOption(AnnotationBackendProtocol, "http"),
			status: resources.MigrationStatusCompleted},
		{name: "mixed-case HTTP backend", change: mirrorOption(AnnotationBackendProtocol, "Http"),
			status: resources.MigrationStatusCompleted},
		{name: "rewrite annotation", change: mirrorOption(AnnotationRewriteTarget, "/other"),
			status: resources.MigrationStatusNotSupported, reason: "rewrite-target"},
		{name: "Host rewrite annotation", change: mirrorOption(AnnotationUpstreamVhost, "other"),
			status: resources.MigrationStatusNotSupported, reason: "upstream-vhost"},
		{name: "snippet", change: mirrorOption(AnnotationConfigurationSnippet, "proxy_set_header Host other;"),
			status: resources.MigrationStatusNotSupported, reason: "configuration-snippet"},
		{name: "HTTPS backend annotation", change: mirrorOption(AnnotationBackendProtocol, backendProtocolHTTPS),
			status: resources.MigrationStatusNotSupported, reason: "backend-protocol"},
		{name: "ExternalName", change: func(p Provider, _ *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			p.input.Services[types.NamespacedName{Namespace: mirrorTestNamespace, Name: shadowServiceName}].Spec.Type = corev1.ServiceTypeExternalName
		}, status: resources.MigrationStatusNotSupported, reason: "ExternalName"},
		{name: "UDP port", change: func(p Provider, _ *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			p.input.Services[types.NamespacedName{Namespace: mirrorTestNamespace, Name: shadowServiceName}].Spec.Ports[0].Protocol = corev1.ProtocolUDP
		}, status: resources.MigrationStatusNotSupported, reason: "TCP"},
		{name: "TLS appProtocol", change: func(p Provider, _ *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			p.input.Services[types.NamespacedName{Namespace: mirrorTestNamespace, Name: shadowServiceName}].Spec.Ports[0].AppProtocol = ptr.To(mirrorProtocolHTTPS)
		}, status: resources.MigrationStatusNotSupported, reason: "appProtocol"},
		{name: "another ingress enables TLS on mirror Service", change: func(p Provider, _ *resources.IngressContext, _ *conversion.HTTPRouteContext) {
			other := resources.NewIngressContext(networkingv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{Namespace: mirrorTestNamespace, Name: "tls", Annotations: map[string]string{AnnotationBackendProtocol: backendProtocolHTTPS}},
				Spec: networkingv1.IngressSpec{DefaultBackend: &networkingv1.IngressBackend{
					Service: &networkingv1.IngressServiceBackend{Name: shadowServiceName, Port: networkingv1.ServiceBackendPort{Name: mirrorPortName}},
				}},
			})
			p.input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: "tls"}] = other
		}, status: resources.MigrationStatusNotSupported, reason: "another input Ingress"},
		{name: "no rules", change: func(_ Provider, _ *resources.IngressContext, r *conversion.HTTPRouteContext) {
			r.Spec.Rules = nil
		}, status: resources.MigrationStatusNotSupported, reason: "no HTTPRoute"},
		{name: "second rule not forwarding", change: func(_ Provider, _ *resources.IngressContext, r *conversion.HTTPRouteContext) {
			r.Spec.Rules[1].BackendRefs = nil
		}, status: resources.MigrationStatusNotSupported, reason: "forwarding"},
		{name: "permanent redirect code", change: mirrorOption(AnnotationPermanentRedirectCode, "308"),
			status: resources.MigrationStatusNotSupported, reason: "permanent-redirect-code"},
		{name: "temporal redirect code", change: mirrorOption(AnnotationTemporalRedirectCode, "307"),
			status: resources.MigrationStatusNotSupported, reason: "temporal-redirect-code"},
		{name: "empty header annotation still adds a filter", change: mirrorOption(AnnotationConnectionProxyHeader, ""),
			status: resources.MigrationStatusNotSupported, reason: "connection-proxy-header"},
		{name: "app root adds a redirect rule", change: mirrorOption(AnnotationAppRoot, "/app"),
			status: resources.MigrationStatusNotSupported, reason: "app-root"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ingress, route := mirrorInputs()
			if tt.change != nil {
				tt.change(p, ingress, route)
			}
			before := route.HTTPRoute.DeepCopy()
			// Sibling order must not affect group validation or status.
			for _, key := range []string{AnnotationMirrorRequestBody, AnnotationMirrorHost, AnnotationMirrorTarget} {
				if annotation := ingress.Annotations[key]; annotation != nil {
					err := p.GetAnnotationHandlers()[key](resources.NewAGCResourceGraph(), nil, route, ingress, annotation)
					if (err != nil) != (tt.status == resources.MigrationStatusError) && key == AnnotationMirrorTarget {
						t.Fatalf("error = %v, want status %s", err, tt.status)
					}
				}
			}
			assertMirrorAnnotations(t, ingress, route, tt.status, tt.reason)
			if tt.status != resources.MigrationStatusCompleted {
				if !reflect.DeepEqual(before, route.HTTPRoute) {
					t.Fatal("failed mirror validation mutated the route")
				}
				return
			}
			assertMirrorFilters(t, before, route, tt.name == "default HTTP port")
			if err := p.handleMirrorTarget(resources.NewAGCResourceGraph(), nil, route, ingress, ingress.Annotations[AnnotationMirrorTarget]); err != nil {
				t.Fatal(err)
			}
			for _, rule := range route.Spec.Rules {
				if len(rule.Filters) != 1 {
					t.Fatal("repeated handling duplicated the mirror filter")
				}
			}
		})
	}
}

func assertMirrorAnnotations(t *testing.T, ingress *resources.IngressContext, route *conversion.HTTPRouteContext, status resources.MigrationStatus, reason string) {
	t.Helper()
	for _, key := range mirrorAnnotations {
		if annotation := ingress.Annotations[key]; annotation != nil {
			if annotation.Status() != status {
				t.Errorf("%s status = %s, want %s", key, annotation.Status(), status)
			}
			if reason != "" && (len(annotation.Issues) != 1 || !strings.Contains(annotation.Issues[0].Error.Error(), reason)) {
				t.Errorf("%s issues = %+v, want reason %q", key, annotation.Issues, reason)
			}
			if status == resources.MigrationStatusCompleted && !annotation.DestinationResources.Has(resources.NewK8sResourceID(route.HTTPRoute)) {
				t.Errorf("%s missing HTTPRoute destination", key)
			}
			if status != resources.MigrationStatusCompleted && len(annotation.DestinationResources) != 0 {
				t.Errorf("%s has destination despite unsuccessful migration", key)
			}
		}
	}
}

func assertMirrorFilters(t *testing.T, before *gatewayv1.HTTPRoute, route *conversion.HTTPRouteContext, defaultPort bool) {
	t.Helper()
	for idx, rule := range route.Spec.Rules {
		if len(rule.Filters) != 1 || rule.Filters[0].RequestMirror == nil {
			t.Fatalf("rule %d does not have exactly one mirror: %+v", idx, rule.Filters)
		}
		mirror := rule.Filters[0].RequestMirror
		wantPort := gatewayv1.PortNumber(8080)
		if defaultPort {
			wantPort = 80
		}
		if mirror.BackendRef.Name != shadowServiceName || mirror.BackendRef.Port == nil || *mirror.BackendRef.Port != wantPort ||
			mirror.BackendRef.Namespace != nil || mirror.Percent != nil || mirror.Fraction != nil {
			t.Errorf("unexpected mirror destination or sampling: %+v", mirror)
		}
		if !reflect.DeepEqual(before.Spec.Rules[idx].BackendRefs, rule.BackendRefs) ||
			!reflect.DeepEqual(before.Spec.Rules[idx].Matches, rule.Matches) {
			t.Error("primary backend or request path changed")
		}
	}
}

func TestMirrorSiblingOrder(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		p, ingress, route := mirrorInputs()
		if invalid {
			ingress.Annotations[AnnotationMirrorRequestBody].Value = "off"
		}
		for _, key := range []string{AnnotationMirrorTarget, AnnotationMirrorHost, AnnotationMirrorRequestBody} {
			if err := p.GetAnnotationHandlers()[key](resources.NewAGCResourceGraph(), nil, route, ingress, ingress.Annotations[key]); err != nil {
				t.Fatal(err)
			}
		}
		for _, key := range mirrorAnnotations {
			expected := resources.MigrationStatusCompleted
			if invalid {
				expected = resources.MigrationStatusNotSupported
			}
			if ingress.Annotations[key].Status() != expected {
				t.Fatalf("target-first order produced %s instead of %s", ingress.Annotations[key].Status(), expected)
			}
		}
	}
}

func mirrorTarget(value string) func(Provider, *resources.IngressContext, *conversion.HTTPRouteContext) {
	return mirrorOption(AnnotationMirrorTarget, value)
}

func mirrorOption(key, value string) func(Provider, *resources.IngressContext, *conversion.HTTPRouteContext) {
	return func(_ Provider, ingress *resources.IngressContext, _ *conversion.HTTPRouteContext) {
		ingress.Annotations[key] = resources.NewIngressAnnotationContext(key, value)
	}
}

func TestMirrorBackendReferencesAndOrphans(t *testing.T) {
	t.Run("numeric backend without Service manifest", func(t *testing.T) {
		p, ingress, _ := mirrorInputs()
		p.input.Services = nil
		backendIngress := networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Namespace: mirrorTestNamespace, Name: existingIngressName},
			Spec: networkingv1.IngressSpec{DefaultBackend: &networkingv1.IngressBackend{
				Service: &networkingv1.IngressServiceBackend{Name: shadowServiceName, Port: networkingv1.ServiceBackendPort{Number: 8080}},
			}},
		}
		p.input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: existingIngressName}] = resources.NewIngressContext(backendIngress)
		if _, _, err := p.resolveMirror(ingress, ingress.Annotations[AnnotationMirrorTarget].Value); err != nil {
			t.Fatal(err)
		}
		backendIngress.Spec.DefaultBackend.Service.Port = networkingv1.ServiceBackendPort{Name: mirrorPortName}
		p.input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: existingIngressName}] = resources.NewIngressContext(backendIngress)
		if _, code, err := p.resolveMirror(ingress, ingress.Annotations[AnnotationMirrorTarget].Value); err == nil || code != resources.IssueNGINXMirrorInvalid {
			t.Fatal("unresolved named port must not be guessed")
		}
	})
	for _, key := range []string{AnnotationMirrorHost, AnnotationMirrorRequestBody} {
		t.Run("orphan "+key, func(t *testing.T) {
			p, ingress, route := mirrorInputs()
			delete(ingress.Annotations, AnnotationMirrorTarget)
			annotation := ingress.Annotations[key]
			err := p.handleMirrorOption(resources.NewAGCResourceGraph(), nil, route, ingress, annotation)
			if err == nil || annotation.Status() != resources.MigrationStatusError || len(annotation.DestinationResources) != 0 {
				t.Fatal("orphan mirror option must be reported as an error")
			}
		})
	}
}

func TestMirrorRollbackAcrossRoutes(t *testing.T) {
	p, ingress, first := mirrorInputs()
	second := conversion.NewHTTPRouteContext(first.HTTPRoute.DeepCopy())
	second.Name = "second"
	second.Spec.Rules[0].BackendRefs = nil
	graph := resources.AGCResourceGraph{HTTPRoutes: map[types.NamespacedName]*gatewayv1.HTTPRoute{}}
	target := ingress.Annotations[AnnotationMirrorTarget]
	for _, route := range []*conversion.HTTPRouteContext{first, second} {
		nn := types.NamespacedName{Namespace: route.Namespace, Name: route.Name}
		ingress.HTTPRoutes = append(ingress.HTTPRoutes, nn)
		if err := p.handleMirrorTarget(graph, nil, route, ingress, target); err != nil {
			t.Fatal(err)
		}
		graph.HTTPRoutes[nn] = route.HTTPRoute
	}
	// A later invocation must not re-add filters or flip the status back.
	if err := p.handleMirrorTarget(graph, nil, first, ingress, target); err != nil {
		t.Fatal(err)
	}
	for _, route := range graph.HTTPRoutes {
		for _, rule := range route.Spec.Rules {
			for _, filter := range rule.Filters {
				if filter.Type == gatewayv1.HTTPRouteFilterRequestMirror {
					t.Fatalf("route %s kept a mirror filter after another route failed", route.Name)
				}
			}
		}
	}
	for _, key := range mirrorAnnotations {
		annotation := ingress.Annotations[key]
		if annotation.Status() != resources.MigrationStatusNotSupported || len(annotation.DestinationResources) != 0 || len(annotation.Issues) != 1 {
			t.Fatalf("%s: status %s, destinations %v, issues %v", key, annotation.Status(), annotation.DestinationResources, annotation.Issues)
		}
	}
}

func TestMirrorCanaryAnnotationsIgnored(t *testing.T) {
	for _, orphan := range []bool{false, true} {
		for _, targetFirst := range []bool{false, true} {
			p, ingress, route := mirrorInputs()
			ingress.Ingress.Annotations[AnnotationCanary] = annotationValueTrue
			ingress.Annotations[AnnotationCanary] = resources.NewIngressAnnotationContext(AnnotationCanary, annotationValueTrue)
			ingress.Annotations[AnnotationMirrorTarget].Value = "not a URL"
			ingress.Annotations[AnnotationMirrorHost].Value = "unsupported"
			ingress.Annotations[AnnotationMirrorRequestBody].Value = "off"
			if orphan {
				delete(ingress.Annotations, AnnotationMirrorTarget)
			}
			order := []string{AnnotationMirrorHost, AnnotationMirrorRequestBody, AnnotationMirrorTarget}
			if targetFirst {
				order = []string{AnnotationMirrorTarget, AnnotationMirrorRequestBody, AnnotationMirrorHost}
			}
			before := route.HTTPRoute.DeepCopy()
			for range 2 {
				for _, key := range order {
					if annotation := ingress.Annotations[key]; annotation != nil {
						if err := p.GetAnnotationHandlers()[key](resources.NewAGCResourceGraph(), nil, route, ingress, annotation); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			assertMirrorAnnotations(t, ingress, route, resources.MigrationStatusWarning, "ignored")
			if !reflect.DeepEqual(before, route.HTTPRoute) {
				t.Fatal("ignored canary annotations mutated the route")
			}
		}
	}
}

func TestMirrorWithCanary(t *testing.T) {
	tests := []struct {
		name        string
		change      func(*networkingv1.Ingress)
		unsupported bool
	}{
		{name: "matching location", unsupported: true},
		{name: "other namespace still merges", change: func(i *networkingv1.Ingress) {
			i.Namespace = "other"
		}, unsupported: true},
		{name: "disabled canary", change: func(i *networkingv1.Ingress) {
			i.Annotations[AnnotationCanary] = "false"
		}},
		{name: "uppercase canary enabled", change: func(i *networkingv1.Ingress) {
			i.Annotations[AnnotationCanary] = "TRUE"
		}, unsupported: true},
		{name: "different host", change: func(i *networkingv1.Ingress) {
			i.Spec.Rules[0].Host = "other.example.com"
		}},
		{name: "wildcard is a distinct server", change: func(i *networkingv1.Ingress) {
			i.Spec.Rules[0].Host = "*.example.com"
		}},
		{name: "different path", change: func(i *networkingv1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].Path = "/different"
		}},
		{name: "different path type", change: func(i *networkingv1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].PathType = ptr.To(networkingv1.PathTypeExact)
		}},
		{name: "default path type", change: func(i *networkingv1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths[0].PathType = nil
		}, unsupported: true},
		{name: "no HTTP paths", change: func(i *networkingv1.Ingress) {
			i.Spec.Rules[0].HTTP = nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ingress, route := mirrorInputs()
			ingress.Ingress.Spec.Rules = []networkingv1.IngressRule{{
				Host: "app.example.com",
				IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{
					Paths: []networkingv1.HTTPIngressPath{{
						Path: "/api", PathType: ptr.To(networkingv1.PathTypePrefix),
						Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
							Name: "primary", Port: networkingv1.ServiceBackendPort{Number: 80},
						}},
					}},
				}},
			}}
			canary := ingress.Ingress.DeepCopy()
			canary.Name = testMirrorCanaryName
			canary.Annotations = map[string]string{AnnotationCanary: annotationValueTrue}
			canary.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Name = testMirrorCanaryName
			if tt.change != nil {
				tt.change(canary)
			}
			p.input.IngressContexts[types.NamespacedName{Namespace: canary.Namespace, Name: canary.Name}] = resources.NewIngressContext(*canary)
			before := route.HTTPRoute.DeepCopy()
			if err := p.handleMirrorTarget(resources.NewAGCResourceGraph(), nil, route, ingress, ingress.Annotations[AnnotationMirrorTarget]); err != nil {
				t.Fatal(err)
			}
			if tt.unsupported {
				assertMirrorAnnotations(t, ingress, route, resources.MigrationStatusNotSupported, testMirrorCanaryName)
				if !reflect.DeepEqual(before, route.HTTPRoute) {
					t.Fatal("unsupported main-plus-canary mirror mutated primary routing")
				}
			} else {
				assertMirrorAnnotations(t, ingress, route, resources.MigrationStatusCompleted, "")
				assertMirrorFilters(t, before, route, false)
			}
		})
	}
}

func TestMirrorOtherIngressHTTPProtocol(t *testing.T) {
	for _, protocol := range []string{"HTTP", "http", "HtTp", mirrorProtocolHTTPS} {
		t.Run(protocol, func(t *testing.T) {
			p, ingress, _ := mirrorInputs()
			other := resources.NewIngressContext(networkingv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{Namespace: mirrorTestNamespace, Name: existingIngressName,
					Annotations: map[string]string{AnnotationBackendProtocol: protocol}},
				Spec: networkingv1.IngressSpec{DefaultBackend: &networkingv1.IngressBackend{
					Service: &networkingv1.IngressServiceBackend{Name: shadowServiceName, Port: networkingv1.ServiceBackendPort{Number: 8080}},
				}},
			})
			p.input.IngressContexts[types.NamespacedName{Namespace: mirrorTestNamespace, Name: existingIngressName}] = other
			_, code, err := p.resolveMirror(ingress, ingress.Annotations[AnnotationMirrorTarget].Value)
			if strings.EqualFold(protocol, "HTTP") {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || code != resources.IssueNGINXMirrorUnsupported {
				t.Fatal("non-HTTP mirror Service protocol was accepted")
			}
		})
	}
}
