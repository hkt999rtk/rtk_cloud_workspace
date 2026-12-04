package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This is only the external StatefulSet controller's OnDelete model. The
// official CLI still authorizes and conditionally deletes the exact old Pod,
// then unseals the real replacement with its original retained share. Native
// applications retain all TLS, identity, custody and acknowledgment behavior.
// The ordinary foundation cleanup continues owning the retained data/audit root.
type isolatedOpenBaoOnDelete struct {
	mu                                                                         sync.Mutex
	c                                                                          *isolatedOpenBaoFirstController
	manager                                                                    *isolatedDeploymentRuntime
	root                                                                       string
	target                                                                     isolatedDeploymentAdmission
	targetObject                                                               deploymentplan.Object
	targetInputs                                                               map[string]deploymentplan.Object
	snapshot, revision, sourcePodUID, sourcePodRV, sourceContainer, requestSHA string
	sourcePod                                                                  deploymentplan.Object
	generation                                                                 *isolatedDeploymentGeneration
	sourceManaged                                                              *isolatedDeploymentGeneration
	attempted, stopped, published                                              bool
}

func newIsolatedOpenBaoOnDelete(t *testing.T, c *isolatedOpenBaoFirstController, m *isolatedDeploymentRuntime) *isolatedOpenBaoOnDelete {
	t.Helper()
	if c == nil || m == nil || m.c != c || c.cfg.Environment != "dev" || !isolatedMigrationControllerRootValid(c.volumeParent) || !isolatedMigrationControllerRootValid(c.objects) {
		t.Fatal("original native OnDelete controller required")
	}
	root, err := os.MkdirTemp(c.volumeParent, "openbao-ondelete-")
	if err != nil || os.Chmod(root, 0700) != nil {
		t.Fatal("private OnDelete state unavailable")
	}
	h := &isolatedOpenBaoOnDelete{c: c, manager: m, root: root}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go h.refreshProjection(ctx)
	return h
}

// Kubelet updates a mounted ConfigMap independently of reads by the CLI.
// Only the already-running generation's admitted public session reference can
// refresh; rejected/unfinished child writes leave its original bytes intact.
func (h *isolatedOpenBaoOnDelete) refreshProjection(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.mu.Lock()
			m := h.manager
			m.mu.Lock()
			if g := h.generation; g != nil && h.sourceManaged == nil && g.Projector != nil && !m.unchanged(g) {
				refresh, cancel := context.WithTimeout(ctx, 5*time.Second)
				_ = m.refreshOpenBaoSessionProjection(refresh, g)
				cancel()
			}
			m.mu.Unlock()
			h.mu.Unlock()
		}
	}
}

// Observe handles a managed desired template and all its subsequent reads.
// Before the actual conditional DELETE it publishes only controller observation
// of the desired revision, preserving the original live Pod and its old revision.
// Afterwards it publishes Running first; Ready is derived from real probes.
// A managed successor must still derive from the same admitted controller and
// the actual currently owned Pod; changing the desired template alone grants
// neither permission to stop the old process nor readiness for the new one.
func isolatedValidateManagedOpenBaoSuccessor(g *isolatedDeploymentGeneration, current, pod deploymentplan.Object, admission isolatedDeploymentAdmission) error {
	bad := errors.New("managed OpenBao successor lacks its original admitted owner")
	if g == nil || g.Object == nil || !environmentPreflightDigest.MatchString(admission.Parent) || !environmentPreflightDigest.MatchString(admission.Child) {
		return bad
	}
	r := admission.Resource
	if r.Action != "update" || r.ID != g.ID || r.UID != g.UID || r.Baseline == nil || deploymentplan.ID(current) != g.ID || deploymentplan.Map(current["metadata"])["uid"] != g.UID || deploymentplan.Digest(deploymentplan.Projection(r.Baseline)) != deploymentplan.Digest(deploymentplan.Projection(g.Object)) || !deploymentplan.Matches(r.Desired, current) || deploymentplan.Digest(deploymentplan.Projection(current)) == deploymentplan.Digest(deploymentplan.Projection(g.Object)) {
		return bad
	}
	meta := deploymentplan.Map(pod["metadata"])
	if meta["uid"] != g.PodUID || meta["name"] != g.PodName && g.PodName != "" || validateOpenBaoPodOwner(current, pod) != nil {
		return bad
	}
	wanted := deploymentplan.Clone(environmentPKIPod(g.Object))
	for _, raw := range certIssuerObjectList(deploymentplan.Map(g.Object["spec"])["volumeClaimTemplates"]) {
		name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
		wanted["volumes"] = append(certIssuerObjectList(wanted["volumes"]), deploymentplan.Object{"name": name, "persistentVolumeClaim": deploymentplan.Object{"claimName": name + "-openbao-0"}})
	}
	if deploymentplan.Digest(pod["spec"]) != deploymentplan.Digest(wanted) {
		return bad
	}
	return nil
}

// Verify every original process and referenced object independently of the
// new desired template. Synthetic projected-token material is not an API object.
func (h *isolatedOpenBaoOnDelete) verifyManagedSource(ctx context.Context, g *isolatedDeploymentGeneration, pod deploymentplan.Object) error {
	m := h.manager
	if m.active[g.ID] != g || m.inspectSandbox(ctx, g) != nil {
		return errors.New("managed OpenBao source owner or sandbox changed")
	}
	for _, actual := range g.Containers {
		if _, _, err := m.inspectContainerState(ctx, g, actual); err != nil {
			return err
		}
	}
	statuses := certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])
	if len(statuses) != len(g.Containers) {
		return errors.New("managed OpenBao source container inventory changed")
	}
	seen := map[string]bool{}
	for _, raw := range statuses {
		status := deploymentplan.Map(raw)
		name := deploymentplan.String(status["name"])
		actual, ok := g.Containers[name]
		if !ok || seen[name] || status["containerID"] != "docker://"+actual.ID {
			return errors.New("managed OpenBao source container owner changed")
		}
		seen[name] = true
	}
	return m.verifyCapturedNativeInputIdentities(g.Inputs)
}

