package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Only Kubernetes' runtime Job boundary is modeled here. The unchanged native
// helper supplies every registry/custody/CRL response and no child journal is
// invented for the CLI's directly-created observer Jobs.
type isolatedCustodyJobs struct {
	mu                            sync.Mutex // protects the Job index, never native I/O
	closed                        bool
	authorityMu                   sync.Mutex
	c                             *isolatedOpenBaoFirstController
	manager                       *isolatedDeploymentRuntime
	root                          string
	jobs                          map[string]*isolatedCustodyJob
	parent, artifact, journalPath string
}
type isolatedCustodyJob struct {
	mu                                                                             sync.Mutex // serializes operations on this exact original Job
	Object                                                                         deploymentplan.Object
	Inputs                                                                         map[string]deploymentplan.Object
	PodUID, PodName, Container, Pending, ImageID, StartedAt, FinishedAt, DeleteSHA string
	Projector                                                                      *isolatedAccountRuntime
	Log                                                                            *os.File
	Interactive, Attempted, Stopped, Deleted, PodRecorded, Closed                  bool
	ExitCode                                                                       int
}

var isolatedCustodyJobName = regexp.MustCompile(`^pki-custody-inspect-[a-f0-9]{32}$`)

func newIsolatedCustodyJobs(t *testing.T, c *isolatedOpenBaoFirstController, manager *isolatedDeploymentRuntime) *isolatedCustodyJobs {
	t.Helper()
	if c == nil || manager == nil || manager.c != c || c.cfg.Environment != "dev" || !validIsolatedKubernetesDirectory(c.objects) || !validIsolatedOpenBaoVolumeParent(c.volumeParent) {
		t.Fatal("original isolated custody runtime required")
	}
	root, err := os.MkdirTemp(c.volumeParent, "native-custody-jobs-")
	if err != nil || os.Chmod(root, 0700) != nil {
		t.Fatal("private native custody runtime unavailable")
	}
	h := &isolatedCustodyJobs{c: c, manager: manager, root: root, jobs: map[string]*isolatedCustodyJob{}}
	t.Cleanup(h.close)
	return h
}
func (h *isolatedCustodyJobs) Owns(namespace, target string) bool {
	target = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(target, "Job/"), "Pod/"), "pod/")
	// Non-custody Pods never belong to this controller. Reject them before
	// consulting the Job index.
	name := strings.TrimSuffix(target, "-native-0")
	if !isolatedCustodyJobName.MatchString(name) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.jobs[namespace+"/"+target] != nil {
		return true
	}
	for _, r := range h.jobs {
		if deploymentplan.Map(r.Object["metadata"])["namespace"] == namespace && r.PodName == target {
			return true
		}
	}
	return false
}

func isolatedCustodyScopeMatches(raw []byte, scope deploymentplan.Object) bool {
	return deploymentplan.Digest(jsonRawObject(raw)) == deploymentplan.Digest(deploymentplan.Clone(scope))
}

// Cache only the exact admitted artifact and journal path while its original
// parent exists. The same immutable artifact remains verifiable after closure;
// no alternative execution/environment is searched as a fallback.
func (h *isolatedCustodyJobs) authority() (environmentCreatePlan, environmentCreateJournal, *environmentCustodyBinding, string, error) {
	var empty environmentCreatePlan
	var journal environmentCreateJournal
	bad := errors.New("native custody Job has no original admitted owner scope")
	checkpoint, checkpointErr := inspectCreateRecoveryCheckpoint(h.c.cfg, h.c.store)
	h.authorityMu.Lock()
	if checkpointErr == nil {
		if h.parent != "" && (h.parent != checkpoint.Journal.PlanSHA256 || h.artifact != checkpoint.Journal.ArtifactSHA256) {
			h.authorityMu.Unlock()
			return empty, journal, nil, "", bad
		}
		h.parent, h.artifact = checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256
		h.journalPath = filepath.Join(h.c.store.Root, checkpoint.Owner.Journal)
	}
	parent, artifact, journalPath := h.parent, h.artifact, h.journalPath
	h.authorityMu.Unlock()
	if parent == "" || journalPath == "" || readExecutionJSON(journalPath, &journal) != nil || journal.PlanSHA256 != parent || journal.ArtifactSHA256 != artifact || journal.Environment != h.c.cfg.Environment || journal.Stack != h.c.cfg.Values["CLOUD_STACK_NAME"] {
		return empty, journal, nil, "", bad
	}
	original, config, err := loadEnvironmentCreateAdmittedGeneration(h.c.store, parent, artifact)
	if err != nil || !original.OpenBaoFirst || config != deploymentplan.Digest(h.c.cfg) || original.Stack != journal.Stack {
		return empty, journal, nil, "", bad
	}
	binding, err := createEnvironmentCustodyBinding(h.c.cfg, original.Bootstrap, parent, "")
	if err != nil {
		return empty, journal, nil, "", err
	}
	scope := deploymentplan.Object{"schema": "rtk.custody.bootstrap/v1", "environment": h.c.cfg.Environment, "generation": parent, "mount": h.c.cfg.Values["PKI_STATE_KV_MOUNT"], "cas_required": true, "owners": binding.Owners}
	raw, err := readBoundedEnvironmentFile(filepath.Join(h.c.store.Root, "deployment/create", parent, "custody/owners.json"), true)
	entry := createOpenBaoACKCompletionEntry(journal, "workload-custody-initialize")
	scopeSHA, scopeErr := environmentCreatePlanSHA256(raw)
	if err != nil || scopeErr != nil || !isolatedCustodyScopeMatches(raw, scope) || entry == nil || entry.State != "completed" || entry.Phase != "bootstrap" || entry.IntentSHA256 != scopeSHA || deploymentplan.Digest(jsonRawObject(entry.Receipt)) != deploymentplan.Digest(map[string]string{"scope_sha256": scopeSHA}) {
		return empty, journal, nil, "", bad
	}
	snapshot, bootstrapRoot, err := readEnvironmentCustodyTransportState(h.c.cfg, h.c.store, parent)
	if err != nil {
		return empty, journal, nil, "", err
	}
	binding.OpenBaoRootSHA256 = snapshot.ManagedRootSHA256
	if snapshot.ManagedOnly {
		bootstrapRoot = ""
	}
	for _, e := range journal.Entries {
		if e.State == "completed" && strings.HasPrefix(e.Key, "pki-activate-") {
			doc := jsonRawObject(e.Receipt)
			if doc["kind"] == "root" && doc["trust_domain"] == "service" {
				issuer, e := environmentCreateRegisteredIssuerFromMap(doc, "")
				if e == nil && issuer.Status == "active" {
					binding.ServiceRootSHA256 = issuer.RootFingerprint
				}
			}
		}
	}
	if !environmentPreflightDigest.MatchString(binding.ServiceRootSHA256) {
		return empty, journal, nil, "", bad
	}
	return original, journal, binding, bootstrapRoot, nil
}

