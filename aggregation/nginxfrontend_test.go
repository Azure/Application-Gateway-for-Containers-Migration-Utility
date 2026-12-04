package aggregation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testFrontendNamespace = "apps"
	testTrue              = "true"
	testNGINXName         = "nginx"
	testAppLabel          = "app"
	testPublicName        = "public"
	testPrivateClassArg   = "--ingress-class=nginx-private"
	testNoLBService       = "no matching LoadBalancer Service"
	testUnrelated         = "unrelated"
	testServices          = "services"
	testIngressClasses    = "ingressclasses"
	testExternalDNS       = "external-dns"
	testExternalDNSImage  = "registry.k8s.io/external-dns/external-dns:v0.15.0"
	testNodePortName      = "nginx-nodeport"
)

func nginxFrontendFixture() (resources.AGICResources, nginxFrontendInputs) {
	ingress := testutil.MakeIngress(testFrontendNamespace, "example", testutil.IngressOptions{})
	class := "nginx-private"
	ingress.Spec.IngressClassName = &class
	controller := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": appRoutingGroup + "/v1alpha1",
		"kind":       appRoutingKind,
		"metadata":   map[string]interface{}{"name": "internal"},
		"spec": map[string]interface{}{
			"ingressClassName": class,
			"loadBalancerAnnotations": map[string]interface{}{
				internalLBAnnotation: testTrue,
			},
		},
	}}
	return resources.NewAGICResources([]networking.Ingress{ingress}, nil), nginxFrontendInputs{
		controllers: []unstructured.Unstructured{controller},
		classes: []networking.IngressClass{{
			ObjectMeta: metav1.ObjectMeta{Name: class},
			Spec:       networking.IngressClassSpec{Controller: "example.com/private"},
		}},
		workloads: []nginxWorkload{{
			namespace: "app-routing-system",
			name:      testNGINXName,
			template: core.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{testAppLabel: testNGINXName}},
				Spec: core.PodSpec{Containers: []core.Container{{
					Name:  "controller",
					Image: "registry.k8s.io/ingress-nginx/controller:v1.12.0@sha256:0123",
					Args:  []string{"--ingress-class=" + class, "--controller-class=example.com/private"},
				}}},
			},
		}},
		services: []core.Service{{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "app-routing-system", Name: testNGINXName,
				Annotations: map[string]string{internalLBAnnotation: testTrue},
			},
			Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, Selector: map[string]string{testAppLabel: testNGINXName}},
		}},
	}
}

