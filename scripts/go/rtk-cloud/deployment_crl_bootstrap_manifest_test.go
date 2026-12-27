package main

import (
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"testing"
)

func TestCRLMaintenanceBootstrapAuthManifest(t *testing.T) {
	for _, env := range []string{"staging", "dev"} {
		e, _, _, _ := applicationResumeFixture(t, env)
		stack := e.Journal.Stack
		r := maintenanceRuntime{cfg: deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": stack}}, createExecution: e}
		for _, name := range []string{"video-cloud-api-pki", "video-cloud-api-app-pki"} {
			labels := deploymentplan.Object{"rtk.realtek.com/stack": stack, "app.kubernetes.io/name": name}
			meta := deploymentplan.Object{"labels": labels}
			flags := map[string]string{"PKI_STATE_BACKEND": "openbao", "PKI_STATE_RECORD_PREFIX": env + "/" + e.Journal.PlanSHA256 + "/" + name, "VIDEO_CLOUD_AUTH_APP_PKI_ENABLED": "true", "VIDEO_CLOUD_AUTH_PRODUCT_PKI_ENABLED": "false", "VIDEO_CLOUD_AUTH_CRL_MANIFEST": ""}
			flags["VIDEO_CLOUD_CONTROLLER_IDENTITY_RENEWAL_SERVER_CRL_MANIFEST"] = environmentCreateServiceTrust + "/outbound-crls.json"
			flags["VIDEO_CLOUD_CONTROLLER_IDENTITY_SERVER_CRL_MANIFEST"] = environmentCreateServiceTrust + "/outbound-crls.json"
			if name == "video-cloud-api-pki" {
				flags["VIDEO_CLOUD_AUTH_PRODUCT_PKI_ENABLED"] = "true"
				flags["VIDEO_CLOUD_AUTH_APP_PKI_ENABLED"] = "false"
				flags["VIDEO_CLOUD_AUTH_PRODUCT_PKI_REQUIRE_CRLS"] = "false"
			}
			check := func() bool {
				return r.bootstrapAuthManifestDisabled(stack+"-video-cloud", meta, deploymentplan.Object{"name": "app", "env": environmentCreateEnv(flags)})
			}
			if !check() {
				t.Fatal(name)
			}
			for key, value := range map[string]string{"VIDEO_CLOUD_AUTH_PRODUCT_PKI_REQUIRE_CRLS": "true", "VIDEO_CLOUD_AUTH_CRL_MANIFEST": "/active", "PKI_STATE_RECORD_PREFIX": "foreign", "PKI_STATE_BACKEND": "local", "VIDEO_CLOUD_CONTROLLER_IDENTITY_RENEWAL_SERVER_CRL_MANIFEST": "", "VIDEO_CLOUD_CONTROLLER_IDENTITY_SERVER_CRL_MANIFEST": "/foreign"} {
				old := flags[key]
				flags[key] = value
				if check() {
					t.Fatal("accepted", key)
				}
				flags[key] = old
			}
			r.createExecution = nil
			if check() {
				t.Fatal("missing fence")
			}
			r.createExecution = e
		}
	}
}