func (h *isolatedOpenBaoOnDelete) Observe(ctx context.Context) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.observe(ctx)
}
func (h *isolatedOpenBaoOnDelete) observe(ctx context.Context) (bool, error) {
	m, c := h.manager, h.c
	var current deploymentplan.Object
	if err := readExecutionJSON(filepath.Join(c.objects, "StatefulSet_"+c.namespace+"_openbao.json"), &current); err != nil {
		return false, nil
	}
	managed := false
	for _, raw := range certIssuerObjectList(environmentPKIPod(current)["containers"]) {
		if deploymentplan.Map(raw)["name"] == "openbao-pki" {
			managed = true
		}
	}
	if !managed {
		if h.targetObject != nil {
			return true, errors.New("admitted managed OpenBao template was replaced")
		}
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.sourceManaged != nil {
		object, _, snapshot, err := m.load("StatefulSet", c.namespace, "openbao")
		if err != nil || snapshot != h.snapshot || deploymentplan.Map(object["metadata"])["uid"] != h.target.Resource.UID {
			return true, errors.New("pending managed OpenBao successor changed")
		}
		return true, h.recordPending()
	}
	if h.generation != nil {
		if !m.unchanged(h.generation) && deploymentplan.Digest(deploymentplan.Projection(current)) != deploymentplan.Digest(deploymentplan.Projection(h.generation.Object)) {
			object, inputs, snapshot, err := m.load("StatefulSet", c.namespace, "openbao")
			if err != nil {
				return true, err
			}
			admission, err := m.admission(object)
			if err != nil {
				return true, err
			}
			var pod deploymentplan.Object
			if readExecutionJSON(filepath.Join(c.objects, "Pod_"+c.namespace+"_openbao-0.json"), &pod) != nil {
				return true, errors.New("managed OpenBao source Pod unavailable")
			}
			if err := isolatedValidateManagedOpenBaoSuccessor(h.generation, object, pod, admission); err != nil {
				return true, err
			}
			if err := h.verifyManagedSource(ctx, h.generation, pod); err != nil {
				return true, err
			}
			for _, name := range []string{"data", "audit"} {
				if _, err := isolatedNativeJobPVC(c, c.namespace, name+"-openbao-0", inputs, m.pvcRoots); err != nil {
					return true, err
				}
			}
			h.target, h.targetObject, h.targetInputs, h.snapshot = admission, object, inputs, snapshot
			h.revision = "isolated-" + deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"]))[:16]
			h.sourceManaged = h.generation
			h.sourcePod, h.sourcePodUID, h.sourcePodRV = deploymentplan.Clone(pod), h.generation.PodUID, deploymentplan.String(deploymentplan.Map(pod["metadata"])["resourceVersion"])
			h.sourceContainer = h.generation.Containers["openbao"].ID
			h.requestSHA, h.attempted = "", false
			return true, h.recordPending()
		}
		if !m.unchanged(h.generation) {
			if err := m.refreshOpenBaoSessionProjection(ctx, h.generation); err != nil {
				return true, err
			}
		}
		if !m.unchanged(h.generation) {
			return true, errors.New("original managed OpenBao runtime input changed")
		}
		ready := m.ready(ctx, h.generation) == nil
		return true, h.record(ctx, ready)
	}
	if h.attempted {
		return true, errors.New("original managed OpenBao launch outcome requires reconciliation")
	}
	object, inputs, snapshot, err := m.load("StatefulSet", c.namespace, "openbao")
	if err != nil {
		return true, err
	}
	if h.targetObject != nil {
		if snapshot != h.snapshot || deploymentplan.Map(object["metadata"])["uid"] != deploymentplan.Map(h.targetObject["metadata"])["uid"] {
			return true, errors.New("pending managed OpenBao target changed")
		}
		return true, h.recordPending()
	}
	admission, err := m.admission(object)
	if err != nil {
		return true, err
	}
	resource := admission.Resource
	if resource.Action != "update" || resource.UID == "" || resource.Baseline == nil || deploymentplan.ID(object) != "StatefulSet/"+c.namespace+"/openbao" || resource.UID != deploymentplan.Map(object["metadata"])["uid"] || deploymentplan.Map(deploymentplan.Map(object["spec"])["updateStrategy"])["type"] != "OnDelete" {
		return true, errors.New("managed OpenBao requires its exact original OnDelete update")
	}
	if c.rpc == nil || c.podUID == "" || !c.rpc.containerOwned() {
		return true, errors.New("original native OpenBao source unavailable")
	}
	var pod deploymentplan.Object
	if readExecutionJSON(filepath.Join(c.objects, "Pod_"+c.namespace+"_openbao-0.json"), &pod) != nil || validateOpenBaoPodOwner(object, pod) != nil || deploymentplan.Map(pod["metadata"])["uid"] != c.podUID {
		return true, errors.New("original OpenBao Pod owner changed")
	}
	for _, group := range []string{"containers", "initContainers"} {
		before, actual := environmentPKIPod(resource.Baseline)[group], deploymentplan.Map(pod["spec"])[group]
		if len(certIssuerObjectList(before)) != len(certIssuerObjectList(actual)) || before != nil && !deploymentplan.Matches(deploymentplan.Object{"kind": "Pod", "spec": deploymentplan.Object{group: before}}, deploymentplan.Object{"kind": "Pod", "spec": deploymentplan.Map(pod["spec"])}) {
			return true, errors.New("original OpenBao Pod differs from admitted baseline")
		}
	}
	statuses := certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])
	if len(statuses) != 1 || deploymentplan.Map(statuses[0])["name"] != "openbao" || deploymentplan.Map(statuses[0])["containerID"] != "docker://"+c.rpc.container {
		return true, errors.New("original OpenBao source process changed")
	}
	// Qualify both original actual storage roots before any source is stopped.
	for _, name := range []string{"data", "audit"} {
		if _, err := isolatedNativeJobPVC(c, c.namespace, name+"-openbao-0", inputs, m.pvcRoots); err != nil {
			return true, err
		}
	}
	h.target, h.targetObject, h.targetInputs, h.snapshot = admission, object, inputs, snapshot
	h.revision = "isolated-" + deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"]))[:16]
	h.sourcePod, h.sourcePodUID, h.sourcePodRV, h.sourceContainer = deploymentplan.Clone(pod), c.podUID, deploymentplan.String(deploymentplan.Map(pod["metadata"])["resourceVersion"]), c.rpc.container
	return true, h.recordPending()
}

