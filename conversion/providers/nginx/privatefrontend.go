package nginx

import (
	"fmt"

	"github.com/kubernetes-sigs/ingress2gateway/pkg/i2gw/providers/common"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
)

func (p Provider) UsesPrivateFrontend(ingress *resources.IngressContext) (bool, error) {
	className := common.GetIngressClass(ingress.Ingress)
	frontend, found := p.input.NGINXFrontends[className]
	if frontend.Err != nil {
		return false, fmt.Errorf("NGINX class %q: %w; fix the controller configuration or set --frontend public|private", className, frontend.Err)
	}
	logOnce := p.frontendLogged != nil && !p.frontendLogged[className]
	if logOnce {
		p.frontendLogged[className] = true
	}
	if !found || frontend.Unknown != "" {
		reason := frontend.Unknown
		if !found {
			reason = "no NGINX controller configuration found for the class"
		}
		ingress.RegisterIssue(resources.NewIssue(resources.IssueFrontendInferenceUnknown,
			fmt.Errorf("NGINX class %q: %s", className, reason)))
		if logOnce {
			p.log.Warn("Cannot infer NGINX frontend exposure; using the public frontend. Set --frontend public|private to choose explicitly",
				"ingress-class", className, "reason", reason)
		}
		return false, nil
	}
	if logOnce {
		exposure := "public"
		if frontend.Private {
			exposure = "private"
		}
		p.log.Info("Inferred NGINX frontend exposure", "ingress-class", className, "exposure", exposure, "source", frontend.Source)
	}
	return frontend.Private, nil
}
