package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The caller authenticates the private RPC capability before entering these
// process primitives. They execute the supplied native program and return its
// actual bytes/exit code. They create no registry row, ACK, receipt or readiness.
func executeIsolatedNativeExec(ctx context.Context, c *isolatedOpenBaoFirstController, namespace, target, container string, argv []string, input []byte) ([]byte, int, error) {
	bad := errors.New("isolated native exec has no original selected container owner")
	if c == nil || c.cfg.Environment != "dev" || !isolatedScriptTempPath(c.store.Root) || !isolatedScriptTempPath(c.volumeParent) {
		return nil, -1, bad
	}
	docker, id, owner, network := "", "", "", ""
	if namespace == c.namespace && (target == "openbao-0" || target == "pod/openbao-0") && container == "openbao" {
		if c.rpc == nil || !c.rpc.containerOwned() || c.podUID == "" {
			return nil, -1, bad
		}
		var pod, set deploymentplan.Object
		if readExecutionJSON(filepath.Join(c.objects, "Pod_"+namespace+"_openbao-0.json"), &pod) != nil || readExecutionJSON(filepath.Join(c.objects, "StatefulSet_"+namespace+"_openbao.json"), &set) != nil || deploymentplan.Map(pod["metadata"])["uid"] != c.podUID || validateOpenBaoPodOwner(set, pod) != nil {
			return nil, -1, bad
		}
		found := false
		for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]) {
			status := deploymentplan.Map(raw)
			if status["name"] == "openbao" && status["containerID"] == "docker://"+c.rpc.container {
				found = true
			}
		}
		if !found {
			return nil, -1, bad
		}
		docker, id, owner, network = c.rpc.docker, c.rpc.container, c.rpc.owner, c.rpc.network
		if network == "" {
			network = "none"
		}
	} else if namespace == c.cfg.Values["CLOUD_STACK_NAME"]+"-platform" && (target == "postgresql-0" || target == "pod/postgresql-0") && container == "postgres" {
		process, ok := c.foundationProcesses["postgres"]
		if !ok || process.Container == "" || c.postgresPodUID == "" {
			return nil, -1, bad
		}
		var pod deploymentplan.Object
		if readExecutionJSON(filepath.Join(c.objects, "Pod_"+namespace+"_postgresql-0.json"), &pod) != nil || deploymentplan.Map(pod["metadata"])["uid"] != c.postgresPodUID {
			return nil, -1, bad
		}
		found := false
		for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]) {
			status := deploymentplan.Map(raw)
			if status["name"] == "postgres" && status["containerID"] == "docker://"+process.Container {
				found = true
			}
		}
		if !found {
			return nil, -1, bad
		}
		var err error
		docker, err = exec.LookPath("docker")
		if err != nil {
			return nil, -1, bad
		}
		id, owner, network = process.Container, c.foundationOwner, c.foundationNetwork
	} else {
		return nil, -1, bad
	}
	return executeIsolatedOwnedContainer(ctx, docker, c.volumeParent, owner, network, id, argv, input)
}

// Infer only a uniquely declared container on the original retained native
// foundation Pod. Multi-container or replaced owners remain explicit errors;
// Kubernetes callers may omit -c only when this exact external owner is known.
func inferIsolatedNativePodContainer(ctx context.Context, c *isolatedOpenBaoFirstController, namespace, target string) (string, error) {
	bad := errors.New("isolated native single-container Pod owner is unavailable")
	if c == nil || c.cfg.Environment != "dev" || !isolatedScriptTempPath(c.objects) {
		return "", bad
	}
	podName := strings.TrimPrefix(target, "pod/")
	expectedUID, expectedID, expectedName, controllerName, owner, network, docker, expectedImage := "", "", "", "", "", "", "", ""
	if namespace == c.namespace && podName == "openbao-0" && c.rpc != nil && c.rpc.containerOwned() {
		expectedUID, expectedID, expectedName, controllerName = c.podUID, c.rpc.container, "openbao", "openbao"
		owner, network, docker = c.rpc.owner, c.rpc.network, c.rpc.docker
		if network == "" {
			network = "none"
		}
	} else if namespace == c.cfg.Values["CLOUD_STACK_NAME"]+"-platform" && podName == "postgresql-0" {
		process, ok := c.foundationProcesses["postgres"]
		if !ok || c.foundationNetwork == "" || c.foundationOwner == "" {
			return "", bad
		}
		var err error
		docker, err = exec.LookPath("docker")
		if err != nil {
			return "", bad
		}
		expectedUID, expectedID, expectedName, controllerName = c.postgresPodUID, process.Container, "postgres", "postgresql"
		owner, network, expectedImage = c.foundationOwner, c.foundationNetwork, process.ConfigDigest
	} else {
		return "", bad
	}
	if expectedUID == "" || expectedID == "" {
		return "", bad
	}
	var pod, controller deploymentplan.Object
	if readExecutionJSON(filepath.Join(c.objects, "Pod_"+namespace+"_"+podName+".json"), &pod) != nil || readExecutionJSON(filepath.Join(c.objects, "StatefulSet_"+namespace+"_"+controllerName+".json"), &controller) != nil {
		return "", bad
	}
	meta := deploymentplan.Map(pod["metadata"])
	if pod["kind"] != "Pod" || meta["name"] != podName || meta["namespace"] != namespace || meta["uid"] != expectedUID || validateOpenBaoPodOwner(controller, pod) != nil || deploymentplan.Map(pod["status"])["phase"] != "Running" {
		return "", bad
	}
	containers := certIssuerObjectList(deploymentplan.Map(pod["spec"])["containers"])
	statuses := certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])
	if len(containers) != 1 || len(statuses) != 1 || deploymentplan.Map(containers[0])["name"] != expectedName {
		return "", bad
	}
	status := deploymentplan.Map(statuses[0])
	if status["name"] != expectedName || status["containerID"] != "docker://"+expectedID {
		return "", bad
	}
	inspected, err := exec.CommandContext(ctx, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}|{{.Id}}|{{.Image}}|{{.State.Running}}`, expectedID).Output()
	parts := strings.Split(strings.TrimSpace(string(inspected)), "|")
	if err != nil || len(parts) != 5 || parts[0] != owner || parts[1] != network || parts[2] != expectedID || parts[4] != "true" || parts[3] != status["imageID"] || expectedImage != "" && parts[3] != expectedImage {
		return "", bad
	}
	return expectedName, nil
}

// A retained PKI runtime may also use this after verifying its own immutable
// Deployment/Pod snapshot. The explicit container ID is never discovered from
// an ambient Docker name, kube context, another worktree or another environment.
func executeIsolatedOwnedContainer(ctx context.Context, docker, privateRoot, owner, network, id string, argv []string, input []byte) ([]byte, int, error) {
	bad := errors.New("isolated native process execution rejected")
	if !filepath.IsAbs(docker) || !isolatedScriptTempPath(privateRoot) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) || owner == "" || len(argv) == 0 || len(input) > 1<<20 {
		return nil, -1, bad
	}
	for _, arg := range argv {
		if strings.ContainsRune(arg, '\x00') {
			return nil, -1, bad
		}
	}
	if argv[0] == "" {
		return nil, -1, bad
	}
	raw, err := exec.CommandContext(ctx, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.State.Running}}|{{.HostConfig.NetworkMode}}`, id).Output()
	parts := strings.Split(strings.TrimSpace(string(raw)), "|")
	if err != nil || len(parts) != 3 || parts[0] != owner || parts[1] != "true" || network != "" && parts[2] != network {
		return nil, -1, bad
	}
	log, err := os.CreateTemp(privateRoot, "native-exec-stderr-")
	if err != nil {
		return nil, -1, bad
	}
	defer log.Close()
	if log.Chmod(0600) != nil {
		return nil, -1, bad
	}
	args := append([]string{"exec", "-i", id}, argv...)
	command := exec.CommandContext(ctx, docker, args...)
	command.Stdin = bytes.NewReader(input)
	command.Stderr = log
	var output bytes.Buffer
	command.Stdout = &output
	code, err := isolatedNativeCommandExit(command.Run())
	if err != nil || output.Len() > 2<<20 {
		return nil, -1, bad
	}
	return output.Bytes(), code, nil
}
func isolatedNativeCommandExit(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode(), nil
	}
	return -1, errors.New("isolated native command outcome unavailable")
}