func isolatedOpenBaoDeleteOptions(raw []byte, uid, version string) error {
	var options struct {
		APIVersion    string `json:"apiVersion"`
		Kind          string `json:"kind"`
		Propagation   string `json:"propagationPolicy"`
		Preconditions struct {
			UID             string `json:"uid"`
			ResourceVersion string `json:"resourceVersion"`
		} `json:"preconditions"`
		DryRun []string `json:"dryRun,omitempty"`
	}
	if len(raw) > 64<<10 || decodeEnvironmentJSON(raw, &options) != nil || options.APIVersion != "v1" || options.Kind != "DeleteOptions" || options.Propagation != "Foreground" || len(options.DryRun) != 0 || uid == "" || version == "" || options.Preconditions.UID != uid || options.Preconditions.ResourceVersion != version {
		return errors.New("OnDelete requires exact original real-delete preconditions")
	}
	return nil
}

// Root's kubectl transport calls this only for non-dry-run DELETE of exactly
// /api/v1/namespaces/<original>/pods/openbao-0, before the existing simulated
// Kubernetes API applies that same body. It neither deletes nor stops anything.
func (h *isolatedOpenBaoOnDelete) PrepareDelete(ctx context.Context, body []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	handled, err := h.observe(ctx)
	if err != nil {
		return err
	}
	if !handled || h.targetObject == nil || h.generation != nil && h.sourceManaged == nil || h.attempted {
		return errors.New("OnDelete has no original pending controlled restart")
	}
	if err := isolatedOpenBaoDeleteOptions(body, h.sourcePodUID, h.sourcePodRV); err != nil {
		return err
	}
	var pod deploymentplan.Object
	if readExecutionJSON(filepath.Join(h.c.objects, "Pod_"+h.c.namespace+"_openbao-0.json"), &pod) != nil || deploymentplan.Digest(pod) != deploymentplan.Digest(h.sourcePod) {
		return errors.New("original OnDelete source changed before conditional deletion")
	}
	if h.sourceManaged != nil {
		h.manager.mu.Lock()
		err := h.verifyManagedSource(ctx, h.sourceManaged, pod)
		h.manager.mu.Unlock()
		if err != nil {
			return err
		}
	} else if h.c.rpc == nil || h.c.rpc.container != h.sourceContainer || !h.c.rpc.containerOwned() {
		return errors.New("original OnDelete source changed before conditional deletion")
	}
	sha := environmentPreflightBytesSHA256(body)
	if h.requestSHA != "" {
		if h.requestSHA == sha {
			return nil
		}
		return errors.New("original OnDelete request changed")
	}
	intent := deploymentplan.Object{"parent": h.target.Parent, "child": h.target.Child, "controller_uid": h.target.Resource.UID, "source_pod_uid": h.sourcePodUID, "source_pod_version": h.sourcePodRV, "source_container": h.sourceContainer, "target_snapshot": h.snapshot, "target_revision": h.revision, "delete_request_sha256": sha}
	raw, _ := json.Marshal(intent)
	file, err := os.OpenFile(filepath.Join(h.root, "delete-intent-"+h.snapshot+".json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("original OnDelete intent already exists or is unavailable")
	}
	_, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("original OnDelete intent outcome unavailable")
	}
	h.requestSHA = sha
	return nil
}

