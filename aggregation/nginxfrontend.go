package aggregation

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubernetes-sigs/ingress2gateway/pkg/i2gw/providers/common"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

const (
	appRoutingGroup        = "approuting.kubernetes.azure.com"
	appRoutingKind         = "NginxIngressController"
	internalLBAnnotation   = "service.beta.kubernetes.io/azure-load-balancer-internal"
	appRoutingDefaultClass = "nginx.approuting.kubernetes.azure.com"
	kindDeployment         = "Deployment"
	kindDaemonSet          = "DaemonSet"
)

type nginxWorkload struct {
	kind      string
	namespace string
	name      string
	template  core.PodTemplateSpec
}

type nginxFrontendInputs struct {
	controllers []unstructured.Unstructured
	classes     []networking.IngressClass
	workloads   []nginxWorkload
	services    []core.Service
}

func (a Aggregator) NGINXFrontendsFromCluster(ctx context.Context, client kubernetes.Interface, custom ctrlclient.Client, input resources.AGICResources) (map[string]resources.NGINXFrontend, error) {
	if len(input.IngressContexts) == 0 {
		return nil, nil
	}
	var data nginxFrontendInputs
	var incomplete []string
	workloadsComplete := true
	discoveryFailed := func(kind string, err error) error {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			incomplete = append(incomplete, fmt.Sprintf("cannot list %s: %v", kind, err))
			a.log.Warn("Cannot list NGINX frontend discovery resources; using the remaining sources. Set --frontend public|private to choose explicitly", "resource", kind, "error", err)
			return nil
		}
		return fmt.Errorf("failed to discover %s: %w; set --frontend public|private to skip NGINX frontend discovery", kind, err)
	}
	controllers := &unstructured.UnstructuredList{}
	controllers.SetGroupVersionKind(schema.GroupVersionKind{Group: appRoutingGroup, Version: "v1alpha1", Kind: appRoutingKind + "List"})
	if err := custom.List(ctx, controllers); err != nil {
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			a.log.Debug("App-routing NginxIngressController API is not installed")
		} else if err := discoveryFailed("app-routing NginxIngressControllers", err); err != nil {
			return nil, err
		}
	} else {
		data.controllers = controllers.Items
	}
	if classes, err := client.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{}); err != nil {
		workloadsComplete = false
		if err := discoveryFailed("IngressClasses", err); err != nil {
			return nil, err
		}
	} else {
		data.classes = classes.Items
	}
	if deployments, err := client.AppsV1().Deployments("").List(ctx, metav1.ListOptions{}); err != nil {
		workloadsComplete = false
		if err := discoveryFailed("Deployments", err); err != nil {
			return nil, err
		}
	} else {
		for _, deployment := range deployments.Items {
			data.workloads = append(data.workloads, nginxWorkload{kindDeployment, deployment.Namespace, deployment.Name, deployment.Spec.Template})
		}
	}
	if daemonsets, err := client.AppsV1().DaemonSets("").List(ctx, metav1.ListOptions{}); err != nil {
		workloadsComplete = false
		if err := discoveryFailed("DaemonSets", err); err != nil {
			return nil, err
		}
	} else {
		for _, daemonset := range daemonsets.Items {
			data.workloads = append(data.workloads, nginxWorkload{kindDaemonSet, daemonset.Namespace, daemonset.Name, daemonset.Spec.Template})
		}
	}
	if services, err := client.CoreV1().Services("").List(ctx, metav1.ListOptions{}); err != nil {
		workloadsComplete = false
		if err := discoveryFailed("Services", err); err != nil {
			return nil, err
		}
	} else {
		data.services = services.Items
	}
	if !workloadsComplete {
		// Controller workloads cannot be matched reliably without IngressClasses, all workloads and Services.
		data.workloads = nil
	}
	result := a.inferNGINXFrontends(input, data)
	if len(incomplete) > 0 {
		reason := "NGINX controller discovery is incomplete (" + strings.Join(incomplete, "; ") + ")"
		for class := range ingressClasses(input) {
			if _, resolved := result[class]; !resolved {
				result[class] = resources.NGINXFrontend{Unknown: reason}
			}
		}
	}
	return result, nil
}
func (a Aggregator) NGINXFrontendsFromFiles(input resources.AGICResources, files ...string) (map[string]resources.NGINXFrontend, error) {
	var data nginxFrontendInputs
	for _, file := range files {
		objects, err := a.readUnstructuredFromFile(file)
		if err != nil {
			return nil, err
		}
		for _, object := range objects {
			var target interface{}
			switch object.GroupVersionKind().GroupKind() {
			case schema.GroupKind{Group: appRoutingGroup, Kind: appRoutingKind}:
				data.controllers = append(data.controllers, *object)
				continue
			case schema.GroupKind{Group: networking.GroupName, Kind: "IngressClass"}:
				target = &networking.IngressClass{}
			case schema.GroupKind{Group: apps.GroupName, Kind: kindDeployment}:
				target = &apps.Deployment{}
			case schema.GroupKind{Group: apps.GroupName, Kind: kindDaemonSet}:
				target = &apps.DaemonSet{}
			case schema.GroupKind{Kind: "Service"}:
				target = &core.Service{}
			default:
				continue
			}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, target); err != nil {
				return nil, fmt.Errorf("failed to read NGINX frontend resource %s %s from %q: %w", object.GetKind(), object.GetName(), file, err)
			}
			switch value := target.(type) {
			case *networking.IngressClass:
				data.classes = append(data.classes, *value)
			case *apps.Deployment:
				data.workloads = append(data.workloads, nginxWorkload{kindDeployment, value.Namespace, value.Name, value.Spec.Template})
			case *apps.DaemonSet:
				data.workloads = append(data.workloads, nginxWorkload{kindDaemonSet, value.Namespace, value.Name, value.Spec.Template})
			case *core.Service:
				data.services = append(data.services, *value)
			}
		}
	}
	return a.inferNGINXFrontends(input, data), nil
}