// The shared initial-listener helper deliberately accepts one user shape.
// Jobs additionally declare exact root permission initializers and native
// owner UID overrides; translate those declarations before reusing its resource
// and privilege validation. No undeclared capabilities are introduced.
func isolatedNativeJobSecurity(pod, container deploymentplan.Object) ([]string, int64, error) {
	bad := errors.New("isolated native Job security unsupported")
	p, c := deploymentplan.Clone(pod), deploymentplan.Clone(container)
	ps := deploymentplan.Map(p["securityContext"])
	cs := deploymentplan.Map(c["securityContext"])
	if ps == nil || cs == nil {
		return nil, 0, bad
	}
	for _, key := range []string{"runAsUser", "runAsGroup", "runAsNonRoot"} {
		if value, ok := cs[key]; ok {
			ps[key] = value
			delete(cs, key)
		}
	}
	uid, uok := ps["runAsUser"].(float64)
	gid, gok := ps["runAsGroup"].(float64)
	if !uok || !gok || uid < 0 || gid < 0 || uid != float64(int64(uid)) || gid != float64(int64(gid)) || uid == 0 && ps["runAsNonRoot"] != false || uid > 0 && ps["runAsNonRoot"] != true {
		return nil, 0, bad
	}
	if profile := cs["seccompProfile"]; profile != nil {
		m := deploymentplan.Map(profile)
		if len(m) != 1 || m["type"] != "RuntimeDefault" {
			return nil, 0, bad
		}
		delete(cs, "seccompProfile")
	}
	var added []string
	if caps := deploymentplan.Map(cs["capabilities"]); caps["add"] != nil {
		if uid != 0 || len(caps) != 2 {
			return nil, 0, bad
		}
		seen := map[string]bool{}
		for _, raw := range certIssuerObjectList(caps["add"]) {
			name := deploymentplan.String(raw)
			if name != "CHOWN" && name != "DAC_OVERRIDE" && name != "FOWNER" || seen[name] {
				return nil, 0, bad
			}
			seen[name] = true
			added = append(added, "--cap-add", name)
		}
		delete(caps, "add")
	}
	// Supplemental groups are independent of the volume fsGroup. In particular
	// the maintained native TLS Secret readers explicitly declare group zero.
	var supplemental []string
	if raw, present := ps["supplementalGroups"]; present {
		groups, ok := raw.([]any)
		if !ok {
			return nil, 0, bad
		}
		seen := map[int64]bool{}
		for _, raw := range groups {
			group, ok := raw.(float64)
			if !ok || group < 0 || group > 2147483647 || group != float64(int64(group)) || seen[int64(group)] {
				return nil, 0, bad
			}
			seen[int64(group)] = true
			supplemental = append(supplemental, "--group-add", strconv.FormatInt(int64(group), 10))
		}
		delete(ps, "supplementalGroups")
	}
	_, hasFS := ps["fsGroup"]
	if !hasFS {
		fallback := gid
		if fallback == 0 {
			fallback = 1
		}
		ps["fsGroup"] = fallback
	}
	// Positive placeholders let the existing helper validate every remaining
	// field. Replace only its --user argument with the exact original UID/GID.
	ps["runAsUser"], ps["runAsGroup"], ps["runAsNonRoot"] = float64(1), float64(1), true
	args, fsGroup, err := isolatedRenderedSecurityAndResources(p, c)
	if err != nil {
		return nil, 0, err
	}
	args[1] = fmt.Sprintf("%d:%d", int64(uid), int64(gid))
	args = append(args, added...)
	if !hasFS {
		for i := 0; i < len(args); i++ {
			if args[i] == "--group-add" {
				args = append(args[:i], args[i+2:]...)
				break
			}
		}
		fsGroup = int64(gid)
	}
	args = append(args, supplemental...)
	return args, fsGroup, nil
}