func TestInferNGINXFrontends(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*nginxFrontendInputs)
		private bool
		missing bool
		unknown string
		err     string
	}{
		{name: "app-routing and Service private", private: true},
		{name: "app-routing CR only", private: true, change: func(data *nginxFrontendInputs) {
			data.workloads = nil
			data.services = nil
		}},
		{name: "Deployment and Service only", private: true, change: func(data *nginxFrontendInputs) { data.controllers = nil }},
		{name: "default namespace", private: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.workloads[0].namespace = "default"
			data.services[0].Namespace = ""
		}},
		{name: testPublicName, change: func(data *nginxFrontendInputs) {
			unstructured.RemoveNestedField(data.controllers[0].Object, "spec", "loadBalancerAnnotations")
			data.services[0].Annotations = nil
		}},
		{name: "explicit public", change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.services[0].Annotations[internalLBAnnotation] = "false"
		}},
		{name: "split arguments", private: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.workloads[0].template.Spec.Containers[0].Args = []string{"--ingress-class", "nginx-private", "--controller-class", "example.com/private"}
		}},
		{name: "controller class binding", private: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.workloads[0].template.Spec.Containers[0].Args = []string{"--controller-class=example.com/private"}
		}},
		{name: "default controller class", private: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.classes[0].Spec.Controller = "k8s.io/ingress-nginx"
			data.workloads[0].template.Spec.Containers[0].Args = []string{testPrivateClassArg}
		}},
		{name: "legacy class without IngressClass", private: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.classes = nil
		}},
		{name: "unrelated controller and private Service", missing: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.workloads[0].template.Spec.Containers[0].Args = []string{"--controller-class=unrelated.example.com/controller"}
		}},
		{name: "no controller configuration", missing: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.workloads = nil
		}},
		{name: "Service selector mismatch", unknown: testNoLBService, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.services[0].Spec.Selector[testAppLabel] = testUnrelated
		}},
		{name: "Service namespace mismatch", unknown: testNoLBService, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.services[0].Namespace = testUnrelated
		}},
		{name: "selectorless Service", unknown: testNoLBService, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.services[0].Spec.Selector = nil
		}},
		{name: "NodePort exposure is unknown", unknown: testNoLBService, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.services[0].Spec.Type = core.ServiceTypeNodePort
		}},
		{name: "conflicting desired and observed exposure", unknown: "both public and internal exposures exist", change: func(data *nginxFrontendInputs) {
			data.services[0].Annotations = nil
		}},
		{name: "dual public and private Services", unknown: "both public and internal exposures exist", change: func(data *nginxFrontendInputs) {
			public := data.services[0].DeepCopy()
			public.Name = testPublicName
			public.Annotations = nil
			data.services = append(data.services, *public)
		}},
		{name: "invalid Service annotation", err: "expected \"true\" or \"false\"", change: func(data *nginxFrontendInputs) {
			data.services[0].Annotations[internalLBAnnotation] = "TRUE"
		}},
		{name: "invalid controller annotation", err: "invalid loadBalancerAnnotations", change: func(data *nginxFrontendInputs) {
			if err := unstructured.SetNestedField(data.controllers[0].Object, map[string]interface{}{internalLBAnnotation: true}, "spec", "loadBalancerAnnotations"); err != nil {
				panic(err)
			}
		}},
		{name: "invalid controller class", err: "invalid spec.ingressClassName", change: func(data *nginxFrontendInputs) {
			if err := unstructured.SetNestedField(data.controllers[0].Object, true, "spec", "ingressClassName"); err != nil {
				panic(err)
			}
		}},
		{name: "empty controller class argument is skipped", missing: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			data.workloads[0].template.Spec.Containers[0].Args = []string{testPrivateClassArg, "--controller-class"}
		}},
		{name: "unrelated controller with empty ingress class does not fail", private: true, change: func(data *nginxFrontendInputs) {
			data.controllers = nil
			unrelated := data.workloads[0]
			unrelated.name = testUnrelated
			unrelated.template = *data.workloads[0].template.DeepCopy()
			unrelated.template.Spec.Containers[0].Args = []string{"--ingress-class="}
			data.workloads = append(data.workloads, unrelated)
		}},
		{name: "invalid value wins over unknown exposure", err: "expected \"true\" or \"false\"", change: func(data *nginxFrontendInputs) {
			public := data.services[0].DeepCopy()
			public.Name = testPublicName
			public.Annotations = nil
			invalid := data.services[0].DeepCopy()
			invalid.Name = "invalid"
			invalid.Annotations = map[string]string{internalLBAnnotation: "yes"}
			data.services = append(data.services, *public, *invalid)
		}},
		{name: "hostNetwork controller with app-routing CR uses the CR exposure", private: true, change: func(data *nginxFrontendInputs) {
			data.workloads[0].template.Spec.HostNetwork = true
			data.services = nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, data := nginxFrontendFixture()
			if tt.change != nil {
				tt.change(&data)
			}
			frontends := NewAggregator(Options{}).inferNGINXFrontends(input, data)
			frontend, found := frontends["nginx-private"]
			if found == tt.missing {
				t.Fatalf("unexpected frontend presence: %+v", frontends)
			}
			if tt.missing {
				return
			}
			switch {
			case tt.err != "":
				if frontend.Err == nil || !strings.Contains(frontend.Err.Error(), tt.err) {
					t.Fatalf("expected error %q, got %+v", tt.err, frontend)
				}
			case tt.unknown != "":
				if frontend.Err != nil || frontend.Private || !strings.Contains(frontend.Unknown, tt.unknown) {
					t.Fatalf("expected unknown exposure %q, got %+v", tt.unknown, frontend)
				}
			case frontend.Err != nil || frontend.Unknown != "" || frontend.Private != tt.private || frontend.Source == "":
				t.Fatalf("unexpected frontend inference: %+v", frontend)
			}
		})
	}
}

