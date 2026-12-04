package migration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	reportyaml "gopkg.in/yaml.v3"
	appsv1 "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/aggregation"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/output"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/reporting"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/testutil"
)

const (
	testInternalLBAnnotation = "service.beta.kubernetes.io/azure-load-balancer-internal"
	testTrue                 = "true"
	testFalse                = "false"
	testInvalid              = "invalid"
	testSubnet               = "subnet"
	testServices             = "services"
	testIngressNGINX         = "ingress-nginx"
	testFrontendBackend      = "backend"
	testFrontendHost         = "example.com"
	testFrontendNamespace    = "apps"
	testFrontendIngressName  = "example"
)

const appRoutingTestClass = "webapprouting.kubernetes.azure.com"

func appRoutingTestObjects(private string) (networking.Ingress, unstructured.Unstructured) {
	ingress := testutil.MakeIngress(testFrontendNamespace, testFrontendIngressName, testutil.IngressOptions{
		Host: testFrontendHost, Path: "/", Service: testFrontendBackend, ServicePortNumber: 80,
	})
	class := appRoutingTestClass
	ingress.Spec.IngressClassName = &class
	controller := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "approuting.kubernetes.azure.com/v1alpha1",
		"kind":       "NginxIngressController",
		"metadata":   map[string]interface{}{"name": "default"},
		"spec": map[string]interface{}{
			"ingressClassName": class,
			"loadBalancerAnnotations": map[string]interface{}{
				testInternalLBAnnotation: private,
			},
		},
	}}
	return ingress, controller
}

func TestNGINXPrivateFrontendFiles(t *testing.T) {
	for _, tt := range []struct {
		name       string
		annotation string
		byo        bool
		frontend   string
		override   conversion.FrontendMode
		list       bool
		wantClass  gatewayapi.ObjectName
		err        string
	}{
		{name: "private managed", annotation: testTrue, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "private BYO", annotation: testTrue, byo: true, frontend: "private-fe", wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "Kubernetes List input", annotation: testTrue, list: true, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "public managed", annotation: testFalse, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "public BYO", annotation: testFalse, byo: true, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "private BYO needs frontend name", annotation: testTrue, byo: true, err: "requires --byo-frontend-name"},
		{name: "invalid annotation", annotation: testInvalid, err: "expected \"true\" or \"false\""},
		{name: "explicit private overrides invalid inference", annotation: testInvalid, override: conversion.FrontendPrivate, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "explicit private overrides public", annotation: testFalse, override: conversion.FrontendPrivate, wantClass: k8snames.ALBInternalGatewayClassName},
		{name: "explicit public overrides private", annotation: testTrue, override: conversion.FrontendPublic, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "explicit public overrides invalid inference", annotation: testInvalid, override: conversion.FrontendPublic, wantClass: k8snames.ALBExternalGatewayClassName},
		{name: "explicit auto infers private", annotation: testTrue, override: conversion.FrontendAuto, wantClass: k8snames.ALBInternalGatewayClassName},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ingress, controller := appRoutingTestObjects(tt.annotation)
			var data []byte
			if tt.list {
				var err error
				data, err = yaml.Marshal(map[string]interface{}{
					"apiVersion": "v1", "kind": "List", "items": []interface{}{&ingress, &controller},
				})
				if err != nil {
					t.Fatal(err)
				}
			} else {
				for _, object := range []interface{}{&ingress, &controller} {
					encoded, err := yaml.Marshal(object)
					if err != nil {
						t.Fatal(err)
					}
					data = append(data, []byte("---\n")...)
					data = append(data, encoded...)
				}
			}
			dir := t.TempDir()
			file := filepath.Join(dir, "input.yaml")
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			opts := Options{
				ProviderName: ProviderNameNGINX,
				Aggregation:  aggregation.Options{IngressClassName: appRoutingTestClass},
				Conversion: conversion.Options{
					ManagedSubnetID: "managed-subnet", Frontend: tt.override, BYOFrontendName: tt.frontend,
				},
			}
			if tt.byo {
				opts.Conversion.ManagedSubnetID = ""
				opts.Conversion.BYOResourceID = "existing-agc"
			}
			graph, report, err := MigrateFiles(t.Context(), opts, file)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("expected error %q, got %v", tt.err, err)
				}
				if graph.Gateway != nil {
					t.Fatal("invalid inference must not emit a fallback Gateway")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if graph.Gateway.Spec.GatewayClassName != tt.wantClass || len(graph.HTTPRoutes) != 1 {
				t.Fatalf("unexpected migration output: %+v", graph.Gateway)
			}
			if report.PrivateFrontend != (tt.wantClass == k8snames.ALBInternalGatewayClassName) {
				t.Fatal("report does not reflect inferred exposure")
			}
			if tt.byo {
				if tt.frontend != "" && (len(graph.Gateway.Spec.Addresses) != 1 || graph.Gateway.Spec.Addresses[0].Value != tt.frontend ||
					graph.Gateway.Spec.Addresses[0].Type == nil || *graph.Gateway.Spec.Addresses[0].Type != k8snames.ALBFrontendAddressType) {
					t.Fatal("BYO private frontend address missing")
				}
			} else if graph.ApplicationLoadBalancer == nil || graph.ApplicationLoadBalancer.Spec.Associations[0] != "managed-subnet" ||
				len(graph.Gateway.Spec.Addresses) != 0 {
				t.Fatal("managed ALB output changed")
			}
			outputDir := filepath.Join(dir, "output")
			if err := output.Write(output.Options{OutputDir: outputDir}, report, graph); err != nil {
				t.Fatal(err)
			}
			written, err := os.ReadFile(filepath.Clean(filepath.Join(outputDir, fmt.Sprintf("gateway-%s-%s.yaml", graph.Gateway.Namespace, graph.Gateway.Name))))
			if err != nil {
				t.Fatal(err)
			}
			var gateway gatewayapi.Gateway
			if err := yaml.Unmarshal(written, &gateway); err != nil {
				t.Fatal(err)
			}
			if gateway.Spec.GatewayClassName != tt.wantClass {
				t.Fatal("serialized Gateway lost inferred exposure")
			}
		})
	}
}

