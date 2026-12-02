package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestHealthFreezesSelectedKubernetesIdentityWithoutControllerImage(t *testing.T) {
	t.Setenv("RTK_CLOUD_KUBECTL", "/nonexistent-isolated-health-kubectl")
	cfg, store, _, _ := createStateFixture(t, "dev")
	cfg.Values["PKI_STATE_BACKEND"] = "openbao"
	kube, err := yaml.Marshal(frozenKubernetesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.write("kube/kubeconfig.yaml", kube, true); err != nil {
		t.Fatal(err)
	}
	selected, err := newEnvironmentKubernetesBackend(string(kube), "dev")
	if err != nil {
		t.Fatal(err)
	}
	r := newEnvironmentCheckRuntime(t.Context(), cfg, store, nil, "")
	if r.custodyError == nil {
		t.Fatal("missing selected image must still fail custody")
	}
	if r.frozenBackend == nil || !bytes.Equal(r.frozenBackend.KubeconfigContent, selected.KubeconfigContent) {
		t.Fatal("missing image must not discard selected Kubernetes identity")
	}
}

func TestRolloutHealthUsesQualifiedReleaseAndSelectedKubernetesIdentity(t *testing.T) {
	checks, _ := facadeFixture(t, true)
	cfg, store, _, _ := createStateFixture(t, "dev")
	cfg.Values["PKI_STATE_BACKEND"] = "openbao"
	kube, err := yaml.Marshal(frozenKubernetesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	backend, err := newEnvironmentKubernetesBackend(string(kube), "dev")
	if err != nil {
		t.Fatal(err)
	}
	backend.Store = store
	image := "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("a", 64)
	c := &compiledEnvironmentDeployment{Plan: &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: "dev"}}, Configuration: cfg, Store: store, Backend: backend, Release: environmentRelease{Images: map[string]environmentReleaseImage{"LKE_PKI_CONTROLLER_IMAGE": {Reference: image}}}}
	if err := store.write("kube/kubeconfig.yaml", kube, true); err != nil {
		t.Fatal(err)
	}
	checks.resolve = func(_, _, _ string) (deploymentConfig, error) { return cfg, nil }
	checks.store = func(string) (secretStore, error) { return store, nil }
	checks.guard = func([]string) error { return nil }
	seen := false
	checks.bindings = func(s secretStore) error {
		seen = true
		if s.checkRuntime == nil || s.checkRuntime.frozenBackend == nil || !bytes.Equal(s.checkRuntime.frozenBackend.KubeconfigContent, backend.KubeconfigContent) || s.checkRuntime.custodyReader == nil || s.checkRuntime.custodyReader.image != image {
			t.Error("rollout health did not reuse the qualified image and Kubernetes identity")
		}
		return nil
	}
	checks.runtime = func(secretStore, time.Time) error { return nil }
	checks.public = func(context.Context, deploymentConfig, secretStore) error { return nil }
	_ = acceptEnvironmentRollout(t.Context(), c, checks, io.Discard)
	if !seen {
		t.Fatal("health bindings did not execute")
	}
}

func TestHealthControllerImageReadsOnlySelectedExistingWorkload(t *testing.T) {
	image := "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("c", 64)
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}
	for _, mode := range []string{"existing", "foreign-namespace", "missing-owner", "mutable-image", "duplicate-container", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			read := func(_ context.Context, id string) (deploymentplan.Object, error) {
				if id != "Deployment/video-cloud-dev-video-cloud/pki-controller" {
					t.Fatalf("wrong workload: %s", id)
				}
				if mode == "unavailable" {
					return nil, io.EOF
				}
				namespace, uid, ref := "video-cloud-dev-video-cloud", "original-controller", image
				if mode == "foreign-namespace" {
					namespace = "video-cloud-staging-video-cloud"
				}
				if mode == "missing-owner" {
					uid = ""
				}
				if mode == "mutable-image" {
					ref = "ghcr.io/example/controller:latest"
				}
				containers := []any{deploymentplan.Object{"name": "pki-controller", "image": ref}}
				if mode == "duplicate-container" {
					containers = append(containers, deploymentplan.Object{"name": "pki-controller", "image": ref})
				}
				return deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": "pki-controller", "namespace": namespace, "uid": uid}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": containers}}}}, nil
			}
			got, err := environmentHealthControllerImage(t.Context(), cfg, read)
			if mode == "existing" && (err != nil || got != image) {
				t.Fatalf("selected running workload image not used: %q %v", got, err)
			}
			if mode != "existing" && (err == nil || got != "") {
				t.Fatalf("unsafe workload accepted: %q %v", got, err)
			}
		})
	}
}

func TestStandaloneHealthUsesInstalledControllerThroughFrozenKubectl(t *testing.T) {
	cfg, store, _, _ := createStateFixture(t, "dev")
	cfg.Values["PKI_STATE_BACKEND"] = "openbao"
	cfg.Values["CLOUD_STACK_NAME"] = "video-cloud-dev"
	kube, err := yaml.Marshal(frozenKubernetesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	// The shared kubeconfig fixture creates its own store; reselect this test's
	// canonical isolated store before constructing the Kubernetes adapter.
	t.Setenv("RTK_CLOUD_CONFIG_ROOT", store.ConfigRoot)
	if err = store.write("kube/kubeconfig.yaml", kube, true); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	vars, objects := installIsolatedFreshStatefulKube(t, store, kube, bin)
	for key, value := range vars {
		t.Setenv(key, value)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", filepath.Join(bin, "kubectl"))
	image := "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("a", 64)
	ns := "video-cloud-dev-video-cloud"
	object := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": deploymentplan.Object{"name": "pki-controller", "namespace": ns, "uid": "original-controller"}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "pki-controller", "image": image}}}}}}
	path := filepath.Join(objects, "Deployment_"+ns+"_pki-controller.json")
	if err = os.WriteFile(path, mustProviderRecoveryJSON(object), 0600); err != nil {
		t.Fatal(err)
	}
	runtime := newEnvironmentCheckRuntime(t.Context(), cfg, store, nil, "")
	if runtime.custodyError != nil || runtime.custodyReader == nil || runtime.custodyReader.image != image || runtime.frozenBackend == nil {
		t.Fatalf("standalone health could not reuse selected installed controller: %v", runtime.custodyError)
	}
}

func TestHealthUsesExplicitEnvironmentControllerImage(t *testing.T) {
	t.Setenv("RTK_CLOUD_KUBECTL", "/nonexistent-isolated-health-kubectl")
	cfg, store, _, _ := createStateFixture(t, "dev")
	cfg.Values["PKI_STATE_BACKEND"] = "openbao"
	image := "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("d", 64)
	cfg.Values["LKE_PKI_CONTROLLER_IMAGE"] = image
	kube, err := yaml.Marshal(frozenKubernetesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_CONFIG_ROOT", store.ConfigRoot)
	if err = store.write("kube/kubeconfig.yaml", kube, true); err != nil {
		t.Fatal(err)
	}
	r := newEnvironmentCheckRuntime(t.Context(), cfg, store, nil, "")
	if r.custodyError != nil || r.custodyReader == nil || r.custodyReader.image != image {
		t.Fatalf("explicit environment image ignored: %v", r.custodyError)
	}
}