func TestNGINXFrontendDiscoveryAPIErrors(t *testing.T) {
	input, data := nginxFrontendFixture()
	deployment := &apps.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: data.workloads[0].namespace, Name: testNGINXName},
		Spec:       apps.DeploymentSpec{Template: data.workloads[0].template},
	}
	for _, tt := range []struct {
		name        string
		err         error
		servicesErr error
		fail        bool
		unknown     bool
	}{
		{name: "CRD not installed", err: &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: appRoutingGroup, Kind: appRoutingKind + "List"}}},
		{name: "CRD not found", err: apierrors.NewNotFound(schema.GroupResource{Group: appRoutingGroup, Resource: "nginxingresscontrollers"}, "")},
		{name: "CRD access forbidden uses workload discovery", err: apierrors.NewForbidden(schema.GroupResource{Group: appRoutingGroup, Resource: "nginxingresscontrollers"}, "", fmt.Errorf("denied"))},
		{name: "CRD access unauthorized uses workload discovery", err: apierrors.NewUnauthorized("expired token")},
		{name: "CRD and Services forbidden", unknown: true, err: apierrors.NewUnauthorized("expired token"), servicesErr: apierrors.NewForbidden(schema.GroupResource{Resource: testServices}, "", fmt.Errorf("denied"))},
		{name: "API unavailable", fail: true, err: errors.New("connection refused")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			custom := ctrlfake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
				List: func(context.Context, ctrlclient.WithWatch, ctrlclient.ObjectList, ...ctrlclient.ListOption) error {
					return tt.err
				},
			}).Build()
			kube := fake.NewClientset(deployment, &data.services[0], &data.classes[0])
			if tt.servicesErr != nil {
				kube.PrependReactor("list", testServices, func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, tt.servicesErr
				})
			}
			frontends, err := NewAggregator(Options{}).NGINXFrontendsFromCluster(t.Context(), kube, custom, input)
			if tt.fail {
				if err == nil || !strings.Contains(err.Error(), tt.err.Error()) || !strings.Contains(err.Error(), "--frontend public|private") || frontends != nil {
					t.Fatalf("discovery error must not produce public fallback: %v, %+v", err, frontends)
				}
			} else if tt.unknown {
				if frontend := frontends["nginx-private"]; err != nil || frontend.Err != nil || frontend.Private || !strings.Contains(frontend.Unknown, "cannot list") {
					t.Fatalf("inaccessible discovery must keep the public default with a warning: %v, %+v", err, frontends)
				}
			} else if err != nil || !frontends["nginx-private"].Private || frontends["nginx-private"].Err != nil || frontends["nginx-private"].Unknown != "" {
				t.Fatalf("missing or inaccessible CRD must allow Service-based inference: %v, %+v", err, frontends)
			}
		})
	}
}

func TestInferNGINXAppRoutingDefaultClass(t *testing.T) {
	input, data := nginxFrontendFixture()
	for _, ingress := range input.IngressContexts {
		class := appRoutingDefaultClass
		ingress.Ingress.Spec.IngressClassName = &class
	}
	unstructured.RemoveNestedField(data.controllers[0].Object, "spec", "ingressClassName")
	data.workloads = nil
	inferred := NewAggregator(Options{}).inferNGINXFrontends(input, data)
	if !inferred[appRoutingDefaultClass].Private || inferred[appRoutingDefaultClass].Err != nil {
		t.Fatalf("CRD default ingress class not applied: %+v", inferred)
	}
}