func ingressClasses(input resources.AGICResources) map[string]bool {
	wanted := map[string]bool{}
	for _, ingress := range input.Ingresses() {
		wanted[common.GetIngressClass(ingress)] = true
	}
	return wanted
}

// inferNGINXFrontends returns the exposure of each Ingress class. Invalid configuration values are
// reported as Err; configuration that cannot prove a single exposure is reported as Unknown.
func (a Aggregator) inferNGINXFrontends(input resources.AGICResources, data nginxFrontendInputs) map[string]resources.NGINXFrontend {
	recorder := &nginxFrontendRecorder{
		result: map[string]resources.NGINXFrontend{},
		// Controllers without a LoadBalancer Service only decide a class when no other source proves its exposure.
		unresolved: map[string][]resources.NGINXFrontend{},
		wanted:     ingressClasses(input),
	}
	recorder.recordAppRoutingControllers(data.controllers)
	workloads := slices.Clone(data.workloads)
	slices.SortStableFunc(workloads, func(x, y nginxWorkload) int {
		return cmp.Or(cmp.Compare(x.kind, y.kind), cmp.Compare(x.namespace, y.namespace), cmp.Compare(x.name, y.name))
	})
	for _, workload := range workloads {
		a.recordNGINXWorkload(recorder, data, workload)
	}
	a.resolveUnresolvedNGINXFrontends(recorder)
	return recorder.result
}

type nginxFrontendRecorder struct {
	result     map[string]resources.NGINXFrontend
	unresolved map[string][]resources.NGINXFrontend
	wanted     map[string]bool
}

func (r *nginxFrontendRecorder) record(class, source string, private bool, unknown string, err error) {
	previous, found := r.result[class]
	switch {
	case found && previous.Err != nil:
	case err != nil:
		r.result[class] = resources.NGINXFrontend{Source: source, Err: err}
	case unknown != "":
		if !slices.ContainsFunc(r.unresolved[class], func(f resources.NGINXFrontend) bool { return f.Source == source }) {
			r.unresolved[class] = append(r.unresolved[class], resources.NGINXFrontend{Source: source, Unknown: unknown})
		}
	case found && previous.Unknown != "":
	case found && previous.Private != private:
		r.result[class] = resources.NGINXFrontend{
			Source: previous.Source + ", " + source,
			Unknown: fmt.Sprintf("both public and internal exposures exist (%s and %s); the public exposure is migrated. "+
				"Use --frontend private to select internal exposure instead. Separate runs reuse resource names; "+
				"rename generated resources and update their references before applying both outputs", previous.Source, source),
		}
	default:
		r.result[class] = resources.NGINXFrontend{Private: private, Source: source}
	}
}

