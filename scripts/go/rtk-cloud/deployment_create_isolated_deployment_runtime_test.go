package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This is the native process portion of the explicit Kubernetes boundary.
// Every generation requires the actual current owner/body to match a written
// resource in an original in-progress frozen child plan. Native applications
// retain all identity, lease and ACK behavior. No business response is modeled.
type isolatedDeploymentRuntime struct {
	t                     *testing.T
	c                     *isolatedOpenBaoFirstController
	root, docker          string
	pvcRoots              map[string]string
	mu                    sync.Mutex
	closed                bool
	lastNativeReconcile   time.Time
	nativeReconcileActive bool
	nativeReconcileCancel context.CancelFunc
	active                map[string]*isolatedDeploymentGeneration
	history               []*isolatedDeploymentGeneration
	initialAccount        *isolatedAccountRuntime
	initialPKI            map[string]*isolatedPKIRuntime
	imageUsers            map[string][2]float64
	retirements           map[string]*isolatedDeploymentRetirement
	bootstrapParent       *isolatedNativeBootstrapParent
}
type isolatedDeploymentContainer struct {
	ID, Image, ImageID, StartedAt, Name string
	ExitCode                            int
	Init                                bool
}
type isolatedDeploymentGeneration struct {
	ID, UID, Snapshot, Template, Child, Sandbox, PodIP, PodName, PodUID, ReplicaName, ReplicaUID string
	Object                                                                                       deploymentplan.Object
	Inputs                                                                                       map[string]deploymentplan.Object
	Projector                                                                                    *isolatedAccountRuntime
	Containers                                                                                   map[string]isolatedDeploymentContainer
	RestartPublication                                                                           *isolatedNativeRestartPublication
	Initializers                                                                                 map[string]isolatedDeploymentContainer
	Targets                                                                                      map[int]string
	NativeListeners                                                                              []net.Listener
	NativeCancel                                                                                 context.CancelFunc
	Pending                                                                                      []string
	Attempted                                                                                    bool
	Preparing                                                                                    chan struct{}
	PodPublished, ReplicaPublished                                                               bool
	Log                                                                                          *os.File
	LaunchError                                                                                  string
}
type isolatedDeploymentAdmission struct {
	Parent, Child, Stage string
	Resource             deploymentplan.Resource
	Plan                 *deploymentplan.Plan
	Journal              deploymentplan.Journal
	Release              environmentRelease
}

func newIsolatedDeploymentRuntime(t *testing.T, c *isolatedOpenBaoFirstController, pvcRoots map[string]string) *isolatedDeploymentRuntime {
	t.Helper()
	if c == nil || c.cfg.Environment != "dev" || !isolatedScriptTempPath(c.store.Root) || !isolatedMigrationControllerRootValid(c.objects) || !isolatedMigrationControllerRootValid(c.volumeParent) || c.foundationNetwork == "" || c.foundationOwner == "" {
		t.Fatal("original isolated native deployment controller required")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(c.volumeParent, "native-deployments-")
	if err != nil || os.Chmod(root, 0700) != nil {
		t.Fatal("private native Deployment state unavailable")
	}
	m := &isolatedDeploymentRuntime{t: t, c: c, root: root, docker: docker, pvcRoots: pvcRoots, active: map[string]*isolatedDeploymentGeneration{}, initialPKI: map[string]*isolatedPKIRuntime{}}
	t.Cleanup(m.close)
	return m
}

// Refresh only the explicit same-generation synthetic CSI bindings. The PVC
// resolver revalidates original claim/PV UIDs and handles at every mount.
func (m *isolatedDeploymentRuntime) refreshPVCRoots(roots map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	parent, err := filepath.EvalSymlinks(m.c.volumeParent)
	if err != nil {
		return err
	}
	copied := map[string]string{}
	for claim, root := range roots {
		parts := strings.Split(claim, "/")
		if len(parts) != 2 || !strings.HasPrefix(parts[0], m.c.cfg.Values["CLOUD_STACK_NAME"]+"-") || !filepath.IsAbs(root) || !isolatedScriptTempPath(root) {
			return errors.New("native claim refresh escaped its original fixture")
		}
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("native claim root is unavailable")
		}
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(parent, resolved)
		if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
			return errors.New("native claim root escaped its original volume parent")
		}
		if old := m.pvcRoots[claim]; old != "" && old != root {
			return errors.New("original native claim path changed")
		}
		copied[claim] = root
	}
	for claim, root := range m.pvcRoots {
		if copied[claim] == "" {
			copied[claim] = root
		}
	}
	m.pvcRoots = copied
	return nil
}

func (m *isolatedDeploymentRuntime) registerInitialAccount(c *isolatedAccountRuntime) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.initialAccount != nil || c == nil || c.objects != m.c.objects || c.owner != m.c.foundationOwner || c.network != m.c.foundationNetwork {
		m.t.Fatal("original initial Account runtime required")
	}
	m.initialAccount = c
}
func (m *isolatedDeploymentRuntime) registerInitialPKI(c *isolatedPKIRuntime) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c == nil || m.initialPKI[c.name] != nil || c.objects != m.c.objects || c.owner != m.c.foundationOwner || c.network != m.c.foundationNetwork {
		m.t.Fatal("original initial PKI runtime required")
	}
	m.initialPKI[c.name] = c
}

// Classify by the actual native image families and explicit maintained catalog.
// Placeholder frontend/admin/billing/logger images remain external Kubernetes
// models; this runner never reports that those native processes executed.
func isolatedNativeDeploymentContract(object deploymentplan.Object, release environmentRelease) error {
	bad := errors.New("workload is outside the selected native RTK process catalog")
	kind := deploymentplan.String(object["kind"])
	meta := deploymentplan.Map(object["metadata"])
	ns := deploymentplan.String(meta["namespace"])
	if (kind != "Deployment" && kind != "StatefulSet") || !strings.HasPrefix(ns, release.Stack+"-") {
		return bad
	}
	allowed := map[string]bool{}
	for _, key := range []string{"LKE_VIDEO_CLOUD_IMAGE", "LKE_ACCOUNT_MANAGER_IMAGE", "LKE_MQTT_IMAGE", "LKE_MQTT_PKI_IMAGE", "LKE_OPENBAO_IMAGE", "LKE_OPENBAO_PKI_IMAGE"} {
		if image := release.Images[key].Reference; image != "" {
			allowed[image] = true
		}
	}
	pod := environmentPKIPod(object)
	if deploymentplan.Map(object["spec"])["replicas"] != float64(1) || pod["hostNetwork"] == true || pod["hostPID"] == true || pod["hostIPC"] == true {
		return bad
	}
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) == 0 {
		return bad
	}
	names := map[string]bool{}
	for _, raw := range containers {
		container := deploymentplan.Map(raw)
		n := deploymentplan.String(container["name"])
		image := deploymentplan.String(container["image"])
		if n == "" || names[n] || !allowed[image] || !immutableEnvironmentImage.MatchString(image) {
			return bad
		}
		names[n] = true
	}
	for _, raw := range certIssuerObjectList(pod["initContainers"]) {
		image := deploymentplan.String(deploymentplan.Map(raw)["image"])
		if image != release.Images["LKE_ALPINE_IMAGE"].Reference && !allowed[image] {
			return bad
		}
		if !immutableEnvironmentImage.MatchString(image) {
			return bad
		}
	}
	return nil
}

// At Backend.Wait the API write has finished, Owners is durably populated,
// and Completed may not yet include this resource. InFlight must be empty.
func isolatedNativeWrittenDeployment(plan *deploymentplan.Plan, j deploymentplan.Journal, current deploymentplan.Object) (deploymentplan.Resource, error) {
	bad := errors.New("native Deployment has no exact original written child resource")
	if plan == nil || j.PlanSHA256 != plan.SHA256() || j.InFlight != "" || j.Failed != "" {
		return deploymentplan.Resource{}, bad
	}
	id := deploymentplan.ID(current)
	uid := deploymentplan.String(deploymentplan.Map(current["metadata"])["uid"])
	if uid == "" || j.Owners[id] != uid {
		return deploymentplan.Resource{}, bad
	}
	for _, r := range plan.Resources {
		if r.ID == id {
			if (r.Action != "create" && r.Action != "update" && r.Action != "retain" && r.Action != "adopt") || (r.UID != "" && r.UID != uid) || !deploymentplan.Matches(r.Desired, current) {
				return deploymentplan.Resource{}, bad
			}
			return r, nil
		}
	}
	return deploymentplan.Resource{}, bad
}
func (m *isolatedDeploymentRuntime) admission(current deploymentplan.Object) (isolatedDeploymentAdmission, error) {
	var out isolatedDeploymentAdmission
	bad := errors.New("native rollout requires its original pending frozen child and owner")
	checkpoint, err := inspectCreateRecoveryCheckpoint(m.c.cfg, m.c.store)
	if err != nil {
		return out, bad
	}
	original, config, err := loadEnvironmentCreateAdmittedGeneration(m.c.store, checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256)
	if err != nil || config != deploymentplan.Digest(m.c.cfg) || original.ConfigurationSHA256 != config || original.Stack != m.c.cfg.Values["CLOUD_STACK_NAME"] || !original.OpenBaoFirst {
		return out, bad
	}
	if err := m.rememberNativeBootstrapParent(checkpoint); err != nil {
		return out, err
	}
	execution := &environmentCreateExecution{Store: m.c.store, owner: checkpoint.Owner, Journal: checkpoint.Journal}
	for i := len(checkpoint.Journal.Entries) - 1; i >= 0; i-- {
		entry := checkpoint.Journal.Entries[i]
		if !strings.HasPrefix(entry.Key, "kubernetes/") || (entry.State != "pending" && entry.State != "allocated") || len(entry.Receipt) != 0 {
			continue
		}
		plan, journal, err := originalCreateChildAtIntent(m.c.store, execution, entry)
		if err != nil || plan.Environment != original.Environment || plan.Stack != original.Stack || plan.ConfigurationSHA256 != original.ConfigurationSHA256 || plan.ReleaseSHA256 != deploymentplan.Digest(original.Release) || plan.CreateParentSHA256 != "" && plan.CreateParentSHA256 != checkpoint.Journal.PlanSHA256 {
			continue
		}
		resource, err := isolatedNativeWrittenDeployment(plan, journal, current)
		if err != nil {
			continue
		}
		if err := isolatedNativeDeploymentContract(current, original.Release); err != nil {
			return out, err
		}
		return isolatedDeploymentAdmission{Parent: checkpoint.Journal.PlanSHA256, Child: plan.SHA256(), Stage: entry.Key, Resource: resource, Plan: plan, Journal: journal, Release: original.Release}, nil
	}
	return out, bad
}

func isolatedNativeRuntimeObject(object deploymentplan.Object) deploymentplan.Object {
	out := deploymentplan.Clone(object)
	delete(out, "status")
	meta := deploymentplan.Map(out["metadata"])
	for _, key := range []string{"resourceVersion", "generation", "managedFields", "creationTimestamp"} {
		delete(meta, key)
	}
	return out
}
func (m *isolatedDeploymentRuntime) load(kind, namespace, name string) (deploymentplan.Object, map[string]deploymentplan.Object, string, error) {
	bad := errors.New("original native Deployment inventory unavailable")
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	if (kind != "Deployment" && kind != "StatefulSet") || !valid.MatchString(namespace) || !valid.MatchString(name) || !strings.HasPrefix(namespace, m.c.cfg.Values["CLOUD_STACK_NAME"]+"-") {
		return nil, nil, "", bad
	}
	objects := map[string]deploymentplan.Object{}
	load := func(kind, ns, name string) (deploymentplan.Object, error) {
		if !valid.MatchString(name) {
			return nil, bad
		}
		id := kind + "/" + ns + "/" + name
		if objects[id] != nil {
			return objects[id], nil
		}
		var o deploymentplan.Object
		if readExecutionJSON(filepath.Join(m.c.objects, kind+"_"+ns+"_"+name+".json"), &o) != nil || deploymentplan.ID(o) != id || deploymentplan.String(deploymentplan.Map(o["metadata"])["uid"]) == "" || deploymentplan.Map(o["metadata"])["deletionTimestamp"] != nil {
			return nil, bad
		}
		objects[id] = o
		return o, nil
	}
	object, err := load(kind, namespace, name)
	if err != nil {
		return nil, nil, "", bad
	}
	if deploymentplan.Map(deploymentplan.Map(object["metadata"])["labels"])["rtk.realtek.com/stack"] != m.c.cfg.Values["CLOUD_STACK_NAME"] {
		return nil, nil, "", bad
	}
	if _, err := load("Namespace", "", namespace); err != nil {
		return nil, nil, "", bad
	}
	pod := environmentPKIPod(object)
	if account := deploymentplan.String(pod["serviceAccountName"]); account != "" {
		if _, err := load("ServiceAccount", namespace, account); err != nil {
			return nil, nil, "", bad
		}
	}
	for _, raw := range append(certIssuerObjectList(pod["initContainers"]), certIssuerObjectList(pod["containers"])...) {
		container := deploymentplan.Map(raw)
		for _, raw := range certIssuerObjectList(container["envFrom"]) {
			ref := deploymentplan.Map(deploymentplan.Map(raw)["secretRef"])
			if _, err := load("Secret", namespace, deploymentplan.String(ref["name"])); err != nil {
				return nil, nil, "", bad
			}
		}
		for _, raw := range certIssuerObjectList(container["env"]) {
			ref := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(raw)["valueFrom"])["secretKeyRef"])
			if len(ref) > 0 {
				if _, err := load("Secret", namespace, deploymentplan.String(ref["name"])); err != nil {
					return nil, nil, "", bad
				}
			}
		}
	}
	volumes := append([]any(nil), certIssuerObjectList(pod["volumes"])...)
	if kind == "StatefulSet" {
		for _, raw := range certIssuerObjectList(deploymentplan.Map(object["spec"])["volumeClaimTemplates"]) {
			n := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
			volumes = append(volumes, deploymentplan.Object{"name": n, "persistentVolumeClaim": deploymentplan.Object{"claimName": n + "-" + name + "-0"}})
		}
	}
	for _, raw := range volumes {
		v := deploymentplan.Map(raw)
		if ref := deploymentplan.Map(v["secret"]); len(ref) > 0 {
			if _, err := load("Secret", namespace, deploymentplan.String(ref["secretName"])); err != nil {
				return nil, nil, "", bad
			}
		} else if ref := deploymentplan.Map(v["configMap"]); len(ref) > 0 {
			if _, err := load("ConfigMap", namespace, deploymentplan.String(ref["name"])); err != nil {
				return nil, nil, "", bad
			}
		} else if ref := deploymentplan.Map(v["persistentVolumeClaim"]); len(ref) > 0 {
			claim, err := load("PersistentVolumeClaim", namespace, deploymentplan.String(ref["claimName"]))
			if err != nil {
				return nil, nil, "", bad
			}
			if _, err := load("PersistentVolume", "", deploymentplan.String(deploymentplan.Map(claim["spec"])["volumeName"])); err != nil {
				return nil, nil, "", bad
			}
		} else if v["projected"] == nil && v["emptyDir"] == nil {
			return nil, nil, "", bad
		}
	}
	normalized := map[string]deploymentplan.Object{}
	for id, object := range objects {
		normalized[id] = isolatedNativeRuntimeObject(object)
	}
	return object, objects, deploymentplan.Digest(normalized), nil
}
func (m *isolatedDeploymentRuntime) unchanged(g *isolatedDeploymentGeneration) bool {
	parts := strings.Split(g.ID, "/")
	_, _, snapshot, err := m.load(parts[0], parts[1], parts[2])
	return err == nil && snapshot == g.Snapshot
}