// Compare a directly-created Job to the maintained public custody renderer.
// The runtime pool may shorten only its active deadline to its parent deadline.
func isolatedCustodyRecipeMatches(cfg deploymentConfig, binding *environmentCustodyBinding, job, source deploymentplan.Object, image, bootstrapRoot string) bool {
	pod := environmentPKIPod(job)
	containers := certIssuerObjectList(pod["containers"])
	if len(containers) != 1 || len(certIssuerObjectList(pod["initContainers"])) != 0 {
		return false
	}
	container := deploymentplan.Map(containers[0])
	command := certIssuerObjectList(container["command"])
	prefix := mqttFoundationEnv(container, "PKI_STATE_RECORD_PREFIX")
	var owner *environmentCustodyOwnerBinding
	for _, candidate := range binding.Owners {
		if prefix == cfg.Environment+"/"+binding.Generation+"/"+candidate.ID && deploymentplan.Map(job["metadata"])["namespace"] == candidate.Namespace {
			copy := candidate
			owner = &copy
		}
	}
	if owner == nil || len(owner.StorageAliases) == 0 || container["image"] != image {
		return false
	}
	state := ""
	interactive := false
	if len(command) == 7 && command[0] == "/app/serviceidentity-bootstrap" && command[1] == "inspect-admitted" {
		state = deploymentplan.String(command[2])
	} else if len(command) == 3 && command[0] == "/app/serviceidentity-bootstrap" && command[1] == "inspect-admitted-batch" {
		var batch environmentCustodyAdmissionBatch
		// Native inspection always checks now and checks a later horizon only
		// when requested. This cutoff is not the Job execution deadline.
		if decodeEnvironmentJSON([]byte(deploymentplan.String(command[2])), &batch) != nil || len(batch.Records) == 0 || batch.ValidUntil.IsZero() {
			return false
		}
		state = batch.Records[0].Path
	} else if len(command) == 3 && command[0] == "/bin/sh" && command[1] == "-ec" && command[2] == "trap 'exit 0' TERM INT; while :; do sleep 1; done" {
		interactive = true
		for _, client := range owner.Clients {
			state = client.StatePath
			break
		}
		if state == "" {
			for _, server := range owner.Servers {
				state = server.StatePath
				break
			}
		}
		if mount := managedNamedField(container["volumeMounts"], "identity"); mount != nil {
			state = filepath.Join(deploymentplan.String(mount["mountPath"]), "public-crl.json")
		}
	} else {
		return false
	}
	if state == "" || filepath.Clean(state) != state || !filepath.IsAbs(state) {
		return false
	}
	for _, projection := range []bool{false, true} {
		if !interactive && projection {
			continue
		}
		var expected deploymentplan.Object
		var err error
		if interactive {
			expected, err = environmentCustodyScopedJob(cfg, binding, owner.Namespace, owner.StorageAliases[0], state, source, image, bootstrapRoot, command, projection)
		} else if command[1] == "inspect-admitted-batch" {
			var batch environmentCustodyAdmissionBatch
			if decodeEnvironmentJSON([]byte(deploymentplan.String(command[2])), &batch) != nil {
				continue
			}
			expected, err = environmentCustodyAdmissionJob(cfg, binding, *owner, source, image, bootstrapRoot, batch)
		} else {
			ref, e := newEnvironmentCustodyStateReference(cfg, binding, owner.Namespace, owner.StorageAliases[0], state, deploymentplan.String(command[5]))
			if e != nil {
				continue
			}
			domain := deploymentplan.String(command[3])
			if domain == "-" {
				domain = ""
			}
			var names []string
			if wire := deploymentplan.String(command[6]); wire != "-" {
				names = strings.Split(wire, ",")
			}
			expected, err = environmentCustodyInspectionJob(cfg, binding, ref, source, image, bootstrapRoot, domain, deploymentplan.String(command[4]), names)
		}
		if err != nil {
			continue
		}
		actualDeadline, ok := deploymentplan.Map(job["spec"])["activeDeadlineSeconds"].(float64)
		maximum, _ := deploymentplan.Map(expected["spec"])["activeDeadlineSeconds"].(float64)
		if !ok || actualDeadline <= 0 || actualDeadline > maximum || actualDeadline != float64(int64(actualDeadline)) {
			continue
		}
		deploymentplan.Map(expected["spec"])["activeDeadlineSeconds"] = actualDeadline
		deploymentplan.Map(expected["metadata"])["name"] = deploymentplan.Map(job["metadata"])["name"]
		// The API allocates this runtime Job's UID after the maintained renderer
		// supplies its body. Admit separately captures that exact nonempty UID;
		// every later observation and deletion keeps checking the captured owner.
		wanted, actual := deploymentplan.Projection(expected), deploymentplan.Projection(job)
		delete(deploymentplan.Map(wanted["metadata"]), "uid")
		delete(deploymentplan.Map(actual["metadata"]), "uid")
		if deploymentplan.Digest(wanted) == deploymentplan.Digest(actual) {
			return true
		}
	}
	return false
}
func isolatedCustodyWorkloadRecipeMatches(cfg deploymentConfig, binding *environmentCustodyBinding, job, workload deploymentplan.Object, image, bootstrapRoot string) bool {
	if isolatedCustodyRecipeMatches(cfg, binding, job, environmentPKIPod(workload), image, bootstrapRoot) {
		return true
	}
	if binding == nil || workload["kind"] != "Deployment" {
		return false
	}
	generation, selected, err := environmentCustodyAdmissionWorkloads(cfg, []deploymentplan.Object{workload})
	if err != nil || generation != binding.Generation {
		return false
	}
	meta := deploymentplan.Map(workload["metadata"])
	key := deploymentplan.String(meta["namespace"]) + "/" + deploymentplan.String(meta["name"])
	return isolatedCustodyRecipeMatches(cfg, binding, job, selected[key], image, bootstrapRoot)
}
func (h *isolatedCustodyJobs) qualify(job deploymentplan.Object, inputs map[string]deploymentplan.Object) error {
	original, journal, binding, bootstrapRoot, err := h.authority()
	if err != nil {
		return err
	}
	image := original.Release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference
	if image != isolatedPKINativeImage {
		return errors.New("native custody selected immutable image changed")
	}
	execution := &environmentCreateExecution{Store: h.c.store, Journal: journal}
	owned := map[string]bool{}
	matched := false
	for _, entry := range journal.Entries {
		if !strings.HasPrefix(entry.Key, "kubernetes/") {
			continue
		}
		var plan *deploymentplan.Plan
		var j deploymentplan.Journal
		var err error
		if entry.State == "completed" {
			plan, j, err = acceptedCreateStage(h.c.store, execution, entry.Key)
		} else if (entry.State == "pending" || entry.State == "allocated") && len(entry.Receipt) == 0 {
			plan, j, err = originalCreateChildAtIntent(h.c.store, execution, entry)
		} else {
			continue
		}
		if err != nil || plan == nil || j.InFlight != "" || j.Failed != "" {
			continue
		}
		for _, resource := range plan.Resources {
			if current := inputs[resource.ID]; current != nil && j.Owners[resource.ID] == deploymentplan.Map(current["metadata"])["uid"] && deploymentplan.Matches(resource.Desired, current) {
				owned[resource.ID] = true
			}
			if j.Owners[resource.ID] != "" && environmentPKIPod(resource.Desired) != nil && isolatedCustodyWorkloadRecipeMatches(h.c.cfg, binding, job, resource.Desired, image, bootstrapRoot) {
				matched = true
			}
		}
	}
	for id := range inputs {
		if id != deploymentplan.ID(job) && !owned[id] {
			return errors.New("native custody input lacks original recorded UID")
		}
	}
	if !matched {
		return errors.New("native custody Job differs from every original maintained owner profile")
	}
	return nil
}
func (h *isolatedCustodyJobs) unchanged(r *isolatedCustodyJob, deleted bool) bool {
	for id, before := range r.Inputs {
		if strings.Contains(id, "/native-projection-") {
			continue
		}
		if deleted && id == deploymentplan.ID(r.Object) {
			continue
		}
		meta := deploymentplan.Map(before["metadata"])
		var current deploymentplan.Object
		if readExecutionJSON(filepath.Join(h.c.objects, deploymentplan.String(before["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), &current) != nil || deploymentplan.Digest(isolatedNativeRuntimeObject(before)) != deploymentplan.Digest(isolatedNativeRuntimeObject(current)) {
			return false
		}
	}
	return true
}
func (h *isolatedCustodyJobs) job(namespace, name string) *isolatedCustodyJob {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	return h.jobs[namespace+"/"+name]
}

func (h *isolatedCustodyJobs) observeExisting(ctx context.Context, job *isolatedCustodyJob) error {
	job.mu.Lock()
	defer job.mu.Unlock()
	return h.record(ctx, job)
}

func (h *isolatedCustodyJobs) Admit(ctx context.Context, namespace, name string) error {
	if !isolatedCustodyJobName.MatchString(name) || !strings.HasPrefix(namespace, h.c.cfg.Values["CLOUD_STACK_NAME"]+"-") {
		return errors.New("native custody Job namespace or name unavailable")
	}
	var job deploymentplan.Object
	if readExecutionJSON(filepath.Join(h.c.objects, "Job_"+namespace+"_"+name+".json"), &job) != nil {
		return errors.New("original custody Job unavailable")
	}
	key := namespace + "/" + name
	if old := h.job(namespace, name); old != nil {
		return h.observeExisting(ctx, old)
	}
	if !environmentBootstrapOwnerUUID.MatchString(deploymentplan.String(deploymentplan.Map(job["metadata"])["uid"])) {
		return errors.New("original custody Job UID unavailable")
	}
	inputs, err := isolatedNativeJobInventory(h.c, job)
	if err != nil {
		return err
	}
	if err := h.qualify(job, inputs); err != nil {
		return err
	}
	r := &isolatedCustodyJob{Object: job, Inputs: inputs, ExitCode: -1, PodName: name + "-native-0"}
	r.PodUID, err = isolatedOpenBaoMockUUID()
	if err != nil {
		return err
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("original custody runtime is closed")
	}
	if old := h.jobs[key]; old != nil {
		h.mu.Unlock()
		return h.observeExisting(ctx, old)
	}
	r.mu.Lock()     // Not visible to any peer until the reservation below.
	h.jobs[key] = r // Retain an uncertain attempt; never silently launch twice.
	h.mu.Unlock()
	defer r.mu.Unlock()
	r.Log, err = os.OpenFile(filepath.Join(h.root, "job-"+deploymentplan.String(deploymentplan.Map(job["metadata"])["uid"])+".log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	pod := environmentPKIPod(job)
	container := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
	command := certIssuerObjectList(container["command"])
	r.Interactive = len(command) == 3 && command[0] == "/bin/sh"
	h.manager.mu.Lock()
	imageID, err := h.manager.imageConfig(ctx, deploymentplan.String(container["image"]))
	var securityPod, securityContainer deploymentplan.Object
	if err == nil {
		securityPod, securityContainer, err = h.manager.resolvedSecurity(ctx, pod, container)
	}
	roots := map[string]string{}
	for k, v := range h.manager.pvcRoots {
		roots[k] = v
	}
	h.manager.mu.Unlock()
	if err != nil {
		return err
	}
	r.ImageID = imageID
	r.Projector = &isolatedAccountRuntime{docker: h.manager.docker, root: h.root, objects: h.c.objects, network: h.c.foundationNetwork, owner: h.c.foundationOwner, image: deploymentplan.String(container["image"])}
	volumes, prepared, err := prepareIsolatedNativePodVolumes(ctx, h.c, namespace, securityPod, inputs, roots, r.Projector, r.Log)
	if err != nil {
		return err
	}
	r.Inputs = prepared
	values, err := isolatedDeploymentEnvironment(container, namespace, r.PodName, "127.0.0.1", prepared, r.PodUID)
	if err != nil {
		return err
	}
	security, _, err := isolatedNativeJobSecurity(securityPod, securityContainer)
	if err != nil {
		return err
	}
	mounts, err := isolatedNativeContainerMountArgs(container, volumes)
	if err != nil {
		return err
	}
	env, err := os.CreateTemp(h.root, "custody-env-")
	if err != nil {
		return err
	}
	defer os.Remove(env.Name())
	if env.Chmod(0600) != nil {
		env.Close()
		return errors.New("private custody environment unavailable")
	}
	for _, key := range sortedMapKeys(values) {
		if _, err = fmt.Fprintf(env, "%s=%s\n", key, values[key]); err != nil {
			env.Close()
			return err
		}
	}
	if err = env.Close(); err != nil {
		return err
	}
	program, err := isolatedDeploymentProgram(container)
	if err != nil || len(program) == 0 {
		return errors.New("original custody program unavailable")
	}
	for i, value := range program {
		program[i] = isolatedNativeKubernetesExpansion(value, values)
	}
	r.Pending = "rtk-native-custody-" + strings.ReplaceAll(r.PodUID, "-", "")
	args := []string{"run", "--detach", "--platform", "linux/amd64", "--pull=never", "--name", r.Pending, "--label", "rtk.test.owner=" + h.c.foundationOwner, "--label", "rtk.test.custody-job=" + deploymentplan.String(deploymentplan.Map(job["metadata"])["uid"]), "--network", h.c.foundationNetwork, "--env-file", env.Name()}
	args = append(args, security...)
	args = append(args, mounts...)
	args = append(args, "--entrypoint", program[0], deploymentplan.String(container["image"]))
	args = append(args, program[1:]...)
	if !h.unchanged(r, false) {
		return errors.New("original custody inputs changed before native launch")
	}
	r.Attempted = true
	raw, err := exec.CommandContext(ctx, h.manager.docker, args...).Output()
	r.Container = strings.TrimSpace(string(raw))
	if err != nil || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(r.Container) {
		return errors.New("native custody launch outcome unavailable")
	}
	return h.record(ctx, r)
}
func (h *isolatedCustodyJobs) inspect(ctx context.Context, r *isolatedCustodyJob) (bool, error) {
	raw, err := exec.CommandContext(ctx, h.manager.docker, "inspect", "--format", `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.ExitCode}},{{json .State.StartedAt}},{{json .State.FinishedAt}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.custody-job")}},{{json .HostConfig.NetworkMode}}]`, r.Container).Output()
	var state []any
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(r.Object)["containers"])[0])
	if err != nil || json.Unmarshal(raw, &state) != nil || len(state) != 10 || state[0] != r.Container || state[1] != r.ImageID || state[2] != container["image"] || state[7] != h.c.foundationOwner || state[8] != deploymentplan.Map(r.Object["metadata"])["uid"] || state[9] != h.c.foundationNetwork {
		return false, errors.New("original native custody process unavailable")
	}
	running, ok := state[3].(bool)
	if !ok {
		return false, errors.New("native custody process state unavailable")
	}
	r.StartedAt = deploymentplan.String(state[5])
	if _, err = time.Parse(time.RFC3339Nano, r.StartedAt); err != nil {
		return false, err
	}
	if !running {
		code, ok := state[4].(float64)
		if !ok || code < 0 || code != float64(int(code)) {
			return false, errors.New("native custody exit unavailable")
		}
		r.ExitCode = int(code)
		r.FinishedAt = deploymentplan.String(state[6])
		if _, err = time.Parse(time.RFC3339Nano, r.FinishedAt); err != nil {
			return false, err
		}
	}
	return running, nil
}
func (h *isolatedCustodyJobs) record(ctx context.Context, r *isolatedCustodyJob) error {
	if r.Closed || r.Deleted || !h.unchanged(r, false) {
		return errors.New("original custody Job changed before observation")
	}
	running, err := h.inspect(ctx, r)
	if err != nil {
		return err
	}
	meta := deploymentplan.Map(r.Object["metadata"])
	ns, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(r.Object)["containers"])[0])
	phase, condition := "Running", "True"
	jobStatus := deploymentplan.Object{"active": float64(1)}
	state := deploymentplan.Object{"running": deploymentplan.Object{"startedAt": r.StartedAt}}
	if !running {
		condition = "False"
		phase = "Failed"
		kind := "Failed"
		jobStatus = deploymentplan.Object{"failed": float64(1)}
		if r.ExitCode == 0 {
			phase = "Succeeded"
			kind = "Complete"
			jobStatus = deploymentplan.Object{"succeeded": float64(1)}
		}
		jobStatus["conditions"] = []any{deploymentplan.Object{"type": kind, "status": "True"}}
		state = deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": float64(r.ExitCode), "startedAt": r.StartedAt, "finishedAt": r.FinishedAt, "containerID": "docker://" + r.Container}}
	}
	labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(r.Object["spec"])["template"])["metadata"]))
	labels = deploymentplan.Clone(deploymentplan.Map(labels["labels"]))
	if labels == nil {
		labels = deploymentplan.Object{}
	}
	labels["batch.kubernetes.io/controller-uid"], labels["batch.kubernetes.io/job-name"] = meta["uid"], name
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": r.PodName, "namespace": ns, "uid": r.PodUID, "resourceVersion": "1", "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "name": name, "uid": meta["uid"], "controller": true}}}, "spec": deploymentplan.Clone(environmentPKIPod(r.Object)), "status": deploymentplan.Object{"phase": phase, "conditions": []any{deploymentplan.Object{"type": "Ready", "status": condition}}, "containerStatuses": []any{deploymentplan.Object{"name": container["name"], "image": container["image"], "imageID": r.ImageID, "containerID": "docker://" + r.Container, "ready": running, "started": true, "restartCount": float64(0), "state": state}}}}
	return h.inventory(func() error {
		var current deploymentplan.Object
		if readExecutionJSON(filepath.Join(h.c.objects, "Job_"+ns+"_"+name+".json"), &current) != nil || deploymentplan.Map(current["metadata"])["uid"] != meta["uid"] {
			return errors.New("original custody Job owner changed")
		}
		current["status"] = jobStatus
		writer := &isolatedAccountRuntime{objects: h.c.objects}
		if err := h.writePodObservation(r, pod); err != nil {
			return err
		}
		return writer.writeObject(filepath.Join(h.c.objects, "Job_"+ns+"_"+name+".json"), current)
	})
}

