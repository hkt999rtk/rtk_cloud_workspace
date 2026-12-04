package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Keep the canonical credentials and actual finalized broker recipe together.
// The optional handoff worker must not decide whether another native consumer
// receives those already-owned broker API credentials.
func maintainedFinalMQTTBrokerCredentials(t *testing.T, environment string, handoff bool) (map[string]string, map[string]string, map[string]string) {
	t.Helper()
	cfg, p, release, runtime, service, roots, issuers, initial := createApplicationFinalizeFixture(t, environment)
	cfg.Values["LKE_ACCOUNT_MANAGER_HANDOFF_WORKER_ENABLED"] = fmt.Sprint(handoff)
	p.Image = isolatedPKINativeImage
	for _, role := range []string{"LKE_VIDEO_CLOUD_IMAGE", "LKE_PKI_CONTROLLER_IMAGE", "LKE_CERTISSUER_IMAGE"} {
		selected := release.Images[role]
		selected.Reference = isolatedPKINativeImage
		release.Images[role], p.Images[role], cfg.Values[role] = selected, isolatedPKINativeImage, isolatedPKINativeImage
	}
	store := runtime.Backend.Store
	for _, id := range []string{"mqtt-usage-handoff", "mqtt-usage-settlement"} {
		if _, err := store.readRuntime(id); os.IsNotExist(err) {
			if err := store.write(filepath.Join("runtime", id), []byte("original-isolated-"+id), false); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	secrets, err := environmentRuntimeSecretSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := store.readOperator()
	if err != nil {
		t.Fatal(err)
	}
	runtime.InitialListeners, err = renderEnvironmentCreateInitialPKIListeners(cfg, release, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", operator)
	if err != nil {
		t.Fatal(err)
	}
	var worker, broker deploymentplan.Object
	original := deploymentplan.Digest(initial)
	err = withEnvironmentRenderInputs(cfg, store, release, environmentDeploymentSnapshot{Operator: operator, Secrets: secrets}, func(values map[string]string) error {
		definitions, err := decodeEnvironmentCreateManifests(lkeVideoCloudWorkersSecretManifest(values))
		if err != nil || len(definitions) != 1 {
			return fmt.Errorf("canonical worker Secret unavailable: %w", err)
		}
		worker = definitions[0].Object
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The finalizer installs its own canonical render scope internally.
	final, err := finalizeEnvironmentCreateApplicationDefinitions(t.Context(), cfg, p, release, runtime, service, roots, issuers, initial)
	if err != nil {
		t.Fatal(err)
	}
	for _, definition := range final {
		if deploymentplan.ID(definition.Object) == "Deployment/"+p.Stack+"-video-cloud/mqtt-pki" {
			broker = managedNamedField(environmentPKIPod(definition.Object)["containers"], "pkibroker")
		}
	}
	if broker == nil || broker["image"] != isolatedPKINativeImage || deploymentplan.Digest(initial) != original {
		t.Fatal("maintained final broker recipe or original input changed")
	}
	namespace := p.Stack + "-video-cloud"
	verifier := environmentCreateSecret(namespace, "pki-verifier-database", map[string]string{"url": "unused-native-constructor-probe"}).Object
	values, err := isolatedDeploymentEnvironment(broker, namespace, "original-mqtt-broker-0", "", map[string]deploymentplan.Object{
		"Secret/" + namespace + "/video-cloud-workers-runtime": worker,
		"Secret/" + namespace + "/pki-verifier-database":       verifier,
	})
	if err != nil {
		t.Fatal(err)
	}
	workerValues, err := isolatedRenderedObjectValues(worker)
	if err != nil {
		t.Fatal(err)
	}
	return values, workerValues, secrets
}

func TestManagedMQTTBrokerCredentialsDoNotDependOnHandoffWorker(t *testing.T) {
	t.Setenv("LKE_ACCOUNT_MANAGER_HANDOFF_WORKER_ENABLED", "")
	for _, environment := range []string{"dev", "staging"} {
		for _, handoff := range []bool{false, true} {
			t.Run(environment+"/handoff-"+fmt.Sprint(handoff), func(t *testing.T) {
				values, worker, secrets := maintainedFinalMQTTBrokerCredentials(t, environment, handoff)
				for _, field := range []struct{ env, key, id string }{
					{"PKI_BROKER_API_KEY", "VIDEO_CLOUD_EMQX_API_KEY", "emqx-handoff-api-key"},
					{"PKI_BROKER_API_SECRET", "VIDEO_CLOUD_EMQX_API_SECRET", "emqx-handoff-api-secret"},
				} {
					expected := secrets[lkeSecretFileName(field.id)]
					if expected == "" || worker[field.key] != expected || values[field.env] != expected {
						t.Fatal("normal broker lost its original canonical API credential", field.env)
					}
				}
				if values["PKI_BROKER_API_URL"] != "http://127.0.0.1:18083/api/v5" {
					t.Fatal("final broker lost maintained loopback API endpoint")
				}
				for _, field := range []struct{ key, id string }{{"VIDEO_CLOUD_MQTT_USAGE_HANDOFF_TOKEN", "mqtt-usage-handoff"}, {"VIDEO_CLOUD_MQTT_USAGE_SETTLEMENT_TOKEN", "mqtt-usage-settlement"}} {
					expected := ""
					if handoff {
						expected = secrets[lkeSecretFileName(field.id)]
					}
					if worker[field.key] != expected {
						t.Fatal("optional handoff token policy changed", field.key)
					}
				}
			})
		}
	}
}

// The real selected binary must accept the finalized URL/credentials before it
// requests a DB. The expected missing-DB exit claims no PKI, ACK or readiness.
func TestIsolatedNativeMQTTBrokerCredentialStartup(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_MQTT_BROKER") != "1" {
		t.Skip("explicit owned native broker constructor check required")
	}
	t.Setenv("LKE_ACCOUNT_MANAGER_HANDOFF_WORKER_ENABLED", "")
	if path := os.Getenv("RTK_TEST_VIDEO_RELEASE_MANIFEST"); path != "" {
		raw, err := os.ReadFile(path)
		var manifest struct {
			Images map[string]struct{ Image, Digest string }
		}
		if err != nil || json.Unmarshal(raw, &manifest) != nil || manifest.Images["video_cloud_api"].Image+"@"+manifest.Images["video_cloud_api"].Digest != isolatedPKINativeImage {
			t.Fatal("native broker constructor requires selected original API image")
		}
	}
	values, _, _ := maintainedFinalMQTTBrokerCredentials(t, "dev", false)
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-broker-credentials-" + hex.EncodeToString(nonce[:])
	manager := &isolatedDeploymentRuntime{docker: docker, c: &isolatedOpenBaoFirstController{foundationOwner: owner}}
	if _, err := manager.imageConfig(ctx, isolatedPKINativeImage); err != nil {
		t.Fatal(err)
	}
	private := t.TempDir()
	if os.Chmod(private, 0700) != nil {
		t.Fatal("private native probe root unavailable")
	}
	envPath := filepath.Join(private, "broker.env")
	var env strings.Builder
	for _, name := range []string{"PKI_ENVIRONMENT", "PKI_BROKER_API_URL", "PKI_BROKER_API_KEY", "PKI_BROKER_API_SECRET"} {
		fmt.Fprintf(&env, "%s=%s\n", name, values[name])
	}
	if os.WriteFile(envPath, []byte(env.String()), 0600) != nil {
		t.Fatal("private native probe input unavailable")
	}
	log, err := os.OpenFile(filepath.Join(private, "native-broker.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		raw, err := exec.CommandContext(cleanup, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.Image}}|{{.HostConfig.NetworkMode}}`, owner).Output()
		if err == nil && strings.TrimSpace(string(raw)) == owner+"|"+isolatedPKINativeConfig+"|none" {
			_ = exec.CommandContext(cleanup, docker, "rm", "--force", owner).Run()
		}
	}()
	command := exec.CommandContext(ctx, docker, "run", "--platform", "linux/amd64", "--pull=never", "--name", owner, "--label", "rtk.test.owner="+owner, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--env-file", envPath, "--entrypoint", "/app/pkibroker", isolatedPKINativeImage, "watch")
	command.Stdout, command.Stderr = log, log
	code, runErr := isolatedNativeCommandExit(command.Run())
	raw, readErr := os.ReadFile(log.Name())
	inspected, inspectErr := exec.CommandContext(ctx, docker, "inspect", "--format", `{{.Config.Image}}|{{.Image}}|{{.State.Running}}|{{.State.ExitCode}}|{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, owner).Output()
	if runErr != nil || code != 1 || readErr != nil || strings.TrimSpace(string(raw)) != "PKI_DATABASE_URL required" || inspectErr != nil || strings.TrimSpace(string(inspected)) != isolatedPKINativeImage+"|"+isolatedPKINativeConfig+"|false|1|"+owner+"|none" {
		t.Fatal("selected native broker rejected canonical credentials before its required DB boundary", runErr, code)
	}
}