// Downward-API values refer to this actual isolated Pod and its captured UID.
// Expansion follows the rendered envFrom/explicit order.
func isolatedDeploymentEnvironment(container deploymentplan.Object, namespace, podName, podIP string, objects map[string]deploymentplan.Object, podUID ...string) (map[string]string, error) {
	if len(podUID) > 1 {
		return nil, errors.New("one original native Pod UID required")
	}
	prepared := deploymentplan.Clone(container)
	prepared["env"] = []any{}
	known, err := isolatedRenderedContainerEnvironment(prepared, namespace, objects)
	if err != nil {
		return nil, err
	}
	var entries []any
	expand := regexp.MustCompile(`\$\(([A-Za-z_][A-Za-z0-9_]*)\)`)
	for _, raw := range certIssuerObjectList(container["env"]) {
		item := isolatedNormalizeEnvItem(raw)
		name := deploymentplan.String(item["name"])
		value, direct := item["value"].(string)
		if !direct {
			from := deploymentplan.Map(item["valueFrom"])
			if field := deploymentplan.Map(from["fieldRef"]); len(field) > 0 {
				if len(from) != 1 || len(field) > 2 || field["apiVersion"] != nil && field["apiVersion"] != "v1" {
					return nil, errors.New("native downward API field unsupported")
				}
				switch field["fieldPath"] {
				case "metadata.name":
					value = podName
				case "metadata.namespace":
					value = namespace
				case "metadata.uid":
					if len(podUID) != 1 || podUID[0] == "" {
						return nil, errors.New("captured original native Pod UID unavailable")
					}
					value = podUID[0]
				case "status.podIP":
					value = podIP
				default:
					return nil, errors.New("native downward API field unsupported")
				}
				item = deploymentplan.Object{"name": name, "value": value}
			} else {
				single := deploymentplan.Clone(container)
				single["envFrom"] = []any{}
				single["env"] = []any{item}
				resolved, err := isolatedRenderedContainerEnvironment(single, namespace, objects)
				if err != nil {
					return nil, err
				}
				value = resolved[name]
			}
		} else {
			missing := false
			value = expand.ReplaceAllStringFunc(value, func(match string) string {
				key := match[2 : len(match)-1]
				v, ok := known[key]
				if !ok {
					missing = true
				}
				return v
			})
			if missing {
				return nil, errors.New("native environment expansion references an absent value")
			}
			item["value"] = value
		}
		known[name] = value
		entries = append(entries, item)
	}
	prepared["env"] = entries
	return isolatedRenderedContainerEnvironment(prepared, namespace, objects)
}

func isolatedNativeKubernetesExpansion(value string, values map[string]string) string {
	var out strings.Builder
	for i := 0; i < len(value); {
		if value[i] != '$' || i+1 >= len(value) {
			out.WriteByte(value[i])
			i++
			continue
		}
		if value[i+1] == '$' {
			out.WriteByte('$')
			i += 2
			continue
		}
		if value[i+1] == '(' {
			if end := strings.IndexByte(value[i+2:], ')'); end >= 0 {
				end += i + 2
				key := value[i+2 : end]
				if replacement, ok := values[key]; ok {
					out.WriteString(replacement)
				} else {
					out.WriteString(value[i : end+1])
				}
				i = end + 1
				continue
			}
		}
		out.WriteByte(value[i])
		i++
	}
	return out.String()
}
func (m *isolatedDeploymentRuntime) inspectSandbox(ctx context.Context, g *isolatedDeploymentGeneration) error {
	return m.inspectSandboxState(ctx, g, true)
}

func (m *isolatedDeploymentRuntime) inspectSandboxState(ctx context.Context, g *isolatedDeploymentGeneration, running bool) error {
	bad := errors.New("native Pod network namespace owner changed")
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(g.Sandbox) {
		return bad
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.deployment")}},{{json (index .Config.Labels "rtk.test.template")}},{{json .HostConfig.NetworkMode}}]`
	raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", format, g.Sandbox).Output()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("native sandbox inspection: %w", err)
	}
	var actual []any
	if json.Unmarshal(raw, &actual) != nil || len(actual) != 8 || actual[0] != g.Sandbox || actual[1] != isolatedPKINativeConfig || actual[2] != isolatedPKINativeImage || actual[3] != running || actual[4] != m.c.foundationOwner || actual[5] != g.UID || actual[6] != g.Template || actual[7] != m.c.foundationNetwork {
		return bad
	}
	return nil
}

// Observe the exact original container without treating an already-exited
// process as foreign. Identity, selected image, start time, owner and network
// must still match; callers must never treat a stopped process as ready.
func (m *isolatedDeploymentRuntime) inspectContainerState(ctx context.Context, g *isolatedDeploymentGeneration, container isolatedDeploymentContainer) (bool, int, error) {
	bad := errors.New("original native container observation changed")
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(container.ID) || g.Sandbox == "" {
		return false, 0, bad
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.StartedAt}},{{json .State.ExitCode}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.deployment")}},{{json (index .Config.Labels "rtk.test.template")}},{{json .HostConfig.NetworkMode}}]`
	raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", format, container.ID).Output()
	if err != nil {
		if ctx.Err() != nil {
			return false, 0, ctx.Err()
		}
		return false, 0, fmt.Errorf("native container inspection: %w", err)
	}
	var actual []any
	if json.Unmarshal(raw, &actual) != nil || len(actual) != 10 || actual[0] != container.ID || actual[1] != container.ImageID || actual[2] != container.Image || actual[4] != container.StartedAt || actual[6] != m.c.foundationOwner || actual[7] != g.UID || actual[8] != g.Template || actual[9] != "container:"+g.Sandbox {
		return false, 0, bad
	}
	running, ok := actual[3].(bool)
	code, valid := actual[5].(float64)
	if !ok || !valid || code < 0 || code > 255 || code != float64(int(code)) {
		return false, 0, bad
	}
	return running, int(code), nil
}

func (m *isolatedDeploymentRuntime) inspectContainer(ctx context.Context, g *isolatedDeploymentGeneration, container isolatedDeploymentContainer, running bool) error {
	actualRunning, code, err := m.inspectContainerState(ctx, g, container)
	if err != nil {
		return err
	}
	if actualRunning != running || !running && code != container.ExitCode {
		return errors.New("original native container observation changed")
	}
	return nil
}

func (m *isolatedDeploymentRuntime) imageConfig(ctx context.Context, image string) (string, error) {
	raw, err := exec.CommandContext(ctx, m.docker, "image", "inspect", "--format", `[{{json .Id}},{{json .Os}},{{json .Architecture}},{{json .RepoDigests}}]`, image).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 4 || !deploymentImageDigestPattern.MatchString(deploymentplan.String(actual[0])) || actual[1] != "linux" || actual[2] != "amd64" {
		return "", errors.New("selected native platform image unavailable")
	}
	if image == isolatedPKINativeImage && actual[0] != isolatedPKINativeConfig || image == isolatedAccountNativeImage && actual[0] != isolatedAccountNativeConfig {
		return "", errors.New("selected native image config changed")
	}
	selected := strings.Split(image, "@")
	if len(selected) != 2 {
		return "", errors.New("selected native image is not immutable")
	}
	repository := environmentImageRepository(image)
	bound := false
	for _, value := range certIssuerObjectList(actual[3]) {
		reference, ok := value.(string)
		_, digest, immutable := strings.Cut(reference, "@")
		if ok && immutable && environmentImageRepository(reference) == repository && digest == selected[1] {
			bound = true
		}
	}
	if !bound {
		return "", fmt.Errorf("selected native image digest binding unavailable for %s", image)
	}
	return deploymentplan.String(actual[0]), nil
}
func isolatedDeploymentProgram(container deploymentplan.Object) ([]string, error) {
	command := certIssuerObjectList(container["command"])
	args := certIssuerObjectList(container["args"])
	var program []string
	for _, raw := range append(command, args...) {
		value, ok := raw.(string)
		if !ok || strings.ContainsRune(value, '\x00') {
			return nil, errors.New("native container command unavailable")
		}
		program = append(program, value)
	}
	if len(command) > 0 && (len(program) == 0 || !strings.HasPrefix(program[0], "/")) {
		return nil, errors.New("native container entrypoint unavailable")
	}
	return program, nil
}

// Inspect a stopped, networkless container when an immutable image has no
// shell. Numeric image users are resolved against that image's own passwd;
// ambiguous or absent users fail closed instead of guessing a group.
func (m *isolatedDeploymentRuntime) numericImageUser(ctx context.Context, image string) ([2]float64, error) {
	var result [2]float64
	bad := errors.New("native image numeric UID/GID unavailable")
	raw, err := exec.CommandContext(ctx, m.docker, "image", "inspect", "--format", "{{.Config.User}}", image).Output()
	if err != nil {
		return result, bad
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), ":")
	if len(parts) < 1 || len(parts) > 2 || parts[0] == "" {
		return result, bad
	}
	uid, err := strconv.ParseUint(parts[0], 10, 31)
	if err != nil {
		return result, bad
	}
	result[0] = float64(uid)
	if len(parts) == 2 {
		gid, err := strconv.ParseUint(parts[1], 10, 31)
		if err != nil {
			return result, bad
		}
		result[1] = float64(gid)
		return result, nil
	}
	if m.c == nil || m.c.foundationOwner == "" {
		return result, bad
	}
	id, err := exec.CommandContext(ctx, m.docker, "create", "--platform", "linux/amd64", "--pull=never", "--network", "none", "--read-only", "--label", "rtk.test.owner="+m.c.foundationOwner, image).Output()
	container := strings.TrimSpace(string(id))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(container) {
		return result, bad
	}
	defer func() { _ = exec.Command(m.docker, "rm", "--force", container).Run() }()
	archive, err := exec.CommandContext(ctx, m.docker, "cp", container+":/etc/passwd", "-").Output()
	if err != nil || len(archive) > 1<<20 {
		return result, bad
	}
	tr := tar.NewReader(bytes.NewReader(archive))
	h, err := tr.Next()
	if err != nil || h.Size < 0 || h.Size > 64<<10 || !h.FileInfo().Mode().IsRegular() {
		return result, bad
	}
	passwd, err := io.ReadAll(io.LimitReader(tr, 64<<10+1))
	if err != nil || len(passwd) > 64<<10 {
		return result, bad
	}
	found := false
	for _, line := range strings.Split(string(passwd), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) != 7 || fields[2] != parts[0] {
			continue
		}
		gid, err := strconv.ParseUint(fields[3], 10, 31)
		if err != nil || found {
			return result, bad
		}
		result[1], found = float64(gid), true
	}
	if !found {
		return result, bad
	}
	return result, nil
}