// The caller holds the inventory lock and has just inspected the actual CID.
// A missing recorded Pod or a replaced owner is an unknown outcome, never
// permission to recreate the observation under the same filename.
func (h *isolatedCustodyJobs) writePodObservation(r *isolatedCustodyJob, pod deploymentplan.Object) error {
	bad := errors.New("original custody Pod observation changed")
	jobMeta := deploymentplan.Map(r.Object["metadata"])
	namespace := deploymentplan.String(jobMeta["namespace"])
	valid := func(object deploymentplan.Object) bool {
		meta := deploymentplan.Map(object["metadata"])
		if object["kind"] != "Pod" || meta["name"] != r.PodName || meta["namespace"] != namespace || meta["uid"] != r.PodUID || meta["deletionTimestamp"] != nil || !isolatedAccountControllerOwner(object, "Job", deploymentplan.String(jobMeta["name"]), jobMeta["uid"]) || deploymentplan.Digest(object["spec"]) != deploymentplan.Digest(environmentPKIPod(r.Object)) {
			return false
		}
		statuses := certIssuerObjectList(deploymentplan.Map(object["status"])["containerStatuses"])
		return len(statuses) == 1 && deploymentplan.Map(statuses[0])["name"] == "inspect" && deploymentplan.Map(statuses[0])["containerID"] == "docker://"+r.Container && deploymentplan.Map(statuses[0])["imageID"] == r.ImageID
	}
	if !valid(pod) {
		return bad
	}
	path := filepath.Join(h.c.objects, "Pod_"+namespace+"_"+r.PodName+".json")
	var previous deploymentplan.Object
	if r.PodRecorded {
		if readExecutionJSON(path, &previous) != nil || !valid(previous) {
			return bad
		}
	} else if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return bad
	}
	if err := (&isolatedAccountRuntime{objects: h.c.objects}).writeObject(path, pod); err != nil {
		return err
	}
	r.PodRecorded = true
	return nil
}