// Root calls this after that actual external API command returned success.
// The old Pod file must truly be absent. No hypothetical deletion or desired
// spec alone can stop the old process or authorize a second native provider.
func (h *isolatedOpenBaoOnDelete) AfterDelete(ctx context.Context, body []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.requestSHA == "" || environmentPreflightBytesSHA256(body) != h.requestSHA || isolatedOpenBaoDeleteOptions(body, h.sourcePodUID, h.sourcePodRV) != nil {
		return errors.New("OnDelete completion has no original admitted request")
	}
	if h.generation != nil && h.sourceManaged == nil {
		h.manager.mu.Lock()
		defer h.manager.mu.Unlock()
		return h.record(ctx, h.manager.ready(ctx, h.generation) == nil)
	}
	if h.attempted {
		return errors.New("original managed OpenBao launch outcome remains uncertain")
	}
	if _, err := os.Lstat(filepath.Join(h.c.objects, "Pod_"+h.c.namespace+"_openbao-0.json")); !os.IsNotExist(err) {
		return errors.New("actual original OpenBao Pod deletion is not observed")
	}
	m, c := h.manager, h.c
	m.mu.Lock()
	defer m.mu.Unlock()
	object, inputs, snapshot, err := m.load("StatefulSet", c.namespace, "openbao")
	if err != nil || snapshot != h.snapshot {
		return errors.New("admitted managed OpenBao target changed after deletion")
	}
	admission, err := m.admission(object)
	if err != nil || admission.Child != h.target.Child || admission.Parent != h.target.Parent || admission.Resource.UID != h.target.Resource.UID {
		return errors.New("original managed OpenBao child no longer authorizes source handoff")
	}
	if h.sourceManaged != nil {
		if err := h.verifyManagedSource(ctx, h.sourceManaged, h.sourcePod); err != nil {
			return err
		}
		h.attempted = true // Unknown stops are never silently retried.
		if err := m.stopIsolatedNativeGenerationWithoutObservationLock(ctx, h.sourceManaged, true); err != nil {
			return err
		}
		delete(m.active, h.sourceManaged.ID)
		h.generation, h.sourceManaged = nil, nil
		h.published = false
	} else {
		if c.rpc == nil || c.rpc.container != h.sourceContainer || !c.rpc.containerOwned() {
			return errors.New("original provider process cannot be verified before stop")
		}
		h.attempted = true // Retain an uncertain attempt; never silently launch twice.
		if exec.CommandContext(ctx, m.docker, "stop", "--time", "10", h.sourceContainer).Run() != nil {
			return errors.New("original native OpenBao stop outcome unavailable")
		}
		if c.initialTokenStop != nil {
			c.initialTokenStop()
		}
		// The original provider uses --rm. An inspected surviving process is allowed
		// only when definitely stopped; Docker/API failures never prove its absence.
		raw, inspectErr := exec.CommandContext(ctx, m.docker, "inspect", "--format", "{{.State.Running}}", h.sourceContainer).Output()
		if inspectErr == nil {
			if strings.TrimSpace(string(raw)) != "false" {
				return errors.New("original native OpenBao process is still running")
			}
		} else {
			var exit *exec.ExitError
			if !errors.As(inspectErr, &exit) || exit.ExitCode() != 1 {
				return errors.New("original provider absence cannot be confirmed")
			}
			// A successful filtered list distinguishes definitive absence from an
			// unavailable daemon after the inspected exact-ID stop completed.
			listed, listErr := exec.CommandContext(ctx, m.docker, "ps", "--all", "--no-trunc", "--filter", "id="+h.sourceContainer, "--format", "{{.ID}}").Output()
			if listErr != nil || strings.TrimSpace(string(listed)) != "" {
				return errors.New("original provider absence is not definitive")
			}
		}
	}
	h.stopped = true
	uid := deploymentplan.String(deploymentplan.Map(object["metadata"])["uid"])
	template := deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"]))
	generation := &isolatedDeploymentGeneration{ID: deploymentplan.ID(object), UID: uid, Snapshot: snapshot, Template: template, Child: admission.Child, Object: object, Inputs: inputs, Containers: map[string]isolatedDeploymentContainer{}, Initializers: map[string]isolatedDeploymentContainer{}, Targets: map[int]string{}, PodName: "openbao-0"}
	generation.PodUID, err = isolatedOpenBaoMockUUID()
	if err != nil {
		return err
	}
	if m.active[generation.ID] != nil {
		return errors.New("another managed OpenBao generation already owns this source")
	}
	file, err := os.OpenFile(filepath.Join(m.root, "intent-"+uid+"-"+snapshot), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("original native replacement intent unavailable")
	}
	_, writeErr := io.WriteString(file, admission.Child+"\n"+snapshot+"\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("native replacement intent outcome unavailable")
	}
	// No generic initialHandoff is called. This exact previous process has been
	// conditionally deleted and definitively stopped; both original PVCs persist.
	h.generation = generation
	m.active[generation.ID] = generation
	m.history = append(m.history, generation)
	if err := m.launchLocked(ctx, generation, admission); err != nil {
		return err
	}
	return h.record(ctx, m.ready(ctx, generation) == nil)
}