// Omitted Kubernetes user/group fields inherit the selected image user.
// Query that immutable image without environment, data mounts or network;
// never substitute a guessed UID for native Account workers.
func (m *isolatedDeploymentRuntime) resolvedSecurity(ctx context.Context, pod, container deploymentplan.Object) (deploymentplan.Object, deploymentplan.Object, error) {
	p, c := deploymentplan.Clone(pod), deploymentplan.Clone(container)
	ps, cs := deploymentplan.Map(p["securityContext"]), deploymentplan.Map(c["securityContext"])
	if ps == nil {
		ps = deploymentplan.Object{}
		p["securityContext"] = ps
	}
	if cs == nil {
		cs = deploymentplan.Object{}
		c["securityContext"] = cs
	}
	image := deploymentplan.String(container["image"])
	needImage := (ps["runAsUser"] == nil && cs["runAsUser"] == nil) || (ps["runAsGroup"] == nil && cs["runAsGroup"] == nil)
	if needImage {
		if m.imageUsers == nil {
			m.imageUsers = map[string][2]float64{}
		}
		user, known := m.imageUsers[image]
		if !known {
			if _, err := m.imageConfig(ctx, image); err != nil {
				return nil, nil, err
			}
			raw, err := exec.CommandContext(ctx, m.docker, "run", "--rm", "--platform", "linux/amd64", "--pull=never", "--label", "rtk.test.owner="+m.c.foundationOwner, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--entrypoint", "/bin/sh", image, "-ec", "id -u; id -g").Output()
			fields := strings.Fields(string(raw))
			if err != nil || len(fields) != 2 {
				user, err = m.numericImageUser(ctx, image)
				if err != nil {
					return nil, nil, errors.New("native image default UID/GID unavailable")
				}
			} else {
				for i, value := range fields {
					n, err := strconv.ParseUint(value, 10, 31)
					if err != nil {
						return nil, nil, errors.New("native image UID/GID invalid")
					}
					user[i] = float64(n)
				}
			}
			m.imageUsers[image] = user
		}
		if ps["runAsUser"] == nil && cs["runAsUser"] == nil {
			ps["runAsUser"] = user[0]
		}
		if ps["runAsGroup"] == nil && cs["runAsGroup"] == nil {
			ps["runAsGroup"] = user[1]
		}
	}
	if ps["runAsUser"] == nil {
		ps["runAsUser"] = cs["runAsUser"]
	}
	if ps["runAsGroup"] == nil {
		ps["runAsGroup"] = cs["runAsGroup"]
	}
	if ps["runAsNonRoot"] == nil && cs["runAsNonRoot"] == nil {
		uid, _ := ps["runAsUser"].(float64)
		ps["runAsNonRoot"] = uid != 0
	}
	// This adds no Docker option; the isolated engine already uses its default
	// seccomp profile when the rendered Pod leaves that field unspecified.
	if ps["seccompProfile"] == nil {
		ps["seccompProfile"] = deploymentplan.Object{"type": "RuntimeDefault"}
	}
	return p, c, nil
}

func (m *isolatedDeploymentRuntime) launchContainer(ctx context.Context, g *isolatedDeploymentGeneration, pod, container deploymentplan.Object, volumes map[string]isolatedNativeMountedVolume, init bool) (isolatedDeploymentContainer, error) {
	var out isolatedDeploymentContainer
	bad := func(stage string) (isolatedDeploymentContainer, error) {
		return out, errors.New("native Deployment container " + stage + " unavailable")
	}
	if !m.unchanged(g) {
		return bad("original-input")
	}
	image := deploymentplan.String(container["image"])
	imageID, err := m.imageConfig(ctx, image)
	if err != nil {
		return out, err
	}
	securityPod, prepared, err := m.resolvedSecurity(ctx, pod, container)
	if err != nil {
		return out, err
	}
	security, _, err := isolatedNativeJobSecurity(securityPod, prepared)
	if err != nil {
		return out, err
	}
	values, err := isolatedDeploymentEnvironment(container, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["namespace"]), g.PodName, g.PodIP, g.Inputs, g.PodUID)
	if err != nil {
		return out, err
	}
	env, err := os.CreateTemp(m.root, "native-env-")
	if err != nil {
		return bad("environment")
	}
	defer os.Remove(env.Name())
	if env.Chmod(0600) != nil {
		_ = env.Close()
		return bad("environment-mode")
	}
	for _, name := range sortedMapKeys(values) {
		if _, err := fmt.Fprintf(env, "%s=%s\n", name, values[name]); err != nil {
			_ = env.Close()
			return bad("environment-write")
		}
	}
	if env.Close() != nil {
		return bad("environment-close")
	}
	mounts, err := isolatedNativeContainerMountArgs(container, volumes)
	if err != nil {
		return out, err
	}
	platformMounts, err := isolatedNativeErlangExecutionMounts(ctx, m.docker, image, imageID, g.Projector)
	if err != nil {
		return out, err
	}
	if len(platformMounts) != 0 {
		for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
			if deploymentplan.Map(raw)["mountPath"] == "/opt/emqx/etc/vm.args" {
				return out, errors.New("original declared Erlang argument mount conflicts with isolated emulator adaptation")
			}
		}
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return bad("nonce")
	}
	name := "rtk-native-container-" + hex.EncodeToString(nonce[:])
	args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--name", name, "--label", "rtk.test.owner=" + m.c.foundationOwner, "--label", "rtk.test.deployment=" + g.UID, "--label", "rtk.test.template=" + g.Template, "--network", "container:" + g.Sandbox, "--env-file", env.Name()}
	if pod["shareProcessNamespace"] == true {
		args = append(args, "--pid", "container:"+g.Sandbox)
	}
	args = append(args, security...)
	args = append(args, mounts...)
	args = append(args, platformMounts...)
	program, err := isolatedDeploymentProgram(container)
	if err != nil {
		return out, err
	}
	command := certIssuerObjectList(container["command"])
	for i, value := range program {
		program[i] = isolatedNativeKubernetesExpansion(value, values)
	}
	g.Pending = append(g.Pending, name)
	if len(command) > 0 {
		args = append(args, "--entrypoint", program[0], image)
		args = append(args, program[1:]...)
	} else {
		args = append(args, image)
		args = append(args, program...)
	}
	launcher := exec.CommandContext(ctx, m.docker, args...)
	// Keep native Docker startup failures in the original private generation
	// log, including failures that happen before a container ID is returned.
	launcher.Stderr = g.Log
	raw, err := launcher.Output()
	id := strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
		return bad("launch")
	}
	out = isolatedDeploymentContainer{ID: id, Image: image, ImageID: imageID, Name: deploymentplan.String(container["name"]), Init: init}
	// Register the actual returned ID before further observation, so uncertain
	// outcomes remain cleanup-owned and are never replayed as a new launch.
	if init {
		g.Initializers[out.Name] = out
	} else {
		g.Containers[out.Name] = out
	}
	if init {
		raw, err = exec.CommandContext(ctx, m.docker, "wait", id).Output()
		if err != nil {
			return bad("initializer-outcome")
		}
		code, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			return bad("initializer-exit")
		}
		out.ExitCode = code
	}
	raw, err = exec.CommandContext(ctx, m.docker, "inspect", "--format", "{{.State.StartedAt}}", id).Output()
	if err != nil {
		return bad("started-at")
	}
	out.StartedAt = strings.TrimSpace(string(raw))
	if _, err := time.Parse(time.RFC3339Nano, out.StartedAt); err != nil {
		return bad("started-at")
	}
	if init {
		g.Initializers[out.Name] = out
	} else {
		g.Containers[out.Name] = out
	}
	if err := m.inspectContainer(ctx, g, out, !init); err != nil {
		return out, err
	}
	if init && out.ExitCode != 0 {
		return bad("initializer-failed")
	}
	return out, nil
}

func isolatedDeploymentProbePort(container, probe deploymentplan.Object) (int, error) {
	value := probe["port"]
	if number, ok := value.(float64); ok && number > 0 && number <= 65535 && number == float64(int(number)) {
		return int(number), nil
	}
	name := deploymentplan.String(value)
	for _, raw := range certIssuerObjectList(container["ports"]) {
		p := deploymentplan.Map(raw)
		if p["name"] == name {
			number, ok := p["containerPort"].(float64)
			if ok && number > 0 && number <= 65535 && number == float64(int(number)) {
				return int(number), nil
			}
		}
	}
	return 0, errors.New("native readiness probe port unavailable")
}

var errIsolatedNativeProbeNotReady = errors.New("native declared readiness probe failed")
var errIsolatedNativeProcessNotReady = errors.New("native original Pod processes are not ready")

// Keep only fixed classifications; probe output can include private data.
type isolatedNativeProbeFailure struct{ reason string }

func (e *isolatedNativeProbeFailure) Error() string { return errIsolatedNativeProbeNotReady.Error() }
func (e *isolatedNativeProbeFailure) Unwrap() error { return errIsolatedNativeProbeNotReady }

// Snapshot original generation data while holding m.mu. Network probes and
// native process inspection can run concurrently on this detached copy.
func isolatedNativeGenerationSnapshot(g *isolatedDeploymentGeneration) isolatedDeploymentGeneration {
	copy := *g
	copy.Object = deploymentplan.Clone(g.Object)
	if g.Inputs != nil {
		copy.Inputs = make(map[string]deploymentplan.Object, len(g.Inputs))
		for id, input := range g.Inputs {
			copy.Inputs[id] = deploymentplan.Clone(input)
		}
	}
	copy.Containers = maps.Clone(g.Containers)
	copy.Initializers = maps.Clone(g.Initializers)
	copy.Targets = maps.Clone(g.Targets)
	return copy
}

func (m *isolatedDeploymentRuntime) sameNativeGeneration(g *isolatedDeploymentGeneration, copy *isolatedDeploymentGeneration) bool {
	return m.active[copy.ID] == g && g.ID == copy.ID && g.UID == copy.UID && g.Snapshot == copy.Snapshot && g.Template == copy.Template && g.Child == copy.Child && g.Sandbox == copy.Sandbox && g.PodIP == copy.PodIP && g.PodName == copy.PodName && g.PodUID == copy.PodUID && g.ReplicaName == copy.ReplicaName && g.ReplicaUID == copy.ReplicaUID && g.Attempted == copy.Attempted && g.RestartPublication == copy.RestartPublication && reflect.DeepEqual(g.Object, copy.Object) && reflect.DeepEqual(g.Inputs, copy.Inputs) && reflect.DeepEqual(g.Containers, copy.Containers) && reflect.DeepEqual(g.Initializers, copy.Initializers) && reflect.DeepEqual(g.Targets, copy.Targets)
}

// Caller holds m.mu. Probe without monopolizing the manager; services may need
// it to resolve dependencies. Recheck the generation after reacquiring it.
func (m *isolatedDeploymentRuntime) probeAllowNativeBridge(ctx context.Context, g *isolatedDeploymentGeneration, container, probe deploymentplan.Object) error {
	if len(probe) == 0 {
		return nil
	}
	copy := isolatedNativeGenerationSnapshot(g)
	containerCopy, probeCopy := deploymentplan.Clone(container), deploymentplan.Clone(probe)
	m.mu.Unlock()
	err := m.probe(ctx, &copy, containerCopy, probeCopy)
	processError := m.verifyNativeRunningProcesses(ctx, &copy)
	m.mu.Lock()
	if !m.sameNativeGeneration(g, &copy) {
		return errIsolatedNativeGenerationChanged
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if processError != nil {
		return processError
	}
	return err
}

func (m *isolatedDeploymentRuntime) probe(ctx context.Context, g *isolatedDeploymentGeneration, container, probe deploymentplan.Object) error {
	bad := errIsolatedNativeProbeNotReady
	if len(probe) == 0 {
		return nil
	}
	if command := deploymentplan.Map(probe["exec"]); len(command) > 0 {
		argv := []string{}
		for _, raw := range certIssuerObjectList(command["command"]) {
			s, ok := raw.(string)
			if !ok || s == "" {
				return bad
			}
			argv = append(argv, s)
		}
		actual := g.Containers[deploymentplan.String(container["name"])]
		_, code, err := executeIsolatedOwnedContainer(ctx, m.docker, m.root, m.c.foundationOwner, "container:"+g.Sandbox, actual.ID, argv, nil)
		if err != nil || code != 0 {
			return bad
		}
		return nil
	}
	target := deploymentplan.Map(probe["tcpSocket"])
	httpGet := deploymentplan.Map(probe["httpGet"])
	if len(target) == 0 {
		target = httpGet
	}
	if len(target) == 0 || target["host"] != nil {
		return bad
	}
	port, err := isolatedDeploymentProbePort(container, target)
	if err != nil {
		return bad
	}
	address := g.Targets[port]
	if address == "" {
		if len(httpGet) == 0 {
			return &isolatedNativeProbeFailure{reason: "declared TCP target unavailable"}
		}
		return &isolatedNativeProbeFailure{reason: "declared HTTP target unavailable"}
	}
	if len(httpGet) == 0 {
		if err := probeIsolatedNativeTCP(ctx, m.docker, m.c.foundationOwner, g.Sandbox, port, func(ctx context.Context) error { return m.inspectSandbox(ctx, g) }); err != nil {
			if err.Error() == "original isolated native TCP port unavailable" {
				return &isolatedNativeProbeFailure{reason: "declared TCP connection failed"}
			}
			return &isolatedNativeProbeFailure{reason: "declared TCP owner or transport unavailable"}
		}
		return nil
	}
	scheme := deploymentplan.String(httpGet["scheme"])
	if scheme == "" {
		scheme = "HTTP"
	}
	if scheme != "HTTP" && scheme != "HTTPS" {
		return bad
	}
	requestPath := deploymentplan.String(httpGet["path"])
	if requestPath == "" {
		requestPath = "/"
	}
	if !strings.HasPrefix(requestPath, "/") || strings.HasPrefix(requestPath, "//") || strings.ContainsAny(requestPath, "\r\n") {
		return bad
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	// Kubernetes HTTPS HTTPGet probes intentionally do not validate the serving
	// certificate. Native application transports retain their own TLS policy.
	if scheme == "HTTPS" {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.ToLower(scheme)+"://"+address+requestPath, nil)
	if err != nil {
		return bad
	}
	for _, raw := range certIssuerObjectList(httpGet["httpHeaders"]) {
		h := deploymentplan.Map(raw)
		name, value := deploymentplan.String(h["name"]), deploymentplan.String(h["value"])
		if name == "" || strings.ContainsAny(name+value, "\r\n") {
			return bad
		}
		request.Header.Add(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return bad
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 400 {
		return bad
	}
	return nil
}

func (m *isolatedDeploymentRuntime) ready(ctx context.Context, g *isolatedDeploymentGeneration) error {
	if !m.unchanged(g) {
		if _, err := m.refreshCustodyTransportProjection(ctx, g); err != nil {
			return err
		}
	}
	if !m.unchanged(g) {
		return errors.New("native original resource snapshot changed")
	}
	if err := m.verifyNativeRunningProcesses(ctx, g); err != nil {
		return err
	}
	for _, raw := range certIssuerObjectList(environmentPKIPod(g.Object)["containers"]) {
		container := deploymentplan.Map(raw)
		for _, field := range []string{"startupProbe", "readinessProbe"} {
			if err := m.probeAllowNativeBridge(ctx, g, container, deploymentplan.Map(container[field])); err != nil {
				return err
			}
		}
	}
	return nil
}

// Distinguish an observed stopped original from lost/foreign identity or an
// inspection failure. Only the former is a retryable readiness observation.
func (m *isolatedDeploymentRuntime) verifyNativeRunningProcesses(ctx context.Context, g *isolatedDeploymentGeneration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.Sandbox == "" || len(g.Containers) != len(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])) {
		return errIsolatedNativeProcessNotReady
	}
	if err := m.inspectSandbox(ctx, g); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if m.inspectSandboxState(ctx, g, false) == nil {
			return errIsolatedNativeProcessNotReady
		}
		return err
	}
	for _, raw := range certIssuerObjectList(environmentPKIPod(g.Object)["containers"]) {
		declared := deploymentplan.Map(raw)
		name := deploymentplan.String(declared["name"])
		actual, ok := g.Containers[name]
		if !ok || actual.Name != name || actual.Image != declared["image"] || actual.Init {
			return errors.New("original native container binding changed")
		}
		running, _, err := m.inspectContainerState(ctx, g, actual)
		if err != nil {
			return err
		}
		if !running {
			return errIsolatedNativeProcessNotReady
		}
	}
	return nil
}

func (m *isolatedDeploymentRuntime) aliases(object deploymentplan.Object) ([]string, error) {
	meta := deploymentplan.Map(object["metadata"])
	ns, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
	names := map[string]bool{name: true}
	labels := deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"])["metadata"])["labels"])
	files, err := filepath.Glob(filepath.Join(m.c.objects, "Service_"+ns+"_*.json"))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		var service deploymentplan.Object
		if readExecutionJSON(file, &service) != nil {
			return nil, errors.New("selected native Service inventory unavailable")
		}
		selector := deploymentplan.Map(deploymentplan.Map(service["spec"])["selector"])
		if len(selector) == 0 {
			continue
		}
		matches := true
		for key, value := range selector {
			if labels[key] != value {
				matches = false
			}
		}
		if matches {
			names[deploymentplan.String(deploymentplan.Map(service["metadata"])["name"])] = true
		}
	}
	var aliases []string
	for name := range names {
		aliases = append(aliases, name+"."+ns+".svc", name+"."+ns+".svc.cluster.local")
	}
	sort.Strings(aliases)
	return aliases, nil
}

