package agic

import (
	"fmt"
	"strconv"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/conversion"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

func (p Provider) UsesPrivateFrontend(ingress *resources.IngressContext) (bool, error) {
	annotation, exists := ingress.Annotations[AnnotationUsePrivateIP]
	private := p.input.UsePrivateIP
	if exists {
		value, err := strconv.ParseBool(annotation.Value)
		if err != nil {
			annotation.RegisterIssue(resources.NewIssue(resources.IssueInvalidAnnotationValue, err))
			return false, err
		}
		private = private || value
	}
	if !private && p.input.AGICFrontendUnknown != "" {
		issue := resources.NewIssue(resources.IssueFrontendInferenceUnknown, fmt.Errorf("%s", p.input.AGICFrontendUnknown))
		if ingress.RegisterIssue(issue) {
			p.log.Warn("Cannot infer AGIC controller frontend exposure; using the public frontend. Set --frontend public|private to choose explicitly",
				"ingress", ingress.Ingress.Namespace+"/"+ingress.Ingress.Name, "reason", p.input.AGICFrontendUnknown)
		}
	}
	return private, nil
}

func (p Provider) handleUsePrivateIP(
	_ resources.AGCResourceGraph,
	gateway *conversion.GatewayContext,
	_ *conversion.HTTPRouteContext,
	ingress *resources.IngressContext,
	annotation *resources.IngressAnnotationContext,
) error {
	if gateway.Frontend.Overridden() {
		annotation.RegisterIssue(resources.NewIssue(resources.IssueFrontendOverridden,
			fmt.Errorf("--frontend %s overrides %s=%q", gateway.Frontend, AnnotationUsePrivateIP, annotation.Value)))
		return nil
	}
	if _, err := p.UsesPrivateFrontend(ingress); err != nil {
		return err
	}
	annotation.AddDestination(resources.NewK8sResourceID(gateway.Gateway))
	return nil
}
