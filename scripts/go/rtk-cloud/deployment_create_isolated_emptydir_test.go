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
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Exercise the maintained API user and custody volume through the same volume,
// security and mount translators used by actual native generations. This runs
// only filesystem operations, never a server or a fabricated readiness/ACK.
func TestIsolatedNativeEmptyDirMaintainedAPIPrivateState(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_EMPTYDIR") != "1" {
		t.Skip("explicit owned native emptyDir check required")
	}
	cfg, plan, release, runtime, service, roots, issuers, _ := createApplicationFinalizeFixture(t, "dev")
	plan.Image = isolatedPKINativeImage
	selected := release.Images["LKE_VIDEO_CLOUD_IMAGE"]
	selected.Reference = isolatedPKINativeImage
	release.Images["LKE_VIDEO_CLOUD_IMAGE"] = selected
	plan.Images["LKE_VIDEO_CLOUD_IMAGE"] = isolatedPKINativeImage
	var err error
	runtime.InitialListeners, err = renderEnvironmentCreateInitialPKIListeners(cfg, release, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", map[string]string{"PKI_OPERATOR_SIGNER_REF": "fixture-operator-key"})
	if err != nil {
		t.Fatal(err)
	}
	store := runtime.Backend.Store
	for _, entry := range rtkSecretCatalog() {
		if _, err := store.readRuntime(entry.ID); os.IsNotExist(err) {
			if err := store.write(filepath.Join("runtime", entry.ID), []byte("isolated-emptydir-"+entry.ID+"\n"), false); err != nil {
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
	definitions, err := renderEnvironmentCreateApplicationOwners(t.Context(), cfg, plan, release, store, operator, service)
	if err != nil {
		t.Fatal(err)
	}
	finalDefinitions, err := finalizeEnvironmentCreateApplicationDefinitions(t.Context(), cfg, plan, release, runtime, service, roots, issuers, definitions)
	if err != nil {
		t.Fatal(err)
	}
	namespace := plan.Stack + "-video-cloud"
	var actual deploymentplan.Definition
	for _, definition := range definitions {
		if deploymentplan.ID(definition.Object) == "Deployment/"+namespace+"/video-cloud-api" {
			actual = definition
		}
	}
	if actual.Object == nil {
		t.Fatal("maintained API owner absent")
	}
	cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "pki-identities", "30s"
	binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), OpenBaoRootSHA256: strings.Repeat("b", 64), Owners: []environmentCustodyOwnerBinding{{ID: "video-cloud-api", Namespace: namespace, ServiceAccount: "video-cloud-api", StorageAliases: []string{"video-cloud-api-service-state"}}}}
	projected, err := projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, runtime.TransportRootSHA256, []deploymentplan.Definition{actual})
	if err != nil {
		t.Fatal(err)
	}
	pod := environmentPKIPod(createRecipeObject(t, projected, deploymentplan.ID(actual.Object)))
	container := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
	ps := deploymentplan.Map(pod["securityContext"])
	if ps["runAsUser"] != float64(10001) || ps["runAsGroup"] != float64(10001) || ps["fsGroup"] != nil || container["image"] != isolatedPKINativeImage {
		t.Fatal("maintained API security/image contract changed")
	}
	var stateVolume, stateMount deploymentplan.Object
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		v := deploymentplan.Map(raw)
		if v["name"] == "service-identity" {
			stateVolume = deploymentplan.Clone(v)
		}
	}
	for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
		m := deploymentplan.Map(raw)
		if m["name"] == "service-identity" {
			stateMount = deploymentplan.Clone(m)
		}
	}
	if deploymentplan.Map(stateVolume["emptyDir"])["medium"] != "Memory" || stateMount["mountPath"] != "/var/lib/video-cloud-service" || stateVolume["persistentVolumeClaim"] != nil {
		t.Fatal("actual custody state is not its maintained memory emptyDir")
	}

	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	config, err := exec.CommandContext(ctx, docker, "image", "inspect", "--format", "{{.Id}}", isolatedPKINativeImage).Output()
	if err != nil || strings.TrimSpace(string(config)) != isolatedPKINativeConfig {
		t.Fatal("selected native API config differs")
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-emptydir-api-" + hex.EncodeToString(nonce[:])
	networkRaw, err := exec.CommandContext(ctx, docker, "network", "create", "--internal", "--label", "rtk.test.owner="+owner, owner).Output()
	network := strings.TrimSpace(string(networkRaw))
	if err != nil || len(network) != 64 {
		t.Fatal("owned emptyDir network unavailable")
	}
	t.Cleanup(func() {
		raw, err := exec.Command(docker, "network", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, network).Output()
		if err == nil && strings.TrimSpace(string(raw)) == owner {
			_ = exec.Command(docker, "network", "rm", network).Run()
		}
	})
	root, objects := t.TempDir(), t.TempDir()
	if os.Chmod(root, 0700) != nil || os.Chmod(objects, 0700) != nil {
		t.Fatal("private emptyDir roots unavailable")
	}
	projector := &isolatedAccountRuntime{docker: docker, root: root, objects: objects, network: network, owner: owner, image: isolatedPKINativeImage}
	t.Cleanup(projector.close)
	foundation := &isolatedOpenBaoFirstController{foundationOwner: owner, foundationNetwork: network, volumeParent: root, objects: objects}
	manager := &isolatedDeploymentRuntime{docker: docker, c: foundation}
	securityPod, securityContainer, err := manager.resolvedSecurity(ctx, pod, container)
	if err != nil {
		t.Fatal(err)
	}
	security, _, err := isolatedNativeJobSecurity(securityPod, securityContainer)
	if err != nil {
		t.Fatal(err)
	}
	// A separate existing bound PVC is intentionally private. Preparing a new
	// emptyDir must not change this owner's directory/file or infer an fsGroup.
	privateRoot := filepath.Join(root, "original-pvc")
	if os.Mkdir(privateRoot, 0700) != nil {
		t.Fatal("private control PVC unavailable")
	}
	privateFile := filepath.Join(privateRoot, "private-state")
	before := []byte("synthetic-original-private-state")
	if os.WriteFile(privateFile, before, 0600) != nil {
		t.Fatal("private control file unavailable")
	}
	dirBefore, _ := os.Stat(privateRoot)
	fileBefore, _ := os.Stat(privateFile)
	inventory := map[string]deploymentplan.Object{
		"PersistentVolumeClaim/" + namespace + "/original-state": {"kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"name": "original-state", "namespace": namespace, "uid": "original-claim"}, "spec": deploymentplan.Object{"volumeName": "original-volume"}, "status": deploymentplan.Object{"phase": "Bound"}},
		"PersistentVolume//original-volume":                      {"kind": "PersistentVolume", "metadata": deploymentplan.Object{"name": "original-volume", "uid": "original-pv"}, "spec": deploymentplan.Object{"claimRef": deploymentplan.Object{"name": "original-state", "namespace": namespace, "uid": "original-claim"}}},
	}
	securityPod["volumes"] = []any{stateVolume, deploymentplan.Object{"name": "original-state", "persistentVolumeClaim": deploymentplan.Object{"claimName": "original-state"}}}
	securityContainer["volumeMounts"] = []any{stateMount, deploymentplan.Object{"name": "original-state", "mountPath": "/preserved-original-pvc", "readOnly": true}}
	securityPod["containers"] = []any{securityContainer}
	log, err := os.OpenFile(filepath.Join(root, "native-emptydir.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	volumes, _, err := prepareIsolatedNativePodVolumes(ctx, foundation, namespace, securityPod, inventory, map[string]string{namespace + "/original-state": privateRoot}, projector, log)
	if err != nil {
		t.Fatal(err)
	}
	mounts, err := isolatedNativeContainerMountArgs(securityContainer, volumes)
	if err != nil {
		t.Fatal(err)
	}
	script := `set -eu
umask 077
mkdir -m 0700 /var/lib/video-cloud-service/private
printf synthetic-private-state > /var/lib/video-cloud-service/private/probe
[ "$(id -u):$(id -g)" = 10001:10001 ]
[ "$(stat -c '%u:%g:%a' /var/lib/video-cloud-service)" = 0:0:777 ]
[ "$(stat -c '%u:%g:%a' /var/lib/video-cloud-service/private)" = 10001:10001:700 ]
[ "$(stat -c '%u:%g:%a' /var/lib/video-cloud-service/private/probe)" = 10001:10001:600 ]
[ "$(stat -f -c '%T' /var/lib/video-cloud-service)" = tmpfs ]
`
	args := []string{"run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", "none"}
	args = append(args, security...)
	args = append(args, mounts...)
	args = append(args, "--entrypoint", "/bin/sh", isolatedPKINativeImage, "-ec", script)
	output, err := exec.CommandContext(ctx, docker, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("maintained API user cannot create private state in its declared emptyDir: %s", strings.TrimSpace(string(output)))
	}
	// Like an init→main transition, no application container is now mounted.
	// Kubernetes retains this volume until Pod teardown, including private data.
	readArgs := append([]string(nil), args...)
	readArgs[len(readArgs)-1] = `set -eu
[ "$(cat /var/lib/video-cloud-service/private/probe)" = synthetic-private-state ]
[ "$(stat -c '%u:%g:%a' /var/lib/video-cloud-service/private)" = 10001:10001:700 ]
[ "$(stat -c '%u:%g:%a' /var/lib/video-cloud-service/private/probe)" = 10001:10001:600 ]`
	if output, err := exec.CommandContext(ctx, docker, readArgs...).CombinedOutput(); err != nil {
		t.Fatalf("declared memory emptyDir did not retain original private data across native containers: %s", strings.TrimSpace(string(output)))
	}
	device := createRecipeObject(t, finalDefinitions, "Deployment/"+namespace+"/video-cloud-api-pki")
	deviceBinding := &environmentCustodyBinding{Generation: binding.Generation, OpenBaoRootSHA256: binding.OpenBaoRootSHA256, Owners: []environmentCustodyOwnerBinding{{ID: "video-cloud-api-pki", Namespace: namespace, ServiceAccount: "video-cloud-api-pki", StorageAliases: []string{"video-cloud-api-pki-trust", "video-cloud-api-pki-controller-identity"}}}}
	deviceDefinitions, err := projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, deviceBinding, runtime.TransportRootSHA256, []deploymentplan.Definition{{Object: device, Phase: "workload"}})
	if err != nil {
		t.Fatal(err)
	}
	devicePod := environmentPKIPod(createRecipeObject(t, deviceDefinitions, deploymentplan.ID(device)))
	deviceInit := deploymentplan.Clone(managedNamedField(devicePod["initContainers"], "initialize-trust-state"))
	deviceMain := deploymentplan.Clone(deploymentplan.Map(certIssuerObjectList(devicePod["containers"])[0]))
	deviceVolume := deploymentplan.Clone(managedNamedField(devicePod["volumes"], "pki-state"))
	initMount := deploymentplan.Clone(managedNamedField(deviceInit["volumeMounts"], "pki-state"))
	mainMount := deploymentplan.Clone(managedNamedField(deviceMain["volumeMounts"], "pki-state"))
	if deploymentplan.Map(deviceVolume["emptyDir"])["medium"] != "Memory" || initMount["subPath"] != nil || mainMount["subPath"] != "private" || mainMount["mountPath"] != "/run/pki-state" || deviceInit["image"] != isolatedPKINativeImage || deviceMain["image"] != isolatedPKINativeImage {
		t.Fatal("maintained Device private-memory initializer/mount contract changed")
	}
	deviceInit["volumeMounts"], deviceMain["volumeMounts"] = []any{initMount}, []any{mainMount}
	devicePod["volumes"], devicePod["containers"] = []any{deviceVolume}, []any{deviceMain}
	devicePod, deviceMain, err = manager.resolvedSecurity(ctx, devicePod, deviceMain)
	if err != nil {
		t.Fatal(err)
	}
	devicePod["containers"] = []any{deviceMain}
	deviceVolumes, _, err := prepareIsolatedNativePodVolumes(ctx, foundation, namespace, devicePod, nil, nil, projector, log)
	if err != nil {
		t.Fatal(err)
	}
	runDevice := func(container deploymentplan.Object, program []any) error {
		securityPod, securityContainer, err := manager.resolvedSecurity(ctx, devicePod, container)
		if err != nil {
			return err
		}
		flags, _, err := isolatedNativeJobSecurity(securityPod, securityContainer)
		if err != nil {
			return err
		}
		mounts, err := isolatedNativeContainerMountArgs(container, deviceVolumes)
		if err != nil {
			return err
		}
		argv := []string{"run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner=" + owner, "--network", "none"}
		argv = append(argv, flags...)
		argv = append(argv, mounts...)
		argv = append(argv, "--entrypoint", deploymentplan.String(program[0]), deploymentplan.String(container["image"]))
		for _, arg := range program[1:] {
			argv = append(argv, deploymentplan.String(arg))
		}
		output, err := exec.CommandContext(ctx, docker, argv...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("native Device filesystem operation failed: %s", strings.TrimSpace(string(output)))
		}
		return nil
	}
	if err := runDevice(deviceInit, certIssuerObjectList(deviceInit["command"])); err != nil {
		t.Fatal("actual maintained Device initializer failed", err)
	}
	if err := runDevice(deviceInit, []any{"/bin/sh", "-ec", `set -eu; umask 077; printf synthetic-device-state > /run/pki-state/private/probe; ln -s /etc /run/pki-state/outside`}); err != nil {
		t.Fatal(err)
	}
	if err := runDevice(deviceMain, []any{"/bin/sh", "-ec", `set -eu
[ "$(cat /run/pki-state/probe)" = synthetic-device-state ]
[ "$(stat -c '%u:%g:%a' /run/pki-state)" = 10001:10001:700 ]
[ "$(stat -c '%u:%g:%a' /run/pki-state/probe)" = 10001:10001:600 ]
printf '%s' -updated >> /run/pki-state/probe
`}); err != nil {
		t.Fatal("actual writable Device private subPath failed", err)
	}
	for _, sub := range []string{"../private", "/private", "private/../private", "private//child"} {
		bad := deploymentplan.Clone(deviceMain)
		deploymentplan.Map(certIssuerObjectList(bad["volumeMounts"])[0])["subPath"] = sub
		if _, err := isolatedNativeContainerMountArgs(bad, deviceVolumes); err == nil {
			t.Fatal("unclean memory subPath accepted", sub)
		}
	}
	escape := deploymentplan.Clone(deviceMain)
	deploymentplan.Map(certIssuerObjectList(escape["volumeMounts"])[0])["subPath"] = "outside"
	if err := runDevice(escape, []any{"/bin/sh", "-ec", "exit 0"}); err == nil {
		t.Fatal("native Docker accepted an escaping memory subPath symlink")
	}
	if err := runDevice(deviceMain, []any{"/bin/sh", "-ec", `test "$(cat /run/pki-state/probe)" = synthetic-device-state-updated`}); err != nil {
		t.Fatal("subPath refusal changed original private state", err)
	}
	projector.mu.Lock()
	err = projector.stopVolumeHolders(ctx)
	projector.mu.Unlock()
	if err != nil || len(projector.volumeHolders) != 0 {
		t.Fatal("original Pod memory holders did not stop after native containers", err)
	}
	dirAfter, _ := os.Stat(privateRoot)
	fileAfter, _ := os.Stat(privateFile)
	after, _ := os.ReadFile(privateFile)
	identity := func(info os.FileInfo) string {
		st := info.Sys().(*syscall.Stat_t)
		return fmt.Sprintf("%d:%d:%o", st.Uid, st.Gid, info.Mode().Perm())
	}
	if !bytes.Equal(before, after) || identity(dirBefore) != identity(dirAfter) || identity(fileBefore) != identity(fileAfter) {
		t.Fatal("emptyDir initialization changed existing private PVC bytes/owner/mode")
	}
}