// The caller holds m.mu. A projected volume writer can need the same API as
// other workloads, so perform the slow preparation without the shared lock.
// The in-flight generation cannot be observed or replaced until it finishes.
func (m *isolatedDeploymentRuntime) prepareIsolatedNativeVolumesWithoutObservationLock(g *isolatedDeploymentGeneration, prepare func() error) error {
	if g == nil || m.active[g.ID] != g || g.Preparing != nil || prepare == nil {
		return errors.New("original native volume preparation unavailable")
	}
	done := make(chan struct{})
	g.Preparing = done
	m.mu.Unlock()
	err := prepare()
	m.mu.Lock()
	valid := !m.closed && m.active[g.ID] == g && g.Preparing == done && m.unchanged(g)
	g.Preparing = nil
	close(done)
	if !valid {
		return errors.New("original native generation changed during volume preparation")
	}
	return err
}

// launch is safe for callers that do not already hold the observation lock.
func (m *isolatedDeploymentRuntime) launch(ctx context.Context, g *isolatedDeploymentGeneration, admission isolatedDeploymentAdmission) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("isolated native runtime is closed")
	}
	return m.launchLocked(ctx, g, admission)
}

// launchLocked is called only with m.mu held.
func (m *isolatedDeploymentRuntime) launchLocked(ctx context.Context, g *isolatedDeploymentGeneration, admission isolatedDeploymentAdmission) error {
	bad := func(stage string) error { return errors.New("native Deployment generation " + stage + " unavailable") }
	g.Attempted = true
	log, err := os.OpenFile(filepath.Join(m.root, "generation-"+g.UID+"-"+g.Snapshot[:16]+".log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return bad("private-log")
	}
	g.Log = log
	pod := deploymentplan.Clone(environmentPKIPod(g.Object))
	hostname, err := isolatedNativePodHostname(g.PodName, pod)
	if err != nil {
		return err
	}
	if g.Object["kind"] == "StatefulSet" {
		for _, raw := range certIssuerObjectList(deploymentplan.Map(g.Object["spec"])["volumeClaimTemplates"]) {
			name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
			pod["volumes"] = append(certIssuerObjectList(pod["volumes"]), deploymentplan.Object{"name": name, "persistentVolumeClaim": deploymentplan.Object{"claimName": name + "-" + deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"]) + "-0"}})
		}
	}
	first := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
	projectionImage := deploymentplan.String(first["image"])
	// The selected API image supplies only the tar/permission utility process.
	// Each actual application/init still runs its own frozen selected image.
	if admission.Release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference != isolatedPKINativeImage {
		return bad("selected-utility-image")
	}
	projectionImage = isolatedPKINativeImage
	g.Projector = &isolatedAccountRuntime{docker: m.docker, root: m.root, objects: m.c.objects, network: m.c.foundationNetwork, owner: m.c.foundationOwner, image: projectionImage}
	if !g.Projector.networkOwned(ctx) {
		return bad("network-owner")
	}
	volumePod, volumePrimary, err := m.resolvedSecurity(ctx, pod, first)
	if err != nil {
		return err
	}
	volumeContainers := append([]any(nil), certIssuerObjectList(volumePod["containers"])...)
	volumeContainers[0] = volumePrimary
	volumePod["containers"] = volumeContainers
	var volumes map[string]isolatedNativeMountedVolume
	var inputs map[string]deploymentplan.Object
	pvcRoots := maps.Clone(m.pvcRoots)
	originalInputs := maps.Clone(g.Inputs)
	err = m.prepareIsolatedNativeVolumesWithoutObservationLock(g, func() error {
		var err error
		volumes, inputs, err = prepareIsolatedNativePodVolumes(ctx, m.c, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["namespace"]), volumePod, originalInputs, pvcRoots, g.Projector, log)
		return err
	})
	if err != nil {
		return err
	}
	g.Inputs = inputs
	aliases, err := m.aliases(g.Object)
	if err != nil {
		return err
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return bad("nonce")
	}
	infraName := "rtk-native-pod-" + hex.EncodeToString(nonce[:])
	g.Pending = append(g.Pending, infraName)
	args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--name", infraName, "--label", "rtk.test.owner=" + m.c.foundationOwner, "--label", "rtk.test.deployment=" + g.UID, "--label", "rtk.test.template=" + g.Template, "--label", "rtk.test.infrastructure=true", "--network", m.c.foundationNetwork, "--hostname", hostname, "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
	for _, alias := range aliases {
		args = append(args, "--network-alias", alias)
	}
	ports := map[int]bool{}
	for _, raw := range certIssuerObjectList(pod["containers"]) {
		container := deploymentplan.Map(raw)
		for _, raw := range certIssuerObjectList(container["ports"]) {
			port := deploymentplan.Map(raw)
			protocol := deploymentplan.String(port["protocol"])
			if protocol != "" && protocol != "TCP" {
				continue
			}
			number, ok := port["containerPort"].(float64)
			if !ok || number <= 0 || number > 65535 || number != float64(int(number)) {
				return bad("container-port")
			}
			ports[int(number)] = true
		}
		for _, field := range []string{"startupProbe", "readinessProbe"} {
			probe := deploymentplan.Map(container[field])
			target := deploymentplan.Map(probe["tcpSocket"])
			if len(target) == 0 {
				target = deploymentplan.Map(probe["httpGet"])
			}
			if len(target) > 0 {
				port, err := isolatedDeploymentProbePort(container, target)
				if err != nil {
					return err
				}
				ports[port] = true
			}
		}
		if container["image"] == isolatedAccountNativeImage {
			ports[8080] = true
		}
	}
	args = append(args, "--entrypoint", "/bin/sh", isolatedPKINativeImage, "-ec", "exec sleep infinity")
	if !m.unchanged(g) {
		return bad("changed-before-network")
	}
	infra := exec.CommandContext(ctx, m.docker, args...)
	infra.Stderr = g.Log
	raw, err := infra.Output()
	g.Sandbox = strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(g.Sandbox) {
		return bad("pod-network")
	}
	raw, err = exec.CommandContext(ctx, m.docker, "inspect", "--format", `[{{json .State.Running}},{{json (index .Config.Labels "rtk.test.owner")}},{{json .HostConfig.NetworkMode}},{{json .NetworkSettings.Ports}},{{json .NetworkSettings.Networks}}]`, g.Sandbox).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 5 || actual[0] != true || actual[1] != m.c.foundationOwner || actual[2] != m.c.foundationNetwork {
		return bad("pod-network-owner")
	}
	// Internal Pod networks are forwarded through actual retained namespace TCP,
	// not Docker host publication (which internal networks do not provide).
	transportCtx, cancel := context.WithCancel(context.Background())
	g.NativeCancel = cancel
	for port := range ports {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return bad("pod-native-listener")
		}
		g.NativeListeners = append(g.NativeListeners, listener)
		g.Targets[port] = listener.Addr().String()
		go func(port int) {
			_ = serveIsolatedNativeTCP(transportCtx, listener, m.docker, m.c.foundationOwner, g.Sandbox, port, func(ctx context.Context) error { return m.inspectSandbox(ctx, g) })
		}(port)
	}
	networks := deploymentplan.Map(actual[4])
	if len(networks) != 1 {
		return bad("pod-network-inventory")
	}
	for _, value := range networks {
		g.PodIP = deploymentplan.String(deploymentplan.Map(value)["IPAddress"])
	}
	if net.ParseIP(g.PodIP) == nil {
		return bad("pod-network-ip")
	}
	for _, raw := range certIssuerObjectList(pod["initContainers"]) {
		if _, err := m.launchContainer(ctx, g, pod, deploymentplan.Map(raw), volumes, true); err != nil {
			return err
		}
	}
	for _, raw := range certIssuerObjectList(pod["containers"]) {
		if _, err := m.launchContainer(ctx, g, pod, deploymentplan.Map(raw), volumes, false); err != nil {
			return err
		}
	}
	return nil
}

// Frozen baselines use the compiler's API-default projection. Compare both
// exact Pod bodies through that same projection, without permitting extra or
// changed fields. Owner and process identity remain fenced at each caller.
func isolatedNativePodSpecsEqual(expected, observed deploymentplan.Object) bool {
	project := func(spec deploymentplan.Object) any {
		return deploymentplan.Projection(deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "spec": spec})["spec"]
	}
	return deploymentplan.Digest(project(expected)) == deploymentplan.Digest(project(observed))
}

func (m *isolatedDeploymentRuntime) initialHandoff(ctx context.Context, object deploymentplan.Object, r deploymentplan.Resource) error {
	meta := deploymentplan.Map(object["metadata"])
	name := deploymentplan.String(meta["name"])
	uid := deploymentplan.String(meta["uid"])
	if name == "openbao" && m.c.rpc != nil && m.c.rpc.container != "" {
		return errors.New("original native OpenBao requires its explicit OnDelete owner handoff; a second process is forbidden")
	}
	var source *isolatedAccountRuntime
	var verify func(context.Context) error
	if name == "account-manager" && m.initialAccount != nil {
		source = m.initialAccount
		verify = source.inspect
	} else if initial := m.initialPKI[name]; initial != nil {
		source = initial.isolatedAccountRuntime
		verify = initial.inspect
	}
	if source == nil || source.container == "" {
		return nil
	}
	if r.Action != "update" || r.UID != uid || source.deploymentUID != uid || r.Baseline == nil || verify(ctx) != nil {
		return errors.New("initial native process cannot hand off to an unbound replacement")
	}
	namespace := deploymentplan.String(meta["namespace"])
	podName := name + "-isolated-0"
	var pod deploymentplan.Object
	if readExecutionJSON(filepath.Join(m.c.objects, "Pod_"+namespace+"_"+podName+".json"), &pod) != nil || deploymentplan.Map(pod["metadata"])["uid"] != source.podUID || !isolatedNativePodSpecsEqual(environmentPKIPod(r.Baseline), deploymentplan.Map(pod["spec"])) {
		return errors.New("initial native Pod baseline changed before handoff")
	}
	found := false
	for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]) {
		status := deploymentplan.Map(raw)
		if status["containerID"] == "docker://"+source.container {
			found = true
		}
	}
	if !found {
		return errors.New("initial native Pod lost its exact process")
	}
	if exec.CommandContext(ctx, m.docker, "stop", "--time", "10", source.container).Run() != nil {
		return errors.New("initial native owner stop outcome unavailable")
	}
	source.mu.Lock()
	source.stopTokenProjections()
	holderErr := source.stopVolumeHolders(ctx)
	source.mu.Unlock()
	if holderErr != nil {
		return holderErr
	}
	containerName := deploymentplan.String(deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(pod["spec"])["containers"])[0])["name"])
	original := &isolatedDeploymentGeneration{ID: deploymentplan.ID(object), UID: uid, Object: r.Baseline, PodName: podName, PodUID: source.podUID, ReplicaName: name + "-isolated", ReplicaUID: source.replicaUID, Containers: map[string]isolatedDeploymentContainer{containerName: {ID: source.container, Image: source.image, ImageID: source.imageID, StartedAt: source.startedAt, Name: containerName}}, Initializers: map[string]isolatedDeploymentContainer{}}
	if err := m.retirePod(ctx, pod, original); err != nil {
		return err
	}
	// The original pointer remains registered with its original cleanup owner;
	// never replace its native identity or make its stale endpoint ready again.
	return nil
}

