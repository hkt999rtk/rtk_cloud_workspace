package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Continue the native cleanup DB fixture only after its real original process,
// Pod and ReplicaSet have retired. The remaining workloads are explicitly
// external controller models, not native application readiness or ACK proof.
func verifyIsolatedClaimInventoryAfterNativeRetirement(t *testing.T, ctx context.Context, native *isolatedDeploymentRuntime, api *isolatedKubernetesAPI) {
	t.Helper()
	objects := native.c.objects
	// Exercise the same actual API conditional Secret deletion used by native
	// finalizers, across the Docker/host inventory boundary. No token is logged.
	cid, err := api.StartDocker(ctx, native.docker, native.c.foundationNetwork, native.c.foundationOwner, isolatedPKINativeImage)
	if err != nil {
		t.Fatal("native post-retirement API unavailable", err)
	}
	namespace, name := "video-cloud-dev-video-cloud", "isolated-retired-bootstrap"
	secret := deploymentplan.Object{"apiVersion": "v1", "kind": "Secret", "metadata": deploymentplan.Object{"namespace": namespace, "name": name, "uid": "original-post-retirement-secret", "resourceVersion": "1"}, "data": deploymentplan.Object{}}
	writer := &isolatedAccountRuntime{objects: objects}
	path := filepath.Join(objects, "Secret_"+namespace+"_"+name+".json")
	if err := writer.writeObject(path, secret); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"apiVersion":"v1","kind":"DeleteOptions","preconditions":{"uid":"original-post-retirement-secret","resourceVersion":"1"}}`)
	request := []byte(fmt.Sprintf("DELETE /api/v1/namespaces/%s/secrets/%s HTTP/1.1\r\nHost: kubernetes.default.svc\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", namespace, name, api.admin, len(body)))
	request = append(request, body...)
	command := exec.CommandContext(ctx, native.docker, "exec", "-i", cid, "openssl", "s_client", "-quiet", "-verify_return_error", "-connect", "127.0.0.1:443", "-servername", "kubernetes.default.svc", "-CAfile", "/fixture/ca.crt")
	command.Stdin = bytes.NewReader(request)
	response, err := command.Output()
	if err != nil || !bytes.HasPrefix(response, []byte("HTTP/1.1 200 ")) {
		t.Fatal("actual conditional native Secret DELETE did not succeed", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("original deleted Secret remains", err)
	}

	t.Setenv("LKE_RUNTIME_SECRET_SEED", "isolated-post-retirement-catalog")
	env, bindings, release := completeEnvironmentRenderFixture("dev")
	env["NODE_CLASS_LABEL_KEY"], env["DEFAULT_WORKLOAD_NODE_CLASS"] = "rtk.io/node-class", "general"
	bindings.IngressAdmission = &environmentAdmissionBinding{SecretName: "ingress-nginx-admission", CABundle: base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))}
	restore := installAllCredentialEnvironment(env)
	defer restore()
	definitions, err := renderEnvironmentResources(env, bindings, release)
	if err != nil {
		t.Fatal("maintained post-retirement catalog unavailable", err)
	}
	runtimeClaims, err := decodeEnvironmentCreateManifests(lkeCloudLoggerBillingInboxPVCManifest(env), lkeVideoCloudMQTTUsageCheckpointPVCManifest(env))
	if err != nil {
		t.Fatal(err)
	}
	definitions = append(definitions, runtimeClaims...)
	if err := bindEnvironmentNewStorageClasses(definitions, env["DURABLE_DATA_STORAGE_CLASS"], bindings.Owners); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil {
		t.Fatal("private post-retirement CSI root unavailable")
	}
	claims := newIsolatedClaimController(t, objects, root, release.Stack, env["DURABLE_DATA_STORAGE_CLASS"])
	classPath := filepath.Join(objects, "StorageClass__"+env["DURABLE_DATA_STORAGE_CLASS"]+".json")
	if _, err := os.Lstat(classPath); os.IsNotExist(err) {
		if err := claims.write(isolatedClaimStorageClassFixture(env["DURABLE_DATA_STORAGE_CLASS"], "WaitForFirstConsumer")); err != nil {
			t.Fatal("selected post-retirement StorageClass fixture unavailable", err)
		}
	} else if err != nil {
		t.Fatal("original StorageClass fixture cannot be inspected", err)
	}
	model := newIsolatedKubernetesWorkloadModel(t, deploymentConfig{Environment: "dev", Values: env}, release, objects, claims)
	retained := map[string][]byte{}
	for _, pattern := range []string{"PersistentVolume__*.json", "PersistentVolumeClaim_*.json", "Namespace__*.json"} {
		paths, err := filepath.Glob(filepath.Join(objects, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			retained[path] = raw
		}
	}
	for _, definition := range definitions {
		object := deploymentplan.Clone(definition.Object)
		meta := deploymentplan.Map(object["metadata"])
		if object["kind"] == "Namespace" {
			path := filepath.Join(objects, "Namespace__"+deploymentplan.String(meta["name"])+".json")
			if _, err := os.Lstat(path); err == nil {
				continue // Keep the original native fixture's namespace identity.
			} else if !os.IsNotExist(err) {
				t.Fatal("original namespace fixture cannot be inspected", err)
			}
		}
		uid, err := isolatedOpenBaoMockUUID()
		if err != nil {
			t.Fatal(err)
		}
		meta["uid"], meta["resourceVersion"], meta["generation"] = uid, "1", float64(1)
		if err := model.write(object); err != nil {
			t.Fatal(err)
		}
	}
	node := deploymentplan.Object{"apiVersion": "v1", "kind": "Node", "metadata": deploymentplan.Object{"name": "post-retirement-node", "uid": "original-post-retirement-node", "labels": deploymentplan.Object{"rtk.test/synthetic-node": "true", env["NODE_CLASS_LABEL_KEY"]: "general"}}}
	if err := model.write(node); err != nil {
		t.Fatal(err)
	}
	ingress := "Deployment/" + release.Stack + "-ingress/ingress-nginx-controller"
	ids := []string{ingress}
	var remaining []string
	for id := range model.targets {
		if id != ingress {
			remaining = append(remaining, id)
		}
	}
	sort.Strings(remaining)
	ids = append(ids, remaining...)
	var health []deploymentplan.Object
	for _, id := range ids {
		parts := strings.Split(id, "/")
		if err := model.observe(parts[0], parts[1], parts[2]); err != nil {
			t.Fatal("post-retirement maintained workload observation failed", id, err)
		}
		controller, err := model.read(parts[0], parts[1], parts[2])
		if err != nil {
			t.Fatal(err)
		}
		health = append(health, controller)
		for childID := range model.owners[id].children {
			parts := strings.Split(childID, "/")
			child, err := model.read(parts[0], parts[1], parts[2])
			if err != nil {
				t.Fatal(err)
			}
			// Match the production deployment,statefulset,daemonset,pod query.
			// ReplicaSets retain ownership evidence but are not health inputs.
			if child["kind"] == "Pod" {
				health = append(health, child)
			}
		}
	}
	if err := validateDeploymentWorkloadHealthForStack(release.Stack, mustProviderRecoveryJSON(deploymentplan.Object{"items": health})); err != nil {
		t.Fatal("ordinary health validator rejected post-retirement external workloads", err)
	}
	for path, before := range retained {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("post-retirement catalog changed original retained storage", err)
		}
	}
	allocations := map[string]isolatedClaimAllocation{}
	for key, allocation := range claims.allocations {
		allocations[key] = allocation
	}
	if len(allocations) == 0 {
		t.Fatal("maintained catalog did not exercise later storage allocation")
	}
	if err := claims.reconcile(); err != nil {
		t.Fatal("later storage inventory rejected original bindings", err)
	}
	for key, allocation := range allocations {
		if claims.allocations[key] != allocation {
			t.Fatal("later storage observation replaced original allocation")
		}
	}
}
