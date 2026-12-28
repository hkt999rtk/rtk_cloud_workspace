package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestBootstrapCapabilityExecutionContractChecksImmutableImagesBeforeAllocation(t *testing.T) {
	for _, mode := range []string{"original", "kv-supported", "kv-management-export-missing", "kv-management-export-supported", "kv-management-final-export-missing", "kv-management-final-export-supported", "kv-final-controller-old", "kv-final-management-old", "kv-final-explicit-compatible", "kv-missing-inspection", "kv-missing-public-crl", "kv-missing-initial-crl", "kv-missing-app-crl", "kv-missing-openbao-crl", "kv-recovery-no-app-crl", "wrong-environment", "mutable-image", "missing-operator", "changed-operator", "changed-template", "existing-authority", "missing-binary", "wrong-service", "missing-feature", "malformed", "oversized", "command-failed"} {
		t.Run(mode, func(t *testing.T) {
			cfg, store, _, operator, plan := createDependencyContractFixture(t)
			cfg.Values["PKI_REQUIRE_USER_MFA"] = "false"
			if strings.HasPrefix(mode, "kv-") {
				cfg.Values["PKI_STATE_BACKEND"] = "openbao"
			}
			for key, value := range map[string]string{"ACCOUNT_MANAGER_BOOTSTRAP_PLATFORM_ADMIN_EMAIL": "operator@isolated.test", "ACCOUNT_MANAGER_BOOTSTRAP_PLATFORM_ADMIN_PASSWORD": "isolated-original-password", "PKI_OPERATOR_SIGNER_REF": "isolated-original-offline-signer"} {
				operator[key] = value
				if err := store.write(filepath.Join("operator/env", key), []byte(value), false); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "kv-final-controller-old" || mode == "kv-final-management-old" || mode == "kv-final-explicit-compatible" {
				role := "LKE_PKI_CONTROLLER_IMAGE"
				if mode == "kv-final-management-old" {
					role = "LKE_PKI_MANAGEMENT_IMAGE"
				}
				plan.Images[role] = "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("f", 64)
				if mode == "kv-final-explicit-compatible" {
					raw := mustProviderRecoveryJSON(environmentImageSelection{Environment: cfg.Environment, Images: map[string]environmentReleaseImage{role: {Reference: plan.Image}}})
					operator[environmentImagesKey] = string(raw)
					if err := store.write("operator/env/"+environmentImagesKey, raw, false); err != nil {
						t.Fatal(err)
					}
				}

			}
			if strings.HasPrefix(mode, "kv-management-") {
				plan.Images["LKE_PKI_MANAGEMENT_IMAGE"] = plan.Image
				operator["ACCOUNT_MANAGER_SERVICE_REGISTRATION_CRL_REFRESH_PROFILE"] = "managed-public-pem-v1"
				if err := store.write("operator/env/ACCOUNT_MANAGER_SERVICE_REGISTRATION_CRL_REFRESH_PROFILE", []byte("managed-public-pem-v1"), false); err != nil {
					t.Fatal(err)
				}
			}

			if strings.HasPrefix(mode, "kv-management-final-") {
				selection := environmentImageSelection{Environment: cfg.Environment, Images: map[string]environmentReleaseImage{"LKE_PKI_MANAGEMENT_IMAGE": {Reference: "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("e", 64)}}}
				raw := mustProviderRecoveryJSON(selection)
				operator[environmentImagesKey] = string(raw)
				if err := store.write("operator/env/"+environmentImagesKey, raw, false); err != nil {
					t.Fatal(err)
				}
			}
			log := installBootstrapCapabilityFixture(t, mode)
			switch mode {
			case "wrong-environment":
				plan.Environment = "staging"
			case "mutable-image":
				plan.AccountManagerImage = "example.invalid/account-manager:latest"
			case "missing-operator":
				if err := os.Remove(filepath.Join(store.Root, "operator/env/PKI_OPERATOR_SIGNER_REF")); err != nil {
					t.Fatal(err)
				}
			case "changed-operator":
				operator["PKI_OPERATOR_SIGNER_REF"] = "foreign-signer"
			case "changed-template":
				for name := range plan.Templates {
					plan.Templates[name] = deploymentplan.Digest("unreviewed template")
					break
				}
			case "existing-authority":
				if err := store.write("pki/service/issuer.json", []byte(`{"original":"retained authority"}`), false); err != nil {
					t.Fatal(err)
				}
			}
			before := createBootstrapStateSnapshot(t, store.Root)
			var err error
			if mode == "kv-recovery-no-app-crl" {
				err = qualifyEnvironmentCreateBootstrapCapabilitiesWithPublications(context.Background(), cfg, plan, store, operator, nil)
			} else {
				err = qualifyEnvironmentCreateBootstrapCapabilities(context.Background(), cfg, plan, store, operator)
			}
			if (err == nil) != (mode == "original" || mode == "kv-supported" || mode == "kv-recovery-no-app-crl" || mode == "kv-final-explicit-compatible" || mode == "kv-management-export-supported" || mode == "kv-management-final-export-supported") {
				t.Fatal("unexpected immutable bootstrap capability qualification", err)
			}
			if !reflect.DeepEqual(before, createBootstrapStateSnapshot(t, store.Root)) {
				t.Fatal("capability qualification generated identity, allocation or admission evidence")
			}
			calls, readErr := os.ReadFile(log)
			if mode == "original" || mode == "kv-supported" || mode == "kv-recovery-no-app-crl" || mode == "kv-final-explicit-compatible" {
				if readErr != nil || len(strings.Split(strings.TrimSpace(string(calls)), "\n")) != 14 {
					t.Fatal("capability qualification omitted an enabled service", readErr, string(calls))
				}
			}
			for _, call := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
				if call == "" {
					continue
				}
				for _, required := range []string{"run --rm", "--platform linux/amd64", "--network none", "--read-only", "--cap-drop ALL", "--security-opt no-new-privileges", "@sha256:"} {
					if !strings.Contains(call, required) {
						t.Fatal("capability metadata did not use the isolated immutable image contract", required)
					}
				}
				for _, private := range []string{store.Root, operator["ACCOUNT_MANAGER_BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"], " -v ", " --env ", " -e "} {
					if strings.Contains(call, private) {
						t.Fatal("metadata qualification supplied private deployment material to a container")
					}
				}
			}
		})
	}
}

func installBootstrapCapabilityFixture(t *testing.T, mode string) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	features := []string{"deployment-bootstrap-finalize-v1", "first-trust-v1", "create-service-enrollment-v1", "registry-only-issuance-v1", "fresh-bootstrap-trust-v1", "mqtt-bundle-bootstrap-v1", "owned-server-export-v1", "managed-callback-export-v1", "managed-test-lab-callback-v1", "service-registration-bootstrap-ack-v1"}
	if strings.HasPrefix(mode, "kv-") && mode != "kv-missing-inspection" {
		features = append(features, "committed-identity-inspection-v1", "committed-identity-batch-admission-v1")
		if mode != "kv-missing-public-crl" {
			features = append(features, "committed-public-crl-maintenance-v1")
		}
		if mode != "kv-missing-initial-crl" {
			features = append(features, "initial-service-crl-custody-v1")
		}
		if mode != "kv-missing-app-crl" && mode != "kv-recovery-no-app-crl" {
			features = append(features, "initial-public-crl-custody-v2")
		}
		if mode != "kv-missing-openbao-crl" && mode != "kv-recovery-no-app-crl" {
			features = append(features, "initial-openbao-public-crl-custody-v1")
		}
	}
	for _, service := range []string{"rtk-account-manager", "pkimanagement", "certissuer", "api", "logingester", "pkibroker", "serviceidentity-bootstrap", "emqxpkihost", "mqttfoundation", "shadowworker", "otaservice", "videostorage", "webrtcservice", "cloudlogger"} {
		name := service
		if (mode == "kv-management-export-supported" || mode == "kv-management-final-export-missing") && service == "pkimanagement" {
			features = append(features, "public-registration-crl-bundle-v1")
		}
		if service == "rtk-account-manager" {
			name = "account-manager"
		}
		body := mustProviderRecoveryJSON(map[string]any{"schema": "rtk-cloud.deployment-capabilities/v1", "service": name, "features": features})
		if service == "rtk-account-manager" {
			switch mode {
			case "wrong-service":
				body = mustProviderRecoveryJSON(map[string]any{"schema": "rtk-cloud.deployment-capabilities/v1", "service": "foreign-service", "features": features})
			case "missing-feature":
				body = mustProviderRecoveryJSON(map[string]any{"schema": "rtk-cloud.deployment-capabilities/v1", "service": name, "features": []string{}})
			case "malformed":
				body = []byte("invalid capability metadata")
			case "oversized":
				body = []byte(strings.Repeat("x", 17<<10))
			}
		}
		if err := os.WriteFile(filepath.Join(bin, service+".json"), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$RTK_BOOTSTRAP_CAPABILITY_CALLS"
entrypoint=
while [ "$#" -gt 0 ]; do
  if [ "$1" = --entrypoint ]; then shift; entrypoint="$1"; shift; image="$1"; break; fi
  shift
done
if [ "$entrypoint" = /bin/sh ]; then
  test "$RTK_BOOTSTRAP_CAPABILITY_MODE" != missing-binary
  exit
fi
if [ "$entrypoint" = /app/pkimanagement ] && [ "${image##*@sha256:}" = eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee ]; then
 if [ "$RTK_BOOTSTRAP_CAPABILITY_MODE" = kv-management-final-export-supported ]; then
  printf '%s\n' '{"schema":"rtk-cloud.deployment-capabilities/v1","service":"pkimanagement","features":["public-registration-crl-bundle-v1"]}'
 else
  printf '%s\n' '{"schema":"rtk-cloud.deployment-capabilities/v1","service":"pkimanagement","features":[]}'
 fi
 exit
fi
case "$image" in
  *ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff)
    printf '%s\n' '{"schema":"rtk-cloud.deployment-capabilities/v1","service":"serviceidentity-bootstrap","features":["owned-server-export-v1"]}'
    exit;;
esac
test "$RTK_BOOTSTRAP_CAPABILITY_MODE" != command-failed
cat "$RTK_BOOTSTRAP_CAPABILITY_DIRECTORY/${entrypoint##*/}.json"
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RTK_BOOTSTRAP_CAPABILITY_DIRECTORY", bin)
	t.Setenv("RTK_BOOTSTRAP_CAPABILITY_CALLS", log)
	t.Setenv("RTK_BOOTSTRAP_CAPABILITY_MODE", mode)
	return log
}