func (h *isolatedOpenBaoOnDelete) inventory(fn func() error) error {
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
func isolatedOnDeleteResourceVersion(meta deploymentplan.Object) string {
	old := deploymentplan.String(meta["resourceVersion"])
	value, err := strconv.ParseUint(old, 10, 63)
	if err == nil {
		return strconv.FormatUint(value+1, 10)
	}
	return "isolated-ondelete-" + environmentPreflightBytesSHA256([]byte(old))[:16]
}
func (h *isolatedOpenBaoOnDelete) recordPending() error {
	return h.inventory(func() error {
		var current, pod deploymentplan.Object
		if readExecutionJSON(filepath.Join(h.c.objects, "StatefulSet_"+h.c.namespace+"_openbao.json"), &current) != nil || readExecutionJSON(filepath.Join(h.c.objects, "Pod_"+h.c.namespace+"_openbao-0.json"), &pod) != nil || deploymentplan.Digest(pod) != deploymentplan.Digest(h.sourcePod) || !deploymentplan.Matches(h.target.Resource.Desired, current) || deploymentplan.Map(current["metadata"])["uid"] != h.target.Resource.UID {
			return errors.New("original OnDelete pending owners changed")
		}
		status := deploymentplan.Clone(deploymentplan.Map(current["status"]))
		if status == nil {
			status = deploymentplan.Object{}
		}
		meta := deploymentplan.Map(current["metadata"])
		status["observedGeneration"], status["updateRevision"], status["updatedReplicas"] = meta["generation"], h.revision, float64(0)
		status["currentRevision"] = deploymentplan.Map(deploymentplan.Map(h.sourcePod["metadata"])["labels"])["controller-revision-hash"]
		if deploymentplan.Digest(status) == deploymentplan.Digest(current["status"]) {
			return nil
		}
		current["status"] = status
		meta["resourceVersion"] = isolatedOnDeleteResourceVersion(meta)
		return (&isolatedAccountRuntime{objects: h.c.objects}).writeObject(filepath.Join(h.c.objects, "StatefulSet_"+h.c.namespace+"_openbao.json"), current)
	})
}
func (h *isolatedOpenBaoOnDelete) record(ctx context.Context, ready bool) error {
	g, m, c := h.generation, h.manager, h.c
	if g != nil && !m.unchanged(g) {
		if err := m.refreshOpenBaoSessionProjection(ctx, g); err != nil {
			return err
		}
	}
	if g == nil || !h.stopped || !m.unchanged(g) || m.inspectSandbox(ctx, g) != nil {
		return errors.New("managed OpenBao has no exact actual replacement")
	}
	podSpec := deploymentplan.Clone(environmentPKIPod(g.Object))
	for _, raw := range certIssuerObjectList(deploymentplan.Map(g.Object["spec"])["volumeClaimTemplates"]) {
		name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
		podSpec["volumes"] = append(certIssuerObjectList(podSpec["volumes"]), deploymentplan.Object{"name": name, "persistentVolumeClaim": deploymentplan.Object{"claimName": name + "-openbao-0"}})
	}
	if len(g.Containers) != len(certIssuerObjectList(podSpec["containers"])) || len(g.Initializers) != len(certIssuerObjectList(podSpec["initContainers"])) {
		return errors.New("managed OpenBao actual container inventory incomplete")
	}
	var statuses, initializers []any
	for _, raw := range certIssuerObjectList(podSpec["containers"]) {
		container := deploymentplan.Map(raw)
		actual := g.Containers[deploymentplan.String(container["name"])]
		if m.inspectContainer(ctx, g, actual, true) != nil {
			return errors.New("managed OpenBao actual provider process unavailable")
		}
		statuses = append(statuses, deploymentplan.Object{"name": actual.Name, "image": actual.Image, "imageID": actual.ImageID, "containerID": "docker://" + actual.ID, "ready": ready, "started": true, "state": deploymentplan.Object{"running": deploymentplan.Object{"startedAt": actual.StartedAt}}})
	}
	for _, raw := range certIssuerObjectList(podSpec["initContainers"]) {
		container := deploymentplan.Map(raw)
		actual := g.Initializers[deploymentplan.String(container["name"])]
		if actual.ExitCode != 0 || m.inspectContainer(ctx, g, actual, false) != nil {
			return errors.New("managed OpenBao native initializer outcome unavailable")
		}
		initializers = append(initializers, deploymentplan.Object{"name": actual.Name, "image": actual.Image, "imageID": actual.ImageID, "containerID": "docker://" + actual.ID, "ready": false, "state": deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": float64(actual.ExitCode)}}})
	}
	if ready && m.ready(ctx, g) != nil {
		return errors.New("managed OpenBao readiness lacks its native probes")
	}
	return h.inventory(func() error {
		var controller deploymentplan.Object
		if readExecutionJSON(filepath.Join(c.objects, "StatefulSet_"+c.namespace+"_openbao.json"), &controller) != nil || deploymentplan.Map(controller["metadata"])["uid"] != g.UID || !deploymentplan.Matches(isolatedNativeRuntimeObject(g.Object), isolatedNativeRuntimeObject(controller)) {
			return errors.New("managed OpenBao replacement controller changed")
		}
		labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(g.Object["spec"])["template"])["metadata"])["labels"]))
		if labels == nil {
			labels = deploymentplan.Object{}
		}
		labels["controller-revision-hash"] = h.revision
		condition := "False"
		readyReplicas := float64(0)
		if ready {
			condition = "True"
			readyReplicas = 1
		}
		pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "openbao-0", "namespace": c.namespace, "uid": g.PodUID, "resourceVersion": "1", "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "openbao", "uid": g.UID, "controller": true}}}, "spec": podSpec, "status": deploymentplan.Object{"phase": "Running", "podIP": g.PodIP, "conditions": []any{deploymentplan.Object{"type": "Ready", "status": condition}}, "containerStatuses": statuses, "initContainerStatuses": initializers}}
		if err := h.writeReplacementPodObservation(pod); err != nil {
			return err
		}
		writer := &isolatedAccountRuntime{objects: c.objects}
		meta := deploymentplan.Map(controller["metadata"])
		currentRevision := deploymentplan.Map(deploymentplan.Map(h.sourcePod["metadata"])["labels"])["controller-revision-hash"]
		if ready {
			currentRevision = h.revision
		}
		status := deploymentplan.Object{"observedGeneration": meta["generation"], "currentRevision": currentRevision, "updateRevision": h.revision, "replicas": float64(1), "currentReplicas": float64(1), "updatedReplicas": float64(1), "readyReplicas": readyReplicas}
		if deploymentplan.Digest(status) != deploymentplan.Digest(controller["status"]) {
			controller["status"] = status
			meta["resourceVersion"] = isolatedOnDeleteResourceVersion(meta)
			return writer.writeObject(filepath.Join(c.objects, "StatefulSet_"+c.namespace+"_openbao.json"), controller)
		}
		return nil
	})
}