func TestNGINXPrivateFrontendCluster(t *testing.T) {
	for _, byo := range []bool{false, true} {
		t.Run(fmt.Sprintf("byo=%t", byo), func(t *testing.T) {
			ingress, controller := appRoutingTestObjects(testTrue)
			unrelated := ingress.DeepCopy()
			unrelated.Name = "unrelated"
			otherClass := "nginx"
			unrelated.Spec.IngressClassName = &otherClass
			custom := ctrlfake.NewClientBuilder().WithObjects(&ingress, unrelated).WithRuntimeObjects(&controller).Build()
			opts := Options{
				ProviderName: ProviderNameNGINX,
				Aggregation:  aggregation.Options{IngressClassName: appRoutingTestClass},
				Conversion:   conversion.Options{ManagedSubnetID: testSubnet},
			}
			if byo {
				opts.Conversion = conversion.Options{BYOResourceID: "existing-agc", BYOFrontendName: "private-fe"}
			}
			graph, report, err := MigrateCluster(t.Context(), fake.NewClientset(), custom, opts)
			if err != nil {
				t.Fatal(err)
			}
			if graph.Gateway.Spec.GatewayClassName != k8snames.ALBInternalGatewayClassName ||
				len(graph.HTTPRoutes) != 1 || !report.PrivateFrontend {
				t.Fatal("cluster migration did not honor app-routing class and private exposure")
			}
		})
	}
	t.Run("explicit override avoids discovery RBAC", func(t *testing.T) {
		ingress, _ := appRoutingTestObjects(testTrue)
		custom := ctrlfake.NewClientBuilder().WithObjects(&ingress).Build()
		kube := fake.NewClientset()
		kube.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: testServices}, "", fmt.Errorf("denied"))
		})
		graph, _, err := MigrateCluster(t.Context(), kube, custom, Options{
			ProviderName: ProviderNameNGINX,
			Aggregation:  aggregation.Options{IngressClassName: appRoutingTestClass},
			Conversion:   conversion.Options{Frontend: conversion.FrontendPrivate, ManagedSubnetID: testSubnet},
		})
		if err != nil {
			t.Fatal(err)
		}
		if graph.Gateway.Spec.GatewayClassName != k8snames.ALBInternalGatewayClassName {
			t.Fatal("explicit private override lost")
		}
	})
}

