package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const isolatedMQTTNativeImage = "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-emqx-pki@sha256:36116e37c41a128c77369591854e7ef0b4cedfe076dc153cd0877ff2441bc28b"

// Exercise the maintained managed-host and final-application recipes through
// each pre-launch translator. Values come only from this isolated fixture.
func isolatedMaintainedNativeLauncherDefinitions(t *testing.T) ([]deploymentplan.Definition, []deploymentplan.Definition) {
	t.Helper()
	cfg, p, release, runtime, service, roots, issuers, initial := createApplicationFinalizeFixture(t, "dev")
	originalAPI := p.Image
	p.Image, p.AccountManagerImage = isolatedPKINativeImage, isolatedAccountNativeImage
	selectedImages := map[string]string{
		"LKE_VIDEO_CLOUD_IMAGE":     isolatedPKINativeImage,
		"LKE_ALPINE_IMAGE":          "docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc",
		"LKE_PKI_CONTROLLER_IMAGE":  isolatedPKINativeImage,
		"LKE_CERTISSUER_IMAGE":      isolatedPKINativeImage,
		"LKE_ACCOUNT_MANAGER_IMAGE": isolatedAccountNativeImage,
		"LKE_MQTT_PKI_IMAGE":        isolatedMQTTNativeImage,
		"LKE_OPENBAO_IMAGE":         "quay.io/openbao/openbao@sha256:436eaf9778cad75507ff70ea26ace30dcbe15606e619ac3823495663d7f7c115",
		"LKE_OPENBAO_PKI_IMAGE":     "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-openbao-pki@sha256:d7e318cbea5b293badc2f552141ab377b947c0390ead2431d14b5ab5d6fa4128",
	}
	for role, reference := range selectedImages {
		image := release.Images[role]
		image.Reference = reference
		release.Images[role], p.Images[role], cfg.Values[role] = image, reference, reference
	}
	for _, definition := range initial {
		pod := environmentPKIPod(definition.Object)
		for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
			container := deploymentplan.Map(raw)
			if container["image"] == originalAPI {
				container["image"] = isolatedPKINativeImage
			}
		}
	}
	var err error
	runtime.InitialListeners, err = renderEnvironmentCreateInitialPKIListeners(cfg, release, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", map[string]string{"PKI_OPERATOR_SIGNER_REF": "fixture-operator-key"})
	if err != nil {
		t.Fatal(err)
	}
	transport, err := renderEnvironmentCreateTransportDefinitions(t.Context(), cfg, p, runtime, service, roots, issuers, release)
	if err != nil {
		t.Fatal(err)
	}
	final, err := finalizeEnvironmentCreateApplicationDefinitions(t.Context(), cfg, p, release, runtime, service, roots, issuers, initial)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "pki-identities", "30s"
	custodyPlan := p
	custodyPlan.ProductIdentities, err = environmentCreateProductIdentityIntent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := createEnvironmentCustodyBinding(cfg, custodyPlan, strings.Repeat("a", 64), roots["openbao_tls"].RootFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	transport, err = projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, runtime.TransportRootSHA256, transport)
	if err != nil {
		t.Fatal(err)
	}
	final, err = projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, runtime.TransportRootSHA256, final)
	if err != nil {
		t.Fatal(err)
	}
	return transport, final
}

func TestIsolatedNativeMaintainedHostLauncherInputs(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_MQTT_LAUNCHER") != "1" {
		t.Skip("explicit owned native launcher check required")
	}
	transport, final := isolatedMaintainedNativeLauncherDefinitions(t)
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	m := &isolatedDeploymentRuntime{docker: docker, c: &isolatedOpenBaoFirstController{foundationOwner: "rtk-maintained-launcher-" + strings.ReplaceAll(t.Name(), "/", "-")}}
	for _, group := range []struct {
		name string
		defs []deploymentplan.Definition
	}{{"transport", transport}, {"final", final}} {
		for _, d := range group.defs {
			pod := environmentPKIPod(d.Object)
			if pod == nil {
				continue
			}
			meta := deploymentplan.Map(d.Object["metadata"])
			namespace := deploymentplan.String(meta["namespace"])
			objects := map[string]deploymentplan.Object{}
			for _, definition := range append(append([]deploymentplan.Definition(nil), transport...), final...) {
				objects[deploymentplan.ID(definition.Object)] = definition.Object
			}
			volumes := map[string]isolatedNativeMountedVolume{}
			volumeDeclarations := append([]any(nil), certIssuerObjectList(pod["volumes"])...)
			for _, raw := range certIssuerObjectList(deploymentplan.Map(d.Object["spec"])["volumeClaimTemplates"]) {
				name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
				volumeDeclarations = append(volumeDeclarations, deploymentplan.Object{"name": name, "persistentVolumeClaim": deploymentplan.Object{"claimName": name + "-openbao-0"}})
			}
			for _, raw := range volumeDeclarations {
				v := deploymentplan.Map(raw)
				name := deploymentplan.String(v["name"])
				var files map[string]bool
				if ref := deploymentplan.Map(v["configMap"]); len(ref) > 0 && objects["ConfigMap/"+namespace+"/"+deploymentplan.String(ref["name"])] != nil {
					files, err = isolatedNativeConfigMapSubPaths(namespace, v, objects)
					if err != nil {
						t.Fatal("maintained ConfigMap projection", err)
					}
				}
				kind := "volume"
				if v["persistentVolumeClaim"] != nil {
					kind = "bind"
				}
				volumes[name] = isolatedNativeMountedVolume{source: "isolated-volume", kind: kind, memoryEmptyDir: deploymentplan.Map(v["emptyDir"])["medium"] == "Memory", subPathFiles: files}
			}
			for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
				c := deploymentplan.Map(raw)
				name := group.name + "/" + deploymentplan.String(meta["name"]) + "/" + deploymentplan.String(c["name"])
				t.Run(name, func(t *testing.T) {
					for _, raw := range certIssuerObjectList(c["env"]) {
						ref := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(raw)["valueFrom"])["secretKeyRef"])
						if len(ref) == 0 {
							continue
						}
						id := "Secret/" + namespace + "/" + deploymentplan.String(ref["name"])
						if objects[id] == nil {
							objects[id] = deploymentplan.Object{"apiVersion": "v1", "kind": "Secret", "metadata": deploymentplan.Object{"name": ref["name"], "namespace": namespace}, "stringData": deploymentplan.Object{}}
						}
						data := deploymentplan.Map(objects[id]["stringData"])
						if data == nil {
							continue
						}
						key := deploymentplan.String(ref["key"])
						if data[key] == nil {
							data[key] = "isolated-launcher-value"
						}
					}
					if _, err := m.imageConfig(ctx, deploymentplan.String(c["image"])); err != nil {
						t.Fatalf("image: %v", err)
					}
					sp, sc, err := m.resolvedSecurity(ctx, pod, c)
					if err != nil {
						t.Fatalf("image user: %v", err)
					}
					if _, _, err := isolatedNativeJobSecurity(sp, sc); err != nil {
						t.Fatalf("security: %v", err)
					}
					if _, err := isolatedDeploymentEnvironment(c, namespace, "isolated-original-pod", "127.0.0.1", objects, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"); err != nil {
						t.Fatalf("environment: %v", err)
					}
					if _, err := isolatedNativeContainerMountArgs(c, volumes); err != nil {
						t.Fatalf("mounts: %v; declared=%v available=%v", err, c["volumeMounts"], volumes)
					}
					if _, err := isolatedDeploymentProgram(c); err != nil {
						t.Fatalf("program: %v", err)
					}
				})
			}
		}
	}
}