// The caller holds m.mu. Stop the exact old generation without monopolizing
// unrelated workload observations. Its active successor remains fenced until
// the original stop and ownership verification complete.
func (m *isolatedDeploymentRuntime) stopIsolatedNativeGenerationWithoutObservationLock(ctx context.Context, old *isolatedDeploymentGeneration, deleted bool) error {
	if old == nil {
		return errors.New("original native stop unavailable")
	}
	anchor := m.active[old.ID]
	if anchor == nil || anchor.Preparing != nil || anchor.UID != old.UID {
		return errors.New("original native stop owner unavailable")
	}
	done := make(chan struct{})
	anchor.Preparing = done
	m.mu.Unlock()
	err := m.stopGeneration(ctx, old, nil, deleted)
	m.mu.Lock()
	valid := !m.closed && m.active[old.ID] == anchor && anchor.Preparing == done
	if anchor != old {
		valid = valid && m.unchanged(anchor)
	}
	anchor.Preparing = nil
	close(done)
	if !valid {
		return errors.New("original native stop owner changed")
	}
	return err
}

func (m *isolatedDeploymentRuntime) stop(ctx context.Context, g *isolatedDeploymentGeneration) error {
	return m.stopWithRetirement(ctx, g, nil)
}

func (m *isolatedDeploymentRuntime) stopWithRetirement(ctx context.Context, g *isolatedDeploymentGeneration, retirement *isolatedDeploymentRetirement) error {
	return m.stopGeneration(ctx, g, retirement, false)
}

// The caller has already verified the exact conditional API deletion. Do not
// synthesize or retire a second Pod after the original no longer exists.
func (m *isolatedDeploymentRuntime) stopDeletedGeneration(ctx context.Context, g *isolatedDeploymentGeneration) error {
	return m.stopGeneration(ctx, g, nil, true)
}

func (m *isolatedDeploymentRuntime) stopGeneration(ctx context.Context, g *isolatedDeploymentGeneration, retirement *isolatedDeploymentRetirement, deleted bool) error {
	if deleted {
		parts := strings.Split(g.ID, "/")
		if len(parts) != 3 || g.PodName == "" {
			return errors.New("original deleted native Pod identity unavailable")
		}
		if _, err := os.Lstat(filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")); !os.IsNotExist(err) {
			return errors.New("actual original native Pod deletion is not observed")
		}
	}
	// Check every original owner before changing anything. A genuine exited
	// container may be retired with its observed exit code; unknown or foreign
	// containers remain terminal, and never become readiness evidence.
	running := map[string]bool{}
	for name, actual := range g.Containers {
		state, _, err := m.inspectContainerState(ctx, g, actual)
		if err != nil {
			return err
		}
		running[name] = state
	}
	if g.Sandbox != "" {
		if err := m.inspectSandbox(ctx, g); err != nil {
			return err
		}
	}
	if g.NativeCancel != nil {
		g.NativeCancel()
	}
	for _, listener := range g.NativeListeners {
		_ = listener.Close()
	}
	for name, actual := range g.Containers {
		if running[name] && exec.CommandContext(ctx, m.docker, "stop", "--time", "10", actual.ID).Run() != nil {
			return errors.New("original native generation stop outcome unavailable")
		}
	}
	if g.Projector != nil {
		g.Projector.mu.Lock()
		g.Projector.stopTokenProjections()
		holderErr := g.Projector.stopVolumeHolders(ctx)
		g.Projector.mu.Unlock()
		if holderErr != nil {
			return holderErr
		}
	}
	if g.Sandbox != "" {
		if err := m.inspectSandbox(ctx, g); err != nil {
			return err
		}
		if exec.CommandContext(ctx, m.docker, "stop", "--time", "5", g.Sandbox).Run() != nil || m.inspectSandboxState(ctx, g, false) != nil {
			return errors.New("original Pod namespace stop outcome unavailable")
		}
	}
	if g.PodName != "" && !deleted {
		parts := strings.Split(g.ID, "/")
		if len(parts) != 3 {
			return errors.New("original native Pod controller unavailable")
		}
		var pod deploymentplan.Object
		if readExecutionJSON(filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json"), &pod) != nil {
			return errors.New("original stopped native Pod observation unavailable")
		}
		if err := m.retirePodWithParent(ctx, pod, g, retirement); err != nil {
			return err
		}
	}
	return nil
}

// Model the ReplicaSet controller's retirement of this exact original Pod.
// Archive only actual stopped-container observations, then remove that same
// UID under the fake API lock. A terminal Pod is not left as a live replica.
func (m *isolatedDeploymentRuntime) retirePod(ctx context.Context, pod deploymentplan.Object, expected *isolatedDeploymentGeneration) error {
	return m.retirePodWithParent(ctx, pod, expected, nil)
}

func (m *isolatedDeploymentRuntime) retirePodWithParent(ctx context.Context, pod deploymentplan.Object, expected *isolatedDeploymentGeneration, retirement *isolatedDeploymentRetirement) error {
	bad := errors.New("original stopped native Pod retirement rejected")
	if m == nil || m.c == nil || expected == nil || !isolatedMigrationControllerRootValid(m.root) || !isolatedMigrationControllerRootValid(m.c.objects) || pod["kind"] != "Pod" {
		return bad
	}
	parts := strings.Split(expected.ID, "/")
	if len(parts) != 3 || (parts[0] != "Deployment" && parts[0] != "StatefulSet") {
		return bad
	}
	kind, namespace, name := parts[0], parts[1], parts[2]
	meta := deploymentplan.Map(pod["metadata"])
	valid := regexp.MustCompile(`^[A-Za-z0-9.-]+$`)
	if !strings.HasPrefix(namespace, m.c.cfg.Values["CLOUD_STACK_NAME"]+"-") || expected.UID == "" || !valid.MatchString(expected.PodUID) || !valid.MatchString(expected.PodName) || meta["uid"] != expected.PodUID || meta["name"] != expected.PodName || meta["namespace"] != namespace {
		return bad
	}
	wantedSpec := deploymentplan.Clone(environmentPKIPod(expected.Object))
	if kind == "StatefulSet" {
		for _, raw := range certIssuerObjectList(deploymentplan.Map(expected.Object["spec"])["volumeClaimTemplates"]) {
			n := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
			wantedSpec["volumes"] = append(certIssuerObjectList(wantedSpec["volumes"]), deploymentplan.Object{"name": n, "persistentVolumeClaim": deploymentplan.Object{"claimName": n + "-" + name + "-0"}})
		}
	}
	if deploymentplan.Digest(pod["spec"]) != deploymentplan.Digest(wantedSpec) {
		return bad
	}
	observed := deploymentplan.Clone(pod)
	observedStatus := deploymentplan.Map(observed["status"])
	if observedStatus == nil {
		return bad
	}
	network := m.c.foundationNetwork
	if expected.Sandbox != "" {
		network = "container:" + expected.Sandbox
	}
	seen := map[string]bool{}
	phase := "Succeeded"
	proof := map[string]any{}
	for _, group := range []struct {
		field, spec string
		expected    map[string]isolatedDeploymentContainer
	}{{"containerStatuses", "containers", expected.Containers}, {"initContainerStatuses", "initContainers", expected.Initializers}} {
		declared := certIssuerObjectList(wantedSpec[group.spec])
		if len(declared) != len(group.expected) {
			return bad
		}
		names := map[string]bool{}
		for _, raw := range declared {
			container := deploymentplan.Map(raw)
			name := deploymentplan.String(container["name"])
			actual, ok := group.expected[name]
			if name == "" || names[name] || !ok || actual.Image != container["image"] {
				return bad
			}
			names[name] = true
		}
		statuses := certIssuerObjectList(observedStatus[group.field])
		if len(statuses) != len(group.expected) || group.field == "containerStatuses" && len(statuses) == 0 {
			return bad
		}
		for _, raw := range statuses {
			status := deploymentplan.Map(raw)
			n := deploymentplan.String(status["name"])
			container, ok := group.expected[n]
			if !ok || container.Name != n || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(container.ID) || seen[container.ID] || status["containerID"] != "docker://"+container.ID || status["imageID"] != container.ImageID || status["image"] != container.Image {
				return bad
			}
			seen[container.ID] = true
			format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.StartedAt}},{{json .State.ExitCode}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.deployment")}},{{json (index .Config.Labels "rtk.test.template")}},{{json .HostConfig.NetworkMode}}]`
			actual, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", format, container.ID).Output()
			var fields []any
			if err != nil || json.Unmarshal(actual, &fields) != nil || len(fields) != 10 || fields[0] != container.ID || fields[1] != container.ImageID || fields[2] != container.Image || fields[3] != false || fields[4] != container.StartedAt || fields[6] != m.c.foundationOwner || fields[7] != expected.UID || deploymentplan.String(fields[8]) != expected.Template || fields[9] != network {
				return bad
			}
			code, ok := fields[5].(float64)
			if !ok || code < 0 || code != float64(int64(code)) {
				return bad
			}
			if code != 0 {
				phase = "Failed"
			}
			status["ready"], status["started"] = false, false
			status["state"] = deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": code}}
			proof[container.ID] = fields
		}
	}
	observedStatus["phase"], observedStatus["conditions"] = phase, []any{deploymentplan.Object{"type": "Ready", "status": "False"}}
	fd, err := syscall.Open(filepath.Join(m.c.objects, ".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return bad
	}
	lock := os.NewFile(uintptr(fd), "native Pod retirement")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_EX) != nil {
		return bad
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	path := filepath.Join(m.c.objects, "Pod_"+namespace+"_"+expected.PodName+".json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return bad
	}
	var current, controller deploymentplan.Object
	if readExecutionJSON(path, &current) != nil || deploymentplan.Map(current["metadata"])["uid"] != expected.PodUID || deploymentplan.Digest(current) != deploymentplan.Digest(pod) {
		return bad
	}
	if retirement != nil {
		if !m.deletedRetirementParent(expected, retirement) {
			return bad
		}
	} else if readExecutionJSON(filepath.Join(m.c.objects, kind+"_"+namespace+"_"+name+".json"), &controller) != nil || deploymentplan.Map(controller["metadata"])["uid"] != expected.UID {
		return bad
	}
	if kind == "Deployment" {
		var replica deploymentplan.Object
		if !valid.MatchString(expected.ReplicaName) || expected.ReplicaUID == "" || readExecutionJSON(filepath.Join(m.c.objects, "ReplicaSet_"+namespace+"_"+expected.ReplicaName+".json"), &replica) != nil || deploymentplan.Map(replica["metadata"])["uid"] != expected.ReplicaUID || !isolatedAccountControllerOwner(replica, "Deployment", name, expected.UID) || !isolatedAccountControllerOwner(current, "ReplicaSet", expected.ReplicaName, expected.ReplicaUID) {
			return bad
		}
	} else if !isolatedAccountControllerOwner(current, "StatefulSet", name, expected.UID) {
		return bad
	}
	archive := deploymentplan.Object{"schema": "rtk.test.retired-native-pod/v1", "controller": expected.ID, "controller_uid": expected.UID, "original": pod, "observed_stopped": observed, "native_containers": proof}
	body, err := json.Marshal(archive)
	if err != nil {
		return bad
	}
	file, err := os.OpenFile(filepath.Join(m.root, "retired-pod-"+expected.PodUID+".log.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return bad
	}
	_, writeErr := file.Write(body)
	syncErr := file.Sync()
	closeErr := file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return bad
	}
	return os.Remove(path)
}

var errIsolatedNativeGenerationChanged = errors.New("original native generation changed while awaiting readiness")

func (m *isolatedDeploymentRuntime) observe(ctx context.Context, kind, namespace, name string) error {
	if os.Getenv("RTK_TEST_LIFECYCLE_COMPLETE") == "1" && kind == "Deployment" && (name == "account-manager" || name == "factoryenroll") {
		stop := startIsolatedReadinessStallDiagnostic(m.root, 45*time.Second)
		defer stop()
	}
	m.mu.Lock()
	id := kind + "/" + namespace + "/" + name
	for m.active[id] != nil && m.active[id].Preparing != nil && !m.closed {
		done := m.active[id].Preparing
		m.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
		m.mu.Lock()
	}
	if m.closed {
		m.mu.Unlock()
		return errors.New("isolated native runtime is closed")
	}
	err := m.observeLocked(ctx, kind, namespace, name)
	generation := m.active[id]
	m.mu.Unlock()
	if err != nil || generation == nil {
		return err // Initial bootstrap actors retain their own native observation.
	}
	return waitIsolatedNativeRecordedReadiness(ctx, 250*time.Millisecond,
		func(ctx context.Context) error {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.active[id] != generation {
				return errIsolatedNativeGenerationChanged
			}
			if err := m.ready(ctx, generation); err != nil {
				if errors.Is(err, errIsolatedNativeProcessNotReady) {
					_ = m.recoverCurrentNativeProcesses(ctx, generation)
				}
				m.scheduleNativeReconcileWith(ctx, m.reconcileExitedNativeContainers)
				return err
			}
			return nil
		},
		func(ctx context.Context) error {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.active[id] != generation {
				return errIsolatedNativeGenerationChanged
			}
			return m.recordLocked(ctx, generation)
		})
}