func TestNGINXUnknownFrontendKeepsPublicDefault(t *testing.T) {
	for _, tt := range []struct {
		name     string
		objects  func(selector map[string]string) []runtime.Object
		forbid   bool
		frontend conversion.FrontendMode
		want     gatewayapi.ObjectName
		reason   string
	}{
		{name: "public and internal Services", want: k8snames.ALBExternalGatewayClassName, reason: "both public and internal exposures exist", objects: func(selector map[string]string) []runtime.Object {
			return []runtime.Object{
				&core.Service{ObjectMeta: metav1.ObjectMeta{Name: "public", Namespace: testIngressNGINX},
					Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, Selector: selector}},
				&core.Service{ObjectMeta: metav1.ObjectMeta{Name: "internal", Namespace: testIngressNGINX, Annotations: map[string]string{
					testInternalLBAnnotation: testTrue,
				}}, Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, Selector: selector}},
			}
		}},
		{name: "public and internal Services with private override", frontend: conversion.FrontendPrivate, want: k8snames.ALBInternalGatewayClassName, objects: func(selector map[string]string) []runtime.Object {
			return []runtime.Object{&core.Service{ObjectMeta: metav1.ObjectMeta{Name: "public", Namespace: testIngressNGINX},
				Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer, Selector: selector}}}
		}},
		{name: "NodePort Service", want: k8snames.ALBExternalGatewayClassName, reason: "no matching LoadBalancer Service", objects: func(selector map[string]string) []runtime.Object {
			return []runtime.Object{&core.Service{ObjectMeta: metav1.ObjectMeta{Name: "nodeport", Namespace: testIngressNGINX},
				Spec: core.ServiceSpec{Type: core.ServiceTypeNodePort, Selector: selector}}}
		}},
		{name: "discovery forbidden", forbid: true, want: k8snames.ALBExternalGatewayClassName, reason: "discovery is incomplete"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ingress, _ := appRoutingTestObjects(testTrue)
			selector := map[string]string{"app": testIngressNGINX}
			objects := []runtime.Object{&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "controller", Namespace: testIngressNGINX},
				Spec: appsv1.DeploymentSpec{Template: core.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: selector},
					Spec: core.PodSpec{Containers: []core.Container{{
						Name: "controller", Command: []string{"/nginx-ingress-controller"}, Args: []string{"--ingress-class=" + appRoutingTestClass},
					}}},
				}},
			}}
			if tt.objects != nil {
				objects = append(objects, tt.objects(selector)...)
			}
			kube := fake.NewClientset(objects...)
			if tt.forbid {
				kube.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: testServices}, "", fmt.Errorf("denied"))
				})
			}
			custom := ctrlfake.NewClientBuilder().WithObjects(&ingress).Build()
			graph, report, err := MigrateCluster(t.Context(), kube, custom, Options{
				ProviderName: ProviderNameNGINX,
				Aggregation:  aggregation.Options{IngressClassName: appRoutingTestClass},
				Conversion:   conversion.Options{Frontend: tt.frontend, ManagedSubnetID: testSubnet},
			})
			if err != nil {
				t.Fatal(err)
			}
			if graph.Gateway.Spec.GatewayClassName != tt.want || len(graph.HTTPRoutes) != 1 ||
				report.PrivateFrontend != (tt.want == k8snames.ALBInternalGatewayClassName) {
				t.Fatalf("expected %s, got %s", tt.want, graph.Gateway.Spec.GatewayClassName)
			}
			issues := report.AGICResources.Ingresses[0].Issues
			if tt.frontend.Overridden() {
				if len(issues) != 0 {
					t.Fatalf("explicit exposure must not report a fallback: %+v", issues)
				}
			} else if len(issues) != 1 || !strings.Contains(issues[0].Message, tt.reason) {
				t.Fatalf("fallback reason %q missing from report: %+v", tt.reason, issues)
			}
			if tt.name == "public and internal Services" &&
				(!strings.Contains(issues[0].Message, "reuse resource names") || strings.Contains(issues[0].Message, "to a separate Gateway")) {
				t.Fatalf("dual-exposure advice must explain resource collisions: %+v", issues)
			}
			assertFrontendIssuesSerialize(t, report)
		})
	}
}