func (r *nginxFrontendRecorder) recordAppRoutingControllers(controllers []unstructured.Unstructured) {
	for _, controller := range controllers {
		source := appRoutingKind + "/" + controller.GetName()
		class, found, err := unstructured.NestedString(controller.Object, "spec", "ingressClassName")
		if err != nil || (found && class == "") {
			for candidate := range r.wanted {
				r.record(candidate, source, false, "", fmt.Errorf("%s has an invalid spec.ingressClassName", source))
			}
			continue
		}
		if !found {
			class = appRoutingDefaultClass
		}
		if !r.wanted[class] {
			continue
		}
		annotations, _, err := unstructured.NestedStringMap(controller.Object, "spec", "loadBalancerAnnotations")
		if err != nil {
			r.record(class, source, false, "", fmt.Errorf("%s has invalid loadBalancerAnnotations: %w", source, err))
			continue
		}
		private, err := nginxInternalLB(annotations)
		if err != nil {
			err = fmt.Errorf("%s: %w", source, err)
		}
		r.record(class, source, private, "", err)
	}
}

func (a Aggregator) recordNGINXWorkload(r *nginxFrontendRecorder, data nginxFrontendInputs, workload nginxWorkload) {
	namespace := workload.namespace
	if namespace == "" {
		namespace = metav1.NamespaceDefault
	}
	workloadName := fmt.Sprintf("%s/%s", namespace, workload.name)
	if workload.kind != "" {
		workloadName = workload.kind + " " + workloadName
	}
	source := "controller " + workloadName
	for _, container := range workload.template.Spec.Containers {
		args := slices.Concat(container.Command, container.Args)
		if !isIngressNGINXController(container.Image, args) {
			a.warnIgnoredNGINXContainer(r, data, workloadName, container, args)
			continue
		}
		ingressClass, ingressClassSet := nginxArgument(args, "--ingress-class")
		controllerClass, controllerClassSet := nginxArgument(args, "--controller-class")
		if (ingressClassSet && ingressClass == "") || (controllerClassSet && controllerClass == "") {
			a.log.Warn("Skipping NGINX controller with an empty --ingress-class or --controller-class argument; it cannot be matched to an ingress class",
				"controller", source, "container", container.Name)
			continue
		}
		if !ingressClassSet && !controllerClassSet {
			continue
		}
		for class := range r.wanted {
			if nginxControllerMatchesClass(data.classes, class, ingressClass, controllerClass) {
				r.recordNGINXServices(data.services, workload, namespace, source, class)
			}
		}
	}
}

func (a Aggregator) warnIgnoredNGINXContainer(r *nginxFrontendRecorder, data nginxFrontendInputs, workloadName string, container core.Container, args []string) {
	ingressClass, ingressClassSet := nginxArgument(args, "--ingress-class")
	controllerClass, controllerClassSet := nginxArgument(args, "--controller-class")
	referencesWanted := (ingressClassSet && r.wanted[ingressClass]) || (controllerClassSet && slices.ContainsFunc(data.classes, func(declared networking.IngressClass) bool {
		return r.wanted[declared.Name] && declared.Spec.Controller == controllerClass
	}))
	if !referencesWanted {
		return
	}
	var classArgs []string
	if ingressClassSet {
		classArgs = append(classArgs, "--ingress-class="+ingressClass)
	}
	if controllerClassSet {
		classArgs = append(classArgs, "--controller-class="+controllerClass)
	}
	a.log.Warn("Container references a migrated ingress class but is not recognized as an ingress-nginx controller; ignored for frontend inference. "+
		"Use --frontend public|private if this is your controller",
		"workload", workloadName, "container", container.Name, "image", container.Image, "class-args", strings.Join(classArgs, " "))
}