// The caller holds m.mu only while qualifying or launching one admitted target.
// Readiness waiting runs outside the shared lock, with real probes rechecked.
func (m *isolatedDeploymentRuntime) observeLocked(ctx context.Context, kind, namespace, name string) error {
	object, inputs, snapshot, err := m.load(kind, namespace, name)
	if err != nil {
		return err
	}
	id := deploymentplan.ID(object)
	uid := deploymentplan.String(deploymentplan.Map(object["metadata"])["uid"])
	current := m.active[id]
	if current == nil && kind == "Deployment" {
		if initial := m.initialAccount; initial != nil && namespace == initial.namespace() && name == "account-manager" {
			if initial.container == "" {
				if _, err := m.admission(object); err != nil {
					return err
				}
				return initial.observe(ctx)
			}
			if _, _, original, err := initial.load(); err == nil && original == initial.original {
				return initial.observe(ctx)
			}
		}
		if initial := m.initialPKI[name]; initial != nil && namespace == initial.namespace() {
			if initial.container == "" {
				if _, err := m.admission(object); err != nil {
					return err
				}
				return initial.observe(ctx)
			}
			if _, _, original, err := initial.load(); err == nil && original == initial.original {
				return initial.observe(ctx)
			}
		}
	}
	if current != nil && current.UID != uid {
		return errors.New("original native Deployment UID changed")
	}
	if current != nil && current.Snapshot != snapshot {
		changed, err := m.refreshCustodyTransportProjection(ctx, current)
		if err != nil {
			return err
		}
		if changed {
			object, inputs, snapshot, err = m.load(kind, namespace, name)
			if err != nil {
				return err
			}
		}
	}
	if current == nil || current.Snapshot != snapshot {
		admission, err := m.admission(object)
		if err != nil {
			return err
		}
		if current != nil && (admission.Resource.Action != "update" || admission.Resource.UID != current.UID || admission.Resource.Baseline == nil || !isolatedNativePodSpecsEqual(environmentPKIPod(admission.Resource.Baseline), environmentPKIPod(current.Object))) {
			return errors.New("native generation replacement is outside its original frozen baseline")
		}
		template := deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"]))
		intent, err := os.OpenFile(filepath.Join(m.root, "intent-"+uid+"-"+snapshot), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return errors.New("native generation has an original uncertain launch intent")
		}
		_, writeErr := io.WriteString(intent, admission.Child+"\n"+snapshot+"\n")
		closeErr := intent.Close()
		if writeErr != nil || closeErr != nil {
			return errors.New("native generation launch intent unavailable")
		}
		fresh := &isolatedDeploymentGeneration{ID: id, UID: uid, Snapshot: snapshot, Template: template, Child: admission.Child, Object: object, Inputs: inputs, Containers: map[string]isolatedDeploymentContainer{}, Initializers: map[string]isolatedDeploymentContainer{}, Targets: map[int]string{}}
		fresh.PodUID, err = isolatedOpenBaoMockUUID()
		if err != nil {
			return err
		}
		fresh.ReplicaName = name + "-native-" + template[:12]
		if kind == "Deployment" && current != nil && current.Template == template {
			if err := m.reuseNativeReplica(current, fresh); err != nil {
				return err
			}
		} else {
			fresh.ReplicaUID, err = isolatedOpenBaoMockUUID()
			if err != nil {
				return err
			}
		}
		fresh.PodName = fresh.ReplicaName + "-0"
		if kind == "StatefulSet" {
			fresh.PodName = name + "-0"
		}
		// Retain the new attempt before stopping the original. A cancelled or unknown
		// outcome can only be re-observed, never silently re-executed.
		m.history = append(m.history, fresh)
		m.active[id] = fresh
		if current != nil {
			if err := m.stopIsolatedNativeGenerationWithoutObservationLock(ctx, current, false); err != nil {
				return err
			}
		} else if err := m.initialHandoff(ctx, object, admission.Resource); err != nil {
			return err
		}
		if _, _, currentSnapshot, err := m.load(kind, namespace, name); err != nil || currentSnapshot != snapshot {
			return errors.New("native admitted generation changed before launch")
		}
		if err := m.launchLocked(ctx, fresh, admission); err != nil {
			fresh.LaunchError = err.Error()
			return err
		}
		current = fresh
	}
	if !current.Attempted || len(current.Containers) == 0 {
		return errors.New("native generation launch outcome remains unavailable")
	}
	return nil
}

// The rollout request owns the deadline. A fixed fixture-local deadline can
// fail a healthy native process before the approved per-resource wait expires.
func waitIsolatedNativeReadiness(ctx context.Context, interval time.Duration, probe func(context.Context) error) error {
	var last error
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("native generation did not pass its actual declared probes: %w; last=%s", err, isolatedNativeReadinessReason(last))
		}
		last = probe(ctx)
		if last == nil {
			return nil
		}
		if errors.Is(last, errIsolatedNativeGenerationChanged) {
			return last
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("native generation did not pass its actual declared probes: %w; last=%s", ctx.Err(), isolatedNativeReadinessReason(last))
		case <-timer.C:
		}
	}
}

// Only maintained fixed reasons are retained; arbitrary errors may contain secrets.
func isolatedNativeReadinessReason(err error) string {
	if err == nil {
		return "no readiness observation"
	}
	var probe *isolatedNativeProbeFailure
	if errors.As(err, &probe) {
		switch probe.reason {
		case "declared TCP target unavailable", "declared HTTP target unavailable", "declared TCP connection failed", "declared TCP owner or transport unavailable":
			return probe.reason
		}
	}
	if errors.Is(err, errIsolatedNativeProbeNotReady) {
		return "declared probe failed"
	}
	switch err.Error() {
	case "native original Pod processes are not ready":
		return "original Pod process not ready"
	case "native original resource snapshot changed":
		return "original resource snapshot changed"
	default:
		return "unclassified readiness failure"
	}
}

var errIsolatedNativeRecordReadiness = errors.New("native readiness changed during observation")