func (h *isolatedCustodyJobs) inventory(fn func() error) error {
	lock, err := os.OpenFile(filepath.Join(h.c.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return fn()
}
func (h *isolatedCustodyJobs) pod(namespace, target string) *isolatedCustodyJob {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	target = strings.TrimPrefix(strings.TrimPrefix(target, "Pod/"), "pod/")
	for _, r := range h.jobs {
		if deploymentplan.Map(r.Object["metadata"])["namespace"] == namespace && r.PodName == target {
			return r
		}
	}
	return nil
}
func (h *isolatedCustodyJobs) Wait(ctx context.Context, namespace, name string) error {
	for {
		r := h.job(namespace, strings.TrimPrefix(name, "Job/"))
		if r == nil {
			return errors.New("original custody Job not admitted")
		}
		r.mu.Lock()
		err := h.record(ctx, r)
		done := r.ExitCode >= 0
		code := r.ExitCode
		r.mu.Unlock()
		if err != nil {
			return err
		}
		if done {
			if code == 0 {
				return nil
			}
			return errors.New("native custody Job failed")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
func (h *isolatedCustodyJobs) Ready(ctx context.Context, namespace, target string) error {
	r := h.pod(namespace, target)
	if r == nil {
		return errors.New("original interactive custody Pod unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.Interactive {
		return errors.New("original interactive custody Pod unavailable")
	}
	if err := h.record(ctx, r); err != nil {
		return err
	}
	running, err := h.inspect(ctx, r)
	if err != nil {
		return err
	}
	if !running {
		return errors.New("native custody Pod stopped")
	}
	return nil
}
func (h *isolatedCustodyJobs) Logs(ctx context.Context, namespace, target, container string) ([]byte, error) {
	r := h.pod(namespace, target)
	if r == nil {
		return nil, errors.New("original custody log owner changed")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Closed || container != "inspect" || r.Deleted || !h.unchanged(r, false) {
		return nil, errors.New("original custody log owner changed")
	}
	if _, err := h.inspect(ctx, r); err != nil {
		return nil, err
	}
	raw, err := exec.CommandContext(ctx, h.manager.docker, "logs", r.Container).Output()
	if err != nil || len(raw) > 2<<20 {
		return nil, errors.New("bounded native custody logs unavailable")
	}
	return raw, nil
}
func (h *isolatedCustodyJobs) Execute(ctx context.Context, namespace, target, container string, argv []string, input []byte) ([]byte, int, error) {
	r := h.pod(namespace, target)
	if r == nil {
		return nil, -1, errors.New("original custody RPC scope unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Closed || !r.Interactive || container != "inspect" || r.Deleted || !h.unchanged(r, false) || len(argv) != 5 || argv[0] != "/app/serviceidentity-bootstrap" || argv[1] != "inspect-public-crl" && argv[1] != "apply-public-crl" || !filepath.IsAbs(argv[2]) || filepath.Clean(argv[2]) != argv[2] || !environmentBootstrapOwnerUUID.MatchString(argv[3]) || !environmentPreflightDigest.MatchString(argv[4]) || len(input) > 2<<20 {
		return nil, -1, errors.New("original custody RPC scope unavailable")
	}
	if running, err := h.inspect(ctx, r); err != nil || !running {
		return nil, -1, errors.New("native custody RPC process unavailable")
	}
	return executeIsolatedOwnedContainer(ctx, h.manager.docker, h.root, h.c.foundationOwner, h.c.foundationNetwork, r.Container, argv, input)
}
func isolatedCustodyDeleteOptions(body []byte, uid string) error {
	var options struct {
		APIVersion    string `json:"apiVersion"`
		Kind          string `json:"kind"`
		Preconditions struct {
			UID string `json:"uid"`
		} `json:"preconditions"`
		Grace       *int   `json:"gracePeriodSeconds"`
		Propagation string `json:"propagationPolicy"`
	}
	if len(body) > 64<<10 || decodeEnvironmentJSON(body, &options) != nil || options.APIVersion != "v1" || options.Kind != "DeleteOptions" || options.Preconditions.UID != uid || uid == "" || options.Grace == nil || *options.Grace != 0 || options.Propagation != "Foreground" {
		return errors.New("exact original custody Job delete preconditions required")
	}
	return nil
}
func (h *isolatedCustodyJobs) PrepareDelete(ctx context.Context, namespace, name string, body []byte) error {
	r := h.job(namespace, name)
	if r == nil {
		return errors.New("original custody Job deletion unavailable")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Closed || r.Deleted || !h.unchanged(r, false) {
		return errors.New("original custody Job deletion unavailable")
	}
	if err := isolatedCustodyDeleteOptions(body, deploymentplan.String(deploymentplan.Map(r.Object["metadata"])["uid"])); err != nil {
		return err
	}
	sha := environmentPreflightBytesSHA256(body)
	if r.DeleteSHA != "" && r.DeleteSHA != sha {
		return errors.New("original custody Job delete request changed")
	}
	r.DeleteSHA = sha
	if !r.Stopped {
		if err := h.stop(ctx, r); err != nil {
			return err
		}
		r.Stopped = true
	}
	return nil
}
func (h *isolatedCustodyJobs) stop(ctx context.Context, r *isolatedCustodyJob) error {
	id := r.Container
	if id == "" {
		id = r.Pending
	}
	if id == "" {
		return nil
	}
	raw, err := exec.CommandContext(ctx, h.manager.docker, "inspect", "--format", `{{.Id}}|{{index .Config.Labels "rtk.test.owner"}}|{{index .Config.Labels "rtk.test.custody-job"}}`, id).Output()
	parts := strings.Split(strings.TrimSpace(string(raw)), "|")
	if err != nil || len(parts) != 3 || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(parts[0]) {
		return errors.New("original native custody process stop cannot be verified")
	}
	if parts[1] != h.c.foundationOwner || parts[2] != deploymentplan.String(deploymentplan.Map(r.Object["metadata"])["uid"]) {
		return errors.New("foreign native custody process preserved")
	}
	id = parts[0]
	if exec.CommandContext(ctx, h.manager.docker, "rm", "--force", id).Run() != nil {
		return errors.New("native custody process stop outcome unavailable")
	}
	raw, err = exec.CommandContext(ctx, h.manager.docker, "ps", "--all", "--no-trunc", "--filter", "id="+id, "--format", "{{.ID}}").Output()
	if err != nil || len(bytes.TrimSpace(raw)) != 0 {
		return errors.New("native custody process absence unavailable")
	}
	return nil
}
func (h *isolatedCustodyJobs) AfterDelete(ctx context.Context, namespace, name string, body []byte) error {
	r := h.job(namespace, name)
	if r == nil {
		return errors.New("original custody deletion has no prepared request")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Closed || r.DeleteSHA == "" || r.DeleteSHA != environmentPreflightBytesSHA256(body) {
		return errors.New("original custody deletion has no prepared request")
	}
	if r.Deleted {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(h.c.objects, "Job_"+namespace+"_"+name+".json")); !os.IsNotExist(err) || !h.unchanged(r, true) {
		return errors.New("original custody API deletion not observed")
	}
	if !r.Stopped {
		return errors.New("native custody foreground GC was not completed")
	}
	if err := h.inventory(func() error {
		path := filepath.Join(h.c.objects, "Pod_"+namespace+"_"+r.PodName+".json")
		var pod deploymentplan.Object
		if err := readExecutionJSON(path, &pod); err != nil {
			if _, e := os.Lstat(path); os.IsNotExist(e) {
				return nil
			}
			return err
		}
		if deploymentplan.Map(pod["metadata"])["uid"] != r.PodUID || !isolatedAccountControllerOwner(pod, "Job", name, deploymentplan.Map(r.Object["metadata"])["uid"]) {
			return errors.New("replacement custody Pod preserved")
		}
		return os.Remove(path)
	}); err != nil {
		return err
	}
	r.Deleted = true
	if r.Projector != nil {
		r.Projector.close()
	}
	return nil
}
func (h *isolatedCustodyJobs) close() {
	h.mu.Lock()
	h.closed = true
	jobs := make([]*isolatedCustodyJob, 0, len(h.jobs))
	for _, r := range h.jobs {
		jobs = append(jobs, r)
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	for _, r := range jobs {
		r.mu.Lock()
		r.Closed = true
		if !r.Deleted {
			_ = h.stop(ctx, r)
		}
		if r.Projector != nil {
			r.Projector.close()
		}
		if r.Log != nil {
			r.Log.Close()
		}
		r.mu.Unlock()
	}
}

func TestIsolatedCustodyJobDeleteRejectsForeignAndUnconditional(t *testing.T) {
	valid := []byte(`{"apiVersion":"v1","kind":"DeleteOptions","preconditions":{"uid":"original-job"},"gracePeriodSeconds":0,"propagationPolicy":"Foreground"}`)
	if isolatedCustodyDeleteOptions(valid, "original-job") != nil {
		t.Fatal("original bounded cleanup refused")
	}
	for _, body := range [][]byte{bytes.Replace(valid, []byte("original-job"), []byte("foreign-job"), 1), bytes.Replace(valid, []byte(`"gracePeriodSeconds":0,`), nil, 1), append(append([]byte{}, valid...), []byte(` {}`)...)} {
		if isolatedCustodyDeleteOptions(body, "original-job") == nil {
			t.Fatal("foreign or unbounded Job delete accepted")
		}
	}
}

func TestIsolatedCustodyJobsMatchActualMaintainedRecipes(t *testing.T) {
	cfg, plan, runtime, service := createServiceRecipeFixture(t, "dev")
	shared, err := readStrictEnv(filepath.Join(mustWorkspaceRoot(t), "cloud_deploy/architectures/kubernetes/architecture.env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{deploymentRolloutTimeoutKey, "DEPLOYMENT_UPGRADE_WINDOW_SECONDS"} {
		if shared[key] == "" {
			t.Fatal("maintained bounded timeout missing", key)
		}
		cfg.Values[key] = shared[key]
	}
	cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "identities", "30s"
	binding, err := createEnvironmentCustodyBinding(cfg, plan, strings.Repeat("a", 64), strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	binding.ServiceRootSHA256 = service.Root.RootFingerprint
	definitions, err := renderEnvironmentCreateManagedServiceDefinitions(t.Context(), cfg, plan, runtime, service)
	if err != nil {
		t.Fatal(err)
	}
	definitions, err = projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, binding, "", definitions)
	if err != nil {
		t.Fatal(err)
	}
	owner := binding.Owners[0]
	var source deploymentplan.Object
	for _, definition := range definitions {
		if deploymentplan.ID(definition.Object) == "Deployment/"+owner.Namespace+"/"+owner.ID {
			source = environmentPKIPod(definition.Object)
		}
	}
	if source == nil || len(owner.Clients) == 0 {
		t.Fatal("original maintained owner missing")
	}
	state := owner.Clients[0].StatePath
	ref, err := newEnvironmentCustodyStateReference(cfg, binding, owner.Namespace, owner.StorageAliases[0], state, service.Root.RootFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	inspection, err := environmentCustodyInspectionJob(cfg, binding, ref, source, plan.Image, "", "", owner.Clients[0].Subject, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := environmentCustodyAdmissionRecords(binding, owner, strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
	jobs := []deploymentplan.Object{inspection}
	now := time.Now().UTC()
	for _, cutoff := range []time.Time{now.Add(time.Minute), now, now.Add(-time.Minute)} {
		batch, err := environmentCustodyAdmissionJob(cfg, binding, owner, source, plan.Image, "", environmentCustodyAdmissionBatch{ValidUntil: cutoff, Records: records})
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, batch)
	}
	for _, projection := range []bool{false, true} {
		job, err := environmentCustodyScopedJob(cfg, binding, owner.Namespace, owner.StorageAliases[0], state, source, plan.Image, "", []any{"/bin/sh", "-ec", "trap 'exit 0' TERM INT; while :; do sleep 1; done"}, projection)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	before := deploymentplan.Digest(source)
	for variant, job := range jobs {
		deploymentplan.Map(job["metadata"])["name"] = "pki-custody-inspect-" + strings.Repeat("d", 32)
		deploymentplan.Map(job["metadata"])["uid"] = "11111111-1111-4111-8111-111111111111"
		deploymentplan.Map(job["spec"])["activeDeadlineSeconds"] = float64(1)
		if !isolatedCustodyRecipeMatches(cfg, binding, job, source, plan.Image, "") {
			t.Fatalf("actual maintained custody recipe refused: variant=%d command=%v", variant, managedNamedField(environmentPKIPod(job)["containers"], "inspect")["command"])
		}
		command := certIssuerObjectList(deploymentplan.Map(certIssuerObjectList(environmentPKIPod(job)["containers"])[0])["command"])
		if len(command) == 3 && command[1] == "inspect-admitted-batch" {
			changed := deploymentplan.Clone(job)
			changedCommand := certIssuerObjectList(deploymentplan.Map(certIssuerObjectList(environmentPKIPod(changed)["containers"])[0])["command"])
			var zero environmentCustodyAdmissionBatch
			if decodeEnvironmentJSON([]byte(deploymentplan.String(command[2])), &zero) != nil {
				t.Fatal("maintained admission batch unavailable")
			}
			zero.ValidUntil = time.Time{}
			changedCommand[2] = string(mustProviderRecoveryJSON(zero))
			if isolatedCustodyRecipeMatches(cfg, binding, changed, source, plan.Image, "") {
				t.Fatal("zero admission inspection cutoff accepted")
			}
		}
		changed := deploymentplan.Clone(job)
		deploymentplan.Map(certIssuerObjectList(environmentPKIPod(changed)["containers"])[0])["image"] = "foreign@sha256:" + strings.Repeat("e", 64)
		if isolatedCustodyRecipeMatches(cfg, binding, changed, source, plan.Image, "") {
			t.Fatal("foreign image accepted")
		}
		changed = deploymentplan.Clone(job)
		environmentPKIPod(changed)["serviceAccountName"] = "foreign"
		if isolatedCustodyRecipeMatches(cfg, binding, changed, source, plan.Image, "") {
			t.Fatal("foreign native service account accepted")
		}
	}
	if deploymentplan.Digest(source) != before {
		t.Fatal("original maintained source mutated")
	}
}

func TestIsolatedCustodyPodObservationPreservesForeignAndMissingOwners(t *testing.T) {
	objects := t.TempDir()
	if err := os.Chmod(objects, 0700); err != nil {
		t.Fatal(err)
	}
	namespace, name := "video-cloud-dev-video-cloud", "pki-custody-inspect-"+strings.Repeat("a", 32)
	spec := deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "inspect", "image": isolatedPKINativeImage}}}
	jobUID := "11111111-1111-4111-8111-111111111111"
	r := &isolatedCustodyJob{Object: deploymentplan.Object{"kind": "Job", "metadata": deploymentplan.Object{"name": name, "namespace": namespace, "uid": jobUID}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": spec}}}, PodName: name + "-native-0", PodUID: "22222222-2222-4222-8222-222222222222", Container: strings.Repeat("b", 64), ImageID: "sha256:" + strings.Repeat("c", 64)}
	pod := deploymentplan.Object{"kind": "Pod", "metadata": deploymentplan.Object{"name": r.PodName, "namespace": namespace, "uid": r.PodUID, "ownerReferences": []any{deploymentplan.Object{"kind": "Job", "name": name, "uid": jobUID, "controller": true}}}, "spec": deploymentplan.Clone(spec), "status": deploymentplan.Object{"containerStatuses": []any{deploymentplan.Object{"name": "inspect", "containerID": "docker://" + r.Container, "imageID": r.ImageID}}}}
	h := &isolatedCustodyJobs{c: &isolatedOpenBaoFirstController{objects: objects}}
	if err := h.writePodObservation(r, pod); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(objects, "Pod_"+namespace+"_"+r.PodName+".json")
	for _, change := range []string{"uid", "container"} {
		foreign := deploymentplan.Clone(pod)
		if change == "uid" {
			deploymentplan.Map(foreign["metadata"])["uid"] = "33333333-3333-4333-8333-333333333333"
		} else {
			deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(foreign["status"])["containerStatuses"])[0])["containerID"] = "docker://" + strings.Repeat("d", 64)
		}
		raw, _ := json.Marshal(foreign)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if h.writePodObservation(r, pod) == nil {
			t.Fatal("foreign Pod owner/runtime overwritten", change)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, raw) {
			t.Fatal("foreign observation changed", change)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if h.writePodObservation(r, pod) == nil {
		t.Fatal("disappeared original Pod silently recreated")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("missing original Pod filename recreated")
	}
}