func nginxControllerMatchesClass(classes []networking.IngressClass, class, ingressClass, controllerClass string) bool {
	for _, declared := range classes {
		if declared.Name == class {
			actualController := controllerClass
			if actualController == "" {
				actualController = "k8s.io/ingress-nginx"
			}
			return actualController == declared.Spec.Controller
		}
	}
	return ingressClass == class
}

func (r *nginxFrontendRecorder) recordNGINXServices(services []core.Service, workload nginxWorkload, namespace, source, class string) {
	found := false
	for _, service := range services {
		serviceNamespace := service.Namespace
		if serviceNamespace == "" {
			serviceNamespace = metav1.NamespaceDefault
		}
		if serviceNamespace != namespace || len(service.Spec.Selector) == 0 ||
			!labels.SelectorFromSet(service.Spec.Selector).Matches(labels.Set(workload.template.Labels)) ||
			service.Spec.Type != core.ServiceTypeLoadBalancer {
			continue
		}
		found = true
		serviceSource := fmt.Sprintf("Service %s/%s", serviceNamespace, service.Name)
		private, err := nginxInternalLB(service.Annotations)
		if err != nil {
			err = fmt.Errorf("%s: %w", serviceSource, err)
		}
		r.record(class, serviceSource, private, "", err)
	}
	if !found {
		r.record(class, source, false, source+" has no matching LoadBalancer Service (for example hostNetwork, NodePort or ClusterIP exposure)", nil)
	}
}

func (a Aggregator) resolveUnresolvedNGINXFrontends(r *nginxFrontendRecorder) {
	for _, class := range slices.Sorted(maps.Keys(r.unresolved)) {
		frontend, found := r.result[class]
		if !found {
			r.result[class] = r.unresolved[class][0]
			continue
		}
		if frontend.Err != nil || frontend.Unknown != "" {
			continue
		}
		for _, replica := range r.unresolved[class] {
			a.log.Warn("NGINX controller has no matching LoadBalancer Service; using the exposure determined by another source for its ingress class",
				"ingress-class", class, "controller", strings.TrimPrefix(replica.Source, "controller "), "exposure", nginxExposure(frontend.Private), "source", frontend.Source)
		}
	}
}

func nginxExposure(private bool) string {
	if private {
		return "private"
	}
	return "public"
}

// isIngressNGINXController reports whether a container runs the ingress-nginx controller, either through the
// nginx-ingress-controller binary in its command or arguments, or through an ingress-nginx controller image
// (for example registry.k8s.io/ingress-nginx/controller or the app-routing
// mcr.microsoft.com/oss/kubernetes/ingress/nginx-ingress-controller image). Other containers that accept
// --ingress-class, such as external-dns, are ignored.
func isIngressNGINXController(image string, args []string) bool {
	for _, arg := range args {
		if arg == "nginx-ingress-controller" || strings.HasSuffix(arg, "/nginx-ingress-controller") {
			return true
		}
	}
	repository, _, _ := strings.Cut(image, "@")
	if tag := strings.LastIndex(repository, ":"); tag > strings.LastIndex(repository, "/") {
		repository = repository[:tag]
	}
	return strings.Contains(repository, "ingress-nginx") || strings.Contains(repository, "nginx-ingress-controller")
}

func nginxArgument(args []string, name string) (string, bool) {
	var result string
	var set bool
	for i, arg := range args {
		if value, found := strings.CutPrefix(arg, name+"="); found {
			result, set = value, true
		}
		if arg == name {
			result, set = "", true
			if i+1 < len(args) {
				result = args[i+1]
			}
		}
	}
	return result, set
}
func nginxInternalLB(annotations map[string]string) (bool, error) {
	value, present := annotations[internalLBAnnotation]
	if !present {
		return false, nil
	}
	switch value {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("invalid %s=%q: expected \"true\" or \"false\"", internalLBAnnotation, value)
	}
}