func isolatedNativeJobInventory(c *isolatedOpenBaoFirstController, job deploymentplan.Object) (map[string]deploymentplan.Object, error) {
	bad := errors.New("isolated native Job original inventory unavailable")
	if c == nil || c.cfg.Environment != "dev" || job["kind"] != "Job" || !validIsolatedKubernetesDirectory(c.objects) || !validIsolatedKubernetesDirectory(c.volumeParent) {
		return nil, bad
	}
	meta := deploymentplan.Map(job["metadata"])
	namespace, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	if !valid.MatchString(name) || !valid.MatchString(namespace) || !strings.HasPrefix(namespace, c.cfg.Values["CLOUD_STACK_NAME"]+"-") || deploymentplan.String(meta["uid"]) == "" {
		return nil, bad
	}
	objects := map[string]deploymentplan.Object{}
	load := func(kind, ns, name string) (deploymentplan.Object, error) {
		if !valid.MatchString(name) || ns != "" && !valid.MatchString(ns) {
			return nil, bad
		}
		id := kind + "/" + ns + "/" + name
		if objects[id] != nil {
			return objects[id], nil
		}
		var object deploymentplan.Object
		if readExecutionJSON(filepath.Join(c.objects, kind+"_"+ns+"_"+name+".json"), &object) != nil || deploymentplan.ID(object) != id || deploymentplan.String(deploymentplan.Map(object["metadata"])["uid"]) == "" || deploymentplan.Map(object["metadata"])["deletionTimestamp"] != nil {
			return nil, bad
		}
		objects[id] = object
		return object, nil
	}
	original, err := load("Job", namespace, name)
	if err != nil {
		return nil, bad
	}
	expected, actual := deploymentplan.Clone(job), deploymentplan.Clone(original)
	delete(expected, "status")
	delete(actual, "status")
	if deploymentplan.Digest(expected) != deploymentplan.Digest(actual) {
		return nil, bad
	}
	if _, err = load("Namespace", "", namespace); err != nil {
		return nil, bad
	}
	pod := environmentPKIPod(job)
	if pod == nil || pod["restartPolicy"] != "Never" || pod["automountServiceAccountToken"] != false || len(certIssuerObjectList(pod["containers"])) != 1 {
		return nil, bad
	}
	if account := deploymentplan.String(pod["serviceAccountName"]); account != "" {
		if _, err = load("ServiceAccount", namespace, account); err != nil {
			return nil, bad
		}
	}
	all := append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...)
	for _, raw := range all {
		container := deploymentplan.Map(raw)
		for _, raw := range certIssuerObjectList(container["envFrom"]) {
			ref := deploymentplan.Map(deploymentplan.Map(raw)["secretRef"])
			if _, err = load("Secret", namespace, deploymentplan.String(ref["name"])); err != nil {
				return nil, bad
			}
		}
		for _, raw := range certIssuerObjectList(container["env"]) {
			ref := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(raw)["valueFrom"])["secretKeyRef"])
			if len(ref) > 0 {
				if _, err = load("Secret", namespace, deploymentplan.String(ref["name"])); err != nil {
					return nil, bad
				}
			}
		}
	}
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		volume := deploymentplan.Map(raw)
		if ref := deploymentplan.Map(volume["secret"]); len(ref) > 0 {
			if _, err = load("Secret", namespace, deploymentplan.String(ref["secretName"])); err != nil {
				return nil, bad
			}
		} else if ref := deploymentplan.Map(volume["configMap"]); len(ref) > 0 {
			if _, err = load("ConfigMap", namespace, deploymentplan.String(ref["name"])); err != nil {
				return nil, bad
			}
		} else if ref := deploymentplan.Map(volume["persistentVolumeClaim"]); len(ref) > 0 {
			claim, err := load("PersistentVolumeClaim", namespace, deploymentplan.String(ref["claimName"]))
			if err != nil {
				return nil, bad
			}
			if _, err = load("PersistentVolume", "", deploymentplan.String(deploymentplan.Map(claim["spec"])["volumeName"])); err != nil {
				return nil, bad
			}
		} else if volume["projected"] == nil && volume["emptyDir"] == nil {
			return nil, bad
		}
	}
	return objects, nil
}

func isolatedNativeJobInputs(c *isolatedOpenBaoFirstController, job deploymentplan.Object) (map[string]deploymentplan.Object, map[string]bool, error) {
	objects, err := isolatedNativeJobInventory(c, job)
	if err != nil {
		return nil, nil, err
	}
	bad := errors.New("isolated native Job original release unavailable")
	checkpoint, err := inspectCreateRecoveryCheckpoint(c.cfg, c.store)
	if err != nil {
		return nil, nil, bad
	}
	selected, _, err := loadEnvironmentCreateAdmittedGeneration(c.store, checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256)
	if err != nil {
		return nil, nil, bad
	}
	images := map[string]bool{}
	for _, image := range selected.Release.Images {
		images[image.Reference] = true
	}
	pod := environmentPKIPod(job)
	for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
		image := deploymentplan.String(deploymentplan.Map(raw)["image"])
		if !immutableEnvironmentImage.MatchString(image) || !images[image] {
			return nil, nil, bad
		}
	}
	return objects, images, nil
}

func isolatedNativeJobPVC(c *isolatedOpenBaoFirstController, namespace, claim string, objects map[string]deploymentplan.Object, roots map[string]string) (string, error) {
	bad := errors.New("isolated native Job PVC lacks its original explicit test root")
	object := objects["PersistentVolumeClaim/"+namespace+"/"+claim]
	if object == nil {
		return "", bad
	}
	meta, spec := deploymentplan.Map(object["metadata"]), deploymentplan.Map(object["spec"])
	pv := objects["PersistentVolume//"+deploymentplan.String(spec["volumeName"])]
	if pv == nil || deploymentplan.Map(object["status"])["phase"] != "Bound" {
		return "", bad
	}
	reference := deploymentplan.Map(deploymentplan.Map(pv["spec"])["claimRef"])
	if reference["uid"] != meta["uid"] || reference["namespace"] != namespace || reference["name"] != claim {
		return "", bad
	}
	root := roots[namespace+"/"+claim]
	if namespace == c.namespace {
		for _, name := range []string{"data", "audit"} {
			if claim == name+"-openbao-0" {
				binding, ok := c.mockVolumes[name]
				if !ok || binding.PVCUID != meta["uid"] || binding.PVUID != deploymentplan.Map(pv["metadata"])["uid"] || binding.Handle != deploymentplan.Map(deploymentplan.Map(pv["spec"])["csi"])["volumeHandle"] {
					return "", bad
				}
				expected := filepath.Join(c.volumeRoot, name)
				if root != "" && root != expected {
					return "", bad
				}
				root = expected
			}
		}
	}
	if !filepath.IsAbs(root) || strings.ContainsAny(root, ",\r\n\x00") || !isolatedScriptTempPath(root) {
		return "", bad
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0007 != 0 {
		return "", bad
	}
	parent, err := filepath.EvalSymlinks(c.volumeParent)
	if err != nil {
		return "", bad
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", bad
	}
	relative, err := filepath.Rel(parent, resolved)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return "", bad
	}
	return root, nil
}

type isolatedNativeMountedVolume struct {
	source, kind string
	// Only freshly-created owned Memory emptyDirs permit a declared directory
	// subPath. Docker resolves it within the original volume at container start.
	memoryEmptyDir bool
	// Populated only from regular files created by the owner-labelled native
	// ConfigMap tar projector. PVCs, emptyDir and token projections have none.
	subPathFiles map[string]bool
}

func isolatedNativeConfigMapSubPaths(namespace string, volume deploymentplan.Object, objects map[string]deploymentplan.Object) (map[string]bool, error) {
	bad := errors.New("isolated native ConfigMap file projection unavailable")
	ref := deploymentplan.Map(volume["configMap"])
	if len(ref) == 0 {
		return nil, nil
	}
	object := objects["ConfigMap/"+namespace+"/"+deploymentplan.String(ref["name"])]
	if object == nil || object["kind"] != "ConfigMap" {
		return nil, bad
	}
	values, err := isolatedRenderedObjectValues(object)
	if err != nil {
		return nil, err
	}
	files := map[string]bool{}
	if items := certIssuerObjectList(ref["items"]); len(items) > 0 {
		for _, raw := range items {
			item := deploymentplan.Map(raw)
			key, target := deploymentplan.String(item["key"]), deploymentplan.String(item["path"])
			if _, exists := values[key]; !exists || target == "" || path.Clean(target) != target || strings.ContainsAny(target, "/,\\\r\n\x00") || target == "." || target == ".." || files[target] {
				return nil, bad
			}
			files[target] = true
		}
	} else {
		for key := range values {
			if key == "" || path.Clean(key) != key || strings.ContainsAny(key, "/,\\\r\n\x00") || key == "." || key == ".." {
				return nil, bad
			}
			files[key] = true
		}
	}
	return files, nil
}

