package conversion

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	gatewayapi "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources"
	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/resources/k8snames"
)

// FrontendMode selects how the Gateway frontend exposure is determined.
type FrontendMode string

const (
	// FrontendAuto infers exposure from the source controller configuration.
	FrontendAuto FrontendMode = "auto"
	// FrontendPublic forces the azure-alb-external GatewayClass.
	FrontendPublic FrontendMode = "public"
	// FrontendPrivate forces the azure-alb-internal GatewayClass.
	FrontendPrivate FrontendMode = "private"
)

// ParseFrontendMode validates a --frontend value. An empty value means auto.
func ParseFrontendMode(value string) (FrontendMode, error) {
	switch mode := FrontendMode(value); mode {
	case "", FrontendAuto:
		return FrontendAuto, nil
	case FrontendPublic, FrontendPrivate:
		return mode, nil
	default:
		return "", fmt.Errorf("invalid --frontend value %q: must be one of auto, public, private", value)
	}
}

// Overridden reports whether the mode forces a frontend and skips inference.
func (m FrontendMode) Overridden() bool {
	return m == FrontendPublic || m == FrontendPrivate
}

func selectGatewayClass(input resources.AGICResources, opts Options, ingresses []types.NamespacedName) (gatewayapi.ObjectName, error) {
	mode, err := ParseFrontendMode(string(opts.Frontend))
	if err != nil {
		return "", err
	}
	private := mode == FrontendPrivate
	if provider, ok := opts.Provider.(FrontendProvider); ok && !mode.Overridden() {
		hasPrivate, hasPublic := false, false
		for _, name := range ingresses {
			usesPrivate, err := provider.UsesPrivateFrontend(input.IngressContexts[name])
			if err != nil {
				return "", fmt.Errorf("cannot determine frontend for Ingress %s: %w", name, err)
			}
			hasPrivate = hasPrivate || usesPrivate
			hasPublic = hasPublic || !usesPrivate
		}
		if hasPrivate && hasPublic {
			return "", fmt.Errorf("cannot migrate mixed public and private ingresses into one Gateway; set --frontend public|private to force one exposure, " +
				"or convert each group separately and rename generated resources and update their references before applying both outputs; separate runs reuse resource names")
		}
		private = hasPrivate
	}

	if opts.BYOFrontendName != "" {
		if opts.BYOResourceID == "" {
			return "", fmt.Errorf("--byo-frontend-name requires --byo-resource-id")
		}
		if strings.TrimSpace(opts.BYOFrontendName) != opts.BYOFrontendName {
			return "", fmt.Errorf("--byo-frontend-name must not contain leading or trailing whitespace")
		}
	}
	if private {
		if opts.BYOResourceID != "" && opts.BYOFrontendName == "" {
			return "", fmt.Errorf("private BYO migration requires --byo-frontend-name referencing an existing private frontend")
		}
		return k8snames.ALBInternalGatewayClassName, nil
	}
	return k8snames.ALBExternalGatewayClassName, nil
}