// The caller holds the inventory lock and has just inspected every native
// process. Only status and resourceVersion can advance this published owner;
// missing or foreign observations never authorize recreating its Pod identity.
func (h *isolatedOpenBaoOnDelete) writeReplacementPodObservation(pod deploymentplan.Object) error {
	bad := errors.New("original managed OpenBao Pod observation changed")
	g := h.generation
	if g == nil || g.UID == "" || g.PodUID == "" || h.revision == "" {
		return bad
	}
	wantedSpec := deploymentplan.Clone(environmentPKIPod(g.Object))
	for _, raw := range certIssuerObjectList(deploymentplan.Map(g.Object["spec"])["volumeClaimTemplates"]) {
		name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
		wantedSpec["volumes"] = append(certIssuerObjectList(wantedSpec["volumes"]), deploymentplan.Object{"name": name, "persistentVolumeClaim": deploymentplan.Object{"claimName": name + "-openbao-0"}})
	}
	valid := func(object deploymentplan.Object) bool {
		meta := deploymentplan.Map(object["metadata"])
		if object["apiVersion"] != "v1" || object["kind"] != "Pod" || meta["name"] != "openbao-0" || meta["namespace"] != h.c.namespace || meta["uid"] != g.PodUID || validateOpenBaoPodOwner(g.Object, object) != nil || deploymentplan.Map(meta["labels"])["controller-revision-hash"] != h.revision || deploymentplan.Digest(object["spec"]) != deploymentplan.Digest(wantedSpec) {
			return false
		}
		for _, group := range []struct {
			spec, status string
			actual       map[string]isolatedDeploymentContainer
			init         bool
		}{{"containers", "containerStatuses", g.Containers, false}, {"initContainers", "initContainerStatuses", g.Initializers, true}} {
			declared := certIssuerObjectList(wantedSpec[group.spec])
			statuses := certIssuerObjectList(deploymentplan.Map(object["status"])[group.status])
			if len(declared) != len(group.actual) || len(statuses) != len(declared) {
				return false
			}
			seen := map[string]bool{}
			for _, raw := range statuses {
				status := deploymentplan.Map(raw)
				name := deploymentplan.String(status["name"])
				actual, ok := group.actual[name]
				wanted := managedNamedField(declared, name)
				if !ok || seen[name] || wanted == nil || actual.Name != name || wanted["image"] != actual.Image || status["image"] != actual.Image || status["imageID"] != actual.ImageID || status["containerID"] != "docker://"+actual.ID {
					return false
				}
				seen[name] = true
				if group.init && (actual.ExitCode != 0 || deploymentplan.Map(deploymentplan.Map(status["state"])["terminated"])["exitCode"] != float64(actual.ExitCode)) {
					return false
				}
			}
		}
		return true
	}
	if !valid(pod) {
		return bad
	}
	immutable := func(object deploymentplan.Object) deploymentplan.Object {
		out := deploymentplan.Clone(object)
		delete(out, "status")
		delete(deploymentplan.Map(out["metadata"]), "resourceVersion")
		return out
	}
	path := filepath.Join(h.c.objects, "Pod_"+h.c.namespace+"_openbao-0.json")
	var previous deploymentplan.Object
	if h.published {
		if readExecutionJSON(path, &previous) != nil || !valid(previous) || deploymentplan.Digest(immutable(previous)) != deploymentplan.Digest(immutable(pod)) {
			return bad
		}
		deploymentplan.Map(pod["metadata"])["resourceVersion"] = deploymentplan.Map(previous["metadata"])["resourceVersion"]
		if deploymentplan.Digest(pod) != deploymentplan.Digest(previous) {
			deploymentplan.Map(pod["metadata"])["resourceVersion"] = isolatedOnDeleteResourceVersion(deploymentplan.Map(previous["metadata"]))
		}
	} else if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return bad
	}
	if err := (&isolatedAccountRuntime{objects: h.c.objects}).writeObject(path, pod); err != nil {
		return err
	}
	h.published = true
	g.PodPublished = true
	return nil
}