// Share this direct Pod-volume translation with retained native consumers.
// The caller owns the original desired snapshot, process lifecycle and status.
func prepareIsolatedNativePodVolumes(ctx context.Context, c *isolatedOpenBaoFirstController, namespace string, pod deploymentplan.Object, objects map[string]deploymentplan.Object, pvcRoots map[string]string, projector *isolatedAccountRuntime, log *os.File) (map[string]isolatedNativeMountedVolume, map[string]deploymentplan.Object, error) {
	failure := func(stage string) (map[string]isolatedNativeMountedVolume, map[string]deploymentplan.Object, error) {
		return nil, nil, fmt.Errorf("isolated native Pod volume %s unavailable", stage)
	}
	if c == nil || projector == nil || !projector.networkOwned(ctx) || log == nil {
		return failure("owner")
	}
	docker := projector.docker
	securityResolver := &isolatedDeploymentRuntime{docker: docker, c: c}
	var err error
	var projected map[string]map[string]string
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		if deploymentplan.Map(raw)["projected"] != nil {
			if c.kubeAPI == nil {
				return failure("projected-token")
			}
			projected, err = c.kubeAPI.ProjectedTokenVolumes(namespace, map[string]any(pod))
			if err != nil {
				return failure("projected-token")
			}
			break
		}
	}
	volumes := map[string]isolatedNativeMountedVolume{}
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		volume := deploymentplan.Map(raw)
		name := deploymentplan.String(volume["name"])
		if name == "" || volumes[name].source != "" {
			return failure("volume-name")
		}
		if ref := deploymentplan.Map(volume["persistentVolumeClaim"]); len(ref) > 0 {
			source, err := isolatedNativeJobPVC(c, namespace, deploymentplan.String(ref["claimName"]), objects, pvcRoots)
			if err != nil {
				return nil, nil, err
			}
			volumes[name] = isolatedNativeMountedVolume{source: source, kind: "bind"}
			continue
		}
		if volume["emptyDir"] != nil {
			var nonce [12]byte
			if _, err = rand.Read(nonce[:]); err != nil {
				return failure("empty-dir")
			}
			source := "rtk-native-job-empty-" + hex.EncodeToString(nonce[:])
			empty := deploymentplan.Map(volume["emptyDir"])
			if empty == nil {
				return failure("empty-dir-source")
			}
			if raw := empty["medium"]; raw != nil {
				if _, ok := raw.(string); !ok {
					return failure("empty-dir-source")
				}
			}
			for key := range empty {
				if key != "medium" && key != "sizeLimit" {
					return failure("empty-dir-source")
				}
			}
			medium := deploymentplan.String(empty["medium"])
			create := []string{"volume", "create", "--label", "rtk.test.owner=" + c.foundationOwner}
			if medium == "Memory" {
				options := "mode=0777"
				if empty["sizeLimit"] != nil {
					size, err := postgresBackupQuantityBytes(deploymentplan.String(empty["sizeLimit"]))
					if err != nil {
						return failure("empty-dir-size")
					}
					options += ",size=" + strconv.FormatInt(size, 10)
				}
				create = append(create, "--driver", "local", "--opt", "type=tmpfs", "--opt", "device=tmpfs", "--opt", "o="+options)
			} else if medium != "" || empty["sizeLimit"] != nil {
				return failure("empty-dir-source")
			}
			create = append(create, source)
			if exec.CommandContext(ctx, docker, create...).Run() != nil {
				return failure("empty-dir")
			}
			projector.volumes = append(projector.volumes, source)
			owned, err := exec.CommandContext(ctx, docker, "volume", "inspect", "--format", `{{index .Labels "rtk.test.owner"}}`, source).Output()
			if err != nil || strings.TrimSpace(string(owned)) != c.foundationOwner {
				return failure("empty-dir-owner")
			}
			// Kubernetes emptydir's setupDir initializes only a NEW volume root
			// with mode0777 (pkg/volume/emptydir/empty_dir.go). Docker's default
			// 0755 does not permit the maintained API user to write without fsGroup.
			// Never apply this initialization to an existing PVC or private file.
			script := `set -eu
[ "$(stat -c '%u:%g' /volume)" = 0:0 ]
[ -z "$(ls -A /volume)" ]
chmod 0777 /volume
`
			prepare := exec.CommandContext(ctx, docker, "run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+c.foundationOwner, "--network", "none", "--user", "0:0", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--mount", "type=volume,src="+source+",dst=/volume", "--entrypoint", "/bin/sh", projector.image, "-ec", script)
			prepare.Stdout, prepare.Stderr = log, log
			if err := prepare.Run(); err != nil {
				// Preserve cancellation vs. a command failure without recording
				// projected data or command output in the diagnostic.
				if ctx.Err() != nil {
					err = ctx.Err()
				}
				return nil, nil, fmt.Errorf("isolated native Pod volume empty-dir-root unavailable: %w", err)
			}
			if medium == "Memory" {
				// Docker unmounts local tmpfs on the last container exit. Keep
				// this Pod-owned mount alive across sequential init/main starts.
				holder := source + "-holder"
				if projector.volumeHolders == nil {
					projector.volumeHolders = map[string]string{}
				}
				projector.volumeHolders[holder] = source
				command := exec.CommandContext(ctx, docker, "run", "--detach", "--platform", "linux/amd64", "--pull=never", "--name", holder, "--label", "rtk.test.owner="+c.foundationOwner, "--label", "rtk.test.emptydir="+source, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--mount", "type=volume,src="+source+",dst=/volume", "--entrypoint", "/bin/sleep", projector.image, "infinity")
				command.Stderr = log
				raw, err := command.Output()
				id := strings.TrimSpace(string(raw))
				if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
					return failure("empty-dir-lifetime")
				}
				actual, err := exec.CommandContext(ctx, docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.emptydir"}}|{{.Config.Image}}|{{.HostConfig.NetworkMode}}|{{.State.Running}}`, id).Output()
				if err != nil || strings.TrimSpace(string(actual)) != c.foundationOwner+"|"+source+"|"+projector.image+"|none|true" {
					return failure("empty-dir-lifetime-owner")
				}
				delete(projector.volumeHolders, holder)
				projector.volumeHolders[id] = source
			}
			volumes[name] = isolatedNativeMountedVolume{source: source, kind: "volume", memoryEmptyDir: medium == "Memory"}
			continue
		}
		subPaths, err := isolatedNativeConfigMapSubPaths(namespace, volume, objects)
		if err != nil {
			return nil, nil, err
		}
		// All projection files are external transport material. Feed them to the
		// existing private tar projector without creating a Kubernetes resource.
		if files := projected[name]; files != nil {
			data := deploymentplan.Object{}
			for key, value := range files {
				data[key] = value
			}
			material := "native-projection-" + name
			copied := map[string]deploymentplan.Object{}
			for id, object := range objects {
				copied[id] = object
			}
			copied["ConfigMap/"+namespace+"/"+material] = deploymentplan.Object{"kind": "ConfigMap", "data": data}
			mode := deploymentplan.Map(volume["projected"])["defaultMode"]
			ref := deploymentplan.Object{"name": material}
			if mode != nil {
				ref["defaultMode"] = mode
			}
			volume = deploymentplan.Object{"name": name, "configMap": ref}
			objects = copied
		}
		securityPod, securityContainer, err := securityResolver.resolvedSecurity(ctx, pod, deploymentplan.Map(certIssuerObjectList(pod["containers"])[0]))
		if err != nil {
			return nil, nil, err
		}
		_, fsGroup, err := isolatedNativeJobSecurity(securityPod, securityContainer)
		if err != nil {
			return nil, nil, err
		}
		source, err := projector.projectVolume(ctx, namespace, volume, objects, fsGroup)
		if err != nil {
			return nil, nil, err
		}
		if files := projected[name]; files != nil {
			stop, err := c.kubeAPI.TrackProjectedTokenVolume(ctx, docker, projector.image, source, projector.owner, namespace, pod, name, files, fsGroup)
			if err != nil {
				return nil, nil, err
			}
			projector.projectionStops = append(projector.projectionStops, stop)
		}
		volumes[name] = isolatedNativeMountedVolume{source: source, kind: "volume", subPathFiles: subPaths}
	}
	// This models only kubelet's initial volume-root group handoff. Existing
	// native private files are never recursively re-owned or made group-readable.
	if rawGroup := deploymentplan.Map(pod["securityContext"])["fsGroup"]; rawGroup != nil {
		group, ok := rawGroup.(float64)
		if !ok || group <= 0 || group != float64(int64(group)) {
			return failure("fs-group")
		}
		for name, v := range volumes {
			originalVolume := deploymentplan.Object(nil)
			for _, raw := range certIssuerObjectList(pod["volumes"]) {
				candidate := deploymentplan.Map(raw)
				if candidate["name"] == name {
					originalVolume = candidate
					break
				}
			}
			if originalVolume["persistentVolumeClaim"] == nil && originalVolume["emptyDir"] == nil {
				continue
			}
			script := "set -eu\nactual=$(stat -c '%g' /volume)\n[ \"$actual\" = \"$1\" ] || { chgrp \"$1\" /volume; chmod g+rwx /volume; }\n"
			prepare := exec.CommandContext(ctx, docker, "run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+c.foundationOwner, "--network", "none", "--user", "0:0", "--read-only", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--cap-add", "CHOWN", "--cap-add", "DAC_OVERRIDE", "--cap-add", "FOWNER", "--mount", "type="+v.kind+",src="+v.source+",dst=/volume", "--entrypoint", "/bin/sh", projector.image, "-ec", script, "fixture-fsgroup", fmt.Sprint(int64(group)))
			prepare.Stdout, prepare.Stderr = log, log
			if prepare.Run() != nil {
				return failure("volume-root-group")
			}
		}
	}
	return volumes, objects, nil
}