// Recheck only the actual readiness observation within the original request
// deadline. Original resource, owner and initializer mismatches stay terminal.
func waitIsolatedNativeRecordedReadiness(ctx context.Context, interval time.Duration, probe, record func(context.Context) error) error {
	for {
		if err := waitIsolatedNativeReadiness(ctx, interval, probe); err != nil {
			return err
		}
		err := record(ctx)
		if !errors.Is(err, errIsolatedNativeRecordReadiness) {
			return err
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func isolatedNativeRecordReadinessError(err error) error {
	if errors.Is(err, errIsolatedNativeProbeNotReady) || errors.Is(err, errIsolatedNativeProcessNotReady) {
		return fmt.Errorf("%w: %v", errIsolatedNativeRecordReadiness, err)
	}
	return err
}

func (m *isolatedDeploymentRuntime) record(ctx context.Context, g *isolatedDeploymentGeneration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("isolated native runtime is closed")
	}
	return m.recordLocked(ctx, g)
}

func (m *isolatedDeploymentRuntime) recordLocked(ctx context.Context, g *isolatedDeploymentGeneration) error {
	bad := errors.New("native Deployment observation changed")
	if err := m.ready(ctx, g); err != nil {
		return fmt.Errorf("native Deployment readiness recheck: %w", isolatedNativeRecordReadinessError(err))
	}
	lock, err := os.OpenFile(filepath.Join(m.c.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return fmt.Errorf("%w: inventory lock unavailable", bad)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if !m.unchanged(g) {
		return fmt.Errorf("%w: original resource snapshot changed", bad)
	}
	parts := strings.Split(g.ID, "/")
	kind, ns, name := parts[0], parts[1], parts[2]
	var current deploymentplan.Object
	if readExecutionJSON(filepath.Join(m.c.objects, kind+"_"+ns+"_"+name+".json"), &current) != nil || deploymentplan.Map(current["metadata"])["uid"] != g.UID {
		return fmt.Errorf("%w: original controller UID unavailable", bad)
	}
	ownerKind, ownerName, ownerUID := kind, name, g.UID
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(g.Object["spec"])["template"])["metadata"])["labels"]))
	var replica deploymentplan.Object
	if kind == "Deployment" {
		ownerKind, ownerName, ownerUID = "ReplicaSet", g.ReplicaName, g.ReplicaUID
		replica = deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": g.ReplicaName, "namespace": ns, "uid": g.ReplicaUID, "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": kind, "name": name, "uid": g.UID, "controller": true}}}}
	}
	podSpec := deploymentplan.Clone(environmentPKIPod(g.Object))
	if kind == "StatefulSet" {
		for _, raw := range certIssuerObjectList(deploymentplan.Map(g.Object["spec"])["volumeClaimTemplates"]) {
			n := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
			podSpec["volumes"] = append(certIssuerObjectList(podSpec["volumes"]), deploymentplan.Object{"name": n, "persistentVolumeClaim": deploymentplan.Object{"claimName": n + "-" + name + "-0"}})
		}
	}
	var statuses, initializers []any
	for _, raw := range certIssuerObjectList(podSpec["containers"]) {
		c := deploymentplan.Map(raw)
		actual := g.Containers[deploymentplan.String(c["name"])]
		statuses = append(statuses, deploymentplan.Object{"name": actual.Name, "image": actual.Image, "imageID": actual.ImageID, "containerID": "docker://" + actual.ID, "ready": true, "started": true, "state": deploymentplan.Object{"running": deploymentplan.Object{"startedAt": actual.StartedAt}}})
	}
	if len(g.Initializers) != len(certIssuerObjectList(podSpec["initContainers"])) {
		return bad
	}
	for _, raw := range certIssuerObjectList(podSpec["initContainers"]) {
		c := deploymentplan.Map(raw)
		actual := g.Initializers[deploymentplan.String(c["name"])]
		if actual.ID == "" || actual.ExitCode != 0 || m.inspectContainer(ctx, g, actual, false) != nil {
			return bad
		}
		initializers = append(initializers, deploymentplan.Object{"name": actual.Name, "image": actual.Image, "imageID": actual.ImageID, "containerID": "docker://" + actual.ID, "ready": false, "state": deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": float64(actual.ExitCode)}}})
	}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": g.PodName, "namespace": ns, "uid": g.PodUID, "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": ownerKind, "name": ownerName, "uid": ownerUID, "controller": true}}}, "spec": podSpec, "status": deploymentplan.Object{"phase": "Running", "podIP": g.PodIP, "conditions": []any{deploymentplan.Object{"type": "Ready", "status": "True"}}, "containerStatuses": statuses, "initContainerStatuses": initializers}}
	if kind == "StatefulSet" {
		labels["controller-revision-hash"] = "isolated-" + g.Template[:16]
	}
	if err := m.publishNativeObservationChildren(g, replica, pod); err != nil {
		return err
	}
	status, err := isolatedFoundationControllerStatus(current, g.UID, true)
	if err != nil {
		return err
	}
	current["status"] = status
	return writer.writeObject(filepath.Join(m.c.objects, kind+"_"+ns+"_"+name+".json"), current)
}
func (m *isolatedDeploymentRuntime) endpoint(ctx context.Context, namespace, resource string, remotePort int) (string, error) {
	m.mu.Lock()
	locked := true
	defer func() {
		if locked {
			m.mu.Unlock()
		}
	}()
	parts := strings.Split(resource, "/")
	if len(parts) != 2 {
		return "", errors.New("native tunnel scope unavailable")
	}
	kind := "Deployment"
	if strings.EqualFold(parts[0], "statefulset") {
		kind = "StatefulSet"
	} else if !strings.EqualFold(parts[0], "deployment") {
		return "", errors.New("native tunnel kind unavailable")
	}
	g := m.active[kind+"/"+namespace+"/"+parts[1]]
	if g == nil && kind == "Deployment" {
		if c := m.initialAccount; c != nil && namespace == c.namespace() && parts[1] == "account-manager" {
			return c.endpoint(ctx, namespace, "deployment/account-manager", remotePort)
		}
		if c := m.initialPKI[parts[1]]; c != nil && namespace == c.namespace() {
			address, err := c.endpoint(ctx, namespace, "deployment/"+c.name, remotePort)
			if err != nil {
				return "", err
			}
			return "http://" + address, nil
		}
	}
	if g == nil || !g.Attempted || g.Preparing != nil {
		return "", errors.New("native tunnel original process unavailable")
	}
	if m.verifyNativeEndpointOriginal(g) != nil || g.Targets[remotePort] == "" {
		return "", errors.New("native tunnel original process unavailable")
	}
	// Port-forward targets the recorded native process; unrelated containers'
	// readiness does not authorize or replace its actual response.
	var selected isolatedDeploymentContainer
	if len(g.Containers) == 1 {
		for _, container := range g.Containers {
			selected = container
		}
	} else if kind == "Deployment" && parts[1] == "account-manager" && remotePort == 8080 {
		selected = g.Containers["app"]
	}
	if selected.ID == "" {
		return "", errors.New("native tunnel original process unavailable")
	}
	copy := isolatedNativeGenerationSnapshot(g)
	m.mu.Unlock()
	locked = false
	sandboxOK := m.inspectSandbox(ctx, &copy) == nil
	containerOK := m.inspectContainer(ctx, &copy, selected, true) == nil
	m.mu.Lock()
	locked = true
	if !sandboxOK || !containerOK || !m.sameNativeGeneration(g, &copy) || m.verifyNativeEndpointOriginal(g) != nil {
		return "", errors.New("native tunnel original process unavailable")
	}
	return "http://" + copy.Targets[remotePort], nil
}

// A desired controller update does not stop its retained original Pod. Reads
// bind to that original owner/process; only successor launch uses admission's
// desired-body fence. Published child identities remain independently checked.
func (m *isolatedDeploymentRuntime) verifyNativeEndpointOriginal(g *isolatedDeploymentGeneration) error {
	if err := m.verifyNativeReadParent(g); err != nil {
		return err
	}
	if g.PodPublished {
		_, err := m.verifyNativeGenerationRecords(g)
		return err
	}
	// Native startup callbacks can precede the first Pod status publication.
	// A previously published missing/changed Pod never enters this branch.
	return m.verifyCapturedNativeInputIdentities(g.Inputs)
}
func (m *isolatedDeploymentRuntime) execute(ctx context.Context, namespace, target, container string, argv []string, input []byte) ([]byte, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.active {
		parts := strings.Split(g.ID, "/")
		if parts[1] != namespace {
			continue
		}
		if target != g.PodName && target != "pod/"+g.PodName && !strings.EqualFold(target, parts[0]+"/"+parts[2]) {
			continue
		}
		if g.Preparing != nil {
			return nil, -1, errors.New("native exec original process is preparing")
		}
		selected := container
		if selected == "" && len(g.Containers) == 1 {
			for name := range g.Containers {
				selected = name
			}
		}
		actual, ok := g.Containers[selected]
		if parts[0] == "StatefulSet" && parts[2] == "openbao" && !m.unchanged(g) {
			if err := m.refreshOpenBaoSessionProjection(ctx, g); err != nil {
				return nil, -1, err
			}
		}
		if ok && !m.unchanged(g) {
			if _, err := m.refreshCustodyTransportProjection(ctx, g); err != nil {
				return nil, -1, err
			}
		}
		if !ok || !m.unchanged(g) || m.inspectContainer(ctx, g, actual, true) != nil {
			return nil, -1, errors.New("native exec original process changed")
		}
		// Commands may call the isolated Kubernetes API or another native
		// workload. Do not hold the shared observation lock while they run.
		// An uncertain or replaced generation must never produce a success.
		copy := isolatedNativeGenerationSnapshot(g)
		m.mu.Unlock()
		output, code, err := executeIsolatedOwnedContainer(ctx, m.docker, m.root, m.c.foundationOwner, "container:"+copy.Sandbox, actual.ID, argv, input)
		m.mu.Lock()
		if !m.sameNativeGeneration(g, &copy) || !m.unchanged(g) {
			return nil, -1, errors.New("native exec original process changed")
		}
		return output, code, err
	}
	// Before an explicit admitted handoff, route only the exact original
	// initial Pod/container. Once active has that owner, stale Pod names fail.
	initial := []*isolatedAccountRuntime{}
	if m.initialAccount != nil {
		initial = append(initial, m.initialAccount)
	}
	for _, c := range m.initialPKI {
		initial = append(initial, c.isolatedAccountRuntime)
	}
	for _, source := range initial {
		name, ns := "account-manager", source.namespace()
		var pki *isolatedPKIRuntime
		for _, candidate := range m.initialPKI {
			if candidate.isolatedAccountRuntime == source {
				pki = candidate
				name, ns = candidate.name, candidate.namespace()
				break
			}
		}
		if namespace != ns || m.active["Deployment/"+ns+"/"+name] != nil || (target != name+"-isolated-0" && target != "pod/"+name+"-isolated-0" && !strings.EqualFold(target, "deployment/"+name)) {
			continue
		}
		source.mu.Lock()
		var object deploymentplan.Object
		var digest string
		var err error
		if pki != nil {
			object, _, digest, err = pki.load()
			if err == nil {
				err = pki.inspect(ctx)
			}
		} else {
			object, _, digest, err = source.load()
			if err == nil {
				err = source.inspect(ctx)
			}
		}
		if err != nil || digest != source.original {
			source.mu.Unlock()
			return nil, -1, errors.New("initial native exec original owner changed")
		}
		containers := certIssuerObjectList(environmentPKIPod(object)["containers"])
		if len(containers) != 1 || (container != "" && deploymentplan.Map(containers[0])["name"] != container) {
			source.mu.Unlock()
			return nil, -1, errors.New("initial native exec container changed")
		}
		output, code, err := executeIsolatedOwnedContainer(ctx, m.docker, m.root, m.c.foundationOwner, m.c.foundationNetwork, source.container, argv, input)
		source.mu.Unlock()
		return output, code, err
	}
	return nil, -1, errIsolatedNativeExecOwnerUnavailable
}
func (m *isolatedDeploymentRuntime) close() {
	m.mu.Lock()
	m.closed = true
	if m.nativeReconcileCancel != nil {
		m.nativeReconcileCancel()
	}
	for _, g := range m.history {
		for g.Preparing != nil {
			done := g.Preparing
			m.mu.Unlock()
			<-done
			m.mu.Lock()
		}
	}
	defer m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	for i := len(m.history) - 1; i >= 0; i-- {
		g := m.history[i]
		if g.NativeCancel != nil {
			g.NativeCancel()
		}
		for _, listener := range g.NativeListeners {
			_ = listener.Close()
		}
		for _, group := range []map[string]isolatedDeploymentContainer{g.Containers, g.Initializers} {
			for _, actual := range group {
				raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.deployment"}}|{{index .Config.Labels "rtk.test.template"}}`, actual.ID).Output()
				if err == nil && strings.TrimSpace(string(raw)) == m.c.foundationOwner+"|"+g.UID+"|"+g.Template {
					_ = exec.CommandContext(ctx, m.docker, "rm", "--force", "--volumes", actual.ID).Run()
				}
			}
		}
		if g.Sandbox != "" {
			raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.deployment"}}|{{index .Config.Labels "rtk.test.template"}}`, g.Sandbox).Output()
			if err == nil && strings.TrimSpace(string(raw)) == m.c.foundationOwner+"|"+g.UID+"|"+g.Template {
				_ = exec.CommandContext(ctx, m.docker, "rm", "--force", g.Sandbox).Run()
			}
		}
		for _, name := range g.Pending {
			raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", `{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.deployment"}}|{{index .Config.Labels "rtk.test.template"}}`, name).Output()
			if err == nil && strings.TrimSpace(string(raw)) == m.c.foundationOwner+"|"+g.UID+"|"+g.Template {
				_ = exec.CommandContext(ctx, m.docker, "rm", "--force", "--volumes", name).Run()
			}
		}
		if g.Projector != nil {
			g.Projector.close()
		}
		if g.Log != nil {
			_ = g.Log.Close()
		}
	}
}

func TestIsolatedNativeDeploymentWrittenOwnerRequiresExactChild(t *testing.T) {
	image := isolatedPKINativeImage
	desired := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": deploymentplan.Object{"name": "pki-controller", "namespace": "video-cloud-dev-video-cloud"}, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "pki-controller", "image": image}}}}}}
	plan, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: "dev", Stack: "video-cloud-dev", Operation: "scoped", ConfigurationSHA256: "config", ReleaseSHA256: "release", BindingsSHA256: "bindings"}, []deploymentplan.Definition{{Object: desired, Phase: "workload"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	current := deploymentplan.Clone(plan.Resources[0].Desired)
	deploymentplan.Map(current["metadata"])["uid"] = "original-owner"
	id := deploymentplan.ID(current)
	journal := deploymentplan.Journal{PlanSHA256: plan.SHA256(), Owners: map[string]string{id: "original-owner"}}
	if _, err := isolatedNativeWrittenDeployment(plan, journal, current); err != nil {
		t.Fatal("persisted owner before readiness was rejected", err)
	}
	for _, change := range []string{"foreign-owner", "unknown-write", "failed-child", "changed-body", "missing-owner"} {
		t.Run(change, func(t *testing.T) {
			object := deploymentplan.Clone(current)
			j := journal
			j.Owners = map[string]string{id: "original-owner"}
			switch change {
			case "foreign-owner":
				deploymentplan.Map(object["metadata"])["uid"] = "foreign"
			case "unknown-write":
				j.InFlight = id
			case "failed-child":
				j.Failed = id
			case "changed-body":
				deploymentplan.Map(object["spec"])["replicas"] = float64(2)
			case "missing-owner":
				delete(j.Owners, id)
			}
			if _, err := isolatedNativeWrittenDeployment(plan, j, object); err == nil {
				t.Fatal("unbound generation accepted")
			}
		})
	}
}
func TestIsolatedNativeDeploymentEnvironmentUsesActualPodNamespace(t *testing.T) {
	container := deploymentplan.Object{"env": []any{deploymentplan.Object{"name": "POD_NAME", "valueFrom": deploymentplan.Object{"fieldRef": deploymentplan.Object{"fieldPath": "metadata.name"}}}, deploymentplan.Object{"name": "POD_IP", "valueFrom": deploymentplan.Object{"fieldRef": deploymentplan.Object{"fieldPath": "status.podIP"}}}, deploymentplan.Object{"name": "CLIENT_ID", "value": "native-$(POD_NAME)"}}}
	values, err := isolatedDeploymentEnvironment(container, "video-cloud-dev-video-cloud", "native-pod", "172.22.0.4", nil)
	if err != nil || values["POD_IP"] != "172.22.0.4" || values["CLIENT_ID"] != "native-native-pod" {
		t.Fatal("native downward API environment changed", err)
	}
}
func TestIsolatedNativeDeploymentContractRejectsPlaceholderProcesses(t *testing.T) {
	release := environmentRelease{Stack: "video-cloud-dev", Images: map[string]environmentReleaseImage{"LKE_VIDEO_CLOUD_IMAGE": {Reference: isolatedPKINativeImage}}}
	object := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": "video-cloud-api", "namespace": "video-cloud-dev-video-cloud"}, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "app", "image": "placeholder@sha256:" + strings.Repeat("a", 64)}}}}}}
	if isolatedNativeDeploymentContract(object, release) == nil {
		t.Fatal("external placeholder reported as a native process")
	}
}

// The unit inspector is explicitly a stopped-process observation fixture. No
// Kubernetes readiness, application request, or deployment success is modeled.
func isolatedPodRetirementFixture(t *testing.T) (*isolatedDeploymentRuntime, *isolatedDeploymentGeneration, deploymentplan.Object, map[string][]any) {
	t.Helper()
	root, objects := t.TempDir(), t.TempDir()
	for _, dir := range []string{root, objects} {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	stack, ns, name, uid := "video-cloud-dev", "video-cloud-dev-account-manager", "account-manager", "original-deployment"
	app := isolatedDeploymentContainer{ID: strings.Repeat("a", 64), Image: isolatedAccountNativeImage, ImageID: isolatedAccountNativeConfig, StartedAt: "2026-11-22T00:00:00Z", Name: "app"}
	init := isolatedDeploymentContainer{ID: strings.Repeat("b", 64), Image: isolatedPKINativeImage, ImageID: isolatedPKINativeConfig, StartedAt: "2026-11-22T00:00:00Z", Name: "prepare", Init: true}
	spec := deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": app.Name, "image": app.Image}}, "initContainers": []any{deploymentplan.Object{"name": init.Name, "image": init.Image}}}
	object := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": deploymentplan.Object{"name": name, "namespace": ns, "uid": uid}, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"spec": spec}}}
	g := &isolatedDeploymentGeneration{ID: deploymentplan.ID(object), UID: uid, Object: object, Template: strings.Repeat("e", 64), Sandbox: strings.Repeat("c", 64), PodName: "account-old-0", PodUID: "original-pod", ReplicaName: "account-old", ReplicaUID: "original-replica", Containers: map[string]isolatedDeploymentContainer{app.Name: app}, Initializers: map[string]isolatedDeploymentContainer{init.Name: init}}
	c := &isolatedOpenBaoFirstController{objects: objects, foundationOwner: "retirement-fixture-owner", foundationNetwork: strings.Repeat("d", 64), cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": stack}}}
	m := &isolatedDeploymentRuntime{root: root, c: c, docker: filepath.Join(root, "docker")}
	status := func(actual isolatedDeploymentContainer) deploymentplan.Object {
		return deploymentplan.Object{"name": actual.Name, "image": actual.Image, "imageID": actual.ImageID, "containerID": "docker://" + actual.ID, "ready": false}
	}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": g.PodName, "namespace": ns, "uid": g.PodUID, "resourceVersion": "original-version", "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": g.ReplicaName, "uid": g.ReplicaUID, "controller": true}}}, "spec": deploymentplan.Clone(spec), "status": deploymentplan.Object{"phase": "Running", "containerStatuses": []any{status(app)}, "initContainerStatuses": []any{status(init)}}}
	replica := deploymentplan.Object{"kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": g.ReplicaName, "namespace": ns, "uid": g.ReplicaUID, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "name": name, "uid": uid, "controller": true}}}}
	writer := &isolatedAccountRuntime{objects: objects}
	for _, o := range []deploymentplan.Object{object, replica, pod} {
		meta := deploymentplan.Map(o["metadata"])
		if err := writer.writeObject(filepath.Join(objects, deploymentplan.String(o["kind"])+"_"+ns+"_"+deploymentplan.String(meta["name"])+".json"), o); err != nil {
			t.Fatal(err)
		}
	}
	record := func(actual isolatedDeploymentContainer, code int) []any {
		return []any{actual.ID, actual.ImageID, actual.Image, false, actual.StartedAt, code, c.foundationOwner, uid, g.Template, "container:" + g.Sandbox}
	}
	records := map[string][]any{app.ID: record(app, 137), init.ID: record(init, 0)}
	script := `#!/usr/bin/env python3
import json,os,sys
args=sys.argv[1:]
if len(args)!=4 or args[:2]!=['inspect','--format']:sys.exit(19)
with open(os.path.join(os.path.dirname(__file__),'inspected.json')) as f:records=json.load(f)
if args[3] not in records:sys.exit(1)
print(json.dumps(records[args[3]]))
`
	if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return m, g, pod, records
}

func TestIsolatedNativeDeploymentRetiresOnlyOriginalStoppedPod(t *testing.T) {
	for _, change := range []string{"stopped", "still-running", "foreign-container-owner", "unknown-process", "foreign-pod-uid", "unobserved-container"} {
		t.Run(change, func(t *testing.T) {
			m, g, pod, records := isolatedPodRetirementFixture(t)
			app := g.Containers["app"]
			switch change {
			case "still-running":
				records[app.ID][3] = true
			case "foreign-container-owner":
				records[g.Initializers["prepare"].ID][6] = "foreign-owner"
			case "unknown-process":
				delete(records, app.ID)
			case "foreign-pod-uid":
				foreign := deploymentplan.Clone(pod)
				deploymentplan.Map(foreign["metadata"])["uid"] = "replacement-pod"
				writer := &isolatedAccountRuntime{objects: m.c.objects}
				if err := writer.writeObject(filepath.Join(m.c.objects, "Pod_video-cloud-dev-account-manager_"+g.PodName+".json"), foreign); err != nil {
					t.Fatal(err)
				}
			case "unobserved-container":
				extra := deploymentplan.Object{"name": "unknown", "image": isolatedPKINativeImage}
				deploymentplan.Map(pod["spec"])["containers"] = append(certIssuerObjectList(deploymentplan.Map(pod["spec"])["containers"]), extra)
				environmentPKIPod(g.Object)["containers"] = append(certIssuerObjectList(environmentPKIPod(g.Object)["containers"]), extra)
				writer := &isolatedAccountRuntime{objects: m.c.objects}
				if err := writer.writeObject(filepath.Join(m.c.objects, "Pod_video-cloud-dev-account-manager_"+g.PodName+".json"), pod); err != nil {
					t.Fatal(err)
				}
			}
			raw, _ := json.Marshal(records)
			if err := os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			err := m.retirePod(t.Context(), pod, g)
			path := filepath.Join(m.c.objects, "Pod_video-cloud-dev-account-manager_"+g.PodName+".json")
			archives, _ := filepath.Glob(filepath.Join(m.root, "retired-pod-*.log.json"))
			if change == "stopped" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("old stopped Pod remained in live inventory")
				}
				if len(archives) != 1 {
					t.Fatal("original stop observation was not archived")
				}
				info, _ := os.Stat(archives[0])
				if info.Mode().Perm() != 0600 {
					t.Fatal("private stop archive permissions changed")
				}
				var archive deploymentplan.Object
				if readExecutionJSON(archives[0], &archive) != nil || deploymentplan.Map(deploymentplan.Map(archive["original"])["metadata"])["uid"] != g.PodUID || deploymentplan.Map(deploymentplan.Map(archive["observed_stopped"])["status"])["phase"] != "Failed" {
					t.Fatal("actual old owner/exit observation was not retained")
				}
			} else {
				if err == nil {
					t.Fatal("foreign or uncertain Pod retirement accepted")
				}
				if _, err := os.Lstat(path); err != nil {
					t.Fatal("rejected retirement removed a Pod")
				}
				if len(archives) != 0 {
					t.Fatal("rejected retirement archived unverified process evidence")
				}
			}
		})
	}
}

func TestIsolatedNativeDeploymentAcceptsMaintainedCustodyReaders(t *testing.T) {
	stack := "video-cloud-dev"
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": stack}}
	p := environmentCreateBootstrapPlan{Environment: "dev", Stack: stack, Image: isolatedPKINativeImage}
	release := environmentRelease{Stack: stack, Images: map[string]environmentReleaseImage{"LKE_VIDEO_CLOUD_IMAGE": {Reference: p.Image}}}
	for _, name := range []string{"pki-bootstrap-custody-" + deploymentplan.Digest("original-generation")[:12], "pki-product-custody-" + deploymentplan.Digest("qualified-product-scope")[:12]} {
		service := environmentCreateServiceCeremony{CustodyReader: name, BootstrapSessionID: "11111111-1111-4111-8111-111111111111", BootstrapCredentialNamespace: stack + "-video-cloud", BootstrapClaim: "pki-service-bootstrap-state"}
		definition := renderEnvironmentCreateCustodyReader(cfg, p, service)
		if err := isolatedNativeDeploymentContract(definition.Object, release); err != nil {
			t.Fatal("maintained exact native custody reader rejected", name, err)
		}
	}
}

func TestIsolatedNativeDeploymentMaintainedAccountWorkerProbes(t *testing.T) {
	cfg, store, release, snapshot := runtimeDependencyFixture(t, "dev")
	selected := release.Images["LKE_ACCOUNT_MANAGER_IMAGE"]
	selected.Reference = isolatedAccountNativeImage
	release.Images["LKE_ACCOUNT_MANAGER_IMAGE"] = selected
	var definitions []deploymentplan.Definition
	err := withEnvironmentRenderInputs(cfg, store, release, snapshot, func(values map[string]string) error {
		for _, manifest := range []string{lkeAccountManagerEmailWorkerManifest(values), lkeAccountManagerOutboxWorkerManifest(values)} {
			parsed, err := decodeEnvironmentCreateManifests(manifest)
			if err != nil {
				return err
			}
			definitions = append(definitions, parsed...)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(definitions) != 2 {
		t.Fatal("maintained native Account worker set changed")
	}
	for _, definition := range definitions {
		pod := environmentPKIPod(definition.Object)
		container := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
		if container["image"] != isolatedAccountNativeImage || len(certIssuerObjectList(container["command"])) != 1 || container["readinessProbe"] != nil {
			t.Fatal("maintained native worker contract changed")
		}
	}
}

func TestIsolatedNativeDeploymentResolvesMaintainedCustodyPodIdentity(t *testing.T) {
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_LEASE_DURATION": "30s"}}
	ns := "video-cloud-dev-account-manager"
	binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), OpenBaoRootSHA256: strings.Repeat("b", 64), Owners: []environmentCustodyOwnerBinding{{ID: "account-manager", Namespace: ns, ServiceAccount: "account-manager", StorageAliases: []string{"account-state"}}}}
	owner := deploymentplan.Definition{Phase: "bootstrap", Object: deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": deploymentplan.Object{"name": "account-manager", "namespace": ns}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "account", "image": isolatedAccountNativeImage, "env": environmentCreateEnv(map[string]string{"PKI_CLIENT_IDENTITY_STATE": "/identity/private/client.json"}), "volumeMounts": []any{environmentCreateServiceMount("identity", "/identity", false)}}}, "volumes": []any{environmentCreateServiceVolume("identity", "persistentVolumeClaim", "account-state")}}}}}}
	account := deploymentplan.Definition{Phase: "configuration", Object: deploymentplan.Object{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": deploymentplan.Object{"name": "account-manager", "namespace": ns}, "automountServiceAccountToken": false}}
	projected, err := projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, "", []deploymentplan.Definition{owner, account})
	if err != nil {
		t.Fatal(err)
	}
	var container deploymentplan.Object
	for _, definition := range projected {
		if deploymentplan.ID(definition.Object) == deploymentplan.ID(owner.Object) {
			container = deploymentplan.Map(certIssuerObjectList(environmentPKIPod(definition.Object)["containers"])[0])
		}
	}
	if container == nil {
		t.Fatal("maintained custody owner missing")
	}
	values, err := isolatedDeploymentEnvironment(container, ns, "original-pod", "172.22.0.4", nil, "original-pod-uid")
	if err != nil || values["PKI_STATE_NAMESPACE"] != ns || values["PKI_STATE_POD_UID"] != "original-pod-uid" {
		t.Fatal("maintained custody projection did not receive the actual captured Pod identity", err)
	}
	if _, err := isolatedDeploymentEnvironment(container, ns, "original-pod", "172.22.0.4", nil); err == nil {
		t.Fatal("missing original Pod UID was silently regenerated or omitted")
	}
}

func TestIsolatedNativeDeploymentResolvesMaintainedCustodyJobIdentity(t *testing.T) {
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_LEASE_DURATION": "30s", "DEPLOYMENT_ROLLOUT_TIMEOUT_SECONDS": "60", "DEPLOYMENT_UPGRADE_WINDOW_SECONDS": "600"}}
	ns := "video-cloud-dev-video-cloud"
	binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), OpenBaoRootSHA256: strings.Repeat("b", 64), ServiceRootSHA256: strings.Repeat("c", 64), Owners: []environmentCustodyOwnerBinding{{ID: "api", Namespace: ns, ServiceAccount: "api", StorageAliases: []string{"api-state"}}}}
	ref, err := newEnvironmentCustodyStateReference(cfg, binding, ns, "api-state", "/identity/private/client.json", binding.ServiceRootSHA256)
	if err != nil {
		t.Fatal(err)
	}
	source := deploymentplan.Object{"securityContext": environmentCreateServicePodSecurity(), "containers": []any{deploymentplan.Object{"securityContext": environmentCreateServiceContainerSecurity()}}}
	job, err := environmentCustodyInspectionJob(cfg, binding, ref, source, isolatedPKINativeImage, "", "", "service:api", nil)
	if err != nil {
		t.Fatal(err)
	}
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(job)["containers"])[0])
	objects := map[string]deploymentplan.Object{"Secret/" + ns + "/pki-verifier-database": {"kind": "Secret", "metadata": deploymentplan.Object{"name": "pki-verifier-database", "namespace": ns}, "stringData": deploymentplan.Object{"url": "postgres://synthetic/fixture"}}}
	values, err := isolatedDeploymentEnvironment(container, ns, "original-inspection-pod", "172.22.0.4", objects, "original-inspection-pod-uid")
	if err != nil || values["PKI_STATE_NAMESPACE"] != ns || values["PKI_STATE_POD_UID"] != "original-inspection-pod-uid" {
		t.Fatal("maintained custody Job did not receive its captured original Pod identity", err)
	}
	if _, err := isolatedDeploymentEnvironment(container, ns, "original-inspection-pod", "172.22.0.4", objects); err == nil {
		t.Fatal("custody Job received a fabricated or missing original Pod UID")
	}
}

// Docker reports short Docker Hub repository names even for canonical pulls.
// Preserve the selected digest while accepting only equivalent repository names.
func TestIsolatedNativeImageDigestBindingUsesCanonicalRepository(t *testing.T) {
	const digest = "sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"
	const image = "docker.io/library/alpine:3.20@" + digest
	const config = "sha256:bf8527eb54c3680e728d5b4b383a8ba730d72dae7236fbc8dff97ed6b224a731"
	if os.Getenv("RTK_TEST_REAL_NATIVE_IMAGE") == "1" {
		realDocker, err := exec.LookPath("docker")
		if err != nil {
			t.Fatal(err)
		}
		actual, err := (&isolatedDeploymentRuntime{docker: realDocker}).imageConfig(t.Context(), image)
		if err != nil || actual != config {
			t.Fatal("actual selected Alpine repository binding failed", actual, err)
		}
	}

	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	output := filepath.Join(dir, "inspect.json")
	t.Setenv("RTK_TEST_NATIVE_IMAGE_INSPECT", output)
	if err := os.WriteFile(docker, []byte("#!/bin/sh\ncat \"$RTK_TEST_NATIVE_IMAGE_INSPECT\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	runtime := &isolatedDeploymentRuntime{docker: docker}
	for _, tc := range []struct {
		selected, observed string
		allowed            bool
	}{
		{image, "alpine@" + digest, true},
		{image, "library/alpine@" + digest, true},
		{"alpine@" + digest, "index.docker.io/library/alpine@" + digest, true},
		{image, "other/alpine@" + digest, false},
		{image, "alpine@sha256:" + strings.Repeat("a", 64), false},
		{"alpine:3.20", "alpine@" + digest, false},
	} {
		raw, err := json.Marshal([]any{config, "linux", "amd64", []string{tc.observed}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(output, raw, 0600); err != nil {
			t.Fatal(err)
		}
		actual, err := runtime.imageConfig(t.Context(), tc.selected)
		if tc.allowed && (err != nil || actual != config) || !tc.allowed && err == nil {
			t.Errorf("native image binding selected=%s observed=%s allowed=%t: config=%s err=%v", tc.selected, tc.observed, tc.allowed, actual, err)
		}
	}
}

func TestIsolatedNativeDeploymentReplacesOriginalExitedContainer(t *testing.T) {
	for _, state := range []string{"exited", "running", "foreign", "unknown"} {
		t.Run(state, func(t *testing.T) {
			m, g, _, records := isolatedPodRetirementFixture(t)
			app := g.Containers["app"]
			records[g.Sandbox] = []any{g.Sandbox, isolatedPKINativeConfig, isolatedPKINativeImage, true, m.c.foundationOwner, g.UID, g.Template, m.c.foundationNetwork}
			switch state {
			case "running":
				records[app.ID][3] = true
			case "foreign":
				records[app.ID][6] = "foreign-owner"
			case "unknown":
				delete(records, app.ID)
			}
			raw, _ := json.Marshal(records)
			if err := os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			script := `#!/usr/bin/env python3
import json,os,sys
path=os.path.join(os.path.dirname(__file__),'inspected.json')
with open(path) as f: records=json.load(f)
a=sys.argv[1:]
if len(a)!=4 or a[-1] not in records: sys.exit(1)
if a[:2]==['inspect','--format']:
 print(json.dumps(records[a[-1]])); sys.exit(0)
if a[0]=='stop' and a[1]=='--time':
 records[a[-1]][3]=False
 with open(path,'w') as f: json.dump(records,f)
 sys.exit(0)
sys.exit(1)
`
			if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			err := m.stop(t.Context(), g)
			path := filepath.Join(m.c.objects, "Pod_video-cloud-dev-account-manager_"+g.PodName+".json")
			archives, _ := filepath.Glob(filepath.Join(m.root, "retired-pod-*.log.json"))
			if state == "exited" || state == "running" {
				if err != nil {
					t.Fatal("exact original container could not be retired", err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) || len(archives) != 1 {
					t.Fatal("original Pod retirement was not preserved", err)
				}
			} else {
				if err == nil {
					t.Fatal("foreign or unknown original process was accepted")
				}
				if _, err := os.Stat(path); err != nil || len(archives) != 0 {
					t.Fatal("unsafe retirement changed original Pod", err)
				}
			}
		})
	}
}
