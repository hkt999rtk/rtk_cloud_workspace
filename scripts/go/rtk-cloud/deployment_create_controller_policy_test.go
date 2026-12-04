package main

import (
	"errors"
	"reflect"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Final process policy is already required by normal rendering. Create must
// qualify it before reading native templates or creating runtime outputs.
func TestCreateBootstrapQualifiesControllerPolicyBeforeNativeOutputs(t *testing.T) {
	for _, environment := range []string{"dev", "staging"} {
		t.Run(environment, func(t *testing.T) {
			cfg, store, release, operator, _ := createDependencyContractFixture(t)
			cfg.Environment, store.Environment, release.Environment = environment, environment, environment
			cfg.Values["CLOUD_STACK_NAME"], release.Stack = "video-cloud-"+environment, "video-cloud-"+environment
			for _, mode := range []string{"valid", "reordered-domains", "missing-worker", "disabled-worker", "missing-domains", "incomplete-domains", "missing-mfa", "production-no-mfa", "missing-consumers"} {
				t.Run(mode, func(t *testing.T) {
					selected := cfg
					selected.Values = appendMap(nil, cfg.Values)
					allowed := mode == "valid" || mode == "reordered-domains"
					switch mode {
					case "reordered-domains":
						selected.Values["PKI_SERVER_CRL_DOMAIN"] = "mqtt, openbao_tls, service"
					case "missing-worker":
						delete(selected.Values, "PKI_APP_CRL_WORKER_ENABLED")
					case "disabled-worker":
						selected.Values["PKI_APP_CRL_WORKER_ENABLED"] = "false"
					case "missing-domains":
						delete(selected.Values, "PKI_SERVER_CRL_DOMAIN")
					case "incomplete-domains":
						selected.Values["PKI_SERVER_CRL_DOMAIN"] = "service,mqtt"
					case "missing-mfa":
						delete(selected.Values, "PKI_REQUIRE_USER_MFA")
					case "production-no-mfa":
						selected.Values["DEPLOYMENT_PROTECTION_PROFILE"], selected.Values["PKI_REQUIRE_USER_MFA"] = "production", "false"
					case "missing-consumers":
						delete(selected.Values, "PKI_REQUIRED_CONSUMERS_SERVICE")
					}
					if !allowed {
						selected.Workspace = t.TempDir() // No native source templates exist yet.
					}
					beforeConfig, beforeStore := deploymentplan.Digest(selected), createBootstrapStateSnapshot(t, store.Root)
					_, err := buildEnvironmentCreateBootstrapPlan(t.Context(), selected, release, store, operator)
					if allowed {
						if err != nil {
							t.Fatal("valid selected final process policy did not qualify", err)
						}
					} else {
						var blocker *deploymentplan.Blocker
						if !errors.As(err, &blocker) || blocker.ID != "deployment.pki.controller-policy" || blocker.Resource != "Deployment/"+release.Stack+"-video-cloud/pki-controller" {
							t.Fatal("invalid final policy was not rejected before native source/output dependencies", err)
						}
					}
					if deploymentplan.Digest(selected) != beforeConfig || !reflect.DeepEqual(beforeStore, createBootstrapStateSnapshot(t, store.Root)) {
						t.Fatal("static process policy qualification changed settings or runtime state")
					}
				})
			}
		})
	}
}