func isolatedNativeContainerMountArgs(container deploymentplan.Object, volumes map[string]isolatedNativeMountedVolume) ([]string, error) {
	bad := errors.New("isolated native container mount unsupported")
	var args []string
	seen := map[string]bool{}
	for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
		mount := deploymentplan.Map(raw)
		name, target := deploymentplan.String(mount["name"]), deploymentplan.String(mount["mountPath"])
		v, ok := volumes[name]
		if !ok || seen[name] || len(mount) < 2 || len(mount) > 4 || !strings.HasPrefix(target, "/") || path.Clean(target) != target || strings.ContainsAny(target, ",\r\n\x00") || mount["subPathExpr"] != nil {
			return nil, bad
		}
		seen[name] = true
		suffix := ""
		if readOnly, ok := mount["readOnly"].(bool); ok && readOnly {
			suffix = ",readonly"
		} else if mount["readOnly"] != nil && !ok {
			return nil, bad
		}
		for key := range mount {
			if key != "name" && key != "mountPath" && key != "readOnly" && key != "subPath" {
				return nil, bad
			}
		}
		if raw, declared := mount["subPath"]; declared {
			sub, valid := raw.(string)
			if !valid || v.kind != "volume" || sub == "" || path.IsAbs(sub) || path.Clean(sub) != sub || strings.ContainsAny(sub, ",\\\r\n\x00") || sub == "." || sub == ".." || strings.HasPrefix(sub, "../") {
				return nil, bad
			}
			if !v.memoryEmptyDir && (!v.subPathFiles[sub] || suffix != ",readonly" || strings.Contains(sub, "/")) {
				return nil, bad
			}
			suffix = ",volume-subpath=" + sub + suffix
		}
		// Kubernetes mounts the prepared projection/emptyDir itself. Docker's
		// image copy-up would alter that data and fails for an existing file target.
		if v.kind == "volume" {
			suffix += ",volume-nocopy"
		}
		args = append(args, "--mount", "type="+v.kind+",src="+v.source+",dst="+target+suffix)
	}
	return args, nil
}