func TestIsolatedOnDeleteRequiresRealOriginalConditionalDeletion(t *testing.T) {
	valid := []byte(`{"apiVersion":"v1","kind":"DeleteOptions","propagationPolicy":"Foreground","preconditions":{"uid":"original-pod","resourceVersion":"7"}}`)
	if err := isolatedOpenBaoDeleteOptions(valid, "original-pod", "7"); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"apiVersion":"v1","kind":"DeleteOptions","propagationPolicy":"Foreground","preconditions":{"uid":"replacement","resourceVersion":"7"}}`, `{"apiVersion":"v1","kind":"DeleteOptions","propagationPolicy":"Foreground","preconditions":{"uid":"original-pod","resourceVersion":"6"}}`, `{"apiVersion":"v1","kind":"DeleteOptions","propagationPolicy":"Foreground","dryRun":["All"],"preconditions":{"uid":"original-pod","resourceVersion":"7"}}`} {
		if isolatedOpenBaoDeleteOptions([]byte(body), "original-pod", "7") == nil {
			t.Fatal("foreign, stale or dry-run delete can authorize native takeover")
		}
	}
}

// The filesystem guard receives the actual maintained managed provider shape.
// Container observations here are unit metadata, never native runtime proofs.
func isolatedOnDeleteObservationFixture(t *testing.T) (*isolatedOpenBaoOnDelete, deploymentplan.Object, string) {
	t.Helper()
	cfg, plan, release, runtime, service, roots, issuers, _ := createApplicationFinalizeFixture(t, "dev")
	definitions, err := renderEnvironmentCreateTransportDefinitions(t.Context(), cfg, plan, runtime, service, roots, issuers, release)
	if err != nil {
		t.Fatal(err)
	}
	namespace := plan.Stack + "-secrets"
	object := createRecipeObject(t, definitions, "StatefulSet/"+namespace+"/openbao")
	uid := "11111111-1111-4111-8111-111111111111"
	deploymentplan.Map(object["metadata"])["uid"] = uid
	g := &isolatedDeploymentGeneration{Object: object, UID: uid, PodUID: "22222222-2222-4222-8222-222222222222", Containers: map[string]isolatedDeploymentContainer{}, Initializers: map[string]isolatedDeploymentContainer{}}
	spec := deploymentplan.Clone(environmentPKIPod(object))
	for _, raw := range certIssuerObjectList(deploymentplan.Map(object["spec"])["volumeClaimTemplates"]) {
		name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
		spec["volumes"] = append(certIssuerObjectList(spec["volumes"]), deploymentplan.Object{"name": name, "persistentVolumeClaim": deploymentplan.Object{"claimName": name + "-openbao-0"}})
	}
	var mainStatus, initStatus []any
	for _, group := range []struct {
		key    string
		actual map[string]isolatedDeploymentContainer
		init   bool
	}{{"containers", g.Containers, false}, {"initContainers", g.Initializers, true}} {
		for _, raw := range certIssuerObjectList(spec[group.key]) {
			container := deploymentplan.Map(raw)
			name := deploymentplan.String(container["name"])
			actual := isolatedDeploymentContainer{Name: name, Image: deploymentplan.String(container["image"]), ID: deploymentplan.Digest(group.key + name), ImageID: "sha256:" + deploymentplan.Digest("fixture-image-"+name), StartedAt: "2026-11-22T00:00:00Z", ExitCode: 0}
			group.actual[name] = actual
			state := deploymentplan.Object{"running": deploymentplan.Object{"startedAt": actual.StartedAt}}
			if group.init {
				state = deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": float64(0)}}
			}
			status := deploymentplan.Object{"name": name, "image": actual.Image, "imageID": actual.ImageID, "containerID": "docker://" + actual.ID, "ready": false, "state": state}
			if group.init {
				initStatus = append(initStatus, status)
			} else {
				status["started"] = true
				mainStatus = append(mainStatus, status)
			}
		}
	}
	objects := t.TempDir()
	if err := os.Chmod(objects, 0700); err != nil {
		t.Fatal(err)
	}
	revision := "isolated-" + deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"]))[:16]
	labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"])["metadata"])["labels"]))
	if labels == nil {
		labels = deploymentplan.Object{}
	}
	labels["controller-revision-hash"] = revision
	h := &isolatedOpenBaoOnDelete{c: &isolatedOpenBaoFirstController{objects: objects, namespace: namespace}, generation: g, revision: revision}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "openbao-0", "namespace": namespace, "uid": g.PodUID, "resourceVersion": "1", "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "openbao", "uid": uid, "controller": true}}}, "spec": spec, "status": deploymentplan.Object{"phase": "Running", "conditions": []any{deploymentplan.Object{"type": "Ready", "status": "False"}}, "containerStatuses": mainStatus, "initContainerStatuses": initStatus}}
	return h, pod, filepath.Join(objects, "Pod_"+namespace+"_openbao-0.json")
}
func TestIsolatedOnDeleteObservationPreservesForeignAndMissingOwners(t *testing.T) {
	h, pod, path := isolatedOnDeleteObservationFixture(t)
	raw, _ := json.Marshal(pod)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if h.writeReplacementPodObservation(deploymentplan.Clone(pod)) == nil || h.published {
		t.Fatal("first replacement publication adopted a preexisting Pod")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(raw) {
		t.Fatal("preexisting Pod changed")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := h.writeReplacementPodObservation(deploymentplan.Clone(pod)); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"uid", "owner", "spec", "revision", "container", "image", "image-id", "init-container", "init-image-id", "init-exit"} {
		foreign := deploymentplan.Clone(pod)
		meta := deploymentplan.Map(foreign["metadata"])
		status := deploymentplan.Map(foreign["status"])
		switch change {
		case "uid":
			meta["uid"] = "33333333-3333-4333-8333-333333333333"
		case "owner":
			deploymentplan.Map(certIssuerObjectList(meta["ownerReferences"])[0])["uid"] = "33333333-3333-4333-8333-333333333333"
		case "spec":
			deploymentplan.Map(foreign["spec"])["serviceAccountName"] = "foreign"
		case "revision":
			deploymentplan.Map(meta["labels"])["controller-revision-hash"] = "foreign"
		case "container":
			deploymentplan.Map(certIssuerObjectList(status["containerStatuses"])[0])["containerID"] = "docker://" + strings.Repeat("f", 64)
		case "image":
			deploymentplan.Map(certIssuerObjectList(status["containerStatuses"])[0])["image"] = "foreign@sha256:" + strings.Repeat("f", 64)
		case "image-id":
			deploymentplan.Map(certIssuerObjectList(status["containerStatuses"])[0])["imageID"] = "sha256:" + strings.Repeat("f", 64)
		case "init-container":
			deploymentplan.Map(certIssuerObjectList(status["initContainerStatuses"])[0])["containerID"] = "docker://" + strings.Repeat("f", 64)
		case "init-image-id":
			deploymentplan.Map(certIssuerObjectList(status["initContainerStatuses"])[0])["imageID"] = "sha256:" + strings.Repeat("f", 64)
		case "init-exit":
			deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(certIssuerObjectList(status["initContainerStatuses"])[0])["state"])["terminated"])["exitCode"] = float64(1)
		}
		raw, _ := json.Marshal(foreign)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if h.writeReplacementPodObservation(deploymentplan.Clone(pod)) == nil {
			t.Fatal("foreign observed owner or native binding overwritten", change)
		}
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(raw) {
			t.Fatal("foreign observation changed", change)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if h.writeReplacementPodObservation(deploymentplan.Clone(pod)) == nil {
		t.Fatal("missing published replacement silently recreated")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("missing replacement filename recreated")
	}
}
func TestIsolatedOnDeleteObservationAllowsStatusAndVersionUpdates(t *testing.T) {
	h, pod, path := isolatedOnDeleteObservationFixture(t)
	if err := h.writeReplacementPodObservation(deploymentplan.Clone(pod)); err != nil {
		t.Fatal(err)
	}
	ready := deploymentplan.Clone(pod)
	status := deploymentplan.Map(ready["status"])
	deploymentplan.Map(certIssuerObjectList(status["conditions"])[0])["status"] = "True"
	for _, raw := range certIssuerObjectList(status["containerStatuses"]) {
		deploymentplan.Map(raw)["ready"] = true
	}
	if err := h.writeReplacementPodObservation(ready); err != nil {
		t.Fatal("actual-owner status update refused", err)
	}
	var current deploymentplan.Object
	if readExecutionJSON(path, &current) != nil || deploymentplan.Map(current["metadata"])["resourceVersion"] != "2" || !staleIdentityPodReady(current, true) {
		t.Fatal("status or resource version did not advance")
	}
	if err := h.writeReplacementPodObservation(deploymentplan.Clone(ready)); err != nil {
		t.Fatal(err)
	}
	if readExecutionJSON(path, &current) != nil || deploymentplan.Map(current["metadata"])["resourceVersion"] != "2" {
		t.Fatal("unchanged observation advanced resource version")
	}
}

// Cross the real maintained OnDelete publication boundary into generic GET.
// Docker observations here are unit metadata; no native provider/ACK is claimed.
func TestIsolatedOnDeletePublishedReplacementRemainsReadableAndFenced(t *testing.T) {
	for _, change := range []string{"sealed-running", "healthy", "foreign-uid", "foreign-spec", "foreign-cid"} {
		t.Run(change, func(t *testing.T) {
			h, pod, podPath := isolatedOnDeleteObservationFixture(t)
			g, c := h.generation, h.c
			g.ID, g.PodName = deploymentplan.ID(g.Object), "openbao-0"
			g.Template = deploymentplan.Digest(deploymentplan.Map(deploymentplan.Map(g.Object["spec"])["template"]))
			g.Sandbox, g.Attempted = strings.Repeat("a", 64), true
			c.foundationOwner, c.foundationNetwork = "original-ondelete-observer", strings.Repeat("b", 64)
			c.cfg = deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}
			root := t.TempDir()
			m := &isolatedDeploymentRuntime{c: c, root: root, docker: filepath.Join(root, "docker"), active: map[string]*isolatedDeploymentGeneration{g.ID: g}}
			h.manager = m
			ns := deploymentplan.Object{"apiVersion": "v1", "kind": "Namespace", "metadata": deploymentplan.Object{"name": c.namespace, "uid": "original-provider-namespace"}}
			g.Inputs = map[string]deploymentplan.Object{deploymentplan.ID(ns): ns}
			writer := &isolatedAccountRuntime{objects: c.objects}
			for _, object := range []deploymentplan.Object{g.Object, ns} {
				meta := deploymentplan.Map(object["metadata"])
				if writer.writeObject(filepath.Join(c.objects, deploymentplan.String(object["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), object) != nil {
					t.Fatal("original provider inventory unavailable")
				}
			}
			if os.WriteFile(filepath.Join(c.objects, ".lock"), nil, 0600) != nil {
				t.Fatal("private inventory lock unavailable")
			}
			records := map[string][]any{g.Sandbox: {g.Sandbox, isolatedPKINativeConfig, isolatedPKINativeImage, true, c.foundationOwner, g.UID, g.Template, c.foundationNetwork}}
			for name, actual := range g.Initializers {
				actual.Init = true
				g.Initializers[name] = actual
			}
			for _, group := range []struct {
				actual  map[string]isolatedDeploymentContainer
				running bool
			}{{g.Containers, true}, {g.Initializers, false}} {
				for _, actual := range group.actual {
					records[actual.ID] = []any{actual.ID, actual.ImageID, actual.Image, group.running, actual.StartedAt, float64(0), c.foundationOwner, g.UID, g.Template, "container:" + g.Sandbox}
				}
			}
			raw, err := json.Marshal(records)
			if err != nil || os.WriteFile(filepath.Join(root, "inspected.json"), raw, 0600) != nil {
				t.Fatal("provider process metadata unavailable", err)
			}
			if change == "sealed-running" && os.WriteFile(filepath.Join(root, "sealed"), nil, 0600) != nil {
				t.Fatal("sealed probe fixture unavailable")
			}
			script := `#!/usr/bin/env python3