func assertFrontendIssuesSerialize(t *testing.T, report reporting.MigrationReport) {
	t.Helper()
	data, err := reportyaml.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := reporting.NewReportFromYAML(string(data))
	if err != nil {
		t.Fatal(err)
	}
	for i, ingress := range report.AGICResources.Ingresses {
		issues := decoded.AGICResources.Ingresses[i].Issues
		if len(issues) != len(ingress.Issues) {
			t.Fatal("frontend issues were lost during report serialization")
		}
		for j, issue := range issues {
			if issue.Description == "" || issue.Recommendation == "" || issue.Message != ingress.Issues[j].Message {
				t.Fatalf("fallback issue must be actionable and preserve its reason: %+v", issue)
			}
		}
	}
}

func TestNGINXPartialDiscoveryKeepsAppRoutingResult(t *testing.T) {
	ingress, controller := appRoutingTestObjects(testTrue)
	custom := ctrlfake.NewClientBuilder().WithObjects(&ingress).WithRuntimeObjects(&controller).Build()
	kube := fake.NewClientset()
	kube.PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: testServices}, "", fmt.Errorf("denied"))
	})
	graph, report, err := MigrateCluster(t.Context(), kube, custom, Options{
		ProviderName: ProviderNameNGINX,
		Aggregation:  aggregation.Options{IngressClassName: appRoutingTestClass},
		Conversion:   conversion.Options{ManagedSubnetID: testSubnet},
	})
	if err != nil {
		t.Fatal(err)
	}
	if graph.Gateway.Spec.GatewayClassName != k8snames.ALBInternalGatewayClassName || !report.PrivateFrontend {
		t.Fatalf("app-routing exposure must survive denied workload discovery, got %s", graph.Gateway.Spec.GatewayClassName)
	}
}
func TestNGINXIngressStatusDoesNotInferPrivacy(t *testing.T) {
	ingress, _ := appRoutingTestObjects(testTrue)
	ingress.Status.LoadBalancer.Ingress = []networking.IngressLoadBalancerIngress{{IP: "10.0.0.4"}}
	ingress.Spec.TLS = []networking.IngressTLS{{SecretName: "certificate"}}
	ingress.ObjectMeta.Annotations = map[string]string{"kubernetes.io/ingress.class": appRoutingTestClass}
	ingress.Spec.IngressClassName = nil
	custom := ctrlfake.NewClientBuilder().WithObjects(&ingress).Build()
	kube := fake.NewClientset(&core.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: "apps", Annotations: map[string]string{
			testInternalLBAnnotation: testTrue,
		}},
		Spec: core.ServiceSpec{Type: core.ServiceTypeLoadBalancer},
	})
	graph, _, err := MigrateCluster(t.Context(), kube, custom, Options{
		ProviderName: ProviderNameNGINX,
		Aggregation:  aggregation.Options{IngressClassName: appRoutingTestClass},
		Conversion:   conversion.Options{ManagedSubnetID: testSubnet},
	})
	if err != nil {
		t.Fatal(err)
	}
	if graph.Gateway.Spec.GatewayClassName != k8snames.ALBExternalGatewayClassName {
		t.Fatal("private status IP or unrelated Service must not determine frontend exposure")
	}
}