func TestCollectNGINXFrontends(t *testing.T) {
	input, data := nginxFrontendFixture()
	deployment := &apps.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: kindDeployment},
		ObjectMeta: metav1.ObjectMeta{Namespace: data.workloads[0].namespace, Name: testNGINXName},
		Spec:       apps.DeploymentSpec{Template: data.workloads[0].template},
	}
	daemonset := &apps.DaemonSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: kindDaemonSet},
		ObjectMeta: deployment.ObjectMeta, Spec: apps.DaemonSetSpec{Template: deployment.Spec.Template},
	}
	data.classes[0].TypeMeta = metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "IngressClass"}
	data.services[0].TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}
	aggregator := NewAggregator(Options{})
	for _, daemon := range []bool{false, true} {
		t.Run(fmt.Sprintf("daemonset=%t", daemon), func(t *testing.T) {
			var workload runtime.Object = deployment
			if daemon {
				workload = daemonset
			}
			kube := fake.NewClientset(workload, &data.services[0], &data.classes[0])
			custom := ctrlfake.NewClientBuilder().WithRuntimeObjects(&data.controllers[0]).Build()
			frontends, err := aggregator.NGINXFrontendsFromCluster(t.Context(), kube, custom, input)
			if err != nil {
				t.Fatal(err)
			}
			if frontend := frontends["nginx-private"]; !frontend.Private || frontend.Err != nil {
				t.Fatalf("unexpected cluster inference: %+v", frontend)
			}
			var manifests []byte
			for _, object := range []interface{}{&data.controllers[0], &data.classes[0], workload, &data.services[0]} {
				encoded, err := yaml.Marshal(object)
				if err != nil {
					t.Fatal(err)
				}
				manifests = append(manifests, []byte("---\n")...)
				manifests = append(manifests, encoded...)
			}
			file := filepath.Join(t.TempDir(), "controllers.yaml")
			if err := os.WriteFile(file, manifests, 0600); err != nil {
				t.Fatal(err)
			}
			fromFiles, err := aggregator.NGINXFrontendsFromFiles(input, file)
			if err != nil {
				t.Fatal(err)
			}
			if frontend := fromFiles["nginx-private"]; !frontend.Private || frontend.Err != nil {
				t.Fatalf("unexpected file inference: %+v", frontend)
			}
		})
	}
	for _, tt := range []struct {
		name         string
		resource     string
		err          error
		noController bool
		fail         bool
	}{
		{name: "forbidden Services keep app-routing result", resource: testServices, err: apierrors.NewForbidden(schema.GroupResource{Resource: testServices}, "", fmt.Errorf("denied"))},
		{name: "unauthorized Deployments keep app-routing result", resource: "deployments", err: apierrors.NewUnauthorized("expired token")},
		{name: "DaemonSets not found keep app-routing result", resource: "daemonsets", err: apierrors.NewNotFound(schema.GroupResource{Group: apps.GroupName, Resource: "daemonsets"}, "")},
		{name: "forbidden IngressClasses keep app-routing result", resource: testIngressClasses, err: apierrors.NewForbidden(schema.GroupResource{Resource: testIngressClasses}, "", fmt.Errorf("denied"))},
		{name: "forbidden Services without app-routing is unknown", resource: testServices, noController: true, err: apierrors.NewForbidden(schema.GroupResource{Resource: testServices}, "", fmt.Errorf("denied"))},
		{name: "IngressClasses unavailable", resource: testIngressClasses, err: apierrors.NewServiceUnavailable("unavailable"), fail: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kube := fake.NewClientset(deployment, &data.services[0], &data.classes[0])
			kube.PrependReactor("list", tt.resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.err
			})
			builder := ctrlfake.NewClientBuilder()
			if !tt.noController {
				builder = builder.WithRuntimeObjects(&data.controllers[0])
			}
			frontends, err := aggregator.NGINXFrontendsFromCluster(t.Context(), kube, builder.Build(), input)
			if tt.fail {
				if err == nil || !strings.Contains(err.Error(), "--frontend public|private") {
					t.Fatalf("expected discovery error, got %v", err)
				}
				return
			}
			if !tt.noController {
				if frontend := frontends["nginx-private"]; err != nil || frontend.Err != nil || frontend.Unknown != "" || !frontend.Private {
					t.Fatalf("partial discovery must keep resolved app-routing exposure: %v, %+v", err, frontends)
				}
				return
			}
			if frontend := frontends["nginx-private"]; err != nil || frontend.Err != nil || frontend.Private || !strings.Contains(frontend.Unknown, "cannot list") {
				t.Fatalf("inaccessible discovery must keep the public default with a warning: %v, %+v", err, frontends)
			}
		})
	}
}