// This uses the declared ConfigMap file subPath and its existing image target,
// rather than an absent /tmp target which bypasses Docker's copy-up behavior.
func TestIsolatedNativeMaintainedMQTTConfigMapFileMount(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_MQTT_LAUNCHER") != "1" {
		t.Skip("explicit owned native launcher check required")
	}
	transport, _ := isolatedMaintainedNativeLauncherDefinitions(t)
	namespace := "video-cloud-dev-video-cloud"
	object := createRecipeObject(t, transport, "Deployment/"+namespace+"/mqtt-pki")
	pod := environmentPKIPod(object)
	container := deploymentplan.Clone(managedNamedField(pod["containers"], "mqtt"))
	var configVolume deploymentplan.Object
	var mounts []any
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		v := deploymentplan.Map(raw)
		if v["name"] == "config" {
			configVolume = v
		}
	}
	for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
		v := deploymentplan.Map(raw)
		if v["name"] == "config" {
			mounts = append(mounts, v)
		}
	}
	if len(mounts) != 1 || deploymentplan.Map(mounts[0])["mountPath"] != "/opt/emqx/etc/base.hocon" || deploymentplan.Map(mounts[0])["subPath"] != "base.hocon" {
		t.Fatal("maintained MQTT ConfigMap mount changed")
	}
	container["volumeMounts"] = mounts
	cm := createRecipeObject(t, transport, "ConfigMap/"+namespace+"/mqtt-pki-config")
	objects := map[string]deploymentplan.Object{deploymentplan.ID(cm): cm}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	nonce := make([]byte, 12)
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-mqtt-maintained-mount-" + hex.EncodeToString(nonce)
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil {
		t.Fatal("private mount root unavailable")
	}
	projector := &isolatedAccountRuntime{docker: docker, image: isolatedPKINativeImage, owner: owner, root: root}
	defer projector.close()
	source, err := projector.projectVolume(ctx, namespace, configVolume, objects, 1000)
	if err != nil {
		t.Fatal(err)
	}
	files, err := isolatedNativeConfigMapSubPaths(namespace, configVolume, objects)
	if err != nil {
		t.Fatal(err)
	}
	args, err := isolatedNativeContainerMountArgs(container, map[string]isolatedNativeMountedVolume{"config": {source: source, kind: "volume", subPathFiles: files}})
	if err != nil {
		t.Fatal(err)
	}
	m := &isolatedDeploymentRuntime{docker: docker, c: &isolatedOpenBaoFirstController{foundationOwner: owner}}
	sp, sc, err := m.resolvedSecurity(ctx, pod, container)
	if err != nil {
		t.Fatal(err)
	}
	security, _, err := isolatedNativeJobSecurity(sp, sc)
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", "none"}
	argv = append(argv, security...)
	argv = append(argv, args...)
	argv = append(argv, "--entrypoint", "/bin/cat", deploymentplan.String(container["image"]), "/opt/emqx/etc/base.hocon")
	command := exec.CommandContext(ctx, docker, argv...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	raw, err := command.Output()
	if err != nil {
		path := filepath.Join(root, "mqtt-mount-error.log")
		if os.WriteFile(path, stderr.Bytes(), 0600) != nil {
			t.Fatal("private mount diagnostic unavailable")
		}
		t.Fatalf("maintained MQTT existing-image file mount failed: %v; %s", err, strings.TrimSpace(stderr.String()))
	}
	if string(raw) != deploymentplan.String(deploymentplan.Map(cm["data"])["base.hocon"]) {
		t.Fatal("maintained public configuration bytes changed")
	}
	t.Log(fmt.Sprintf("selected MQTT existing-file subPath mounted original ConfigMap bytes (%d bytes)", len(raw)))
}
