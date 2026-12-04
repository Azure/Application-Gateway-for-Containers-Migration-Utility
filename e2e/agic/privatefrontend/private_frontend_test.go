package privatefrontend

import (
	"testing"

	"github.com/Azure/Application-Gateway-for-Containers-Migration-Utility/e2e/framework"
)

func TestPrivateFrontend(t *testing.T) {
	framework.NewTestCaseFromCurrentDir(t).Run(t,
		"--byo-resource-id", framework.BYOAGC,
		"--byo-frontend-name", "private-frontend",
	)
}