func TestNGINXPartialDiscoveryOnlyUnresolvedClassesFallBack(t *testing.T) {
	input, data := nginxFrontendFixture()
	other := testutil.MakeIngress(testFrontendNamespace, "other", testutil.IngressOptions{})
	otherClass := "nginx-other"
	other.Spec.IngressClassName = &otherClass
	ingresses := []networking.Ingress{other}
	ingresses = append(ingresses, input.Ingresses()...)
	input = resources.NewAGICResources(ingresses, nil)
	kube := fake.NewClientset()
	kube.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: apps.GroupName, Resource: "deployments"}, "", fmt.Errorf("denied"))
	})
	custom := ctrlfake.NewClientBuilder().WithRuntimeObjects(&data.controllers[0]).Build()
	frontends, err := NewAggregator(Options{}).NGINXFrontendsFromCluster(t.Context(), kube, custom, input)
	if err != nil {
		t.Fatal(err)
	}
	if frontend := frontends["nginx-private"]; !frontend.Private || frontend.Unknown != "" || frontend.Err != nil {
		t.Fatalf("resolved class must keep its exposure: %+v", frontend)
	}
	if frontend := frontends[otherClass]; frontend.Private || frontend.Err != nil || !strings.Contains(frontend.Unknown, "discovery is incomplete") {
		t.Fatalf("unresolved class must fall back with a reason: %+v", frontend)
	}
}

func TestNGINXEmptyControllerClassArgumentWarns(t *testing.T) {
	input, data := nginxFrontendFixture()
	data.controllers = nil
	data.workloads[0].template.Spec.Containers[0].Args = []string{"--ingress-class="}
	var logs bytes.Buffer
	aggregator := NewAggregator(Options{})
	aggregator.log = slog.New(slog.NewTextHandler(&logs, nil))
	if frontends := aggregator.inferNGINXFrontends(input, data); len(frontends) != 0 {
		t.Fatalf("workload with an empty class argument must be skipped: %+v", frontends)
	}
	if !strings.Contains(logs.String(), "empty --ingress-class or --controller-class") {
		t.Fatalf("expected skip warning, got %q", logs.String())
	}
}

func TestInferNGINXFrontendsIgnoresNonControllersAndUnresolvedReplicas(t *testing.T) {
	externalDNS := func(data *nginxFrontendInputs) nginxWorkload {
		return nginxWorkload{namespace: data.workloads[0].namespace, name: testExternalDNS, template: core.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{testAppLabel: testExternalDNS}},
			Spec: core.PodSpec{Containers: []core.Container{{
				Name:  testExternalDNS,
				Image: testExternalDNSImage,
				Args:  []string{"--source=ingress", testPrivateClassArg},
			}}},
		}}
	}
	nodePortReplica := func(data *nginxFrontendInputs) nginxWorkload {
		replica := nginxWorkload{namespace: data.workloads[0].namespace, name: testNodePortName, template: *data.workloads[0].template.DeepCopy()}
		replica.template.Labels = map[string]string{testAppLabel: testNodePortName}
		return replica
	}
	tests := []struct {
		name   string
		change func(*nginxFrontendInputs)
	}{
		{name: "external-dns with ingress class", change: func(data *nginxFrontendInputs) {
			data.classes = nil
			data.workloads = append(data.workloads, externalDNS(data))
		}},
		{name: "external-dns with IngressClass binding", change: func(data *nginxFrontendInputs) {
			data.classes[0].Spec.Controller = "k8s.io/ingress-nginx"
			data.workloads[0].template.Spec.Containers[0].Args = []string{testPrivateClassArg}
			data.workloads = append(data.workloads, externalDNS(data))
		}},
		{name: "controller detected by image only", change: func(data *nginxFrontendInputs) {
			data.workloads[0].template.Spec.Containers[0].Image = "mcr.microsoft.com/oss/kubernetes/ingress-nginx/controller:v1.11.5"
			data.workloads = append(data.workloads, externalDNS(data))
		}},
		{name: "app-routing controller image", change: func(data *nginxFrontendInputs) {
			data.workloads[0].template.Spec.Containers[0].Image = "mcr.microsoft.com/oss/kubernetes/ingress/nginx-ingress-controller:v1.13.7"
		}},
		{name: "controller detected by args only", change: func(data *nginxFrontendInputs) {
			container := &data.workloads[0].template.Spec.Containers[0]
			container.Image = "example.com/mirror/controller:v1"
			container.Args = append([]string{"/nginx-ingress-controller"}, container.Args...)
			data.workloads = append(data.workloads, externalDNS(data))
		}},
		{name: "controller detected by command only", change: func(data *nginxFrontendInputs) {
			container := &data.workloads[0].template.Spec.Containers[0]
			container.Image = "example.com/mirror/controller:v1"
			container.Command = []string{"nginx-ingress-controller"}
		}},
		{name: "replica without LoadBalancer Service", change: func(data *nginxFrontendInputs) {
			replica := nodePortReplica(data)
			nodePort := data.services[0].DeepCopy()
			nodePort.Name = testNodePortName
			nodePort.Annotations = nil
			nodePort.Spec.Type = core.ServiceTypeNodePort
			nodePort.Spec.Selector = replica.template.Labels
			data.workloads = append(data.workloads, replica)
			data.services = append(data.services, *nodePort)
		}},
	}
	for _, tt := range tests {
		for _, reverse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reverse=%t", tt.name, reverse), func(t *testing.T) {
				input, data := nginxFrontendFixture()
				data.controllers = nil
				tt.change(&data)
				if reverse {
					slices.Reverse(data.workloads)
					slices.Reverse(data.services)
				}
				frontend, found := NewAggregator(Options{}).inferNGINXFrontends(input, data)["nginx-private"]
				if !found || frontend.Err != nil || frontend.Unknown != "" || !frontend.Private || !strings.HasPrefix(frontend.Source, "Service ") {
					t.Fatalf("expected private exposure from the controller Service, got %+v", frontend)
				}
			})
		}
	}
	for _, image := range []string{testExternalDNSImage, "nginx:1.27", "example.com/nginx/nginx-ingress:4.0"} {
		input, data := nginxFrontendFixture()
		data.controllers = nil
		data.workloads[0].template.Spec.Containers[0].Image = image
		if frontend, found := NewAggregator(Options{}).inferNGINXFrontends(input, data)["nginx-private"]; found {
			t.Fatalf("container with image %q must not be treated as an ingress-nginx controller: %+v", image, frontend)
		}
	}
}