// This is the process half of the existing Job wait controller, not another
// orchestrator. The caller retains its original intent/replay guard and records
// only the inspected returned runtime after this actual one-shot execution.
// PVC roots must already be established by the explicit test CSI boundary.
func runIsolatedNativeJob(ctx context.Context, c *isolatedOpenBaoFirstController, job deploymentplan.Object, pvcRoots map[string]string, logPath string) (isolatedMigrationRuntime, error) {
	var empty isolatedMigrationRuntime
	bad := func(stage string) (isolatedMigrationRuntime, error) {
		return empty, fmt.Errorf("isolated native Job %s unavailable", stage)
	}
	objects, images, err := isolatedNativeJobInputs(c, job)
	if err != nil {
		return empty, err
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return bad("docker")
	}
	securityResolver := &isolatedDeploymentRuntime{docker: docker, c: c}
	projector := &isolatedAccountRuntime{docker: docker, root: c.volumeParent, objects: c.objects, network: c.foundationNetwork, owner: c.foundationOwner, image: deploymentplan.String(deploymentplan.Map(certIssuerObjectList(environmentPKIPod(job)["containers"])[0])["image"])}
	defer projector.close()
	if !projector.networkOwned(ctx) {
		return bad("network")
	}
	relative, err := filepath.Rel(c.volumeParent, logPath)
	if !filepath.IsAbs(logPath) || err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
		return bad("private-log")
	}
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return bad("private-log")
	}
	defer log.Close()
	podUID, err := isolatedOpenBaoMockUUID()
	if err != nil {
		return empty, err
	}
	podName := deploymentplan.String(deploymentplan.Map(job["metadata"])["name"]) + "-runtime"
	pod := environmentPKIPod(job)
	namespace := deploymentplan.String(deploymentplan.Map(job["metadata"])["namespace"])
	volumes, objects, err := prepareIsolatedNativePodVolumes(ctx, c, namespace, pod, objects, pvcRoots, projector, log)
	if err != nil {
		return empty, err
	}
	original := deploymentplan.Digest(objects)
	verify := func() bool {
		for id, object := range objects {
			if strings.Contains(id, "/native-projection-") {
				continue
			}
			var current deploymentplan.Object
			meta := deploymentplan.Map(object["metadata"])
			kind := deploymentplan.String(object["kind"])
			ns, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
			if readExecutionJSON(filepath.Join(c.objects, kind+"_"+ns+"_"+name+".json"), &current) != nil {
				return false
			}
			expected := deploymentplan.Clone(object)
			if kind == "Job" {
				delete(expected, "status")
				delete(current, "status")
			}
			if deploymentplan.Digest(expected) != deploymentplan.Digest(current) {
				return false
			}
		}
		return deploymentplan.Digest(objects) == original
	}
	run := func(container deploymentplan.Object) (isolatedMigrationRuntime, error) {
		if !verify() {
			return bad("changed-original")
		}
		image := deploymentplan.String(container["image"])
		if !images[image] {
			return bad("image")
		}
		values, err := isolatedDeploymentEnvironment(container, namespace, podName, "", objects, podUID)
		if err != nil {
			return empty, err
		}
		securityPod, securityContainer, err := securityResolver.resolvedSecurity(ctx, pod, container)
		if err != nil {
			return empty, err
		}
		security, _, err := isolatedNativeJobSecurity(securityPod, securityContainer)
		if err != nil {
			return empty, err
		}
		env, err := os.CreateTemp(c.volumeParent, "native-job-env-")
		if err != nil {
			return bad("environment")
		}
		defer os.Remove(env.Name())
		if env.Chmod(0600) != nil {
			_ = env.Close()
			return bad("environment")
		}
		for _, key := range sortedMapKeys(values) {
			if _, err = fmt.Fprintf(env, "%s=%s\n", key, values[key]); err != nil {
				_ = env.Close()
				return bad("environment")
			}
		}
		if env.Close() != nil {
			return bad("environment")
		}
		var nonce [12]byte
		if _, err = rand.Read(nonce[:]); err != nil {
			return bad("nonce")
		}
		cid := filepath.Join(c.volumeParent, "native-job-"+hex.EncodeToString(nonce[:])+".cid")
		defer os.Remove(cid)
		cleanup := func() {
			raw, err := os.ReadFile(cid)
			id := strings.TrimSpace(string(raw))
			if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
				return
			}
			actual, err := exec.Command(docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{.HostConfig.NetworkMode}}`, id).Output()
			if err == nil && strings.TrimSpace(string(actual)) == c.foundationOwner+"|"+c.foundationNetwork {
				_ = exec.Command(docker, "rm", "--force", "--volumes", id).Run()
			}
		}
		defer cleanup()
		args := []string{"run", "--platform", "linux/amd64", "--pull=never", "--cidfile", cid, "--label", "rtk.test.owner=" + c.foundationOwner, "--label", "rtk.test.job=" + deploymentplan.String(deploymentplan.Map(job["metadata"])["uid"]), "--network", c.foundationNetwork, "--env-file", env.Name()}
		args = append(args, security...)
		mountArgs, err := isolatedNativeContainerMountArgs(container, volumes)
		if err != nil {
			return empty, err
		}
		args = append(args, mountArgs...)
		program := append(certIssuerObjectList(container["command"]), certIssuerObjectList(container["args"])...)
		if len(program) == 0 {
			return bad("command")
		}
		argv := make([]string, len(program))
		for i, raw := range program {
			value, ok := raw.(string)
			if !ok || strings.ContainsRune(value, '\x00') || i == 0 && !strings.HasPrefix(value, "/") {
				return bad("command")
			}
			argv[i] = isolatedNativeKubernetesExpansion(value, values)
		}
		args = append(args, "--entrypoint", argv[0], image)
		args = append(args, argv[1:]...)
		command := exec.CommandContext(ctx, docker, args...)
		command.Stdout, command.Stderr = log, log
		code, err := isolatedNativeCommandExit(command.Run())
		if err != nil {
			return empty, err
		}
		raw, err := os.ReadFile(cid)
		id := strings.TrimSpace(string(raw))
		if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
			return bad("container-outcome")
		}
		format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.ExitCode}},{{json (index .Config.Labels "rtk.test.owner")}},{{json .HostConfig.NetworkMode}},{{json (index .Config.Labels "rtk.test.job")}}]`
		actual, err := exec.CommandContext(ctx, docker, "inspect", "--format", format, id).Output()
		var state []any
		if err != nil || json.Unmarshal(actual, &state) != nil || len(state) != 7 || state[0] != id || !deploymentImageDigestPattern.MatchString(deploymentplan.String(state[1])) || state[2] != image || state[3] != float64(code) || state[4] != c.foundationOwner || state[5] != c.foundationNetwork || state[6] != deploymentplan.Map(job["metadata"])["uid"] || !verify() {
			return bad("native-observation")
		}
		return isolatedMigrationRuntime{PodUID: podUID, ContainerID: "docker://" + id, ImageID: deploymentplan.String(state[1]), ExitCode: code}, nil
	}
	var initializers map[string]isolatedMigrationRuntime
	for _, raw := range certIssuerObjectList(pod["initContainers"]) {
		container := deploymentplan.Map(raw)
		name := deploymentplan.String(container["name"])
		if name == "" || initializers[name].ContainerID != "" {
			return bad("initializer-name")
		}
		actual, err := run(container)
		if err != nil {
			return empty, err
		}
		if actual.ExitCode != 0 {
			return bad("native-initializer-failed")
		}
		if initializers == nil {
			initializers = map[string]isolatedMigrationRuntime{}
		}
		initializers[name] = actual
	}
	actual, err := run(deploymentplan.Map(certIssuerObjectList(pod["containers"])[0]))
	if err != nil {
		return empty, err
	}
	actual.InitContainers = initializers
	return actual, nil
}

