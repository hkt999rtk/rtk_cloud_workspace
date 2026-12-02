package main

import (
	"bytes"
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

func coreMediaRenderFixture(t *testing.T) (deploymentConfig, secretStore, environmentOTAStorageObservation) {
	t.Helper()
	store := makeIsolatedTestSecretStore(t, "dev")
	cfg := deploymentConfig{Environment: "dev", Adapter: "lke", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "VIDEO_STORAGE_SERVICE_REGISTRATION_ENABLED": "false", "VIDEO_STORAGE_CORE_CUTOVER_ENABLED": "false", "OTA_SERVICE_REGISTRATION_ENABLED": "false"}, Storage: deploymentStoragePlan{RuntimeMedia: deploymentStorageTarget{Purpose: "runtime-media", Bucket: "original-core-media", Region: "us-sea", Prefix: "environments/video-cloud-dev"}}}
	o := environmentOTAStorageObservation{Version: 1, Environment: cfg.Environment, Provider: "linode", Bucket: cfg.Storage.RuntimeMedia.Bucket, Region: cfg.Storage.RuntimeMedia.Region, Prefix: cfg.Storage.RuntimeMedia.Prefix, Endpoint: "https://original-media.example.invalid", EndpointType: "E1"}
	return cfg, store, o
}

func TestCoreMediaRenderContext(t *testing.T) {
	for _, mode := range []string{"default-core", "explicit-core", "disabled", "core-cutover", "independent", "empty-target", "wrong-environment", "wrong-bucket", "wrong-region", "wrong-prefix", "invalid-endpoint", "configured-endpoint-conflict"} {
		t.Run(mode, func(t *testing.T) {
			cfg, store, observation := coreMediaRenderFixture(t)
			used := true
			switch mode {
			case "explicit-core":
				cfg.Values["VIDEO_CLOUD_CLIP_DIRECT_UPLOAD_ENABLED"] = "true"
			case "disabled":
				cfg.Values["VIDEO_CLOUD_CLIP_DIRECT_UPLOAD_ENABLED"] = "false"
				used = false
			case "core-cutover":
				cfg.Values["VIDEO_STORAGE_CORE_CUTOVER_ENABLED"] = "true"
				used = false
			case "independent":
				cfg.Values["VIDEO_CLOUD_CLIP_DIRECT_UPLOAD_ENABLED"] = "false"
				cfg.Values["VIDEO_STORAGE_SERVICE_REGISTRATION_ENABLED"] = "true"
			case "empty-target":
				cfg.Storage.RuntimeMedia = deploymentStorageTarget{}
				used = false
			case "wrong-environment":
				observation.Environment = "staging"
			case "wrong-bucket":
				observation.Bucket = "foreign-bucket"
			case "wrong-region":
				observation.Region = "us-ord"
			case "wrong-prefix":
				observation.Prefix = "another-generation"
			case "invalid-endpoint":
				observation.Endpoint = "http://unqualified.invalid"
			case "configured-endpoint-conflict":
				cfg.Values["VIDEO_CLOUD_BLOB_ENDPOINT"] = "https://another-target.example.invalid"
			}
			original := deploymentplan.Digest(cfg)
			known := environmentConfigurationRenderValues(cfg)
			if cfg.Storage.RuntimeMedia.Bucket != "" {
				for key, want := range map[string]string{"VIDEO_CLOUD_BLOB_BUCKET": cfg.Storage.RuntimeMedia.Bucket, "VIDEO_CLOUD_BLOB_REGION": cfg.Storage.RuntimeMedia.Region, "VIDEO_CLOUD_BLOB_PREFIX": cfg.Storage.RuntimeMedia.Prefix} {
					if known[key] != want {
						t.Error("preallocation omitted configured core media input", key)
					}
				}
			}
			// The preallocation path has configuration only, no observed endpoint.
			err := withEnvironmentRenderValues(store, environmentRelease{}, environmentDeploymentSnapshot{}, known, func(values map[string]string) error {
				if values["VIDEO_CLOUD_BLOB_ENDPOINT"] != cfg.Values["VIDEO_CLOUD_BLOB_ENDPOINT"] {
					t.Error("preallocation invented or replaced a declared endpoint")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !used {
				observation = environmentOTAStorageObservation{}
			}
			rejected := strings.HasPrefix(mode, "wrong-") || mode == "invalid-endpoint" || mode == "configured-endpoint-conflict"
			called := false
			err = withEnvironmentRenderInputs(cfg, store, environmentRelease{}, environmentDeploymentSnapshot{MediaStorage: observation}, func(values map[string]string) error {
				called = true
				if used && !rejected {
					for key, want := range map[string]string{"VIDEO_CLOUD_BLOB_BUCKET": observation.Bucket, "VIDEO_CLOUD_BLOB_REGION": observation.Region, "VIDEO_CLOUD_BLOB_PREFIX": observation.Prefix, "VIDEO_CLOUD_BLOB_ENDPOINT": observation.Endpoint} {
						if values[key] != want {
							t.Error("executable core media input differs from original allocation", key)
						}
					}
				}
				return nil
			})
			if (err != nil) != rejected || rejected && called {
				t.Fatal("original selected media observation admission differs", mode, err)
			}
			if deploymentplan.Digest(cfg) != original {
				t.Fatal("rendering changed selected configuration")
			}
		})
	}
}

func TestCreateCoreMediaSnapshotLoadsSelectedAllocation(t *testing.T) {
	cfg, store, o := coreMediaRenderFixture(t)
	if err := retainEnvironmentCreateStorageObservation(store, environmentMediaObservationPath, o, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Root, environmentMediaObservationPath)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot environmentDeploymentSnapshot
	if err := readEnvironmentCreateStorageRenderSnapshot(cfg, store, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.MediaStorage != o {
		t.Fatal("core media ignored its original allocation when independent roles were disabled")
	}
	cfg.Values["VIDEO_CLOUD_CLIP_DIRECT_UPLOAD_ENABLED"] = "false"
	var disabled environmentDeploymentSnapshot
	if err := readEnvironmentCreateStorageRenderSnapshot(cfg, store, &disabled); err != nil || disabled.MediaStorage.Version != 0 {
		t.Fatal("disabled core acquired an unused allocation dependency", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("reading allocated media rewrote its original evidence", err)
	}
}

// Use the same maintained owner recipes as the complete fresh lifecycle. The
// selected media record is test input; no provider allocation/PKI result occurs.
func coreMediaFinalApplicationFixture(t *testing.T) ([]deploymentplan.Definition, map[string]deploymentplan.Object) {
	t.Helper()
	cfg, p, release, runtime, service, roots, issuers, _ := createApplicationFinalizeFixture(t, "dev")
	cfg.Storage.RuntimeMedia = deploymentStorageTarget{Purpose: "runtime-media", Bucket: "original-core-media", Region: "us-sea", Prefix: "environments/" + p.Stack}
	cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "identities", "30s"
	cfg.Values["VIDEO_STORAGE_SERVICE_REGISTRATION_ENABLED"], cfg.Values["OTA_SERVICE_REGISTRATION_ENABLED"] = "false", "false"
	p.Image = isolatedPKINativeImage
	for _, role := range []string{"LKE_VIDEO_CLOUD_IMAGE", "LKE_PKI_CONTROLLER_IMAGE", "LKE_CERTISSUER_IMAGE"} {
		selected := release.Images[role]
		selected.Reference = isolatedPKINativeImage
		release.Images[role], p.Images[role], cfg.Values[role] = selected, isolatedPKINativeImage, isolatedPKINativeImage
	}
	store := runtime.Backend.Store
	for _, entry := range rtkSecretCatalog() {
		if _, err := store.readRuntime(entry.ID); os.IsNotExist(err) {
			if err := store.write(filepath.Join("runtime", entry.ID), []byte("isolated-core-config-"+entry.ID+strings.Repeat("x", 32)), false); err != nil {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	operator, err := store.readOperator()
	if err != nil {
		t.Fatal(err)
	}
	runtime.InitialListeners, err = renderEnvironmentCreateInitialPKIListeners(cfg, release, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", operator)
	if err != nil {
		t.Fatal(err)
	}
	o := environmentOTAStorageObservation{Version: 1, Environment: cfg.Environment, Provider: "linode", Bucket: cfg.Storage.RuntimeMedia.Bucket, Region: cfg.Storage.RuntimeMedia.Region, Prefix: cfg.Storage.RuntimeMedia.Prefix, Endpoint: "https://original-media.example.invalid", EndpointType: "E1"}
	if err := retainEnvironmentCreateStorageObservation(store, environmentMediaObservationPath, o, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	initial, err := renderEnvironmentCreateApplicationOwners(t.Context(), cfg, p, release, store, operator, service)
	if err != nil {
		t.Fatal(err)
	}
	before := deploymentplan.Digest(initial)
	final, err := finalizeEnvironmentCreateApplicationDefinitions(t.Context(), cfg, p, release, runtime, service, roots, issuers, initial)
	if err != nil {
		t.Fatal(err)
	}
	if deploymentplan.Digest(initial) != before {
		t.Fatal("finalization changed original enrolled definitions")
	}
	binding, err := createEnvironmentCustodyBinding(cfg, p, strings.Repeat("a", 64), roots["openbao_tls"].RootFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	final, err = projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, runtime.TransportRootSHA256, final)
	if err != nil {
		t.Fatal(err)
	}
	objects := map[string]deploymentplan.Object{}
	for _, d := range append(append([]deploymentplan.Definition{}, initial...), final...) {
		objects[deploymentplan.ID(d.Object)] = d.Object
	}
	verifier := environmentCreateSecret(p.Stack+"-video-cloud", "pki-verifier-database", map[string]string{"url": "postgres://original-probe:unused@127.0.0.1:1/video_cloud?sslmode=disable&connect_timeout=2"})
	objects[deploymentplan.ID(verifier.Object)] = verifier.Object
	var selected []deploymentplan.Definition
	for _, d := range final {
		if d.Object["kind"] != "Deployment" {
			continue
		}
		name := deploymentplan.String(deploymentplan.Map(d.Object["metadata"])["name"])
		if !map[string]bool{"video-cloud-api": true, "video-cloud-api-pki": true, "video-cloud-api-app-pki": true, "video-cloud-logingester": true}[name] {
			continue
		}
		c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(d.Object)["containers"])[0])
		if c["image"] != isolatedPKINativeImage {
			t.Fatal("final application changed selected native image")
		}
		if name != "video-cloud-logingester" {
			for key, want := range map[string]string{"VIDEO_CLOUD_BLOB_BUCKET": o.Bucket, "VIDEO_CLOUD_BLOB_REGION": o.Region, "VIDEO_CLOUD_BLOB_PREFIX": o.Prefix, "VIDEO_CLOUD_BLOB_ENDPOINT": o.Endpoint} {
				if mqttFoundationEnv(c, key) != want {
					t.Error("final application lost original core-media setting", name, key)
				}
			}
		}
		selected = append(selected, d)
	}
	if len(selected) != 4 {
		t.Fatal("maintained final API/log profile family missing", len(selected))
	}
	return selected, objects
}

func TestIsolatedNativeFinalApplicationConfiguration(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_FINAL_CONFIG") != "1" {
		t.Skip("explicit owned native final application configuration check required")
	}
	if path := os.Getenv("RTK_TEST_VIDEO_RELEASE_MANIFEST"); path != "" {
		raw, err := os.ReadFile(path)
		var manifest struct {
			Images map[string]struct{ Image, Digest string }
		}
		if err != nil || json.Unmarshal(raw, &manifest) != nil || manifest.Images["video_cloud_api"].Image+"@"+manifest.Images["video_cloud_api"].Digest != isolatedPKINativeImage {
			t.Fatal("final configuration check requires selected original API image")
		}
	}
	definitions, objects := coreMediaFinalApplicationFixture(t)
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	manager := &isolatedDeploymentRuntime{docker: docker}
	if _, err := manager.imageConfig(t.Context(), isolatedPKINativeImage); err != nil {
		t.Fatal(err)
	}
	original := deploymentplan.Digest(objects)
	for _, d := range definitions {
		object := d.Object
		name := deploymentplan.String(deploymentplan.Map(object["metadata"])["name"])
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			namespace := deploymentplan.String(deploymentplan.Map(object["metadata"])["namespace"])
			pod := environmentPKIPod(object)
			container := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
			uid, err := isolatedOpenBaoMockUUID()
			if err != nil {
				t.Fatal(err)
			}
			values, err := isolatedDeploymentEnvironment(container, namespace, name+"-original", "", objects, uid)
			if err != nil {
				t.Fatal(err)
			}
			private := t.TempDir()
			if os.Chmod(private, 0700) != nil {
				t.Fatal("private native configuration root unavailable")
			}
			var env strings.Builder
			for _, key := range sortedMapKeys(values) {
				fmt.Fprintf(&env, "%s=%s\n", key, values[key])
			}
			envPath := filepath.Join(private, "original.env")
			if os.WriteFile(envPath, []byte(env.String()), 0600) != nil {
				t.Fatal("private original configuration unavailable")
			}
			log, err := os.OpenFile(filepath.Join(private, "native-config.log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			var nonce [12]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				t.Fatal(err)
			}
			owner := "rtk-final-config-" + hex.EncodeToString(nonce[:])
			defer func() {
				cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
				defer stop()
				raw, err := exec.CommandContext(cleanup, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.Image}}|{{.HostConfig.NetworkMode}}`, owner).Output()
				if err == nil && strings.TrimSpace(string(raw)) == owner+"|"+isolatedPKINativeConfig+"|none" {
					_ = exec.CommandContext(cleanup, docker, "rm", "--force", owner).Run()
				}
			}()
			program, err := isolatedDeploymentProgram(container)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"run", "--platform", "linux/amd64", "--pull=never", "--name", owner, "--label", "rtk.test.owner=" + owner, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--env-file", envPath}
			if len(program) > 0 {
				args = append(args, "--entrypoint", program[0])
			}
			args = append(args, isolatedPKINativeImage)
			if len(program) > 1 {
				args = append(args, program[1:]...)
			}
			command := exec.CommandContext(ctx, docker, args...)
			command.Stdout, command.Stderr = log, log
			code, runErr := isolatedNativeCommandExit(command.Run())
			raw, readErr := os.ReadFile(log.Name())
			stage := "api"
			if name == "video-cloud-logingester" {
				stage = "logingester"
			}
			build, invalid := false, false
			for _, line := range bytes.Split(raw, []byte{'\n'}) {
				var entry map[string]any
				if json.Unmarshal(line, &entry) == nil {
					build = build || entry["msg"] == "build "+stage+" application"
					invalid = invalid || entry["msg"] == "invalid "+stage+" configuration"
				}
			}
			state, inspectErr := exec.CommandContext(ctx, docker, "inspect", "--format", `{{.Image}}|{{.State.Running}}|{{.State.ExitCode}}|{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, owner).Output()
			if runErr != nil || code != 1 || readErr != nil || !build || invalid || inspectErr != nil || strings.TrimSpace(string(state)) != isolatedPKINativeConfig+"|false|1|"+owner+"|none" {
				if evidence, err := os.CreateTemp("/private/tmp", "rtk-r30-final-config-"+name+"-*.log"); err == nil {
					if evidence.Chmod(0600) == nil {
						_, _ = evidence.Write(raw)
						t.Log("private native configuration diagnostic", evidence.Name())
					}
					_ = evidence.Close()
				}
				t.Fatal("selected native application did not pass its normal validator before unavailable dependencies", runErr, code, "build-stage", build, "invalid-config", invalid)
			}
		})
	}
	if deploymentplan.Digest(objects) != original {
		t.Fatal("native precheck changed original configuration inventory")
	}
}