func TestInferNGINXFrontendsWarnsAboutIgnoredSources(t *testing.T) {
	input, data := nginxFrontendFixture()
	data.controllers = nil
	data.workloads[0].kind = kindDeployment
	dnsContainer := func(name, class string) nginxWorkload {
		return nginxWorkload{kind: kindDeployment, namespace: "dns", name: name, template: core.PodTemplateSpec{
			Spec: core.PodSpec{Containers: []core.Container{{
				Name:  testExternalDNS,
				Image: testExternalDNSImage,
				Args:  []string{"--source=ingress", "--ingress-class=" + class},
			}}},
		}}
	}
	replica := nginxWorkload{kind: kindDaemonSet, namespace: data.workloads[0].namespace, name: testNodePortName, template: *data.workloads[0].template.DeepCopy()}
	replica.template.Labels = map[string]string{testAppLabel: testNodePortName}
	nodePort := data.services[0].DeepCopy()
	nodePort.Name = testNodePortName
	nodePort.Annotations = nil
	nodePort.Spec.Type = core.ServiceTypeNodePort
	nodePort.Spec.Selector = replica.template.Labels
	data.workloads = append(data.workloads, dnsContainer(testExternalDNS, "nginx-private"), dnsContainer("external-dns-other", testUnrelated), replica)
	data.services = append(data.services, *nodePort)

	var logs bytes.Buffer
	aggregator := NewAggregator(Options{})
	aggregator.log = slog.New(slog.NewTextHandler(&logs, nil))
	frontend := aggregator.inferNGINXFrontends(input, data)["nginx-private"]
	if !frontend.Private || frontend.Unknown != "" || frontend.Err != nil {
		t.Fatalf("expected private exposure, got %+v", frontend)
	}
	output := logs.String()
	for _, want := range []string{
		`level=WARN msg="Container references a migrated ingress class but is not recognized as an ingress-nginx controller; ignored for frontend inference. Use --frontend public|private if this is your controller" workload="Deployment dns/external-dns" container=external-dns image=registry.k8s.io/external-dns/external-dns:v0.15.0 class-args="--ingress-class=nginx-private"`,
		`level=WARN msg="NGINX controller has no matching LoadBalancer Service; using the exposure determined by another source for its ingress class" ingress-class=nginx-private controller="DaemonSet app-routing-system/nginx-nodeport" exposure=private source="Service app-routing-system/nginx"`,
	} {
		if strings.Count(output, want) != 1 {
			t.Errorf("expected exactly one log line %q, got:\n%s", want, output)
		}
	}
	if strings.Contains(output, "external-dns-other") {
		t.Errorf("containers that reference classes outside the migration must not warn:\n%s", output)
	}
}