func TestIsolatedNativeJobSecurityPreservesDeclaredPermissionOwner(t *testing.T) {
	pod := deploymentplan.Object{"securityContext": deploymentplan.Object{"runAsNonRoot": true, "runAsUser": float64(10001), "runAsGroup": float64(10001), "fsGroup": float64(10001), "seccompProfile": deploymentplan.Object{"type": "RuntimeDefault"}}}
	init := deploymentplan.Map(environmentCreateServicePrivateInit("unused", false))
	args, fs, err := isolatedNativeJobSecurity(pod, init)
	if err != nil || fs != 10001 {
		t.Fatal("declared root initializer rejected", err)
	}
	found := false
	for i, arg := range args {
		if arg == "--user" && i+1 < len(args) && args[i+1] == "0:10001" {
			found = true
		}
	}
	if !found {
		t.Fatal("initializer UID was replaced")
	}
	forbidden := deploymentplan.Clone(init)
	deploymentplan.Map(deploymentplan.Map(forbidden["securityContext"])["capabilities"])["add"] = []any{"SYS_ADMIN"}
	if _, _, err = isolatedNativeJobSecurity(pod, forbidden); err == nil {
		t.Fatal("undeclared broad capability accepted")
	}
}
func TestIsolatedNativeExecRejectsMissingAndForeignOriginalOwner(t *testing.T) {
	for _, controller := range []*isolatedOpenBaoFirstController{nil, {}} {
		if _, _, err := executeIsolatedNativeExec(context.Background(), controller, "foreign", "openbao-0", "openbao", []string{"/bin/true"}, nil); err == nil {
			t.Fatal("foreign native exec accepted")
		}
	}
}

func TestIsolatedNativeConfigMapSubPathRequiresDeclaredReadOnlyProjection(t *testing.T) {
	object := deploymentplan.Object{"kind": "ConfigMap", "data": deploymentplan.Object{"config": "native-test-content", "other": "unmounted"}}
	volume := deploymentplan.Object{"name": "config", "configMap": deploymentplan.Object{"name": "mqtt-config", "items": []any{deploymentplan.Object{"key": "config", "path": "base.hocon"}}}}
	files, err := isolatedNativeConfigMapSubPaths("native-test", volume, map[string]deploymentplan.Object{"ConfigMap/native-test/mqtt-config": object})
	if err != nil {
		t.Fatal(err)
	}
	selected := map[string]isolatedNativeMountedVolume{"config": {source: "test-owned-projection", kind: "volume", subPathFiles: files}}
	original := deploymentplan.Object{"name": "config", "mountPath": "/opt/emqx/etc/base.hocon", "readOnly": true, "subPath": "base.hocon"}
	container := deploymentplan.Object{"volumeMounts": []any{original}}
	if _, err = isolatedNativeContainerMountArgs(container, selected); err != nil {
		t.Fatal("declared native file mount rejected", err)
	}
	for _, change := range []struct {
		key   string
		value any
	}{{"subPath", "../base.hocon"}, {"subPath", "config"}, {"subPath", "missing"}, {"readOnly", false}} {
		changed := deploymentplan.Clone(original)
		changed[change.key] = change.value
		if _, err = isolatedNativeContainerMountArgs(deploymentplan.Object{"volumeMounts": []any{changed}}, selected); err == nil {
			t.Fatal("foreign or writable subPath was accepted")
		}
	}
	selected["config"] = isolatedNativeMountedVolume{source: "test-owned-pvc", kind: "bind"}
	if _, err = isolatedNativeContainerMountArgs(container, selected); err == nil {
		t.Fatal("PVC was accepted as ConfigMap file projection")
	}
}