import json,os,sys
root=os.path.dirname(__file__)
a=sys.argv[1:]
with open(os.path.join(root,'inspected.json')) as f:records=json.load(f)
if len(a)==4 and a[:2]==['inspect','--format'] and a[3] in records:
 r=records[a[3]]
 if a[2].startswith('{{index .Config.Labels'):print(r[6]+'|'+str(r[3]).lower()+'|'+r[9])
 else:print(json.dumps(r))
elif len(a)>=4 and a[:2]==['exec','-i'] and a[2] in records:sys.exit(2 if os.path.exists(os.path.join(root,'sealed')) else 0)
else:sys.exit(19)
`
			if os.WriteFile(m.docker, []byte(script), 0700) != nil {
				t.Fatal("provider inspection fixture unavailable")
			}
			if change != "sealed-running" {
				status := deploymentplan.Map(pod["status"])
				deploymentplan.Map(certIssuerObjectList(status["conditions"])[0])["status"] = "True"
				for _, raw := range certIssuerObjectList(status["containerStatuses"]) {
					deploymentplan.Map(raw)["ready"] = true
				}
			}
			if err := h.writeReplacementPodObservation(deploymentplan.Clone(pod)); err != nil {
				t.Fatal("exact original replacement was not published", err)
			}
			for range 2 {
				if err := m.VerifyInventory(t.Context(), "StatefulSet", c.namespace, "openbao"); err != nil {
					t.Fatal("published original replacement became unreadable", err)
				}
			}
			if !g.PodPublished {
				t.Fatal("successful original OnDelete publication was not retained by generic observer")
			}
			var original deploymentplan.Object
			if readExecutionJSON(podPath, &original) != nil {
				t.Fatal("published replacement disappeared")
			}
			if change == "sealed-running" {
				if deploymentplan.Map(original["status"])["phase"] != "Running" || managedNamedField(deploymentplan.Map(original["status"])["containerStatuses"], "openbao")["ready"] != false {
					t.Fatal("sealed original provider readiness was promoted")
				}
				return
			}
			foreign := deploymentplan.Clone(original)
			switch change {
			case "healthy":
				return
			case "foreign-uid":
				deploymentplan.Map(foreign["metadata"])["uid"] = "foreign-replacement"
			case "foreign-spec":
				deploymentplan.Map(foreign["spec"])["serviceAccountName"] = "foreign-provider"
			case "foreign-cid":
				deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(foreign["status"])["containerStatuses"])[0])["containerID"] = "docker://" + strings.Repeat("f", 64)
			}
			if writer.writeObject(podPath, foreign) != nil {
				t.Fatal("foreign observation fixture unavailable")
			}
			before, err := os.ReadFile(podPath)
			if err != nil {
				t.Fatal(err)
			}
			if m.VerifyInventory(t.Context(), "StatefulSet", c.namespace, "openbao") == nil {
				t.Fatal("healthy provider bypassed its original Pod/spec/CID fence")
			}
			after, err := os.ReadFile(podPath)
			if err != nil || string(before) != string(after) {
				t.Fatal("foreign provider observation changed", err)
			}
		})
	}
}