func TestIsolatedNativeConfigMapSubPathActualFileRead(t *testing.T) {
	image := os.Getenv("RTK_TEST_NATIVE_SUBPATH_IMAGE")
	if image == "" {
		t.Skip("explicit cached immutable native image required")
	}
	if !immutableEnvironmentImage.MatchString(image) {
		t.Fatal("immutable native image required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 12)
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	projector := &isolatedAccountRuntime{docker: docker, image: image, owner: "rtk-native-subpath-" + hex.EncodeToString(nonce)}
	defer projector.close()
	namespace := "native-test"
	object := deploymentplan.Object{"kind": "ConfigMap", "data": deploymentplan.Object{"config": "actual-native-file", "other": "unmounted"}}
	volume := deploymentplan.Object{"name": "config", "configMap": deploymentplan.Object{"name": "mqtt-config", "items": []any{deploymentplan.Object{"key": "config", "path": "base.hocon"}}}}
	objects := map[string]deploymentplan.Object{"ConfigMap/" + namespace + "/mqtt-config": object}
	source, err := projector.projectVolume(t.Context(), namespace, volume, objects, 10001)
	if err != nil {
		t.Fatal(err)
	}
	files, err := isolatedNativeConfigMapSubPaths(namespace, volume, objects)
	if err != nil {
		t.Fatal(err)
	}
	container := deploymentplan.Object{"volumeMounts": []any{deploymentplan.Object{"name": "config", "mountPath": "/tmp/base.hocon", "readOnly": true, "subPath": "base.hocon"}}}
	mounts, err := isolatedNativeContainerMountArgs(container, map[string]isolatedNativeMountedVolume{"config": {source: source, kind: "volume", subPathFiles: files}})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"run", "--rm", "--pull=never", "--platform", "linux/amd64", "--network", "none", "--user", "10001:10001", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
	args = append(args, mounts...)
	args = append(args, "--entrypoint", "/bin/cat", image, "/tmp/base.hocon")
	raw, err := exec.CommandContext(t.Context(), docker, args...).Output()
	if err != nil || string(raw) != "actual-native-file" {
		t.Fatal("native nonroot file-subpath read failed", err)
	}
}

func executeIsolatedFoundationRedis(ctx context.Context, c *isolatedOpenBaoFirstController, namespace, target, container string, argv []string, input []byte) ([]byte, int, error) {
	bad := errors.New("isolated native Redis exec has no original selected owner")
	if c == nil || c.cfg.Environment != "dev" || !isolatedScriptTempPath(c.store.Root) || !validIsolatedOpenBaoVolumeParent(c.volumeParent) || namespace != c.cfg.Values["CLOUD_STACK_NAME"]+"-platform" || (target != "redis-isolated-0" && target != "pod/redis-isolated-0" && !strings.EqualFold(target, "deployment/redis")) || (container != "" && container != "redis") || c.redisReplicaUID == "" || c.redisPodUID == "" {
		return nil, -1, bad
	}
	checkpoint, err := inspectCreateRecoveryCheckpoint(c.cfg, c.store)
	if err != nil {
		return nil, -1, bad
	}
	parent, configSHA, err := loadEnvironmentCreateAdmittedGeneration(c.store, checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256)
	if err != nil || !parent.OpenBaoFirst || configSHA != deploymentplan.Digest(c.cfg) || parent.Stack != c.cfg.Values["CLOUD_STACK_NAME"] {
		return nil, -1, bad
	}
	execution := &environmentCreateExecution{Store: c.store, owner: checkpoint.Owner, Journal: checkpoint.Journal}
	_, journal, err := acceptedCreateStage(c.store, execution, "kubernetes/foundation-services")
	if err != nil {
		return nil, -1, bad
	}
	var deployment, replica, pod deploymentplan.Object
	if readExecutionJSON(filepath.Join(c.objects, "Deployment_"+namespace+"_redis.json"), &deployment) != nil || readExecutionJSON(filepath.Join(c.objects, "ReplicaSet_"+namespace+"_redis-isolated.json"), &replica) != nil || readExecutionJSON(filepath.Join(c.objects, "Pod_"+namespace+"_redis-isolated-0.json"), &pod) != nil {
		return nil, -1, bad
	}
	uid := journal.Owners["Deployment/"+namespace+"/redis"]
	if uid == "" || deploymentplan.ID(deployment) != "Deployment/"+namespace+"/redis" || deploymentplan.Map(deployment["metadata"])["uid"] != uid || deploymentplan.Map(replica["metadata"])["uid"] != c.redisReplicaUID || deploymentplan.Map(pod["metadata"])["uid"] != c.redisPodUID || !isolatedAccountControllerOwner(replica, "Deployment", "redis", uid) || !isolatedAccountControllerOwner(pod, "ReplicaSet", "redis-isolated", c.redisReplicaUID) {
		return nil, -1, bad
	}
	containers := certIssuerObjectList(deploymentplan.Map(pod["spec"])["containers"])
	if len(containers) != 1 || deploymentplan.Map(containers[0])["name"] != "redis" || deploymentplan.Map(containers[0])["image"] != parent.Release.Images["LKE_REDIS_IMAGE"].Reference {
		return nil, -1, bad
	}
	process, ok := c.foundationProcesses["redis"]
	if !ok || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(process.Container) || process.ConfigDigest != "sha256:09f1cebdbddf5d5c6e7521bd66e488a55bc11c47736572c101d9d0cf628121d0" || process.StartedAt == "" {
		return nil, -1, bad
	}
	status := certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])
	if len(status) != 1 || deploymentplan.Map(status[0])["name"] != "redis" || deploymentplan.Map(status[0])["containerID"] != "docker://"+process.Container || deploymentplan.Map(status[0])["imageID"] != process.ConfigDigest || c.observeMockRedisClaim(true) != nil {
		return nil, -1, bad
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return nil, -1, bad
	}
	network := &isolatedAccountRuntime{docker: docker, network: c.foundationNetwork, owner: c.foundationOwner}
	if !network.networkOwned(ctx) {
		return nil, -1, bad
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.StartedAt}},{{json (index .Config.Labels "rtk.test.owner")}},{{json .HostConfig.NetworkMode}},{{json .Mounts}}]`
	raw, err := exec.CommandContext(ctx, docker, "inspect", "--format", format, process.Container).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 8 || actual[0] != process.Container || actual[1] != process.ConfigDigest || actual[2] != "docker.io/valkey/valkey@sha256:32627109abf6f741121096b45c732f758876803efd7b2e1018ebc0350d117119" || actual[3] != true || actual[4] != process.StartedAt || actual[5] != c.foundationOwner || actual[6] != c.foundationNetwork {
		return nil, -1, bad
	}
	dataMounts := 0
	for _, raw := range certIssuerObjectList(actual[7]) {
		mount := deploymentplan.Map(raw)
		if mount["Source"] == c.redisVolumeRoot && mount["Destination"] == "/data" && mount["RW"] == true {
			dataMounts++
		}
	}
	if dataMounts != 1 {
		return nil, -1, bad
	}
	return executeIsolatedOwnedContainer(ctx, docker, c.volumeParent, c.foundationOwner, c.foundationNetwork, process.Container, argv, input)
}

// Exercise the maintained full bootstrap and final application recipes. The
// fixture supplies issuer metadata only; the production renderer owns all Pod
// fields passed through the exact same native security translator as launch.
func TestIsolatedNativeSecuritySupportsMaintainedApplicationRecipes(t *testing.T) {
	cfg, plan, release, runtime, service, roots, issuers, _ := createApplicationFinalizeFixture(t, "dev")
	store := runtime.Backend.Store
	for _, entry := range rtkSecretCatalog() {
		if _, err := store.readRuntime(entry.ID); os.IsNotExist(err) {
			if err := store.write(filepath.Join("runtime", entry.ID), []byte("isolated-native-value-"+entry.ID+"\n"), false); err != nil {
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
	initial, err := renderEnvironmentCreateApplicationOwners(t.Context(), cfg, plan, release, store, operator, service)
	if err != nil {
		t.Fatal(err)
	}
	final, err := finalizeEnvironmentCreateApplicationDefinitions(t.Context(), cfg, plan, release, runtime, service, roots, issuers, initial)
	if err != nil {
		t.Fatal(err)
	}
	// This unit checks translation of the maintained rendered security body.
	// Its release uses synthetic image references, so inherited image users
	// come from explicit fixture metadata. Native full-create execution keeps
	// resolving its selected immutable image users from actual Docker runs.
	manager := &isolatedDeploymentRuntime{imageUsers: map[string][2]float64{
		release.Images["LKE_MQTT_PKI_IMAGE"].Reference:    {1000, 1000},
		release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference: {10001, 10001},
	}}
	checked, supplementalReaders := 0, 0
	for stage, definitions := range map[string][]deploymentplan.Definition{"initial": initial, "final": final} {
		for _, definition := range definitions {
			object := definition.Object
			if object["kind"] != "Deployment" {
				continue
			}
			pod := environmentPKIPod(object)
			for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
				container := deploymentplan.Map(raw)
				securityPod, securityContainer, err := manager.resolvedSecurity(t.Context(), pod, container)
				if err != nil {
					t.Fatalf("%s %s/%v original security: %v", stage, deploymentplan.ID(object), container["name"], err)
				}
				args, _, err := isolatedNativeJobSecurity(securityPod, securityContainer)
				if err != nil {
					t.Fatalf("%s %s/%v rendered security unsupported: %v", stage, deploymentplan.ID(object), container["name"], err)
				}
				checked++
				if groups := certIssuerObjectList(deploymentplan.Map(pod["securityContext"])["supplementalGroups"]); len(groups) > 0 {
					supplementalReaders++
					found := false
					for i, arg := range args {
						if arg == "--group-add" && i+1 < len(args) && args[i+1] == "0" {
							found = true
						}
					}
					if len(groups) != 1 || groups[0] != float64(0) || !found {
						t.Fatal("maintained TLS reader lost original supplemental group")
					}
					for _, invalid := range []any{[]any{"0"}, []any{float64(-1)}, []any{float64(0), float64(0)}} {
						changed := deploymentplan.Clone(securityPod)
						deploymentplan.Map(changed["securityContext"])["supplementalGroups"] = invalid
						if _, _, err := isolatedNativeJobSecurity(changed, securityContainer); err == nil {
							t.Fatal("invalid supplemental group accepted")
						}
					}
				}
			}
		}
	}
	if checked < 10 || supplementalReaders < 4 {
		t.Fatal("maintained initial/final application coverage is incomplete")
	}
}
