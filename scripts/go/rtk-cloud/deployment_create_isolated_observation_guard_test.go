package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Start calls this under the initial runtime mutex after its strict original
// renderer/config checks. Retain the first immutable object and transport bytes;
// a later desired update cannot replace the proof for an already running Pod.
func (c *isolatedAccountRuntime) captureNativeInputs(object deploymentplan.Object, inputs map[string]deploymentplan.Object) {
	if c.capturedObject != nil {
		return
	}
	c.capturedObject = deploymentplan.Clone(object)
	c.capturedInputs = map[string]deploymentplan.Object{}
	for id, input := range inputs {
		c.capturedInputs[id] = deploymentplan.Clone(input)
	}
}

// This is only the controller's file-backed observation boundary. The caller
// holds the inventory lock and has just verified the original native processes
// and declared probes. A missing observation after publication is uncertainty,
// never permission to recreate that cached UID or adopt another object.
func (m *isolatedDeploymentRuntime) publishNativeObservationChildren(g *isolatedDeploymentGeneration, replica, pod deploymentplan.Object) error {
	bad := errors.New("original native observation identity changed")
	parts := strings.Split(g.ID, "/")
	if len(parts) != 3 || (parts[0] != "Deployment" && parts[0] != "StatefulSet") || g.PodUID == "" || deploymentplan.ID(pod) != "Pod/"+parts[1]+"/"+g.PodName || deploymentplan.Map(pod["metadata"])["uid"] != g.PodUID || !isolatedNativeObservationProcessIdentity(g, pod) {
		return bad
	}
	var previousReplica deploymentplan.Object
	if parts[0] == "Deployment" {
		if g.ReplicaUID == "" || deploymentplan.ID(replica) != "ReplicaSet/"+parts[1]+"/"+g.ReplicaName || deploymentplan.Map(replica["metadata"])["uid"] != g.ReplicaUID || !isolatedAccountControllerOwner(replica, "Deployment", parts[2], g.UID) || !isolatedAccountControllerOwner(pod, "ReplicaSet", g.ReplicaName, g.ReplicaUID) {
			return bad
		}
		var err error
		previousReplica, err = isolatedNativeObservationSlot(m.c.objects, replica, g.ReplicaPublished)
		if err != nil {
			return err
		}
	} else if replica != nil || g.ReplicaPublished || !isolatedAccountControllerOwner(pod, "StatefulSet", parts[2], g.UID) {
		return bad
	}
	previousPod, err := isolatedNativeObservationSlot(m.c.objects, pod, g.PodPublished)
	if err != nil || previousPod != nil && !isolatedNativeObservationProcessIdentity(g, previousPod) {
		return bad
	}
	// Validate both slots before the first write. A foreign Pod cannot cause a
	// partial ReplicaSet publication or refresh in the same observation.
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	if parts[0] == "Deployment" && previousReplica == nil {
		if err := writer.writeObject(filepath.Join(m.c.objects, "ReplicaSet_"+parts[1]+"_"+g.ReplicaName+".json"), replica); err != nil {
			return err
		}
		g.ReplicaPublished = true
	}
	if previousPod != nil {
		// ResourceVersion and unrelated server observations remain the API's
		// current values. Only status comes from the fresh native observation.
		previousPod["status"] = pod["status"]
		pod = previousPod
	}
	if err := writer.writeObject(filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json"), pod); err != nil {
		return err
	}
	g.PodPublished = true
	return nil
}

func isolatedNativeObservationSlot(objects string, wanted deploymentplan.Object, published bool) (deploymentplan.Object, error) {
	bad := errors.New("original native observation was lost or replaced")
	meta := deploymentplan.Map(wanted["metadata"])
	path := filepath.Join(objects, deploymentplan.String(wanted["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json")
	info, err := os.Lstat(path)
	if !published {
		if !os.IsNotExist(err) {
			return nil, bad
		}
		return nil, nil
	}
	var previous deploymentplan.Object
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || readExecutionJSON(path, &previous) != nil || deploymentplan.Digest(deploymentplan.Projection(previous)) != deploymentplan.Digest(deploymentplan.Projection(wanted)) || deploymentplan.Digest(previous["spec"]) != deploymentplan.Digest(wanted["spec"]) {
		return nil, bad
	}
	return previous, nil
}

// Status identity comes from the actual inspected generation, including every
// declared initializer. Readiness/conditions may change; IDs, selected images,
// process start times and initializer outcomes cannot be rewritten by a read.
// Confirmed original-container restarts publish their inspected new start first.
func isolatedNativeObservationProcessIdentity(g *isolatedDeploymentGeneration, pod deploymentplan.Object) bool {
	for _, group := range []struct {
		declaration, observation string
		runtimes                 map[string]isolatedDeploymentContainer
		init                     bool
	}{{"containers", "containerStatuses", g.Containers, false}, {"initContainers", "initContainerStatuses", g.Initializers, true}} {
		declared := certIssuerObjectList(deploymentplan.Map(pod["spec"])[group.declaration])
		statuses := certIssuerObjectList(deploymentplan.Map(pod["status"])[group.observation])
		if len(declared) != len(group.runtimes) || len(statuses) != len(group.runtimes) || !group.init && len(declared) == 0 {
			return false
		}
		seen := map[string]bool{}
		for _, raw := range declared {
			container := deploymentplan.Map(raw)
			name := deploymentplan.String(container["name"])
			actual, ok := group.runtimes[name]
			if !ok || name == "" || seen[name] || actual.Name != name || actual.Image != container["image"] || actual.Init != group.init || actual.ID == "" || actual.ImageID == "" || actual.StartedAt == "" || group.init && actual.ExitCode != 0 {
				return false
			}
			seen[name] = true
		}
		seen = map[string]bool{}
		for _, raw := range statuses {
			status := deploymentplan.Map(raw)
			name := deploymentplan.String(status["name"])
			actual, ok := group.runtimes[name]
			if !ok || seen[name] || status["containerID"] != "docker://"+actual.ID || status["imageID"] != actual.ImageID || status["image"] != actual.Image {
				return false
			}
			seen[name] = true
			state := deploymentplan.Map(status["state"])
			if group.init {
				if deploymentplan.Map(state["terminated"])["exitCode"] != float64(actual.ExitCode) {
					return false
				}
			} else {
				started := deploymentplan.Map(state["running"])["startedAt"]
				if started == nil {
					started = deploymentplan.Map(state["terminated"])["startedAt"]
				}
				if started != actual.StartedAt {
					return false
				}
			}
		}
	}
	return true
}

// Unit observations below exercise only the synthetic API publication boundary;
// no native process, readiness response, or PKI result is claimed by the fixture.
func isolatedNativeObservationFixture(t *testing.T) (*isolatedDeploymentRuntime, *isolatedDeploymentGeneration, deploymentplan.Object, deploymentplan.Object) {
	t.Helper()
	m, g, pod, _ := isolatedPodRetirementFixture(t)
	parts := strings.Split(g.ID, "/")
	var replica deploymentplan.Object
	replicaPath := filepath.Join(m.c.objects, "ReplicaSet_"+parts[1]+"_"+g.ReplicaName+".json")
	if readExecutionJSON(replicaPath, &replica) != nil {
		t.Fatal("original observation fixture unavailable")
	}
	replica["apiVersion"] = "apps/v1"
	deploymentplan.Map(replica["metadata"])["labels"] = nil
	deploymentplan.Map(pod["metadata"])["labels"] = nil
	for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]) {
		status := deploymentplan.Map(raw)
		actual := g.Containers[deploymentplan.String(status["name"])]
		status["state"] = deploymentplan.Object{"running": deploymentplan.Object{"startedAt": actual.StartedAt}}
		status["ready"], status["started"] = true, true
	}
	for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["initContainerStatuses"]) {
		status := deploymentplan.Map(raw)
		actual := g.Initializers[deploymentplan.String(status["name"])]
		status["state"] = deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": float64(actual.ExitCode)}}
	}
	for _, path := range []string{replicaPath, filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	return m, g, replica, pod
}

func TestIsolatedNativeDeploymentObservationRejectsChangedRecords(t *testing.T) {
	for _, change := range []string{"normal-status", "foreign-pod-uid", "foreign-replica-uid", "foreign-pod-owner", "foreign-replica-owner", "foreign-pod-spec", "foreign-replica-spec", "foreign-app-cid", "foreign-app-image", "foreign-app-start", "foreign-init-cid", "foreign-init-exit", "deleted-pod", "deleted-replica"} {
		t.Run(change, func(t *testing.T) {
			m, g, replica, pod := isolatedNativeObservationFixture(t)
			if err := m.publishNativeObservationChildren(g, replica, pod); err != nil || !g.PodPublished || !g.ReplicaPublished {
				t.Fatal("first actual observation was not recorded", err)
			}
			parts := strings.Split(g.ID, "/")
			podPath := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
			replicaPath := filepath.Join(m.c.objects, "ReplicaSet_"+parts[1]+"_"+g.ReplicaName+".json")
			var changed deploymentplan.Object
			path := podPath
			if strings.Contains(change, "replica") {
				path = replicaPath
			}
			if readExecutionJSON(path, &changed) != nil {
				t.Fatal("original published record missing")
			}
			switch change {
			case "normal-status":
				deploymentplan.Map(changed["metadata"])["resourceVersion"] = "next-api-version"
				deploymentplan.Map(changed["status"])["conditions"] = []any{deploymentplan.Object{"type": "Ready", "status": "False"}}
				deploymentplan.Map(changed["status"])["phase"] = "Pending"
				deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(changed["status"])["containerStatuses"])[0])["ready"] = false
			case "foreign-pod-uid", "foreign-replica-uid":
				deploymentplan.Map(changed["metadata"])["uid"] = "foreign-uid"
			case "foreign-pod-owner", "foreign-replica-owner":
				deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(changed["metadata"])["ownerReferences"])[0])["uid"] = "foreign-owner"
			case "foreign-pod-spec", "foreign-replica-spec":
				changed["spec"] = deploymentplan.Object{"foreign": true}
			case "foreign-app-cid", "foreign-app-image", "foreign-app-start", "foreign-init-cid", "foreign-init-exit":
				field := "containerStatuses"
				if strings.Contains(change, "init") {
					field = "initContainerStatuses"
				}
				status := deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(changed["status"])[field])[0])
				switch change {
				case "foreign-app-image":
					status["imageID"] = "sha256:" + strings.Repeat("f", 64)
				case "foreign-app-start":
					deploymentplan.Map(deploymentplan.Map(status["state"])["running"])["startedAt"] = "foreign-start"
				case "foreign-init-exit":
					deploymentplan.Map(deploymentplan.Map(status["state"])["terminated"])["exitCode"] = float64(37)
				default:
					status["containerID"] = "docker://" + strings.Repeat("f", 64)
				}
			}
			writer := &isolatedAccountRuntime{objects: m.c.objects}
			if strings.HasPrefix(change, "deleted-") {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := writer.writeObject(path, changed); err != nil {
				t.Fatal(err)
			}
			before := map[string]string{}
			for _, path := range []string{podPath, replicaPath} {
				if raw, err := os.ReadFile(path); err == nil {
					before[path] = string(raw)
				} else if !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			err := m.publishNativeObservationChildren(g, replica, pod)
			if change == "normal-status" {
				var current deploymentplan.Object
				if err != nil || readExecutionJSON(podPath, &current) != nil || deploymentplan.Map(current["metadata"])["resourceVersion"] != "next-api-version" || deploymentplan.Map(current["status"])["phase"] != "Running" {
					t.Fatal("normal actual status refresh failed or replaced API metadata", err)
				}
				return
			}
			if err == nil {
				t.Fatal("missing or changed native record was overwritten from cache")
			}
			for _, path := range []string{podPath, replicaPath} {
				raw, readErr := os.ReadFile(path)
				if expected, exists := before[path]; exists {
					if readErr != nil || string(raw) != expected {
						t.Fatal("rejected record changed")
					}
				} else if !os.IsNotExist(readErr) {
					t.Fatal("deleted record was restored from cache")
				}
			}
		})
	}
}

func TestIsolatedNativeDeploymentFirstObservationRequiresAbsence(t *testing.T) {
	for _, kind := range []string{"Pod", "ReplicaSet"} {
		t.Run(kind, func(t *testing.T) {
			m, g, replica, pod := isolatedNativeObservationFixture(t)
			object := pod
			if kind == "ReplicaSet" {
				object = replica
			}
			meta := deploymentplan.Map(object["metadata"])
			path := filepath.Join(m.c.objects, kind+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json")
			if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(path, object); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.publishNativeObservationChildren(g, replica, pod); err == nil {
				t.Fatal("pre-existing record was adopted on first publication")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) || g.PodPublished || g.ReplicaPublished {
				t.Fatal("rejected first publication changed a record or claimed its UID")
			}
		})
	}
}

// Reusing the same admitted Pod template retains its original ReplicaSet UID.
// The new Pod still receives its own UID after the original native Pod stops.
// A matching name or template alone never permits adopting an existing RS.
func (m *isolatedDeploymentRuntime) reuseNativeReplica(previous, fresh *isolatedDeploymentGeneration) error {
	bad := errors.New("same-template native ReplicaSet lost its original identity")
	if previous == nil || fresh == nil || !previous.ReplicaPublished || previous.ID != fresh.ID || previous.UID != fresh.UID || previous.Template != fresh.Template || previous.Template == "" || previous.ReplicaName != fresh.ReplicaName || previous.ReplicaUID == "" {
		return bad
	}
	fd, err := syscall.Open(filepath.Join(m.c.objects, ".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return bad
	}
	lock := os.NewFile(uintptr(fd), "native ReplicaSet reuse")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_EX) != nil {
		return bad
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	wanted := isolatedNativeReplicaObservation(previous)
	if _, err := isolatedNativeObservationSlot(m.c.objects, wanted, true); err != nil {
		return err
	}
	fresh.ReplicaUID = previous.ReplicaUID
	fresh.ReplicaPublished = true
	return nil
}

func isolatedNativeReplicaObservation(g *isolatedDeploymentGeneration) deploymentplan.Object {
	parts := strings.Split(g.ID, "/")
	labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(g.Object["spec"])["template"])["metadata"])["labels"]))
	return deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": g.ReplicaName, "namespace": parts[1], "uid": g.ReplicaUID, "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "name": parts[2], "uid": g.UID, "controller": true}}}}
}

// VerifyCurrent observes only registered native actors. It cannot create an
// actor from API inventory, start/restart a container, refresh projected data,
// or establish an identity. It refreshes status only for already-published exact
// original actors. Recovery to Ready additionally requires their current desired
// body and captured inputs; old processes cannot qualify a successor template.
func (m *isolatedDeploymentRuntime) VerifyCurrent(ctx context.Context) error {
	return m.VerifyInventory(ctx, "", "", "")
}

// Scope by the exact controller, Pod, or ReplicaSet requested by this read.
// Empty name selects all known actors of that kind and namespace. Unsupported
// kinds have no actor here; their explicit external model owns verification.
func (m *isolatedDeploymentRuntime) VerifyInventory(ctx context.Context, kind, namespace, name string) error {
	m.mu.Lock()
	// The exact admitted generation can be temporarily fenced while its
	// original is stopping or its own volumes are being prepared. Wait for
	// that fence within the request deadline, then re-read every owner and
	// probe; never expose an old ready observation during the transition.
	for {
		var pending <-chan struct{}
		for _, g := range m.active {
			if g != nil && g.Preparing != nil && isolatedNativeInventoryMatches(kind, namespace, name, g.ID, g.PodName, g.ReplicaName) {
				pending = g.Preparing
				break
			}
		}
		if pending == nil || m.closed {
			break
		}
		m.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
			return ctx.Err()
		}
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	bad := errors.New("current original native workload proof unavailable")
	if m.closed {
		return bad
	}
	if m.c == nil || !isolatedMigrationControllerRootValid(m.c.objects) {
		return bad
	}
	if m.c.store.Root != "" {
		if checkpoint, err := inspectCreateRecoveryCheckpoint(m.c.cfg, m.c.store); err == nil {
			if err := m.rememberNativeBootstrapParent(checkpoint); err != nil {
				return err
			}
		}
	}
	ids := make([]string, 0, len(m.active))
	for id := range m.active {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		g := m.active[id]
		if g != nil && !isolatedNativeInventoryMatches(kind, namespace, name, g.ID, g.PodName, g.ReplicaName) {
			continue
		}
		if g == nil || g.ID != id || g.Preparing != nil {
			return bad
		}
		if api := m.c.kubeAPI; api != nil && g.Projector != nil && api.ProjectedTokenErrorForVolumes(g.Projector.volumes) != nil {
			return errors.New("original native workload token projection failed")
		}
		if err := m.observeNativeReadState(ctx, g, nil, func() error { return m.verifyCapturedNativeProbes(ctx, g) }); err != nil {
			// Retain only a validated Kubernetes resource identifier; never log
			// captured configuration or certificate/secret data.
			return fmt.Errorf("native inventory %s: %w", isolatedNativeDiagnosticID(g.ID), err)
		}
	}
	if initial := m.initialAccount; initial != nil && initial.container != "" && m.active["Deployment/"+initial.namespace()+"/account-manager"] == nil && isolatedNativeInventoryMatches(kind, namespace, name, "Deployment/"+initial.namespace()+"/account-manager", "account-manager-isolated-0", "account-manager-isolated") {
		initial.mu.Lock()
		if api := m.c.kubeAPI; api != nil && api.ProjectedTokenErrorForVolumes(initial.volumes) != nil {
			initial.mu.Unlock()
			return errors.New("original native workload token projection failed")
		}
		object := initial.capturedObject
		err := bad
		if object != nil && initial.original != "" {
			err = m.observeInitialNativeReadState(ctx, initial, object, "account-manager", func() error { return initial.nativeReady(ctx, object) })
		}
		initial.mu.Unlock()
		if err != nil {
			return err
		}
	}
	names := make([]string, 0, len(m.initialPKI))
	for name := range m.initialPKI {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, initialName := range names {
		initial := m.initialPKI[initialName]
		if initial == nil || initial.container == "" || m.active["Deployment/"+initial.namespace()+"/"+initial.name] != nil || !isolatedNativeInventoryMatches(kind, namespace, name, "Deployment/"+initial.namespace()+"/"+initial.name, initial.name+"-isolated-0", initial.name+"-isolated") {
			continue
		}
		initial.mu.Lock()
		if api := m.c.kubeAPI; api != nil && api.ProjectedTokenErrorForVolumes(initial.volumes) != nil {
			initial.mu.Unlock()
			return errors.New("original native workload token projection failed")
		}
		object := initial.capturedObject
		err := bad
		if object != nil && initial.capturedInputs != nil && initial.original != "" {
			err = m.observeInitialNativeReadState(ctx, initial.isolatedAccountRuntime, object, initial.name, func() error { return initial.nativeReady(ctx, initial.capturedInputs) })
		}
		initial.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// Inspect the exact retained CID independently of its current running state.
// A stopped original process is observable; another owner/image/start is not.
type isolatedNativeReadProcess struct {
	running bool
	exit    int64
	started string
}

func (m *isolatedDeploymentRuntime) inspectNativeReadProcess(ctx context.Context, g *isolatedDeploymentGeneration, c isolatedDeploymentContainer, initial *isolatedAccountRuntime) (isolatedNativeReadProcess, error) {
	bad := errors.New("original native read process identity changed")
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(c.ID) || c.ImageID == "" || c.Image == "" {
		return isolatedNativeReadProcess{}, bad
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.StartedAt}},{{json .State.ExitCode}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.deployment")}},{{json (index .Config.Labels "rtk.test.template")}},{{json .HostConfig.NetworkMode}}]`
	fields := 10
	if initial != nil {
		format = strings.TrimSuffix(format, "]") + ",{{json .Config.User}}]"
		fields = 11
	}
	raw, err := exec.CommandContext(ctx, m.docker, "inspect", "--format", format, c.ID).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != fields {
		return isolatedNativeReadProcess{}, bad
	}
	network, owner := "container:"+g.Sandbox, m.c.foundationOwner
	if initial != nil {
		network, owner = initial.network, initial.owner
	}
	running, valid := actual[3].(bool)
	started := deploymentplan.String(actual[4])
	exit, exitOK := actual[5].(float64)
	if !valid || !exitOK || exit < 0 || exit > 2147483647 || exit != float64(int64(exit)) || actual[0] != c.ID || actual[1] != c.ImageID || actual[2] != c.Image || c.StartedAt != "" && started != c.StartedAt || actual[6] != owner || actual[7] != g.UID || deploymentplan.String(actual[8]) != g.Template || actual[9] != network {
		return isolatedNativeReadProcess{}, bad
	}
	if _, err := time.Parse(time.RFC3339Nano, started); err != nil {
		return isolatedNativeReadProcess{}, bad
	}
	if initial != nil && (len(actual) != 11 || actual[10] != "10001:10001") {
		return isolatedNativeReadProcess{}, bad
	}
	return isolatedNativeReadProcess{running: running, exit: int64(exit), started: started}, nil
}

func (m *isolatedDeploymentRuntime) observeInitialNativeReadState(ctx context.Context, initial *isolatedAccountRuntime, object deploymentplan.Object, name string, probe func() error) error {
	if initial == nil || initial.capturedInputs == nil || !initial.networkOwned(ctx) || m.verifyInitialNativeRecords(initial, object, name) != nil {
		return errors.New("original initial native read identity unavailable")
	}
	c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(object)["containers"])[0])
	n := deploymentplan.String(c["name"])
	g := &isolatedDeploymentGeneration{ID: deploymentplan.ID(object), UID: initial.deploymentUID, Object: object, Inputs: initial.capturedInputs, PodName: name + "-isolated-0", PodUID: initial.podUID, ReplicaName: name + "-isolated", ReplicaUID: initial.replicaUID, PodPublished: true, ReplicaPublished: true, Attempted: true, Containers: map[string]isolatedDeploymentContainer{n: {Name: n, ID: initial.container, Image: initial.image, ImageID: initial.imageID, StartedAt: initial.startedAt}}, Initializers: map[string]isolatedDeploymentContainer{}}
	return m.observeNativeReadState(ctx, g, initial, probe)
}

// Caller holds the runtime mutex. GET refreshes only actual lifecycle status;
// original objects and processes remain fenced, including during recovery.
func (m *isolatedDeploymentRuntime) observeNativeReadState(ctx context.Context, g *isolatedDeploymentGeneration, initial *isolatedAccountRuntime, probe func() error) error {
	bad := errors.New("current original native workload proof unavailable")
	if g == nil || m.verifyNativeReadParent(g) != nil {
		return bad
	}
	pod := environmentPKIPod(g.Object)
	complete := g.Attempted && len(g.Containers) == len(certIssuerObjectList(pod["containers"])) && len(g.Initializers) == len(certIssuerObjectList(pod["initContainers"]))
	allRunning := complete
	if initial == nil {
		if g.Sandbox == "" {
			if g.PodPublished || len(g.Containers) > 0 || len(g.Initializers) > 0 {
				return bad
			}
			allRunning = false
		} else if m.inspectSandbox(ctx, g) != nil {
			if m.inspectSandboxState(ctx, g, false) != nil {
				return bad
			}
			allRunning = false
		}
	}
	states := map[string]isolatedNativeReadProcess{}
	for _, collection := range []struct {
		field  string
		actual map[string]isolatedDeploymentContainer
		init   bool
	}{{"containers", g.Containers, false}, {"initContainers", g.Initializers, true}} {
		declared := map[string]deploymentplan.Object{}
		for _, raw := range certIssuerObjectList(pod[collection.field]) {
			c := deploymentplan.Map(raw)
			declared[deploymentplan.String(c["name"])] = c
		}
		for name, c := range collection.actual {
			if declared[name] == nil || c.Name != name || c.Image != declared[name]["image"] || c.Init != collection.init {
				return bad
			}
			state, err := m.inspectNativeReadProcess(ctx, g, c, initial)
			if err != nil {
				return err
			}
			states[name] = state
			if collection.init {
				if state.running || state.exit != int64(c.ExitCode) || c.ExitCode != 0 {
					allRunning = false
				}
			} else if !state.running {
				allRunning = false
			}
			if c.StartedAt == "" {
				complete = false
				allRunning = false
			}
		}
	}
	claimedReady := false
	if g.PodPublished {
		var err error
		claimedReady, err = m.verifyNativeGenerationRecords(g)
		if err != nil {
			return err
		}
	}
	reason := "native process not running or startup incomplete"
	if allRunning && complete {
		if err := probe(); err != nil {
			if errors.Is(err, errIsolatedNativeGenerationChanged) || ctx.Err() != nil {
				return err
			}
			allRunning = false
			reason = "declared startup or readiness probe failed"
		}
	}
	// Another observation may have published the same generation while its
	// probe ran without m.mu. Recheck the actual original child records.
	if initial == nil && g.PodPublished {
		var err error
		claimedReady, err = m.verifyNativeGenerationRecords(g)
		if err != nil {
			return err
		}
	}
	if allRunning && complete {
		if !g.PodPublished || claimedReady {
			return nil
		}
		return m.publishNativeReadState(g, states, true)
	}
	err := m.publishNativeReadState(g, states, false)
	if err == nil && g.PodPublished && claimedReady && m.t != nil {
		m.t.Logf("isolated native readiness changed: %s: %s", g.ID, reason)
	}
	return err
}

func (m *isolatedDeploymentRuntime) publishNativeReadState(g *isolatedDeploymentGeneration, states map[string]isolatedNativeReadProcess, healthy bool) error {
	bad := errors.New("original native status observation identity changed")
	parts := strings.Split(g.ID, "/")
	if len(parts) != 3 {
		return bad
	}
	fd, err := syscall.Open(filepath.Join(m.c.objects, ".lock"), syscall.O_RDONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return bad
	}
	lock := os.NewFile(uintptr(fd), "native status observation")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_EX) != nil {
		return bad
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	if m.verifyNativeReadParent(g) != nil || m.verifyCapturedNativeInputIdentities(g.Inputs) != nil {
		return bad
	}
	parentPath := filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json")
	var parent deploymentplan.Object
	if readExecutionJSON(parentPath, &parent) != nil {
		return bad
	}
	wanted, err := isolatedNativePodObservation(g)
	if err != nil {
		return bad
	}
	observed, err := isolatedNativeObservationSlot(m.c.objects, wanted, g.PodPublished)
	if err != nil {
		return err
	}
	if observed != nil && !isolatedNativeObservationProcessIdentity(g, observed) {
		return bad
	}
	var replica deploymentplan.Object
	if parts[0] == "Deployment" {
		wantedReplica := isolatedNativeReplicaObservation(g)
		replica, err = isolatedNativeObservationSlot(m.c.objects, wantedReplica, g.ReplicaPublished)
		if err != nil {
			return err
		}
	}
	if healthy && (observed == nil || parts[0] == "Deployment" && replica == nil) {
		return bad
	}
	// A healthy retained Pod cannot qualify a changed desired controller or
	// input generation. These remain readable until their formal rollout.
	if healthy && !m.nativeReadRecoveryBinding(g, parent) {
		return nil
	}
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	if observed != nil {
		status := deploymentplan.Clone(deploymentplan.Map(observed["status"]))
		if status == nil {
			status = deploymentplan.Object{}
		}
		condition, reason := "False", "NativeNotReady"
		if healthy {
			condition, reason = "True", "NativeReady"
		}
		status["conditions"] = []any{deploymentplan.Object{"type": "Ready", "status": condition, "reason": reason}, deploymentplan.Object{"type": "ContainersReady", "status": condition, "reason": reason}}
		status["phase"] = "Running"
		allTerminated, anyFailed := len(g.Containers) > 0, false
		for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
			for _, raw := range certIssuerObjectList(status[field]) {
				c := deploymentplan.Map(raw)
				state, ok := states[deploymentplan.String(c["name"])]
				if !ok {
					return bad
				}
				c["ready"] = healthy && field == "containerStatuses" && state.running
				if state.running {
					c["state"] = deploymentplan.Object{"running": deploymentplan.Object{"startedAt": state.started}}
					c["started"] = true
					if field == "containerStatuses" {
						allTerminated = false
					}
				} else {
					c["state"] = deploymentplan.Object{"terminated": deploymentplan.Object{"startedAt": state.started, "exitCode": float64(state.exit)}}
					c["started"] = false
					if field == "containerStatuses" && state.exit != 0 {
						anyFailed = true
					}
				}
			}
		}
		// Always is the Pod default. A retained terminated container remains
		// observable in a nonterminal Pod even though this fixture never restarts it.
		policy := deploymentplan.String(environmentPKIPod(g.Object)["restartPolicy"])
		if allTerminated && (policy == "Never" || policy == "OnFailure" && !anyFailed) {
			status["phase"] = "Succeeded"
			if anyFailed {
				status["phase"] = "Failed"
			}
		}
		observed["status"] = status
	}
	for _, object := range []deploymentplan.Object{replica, parent} {
		if object == nil {
			continue
		}
		status := deploymentplan.Clone(deploymentplan.Map(object["status"]))
		if status == nil {
			status = deploymentplan.Object{}
		}
		status["readyReplicas"], status["availableReplicas"] = float64(0), float64(0)
		desired := float64(1)
		if v, ok := deploymentplan.Map(object["spec"])["replicas"].(float64); ok {
			desired = v
		}
		status["unavailableReplicas"] = desired
		if healthy {
			status["readyReplicas"], status["availableReplicas"], status["unavailableReplicas"] = float64(1), float64(1), float64(0)
		}
		object["status"] = status
	}
	if replica != nil {
		if err := writer.writeObject(filepath.Join(m.c.objects, "ReplicaSet_"+parts[1]+"_"+g.ReplicaName+".json"), replica); err != nil {
			return err
		}
	}
	if err := writer.writeObject(parentPath, parent); err != nil {
		return err
	}
	// Commit process starts last. writeObject ends with atomic rename, so a
	// failed earlier status write leaves the old Pod compatible with a retry.
	if observed != nil {
		return writer.writeObject(filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json"), observed)
	}
	return nil
}

// Caller holds the API observation lock. Recovery binds to the original API
// inputs, using the same server/status normalization as the native launch snapshot.
// It neither adopts changed content nor refreshes mounted projections.
func (m *isolatedDeploymentRuntime) nativeReadRecoveryBinding(g *isolatedDeploymentGeneration, parent deploymentplan.Object) bool {
	if !g.PodPublished || g.Inputs == nil || deploymentplan.Digest(isolatedNativeRuntimeObject(parent)) != deploymentplan.Digest(isolatedNativeRuntimeObject(g.Object)) {
		return false
	}
	for id, original := range g.Inputs {
		parts := strings.Split(id, "/")
		if len(parts) != 3 {
			return false
		}
		meta := deploymentplan.Map(original["metadata"])
		if original["kind"] == "ConfigMap" && len(meta) == 0 && len(original) == 2 && original["data"] != nil && strings.HasPrefix(parts[2], "native-projection-") {
			continue
		}
		var current deploymentplan.Object
		if readExecutionJSON(filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json"), &current) != nil || deploymentplan.Digest(isolatedNativeRuntimeObject(current)) != deploymentplan.Digest(isolatedNativeRuntimeObject(original)) {
			return false
		}
	}
	return true
}

// Readiness refers to the retained original Pod, whose environment and files
// are still its captured generation. A pending new desired template does not
// turn those original probes into a readiness claim for the successor.
func (m *isolatedDeploymentRuntime) verifyCapturedNativeProbes(ctx context.Context, g *isolatedDeploymentGeneration) error {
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

// A read observes the controller's current desired state, including drift or
// a successor that has not rolled out. That does not authorize its execution.
// The captured Pod/RS, actual processes and input identities are checked
// separately; only the original controller UID binds their relationship here.
// New generations still require m.admission's original frozen child proof.
func (m *isolatedDeploymentRuntime) verifyNativeReadParent(g *isolatedDeploymentGeneration) error {
	bad := errors.New("original native controller owner unavailable")
	if m == nil || m.c == nil || g == nil || g.UID == "" {
		return bad
	}
	parts := strings.Split(g.ID, "/")
	if len(parts) != 3 || (parts[0] != "Deployment" && parts[0] != "StatefulSet") {
		return bad
	}
	var current deploymentplan.Object
	if readExecutionJSON(filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json"), &current) != nil || deploymentplan.ID(current) != g.ID || deploymentplan.Map(current["metadata"])["uid"] != g.UID || deploymentplan.Map(current["metadata"])["deletionTimestamp"] != nil {
		return bad
	}
	return nil
}

// Keep diagnostic identifiers bounded and exclude arbitrary data from logs.
func isolatedNativeDiagnosticID(id string) string {
	if len(id) > 512 || !regexp.MustCompile(`^[A-Za-z0-9./-]+$`).MatchString(id) {
		return "unknown"
	}
	return id
}

// Caller holds the API observation lock. Inputs retain their original API
// identities even while an admitted rollout may change Secret/ConfigMap data.
// The token projection utility's in-memory ConfigMaps have no API identity.
func (m *isolatedDeploymentRuntime) verifyCapturedNativeInputIdentities(inputs map[string]deploymentplan.Object) error {
	bad := func(id string) error {
		return fmt.Errorf("captured native input identity or volume binding changed: %s", isolatedNativeDiagnosticID(id))
	}
	for id, original := range inputs {
		kind := deploymentplan.String(original["kind"])
		switch kind {
		case "Namespace", "ServiceAccount", "Secret", "ConfigMap", "PersistentVolumeClaim", "PersistentVolume":
		default:
			continue
		}
		parts := strings.Split(id, "/")
		if len(parts) != 3 {
			return bad(id)
		}
		meta := deploymentplan.Map(original["metadata"])
		if kind == "ConfigMap" && len(meta) == 0 && len(original) == 2 && original["data"] != nil && strings.HasPrefix(parts[2], "native-projection-") {
			continue
		}
		if deploymentplan.ID(original) != id || deploymentplan.String(meta["uid"]) == "" {
			return bad(id)
		}
		path := filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json")
		info, err := os.Lstat(path)
		if os.IsNotExist(err) && kind == "Secret" && m.nativeBootstrapSecretRetired(original) {
			continue
		}
		var current deploymentplan.Object
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || readExecutionJSON(path, &current) != nil || deploymentplan.ID(current) != id || deploymentplan.Map(current["metadata"])["deletionTimestamp"] != nil || deploymentplan.Digest(isolatedNativeInputIdentity(original)) != deploymentplan.Digest(isolatedNativeInputIdentity(current)) {
			return bad(id)
		}
	}
	return nil
}

func isolatedNativeInputIdentity(object deploymentplan.Object) deploymentplan.Object {
	meta, spec := deploymentplan.Map(object["metadata"]), deploymentplan.Map(object["spec"])
	identity := deploymentplan.Object{"id": deploymentplan.ID(object), "uid": meta["uid"]}
	switch object["kind"] {
	case "Namespace", "ServiceAccount", "PersistentVolumeClaim", "PersistentVolume":
		if refs := certIssuerObjectList(meta["ownerReferences"]); len(refs) > 0 {
			identity["ownerReferences"] = refs
		}
	}
	switch object["kind"] {
	case "PersistentVolumeClaim":
		identity["volumeName"] = spec["volumeName"]
	case "PersistentVolume":
		identity["claimRef"], identity["csi"] = spec["claimRef"], spec["csi"]
	}
	return identity
}

func isolatedNativeInventoryMatches(kind, namespace, name, id, podName, replicaName string) bool {
	parts := strings.Split(id, "/")
	if len(parts) != 3 || namespace != "" && namespace != parts[1] {
		return false
	}
	candidate := parts[2]
	switch strings.ToLower(kind) {
	case "":
		return name == "" || name == candidate || name == podName || parts[0] == "Deployment" && name == replicaName
	case "deployment", "deployments", "deploy":
		if parts[0] != "Deployment" {
			return false
		}
	case "statefulset", "statefulsets", "sts":
		if parts[0] != "StatefulSet" {
			return false
		}
	case "pod", "pods", "po":
		candidate = podName
	case "replicaset", "replicasets", "rs":
		if parts[0] != "Deployment" {
			return false
		}
		candidate = replicaName
	default:
		return false
	}
	return name == "" || name == candidate
}

func isolatedNativePodObservation(g *isolatedDeploymentGeneration) (deploymentplan.Object, error) {
	parts := strings.Split(g.ID, "/")
	if len(parts) != 3 || (parts[0] != "Deployment" && parts[0] != "StatefulSet") {
		return nil, errors.New("native Pod observation scope invalid")
	}
	podSpec := deploymentplan.Clone(environmentPKIPod(g.Object))
	labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(g.Object["spec"])["template"])["metadata"])["labels"]))
	ownerKind, ownerName, ownerUID := "ReplicaSet", g.ReplicaName, g.ReplicaUID
	if parts[0] == "StatefulSet" {
		if len(g.Template) < 16 {
			return nil, errors.New("native StatefulSet template unavailable")
		}
		if labels == nil {
			labels = deploymentplan.Object{}
		}
		labels["controller-revision-hash"] = "isolated-" + g.Template[:16]
		ownerKind, ownerName, ownerUID = "StatefulSet", parts[2], g.UID
		for _, raw := range certIssuerObjectList(deploymentplan.Map(g.Object["spec"])["volumeClaimTemplates"]) {
			name := deploymentplan.String(deploymentplan.Map(deploymentplan.Map(raw)["metadata"])["name"])
			podSpec["volumes"] = append(certIssuerObjectList(podSpec["volumes"]), deploymentplan.Object{"name": name, "persistentVolumeClaim": deploymentplan.Object{"claimName": name + "-" + parts[2] + "-0"}})
		}
	}
	return deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": g.PodName, "namespace": parts[1], "uid": g.PodUID, "labels": labels, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": ownerKind, "name": ownerName, "uid": ownerUID, "controller": true}}}, "spec": podSpec}, nil
}

func (m *isolatedDeploymentRuntime) nativeGenerationRecords(g *isolatedDeploymentGeneration) (deploymentplan.Object, error) {
	bad := func(reason string) error {
		return errors.New("original current native child records unavailable: " + reason)
	}
	parts := strings.Split(g.ID, "/")
	if len(parts) != 3 || (parts[0] != "Deployment" && parts[0] != "StatefulSet") || g.RestartPublication != nil || !g.PodPublished && !(parts[0] == "StatefulSet" && parts[2] == "openbao") {
		return nil, bad("generation or observation lock")
	}
	fd, err := syscall.Open(filepath.Join(m.c.objects, ".lock"), syscall.O_RDONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, bad("generation or observation lock")
	}
	lock := os.NewFile(uintptr(fd), "native current observation")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_SH) != nil {
		return nil, bad("generation or observation lock")
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	if m.verifyNativeReadParent(g) != nil {
		return nil, bad("parent identity")
	}
	if err := m.verifyCapturedNativeInputIdentities(g.Inputs); err != nil {
		return nil, fmt.Errorf("%w (%v)", bad("captured input identity"), err)
	}
	wanted, err := isolatedNativePodObservation(g)
	if err != nil {
		return nil, bad("pod declaration")
	}
	pod, err := isolatedNativeObservationSlot(m.c.objects, wanted, true)
	if err != nil {
		return nil, bad("pod observation")
	}
	if !isolatedNativeObservationProcessIdentity(g, pod) {
		return nil, bad("pod process identity")
	}
	if parts[0] == "Deployment" {
		if !g.ReplicaPublished {
			return nil, bad("replica not published")
		}
		if _, err := isolatedNativeObservationSlot(m.c.objects, isolatedNativeReplicaObservation(g), true); err != nil {
			return nil, bad("replica observation")
		}
	}
	return pod, nil
}

func (m *isolatedDeploymentRuntime) verifyNativeGenerationRecords(g *isolatedDeploymentGeneration) (bool, error) {
	pod, err := m.nativeGenerationRecords(g)
	if err != nil {
		return false, err
	}
	claimedReady := false
	for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["conditions"]) {
		condition := deploymentplan.Map(raw)
		if condition["type"] == "Ready" && condition["status"] == "True" {
			claimedReady = true
		}
	}
	for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]) {
		if deploymentplan.Map(raw)["ready"] == true {
			claimedReady = true
		}
	}
	return claimedReady, nil
}

func (m *isolatedDeploymentRuntime) verifyInitialNativeRecords(initial *isolatedAccountRuntime, object deploymentplan.Object, name string) error {
	bad := errors.New("original initial native child records unavailable")
	if initial == nil || initial.replicaUID == "" || initial.podUID == "" || initial.container == "" || deploymentplan.Map(object["metadata"])["uid"] != initial.deploymentUID {
		return bad
	}
	podSpec := environmentPKIPod(object)
	containers := certIssuerObjectList(podSpec["containers"])
	if len(containers) != 1 || len(certIssuerObjectList(podSpec["initContainers"])) != 0 {
		return bad
	}
	container := deploymentplan.Map(containers[0])
	containerName := deploymentplan.String(container["name"])
	g := &isolatedDeploymentGeneration{ID: deploymentplan.ID(object), UID: initial.deploymentUID, Object: object, PodName: name + "-isolated-0", PodUID: initial.podUID, ReplicaName: name + "-isolated", ReplicaUID: initial.replicaUID, Containers: map[string]isolatedDeploymentContainer{containerName: {Name: containerName, ID: initial.container, Image: initial.image, ImageID: initial.imageID, StartedAt: initial.startedAt}}, Initializers: map[string]isolatedDeploymentContainer{}}
	fd, err := syscall.Open(filepath.Join(m.c.objects, ".lock"), syscall.O_RDONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return bad
	}
	lock := os.NewFile(uintptr(fd), "initial native current observation")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_SH) != nil {
		return bad
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	if err := m.verifyNativeReadParent(g); err != nil {
		return err
	}
	if err := m.verifyCapturedNativeInputIdentities(initial.capturedInputs); err != nil {
		return err
	}
	if _, err := isolatedNativeObservationSlot(m.c.objects, isolatedNativeReplicaObservation(g), true); err != nil {
		return err
	}
	wanted, err := isolatedNativePodObservation(g)
	if err != nil {
		return bad
	}
	pod, err := isolatedNativeObservationSlot(m.c.objects, wanted, true)
	if err != nil || !isolatedNativeObservationProcessIdentity(g, pod) {
		return bad
	}
	return nil
}

func TestIsolatedNativeDeploymentSameTemplateRetainsOriginalReplica(t *testing.T) {
	for _, change := range []string{"same-template", "foreign-uid", "foreign-owner", "foreign-spec", "missing-replica"} {
		t.Run(change, func(t *testing.T) {
			m, g, replica, pod := isolatedNativeObservationFixture(t)
			if err := m.publishNativeObservationChildren(g, replica, pod); err != nil {
				t.Fatal(err)
			}
			fresh := &isolatedDeploymentGeneration{ID: g.ID, UID: g.UID, Template: g.Template, ReplicaName: g.ReplicaName, Object: deploymentplan.Clone(g.Object), Snapshot: "new-admitted-input-snapshot"}
			parts := strings.Split(g.ID, "/")
			path := filepath.Join(m.c.objects, "ReplicaSet_"+parts[1]+"_"+g.ReplicaName+".json")
			var current deploymentplan.Object
			if readExecutionJSON(path, &current) != nil {
				t.Fatal("published original RS missing")
			}
			switch change {
			case "foreign-uid":
				deploymentplan.Map(current["metadata"])["uid"] = "foreign-rs"
			case "foreign-owner":
				deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(current["metadata"])["ownerReferences"])[0])["uid"] = "foreign-controller"
			case "foreign-spec":
				current["spec"] = deploymentplan.Object{"foreign": true}
			}
			if change == "missing-replica" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(path, current); err != nil {
				t.Fatal(err)
			}
			err := m.reuseNativeReplica(g, fresh)
			if change == "same-template" {
				if err != nil || fresh.ReplicaUID != g.ReplicaUID || !fresh.ReplicaPublished || fresh.PodPublished {
					t.Fatal("same admitted template did not retain its original RS identity", err)
				}
			} else if err == nil || fresh.ReplicaUID != "" || fresh.ReplicaPublished {
				t.Fatal("lost or foreign RS was adopted into a new generation")
			}
		})
	}
}

func isolatedNativeCurrentObservationFixture(t *testing.T, probe bool, withConfig ...bool) (*isolatedDeploymentRuntime, *isolatedDeploymentGeneration, map[string][]any) {
	t.Helper()
	m, g, replica, pod := isolatedNativeObservationFixture(t)
	// The maintained Account worker has no declared readiness probe.
	// These unit observations exercise retained-process checks only.
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0])
	container["command"] = []any{"/app/rtk-account-manager-email-worker"}
	if probe {
		container["readinessProbe"] = deploymentplan.Object{"tcpSocket": deploymentplan.Object{"port": float64(12345)}}
	}
	if len(withConfig) == 1 && withConfig[0] {
		environmentPKIPod(g.Object)["volumes"] = []any{deploymentplan.Object{"name": "observer-config", "configMap": deploymentplan.Object{"name": "native-observer-config"}}}
	}
	pod["spec"] = deploymentplan.Clone(environmentPKIPod(g.Object))
	deploymentplan.Map(g.Object["metadata"])["labels"] = deploymentplan.Object{"rtk.realtek.com/stack": m.c.cfg.Values["CLOUD_STACK_NAME"]}
	parts := strings.Split(g.ID, "/")
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	if len(withConfig) == 1 && withConfig[0] {
		cm := deploymentplan.Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": deploymentplan.Object{"name": "native-observer-config", "namespace": parts[1], "uid": "original-configmap"}, "data": deploymentplan.Object{"value": "captured-original"}}
		if err := writer.writeObject(filepath.Join(m.c.objects, "ConfigMap_"+parts[1]+"_native-observer-config.json"), cm); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.writeObject(filepath.Join(m.c.objects, "Deployment_"+parts[1]+"_"+parts[2]+".json"), g.Object); err != nil {
		t.Fatal(err)
	}
	ns := deploymentplan.Object{"apiVersion": "v1", "kind": "Namespace", "metadata": deploymentplan.Object{"name": parts[1], "uid": "original-native-namespace"}}
	if err := writer.writeObject(filepath.Join(m.c.objects, "Namespace__"+parts[1]+".json"), ns); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.c.objects, ".lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.publishNativeObservationChildren(g, replica, pod); err != nil {
		t.Fatal(err)
	}
	_, inputs, snapshot, err := m.load(parts[0], parts[1], parts[2])
	if err != nil {
		t.Fatal(err)
	}
	g.Snapshot, g.Inputs, g.Attempted = snapshot, inputs, true
	g.Targets = map[int]string{}
	if probe {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		g.Targets[12345] = listener.Addr().String()
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	m.active = map[string]*isolatedDeploymentGeneration{g.ID: g}
	app, init := g.Containers["app"], g.Initializers["prepare"]
	record := func(actual isolatedDeploymentContainer, running bool) []any {
		return []any{actual.ID, actual.ImageID, actual.Image, running, actual.StartedAt, float64(0), m.c.foundationOwner, g.UID, g.Template, "container:" + g.Sandbox}
	}
	records := map[string][]any{app.ID: record(app, true), init.ID: record(init, false), g.Sandbox: {g.Sandbox, isolatedPKINativeConfig, isolatedPKINativeImage, true, m.c.foundationOwner, g.UID, g.Template, m.c.foundationNetwork}}
	return m, g, records
}

func TestIsolatedNativeDeploymentVerifyCurrentRejectsStaleReady(t *testing.T) {
	for _, change := range []string{"running", "exited-app", "exited-sandbox", "foreign-runtime-owner", "lost-initializer", "foreign-pod-uid", "foreign-cid", "deleted-pod", "failed-declared-probe", "not-ready-replacement", "initial-account-handed-off"} {
		t.Run(change, func(t *testing.T) {
			m, g, records := isolatedNativeCurrentObservationFixture(t, change == "failed-declared-probe" || change == "not-ready-replacement")
			parts := strings.Split(g.ID, "/")
			podPath := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
			switch change {
			case "exited-app":
				records[g.Containers["app"].ID][3] = false
			case "exited-sandbox":
				records[g.Sandbox][3] = false
			case "foreign-runtime-owner":
				records[g.Containers["app"].ID][6] = "foreign-owner"
			case "lost-initializer":
				delete(records, g.Initializers["prepare"].ID)
			case "foreign-pod-uid", "foreign-cid":
				var pod deploymentplan.Object
				if readExecutionJSON(podPath, &pod) != nil {
					t.Fatal("original observed Pod missing")
				}
				if change == "foreign-pod-uid" {
					deploymentplan.Map(pod["metadata"])["uid"] = "foreign-pod"
				} else {
					deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])[0])["containerID"] = "docker://" + strings.Repeat("f", 64)
				}
				if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(podPath, pod); err != nil {
					t.Fatal(err)
				}
			case "deleted-pod":
				if err := os.Remove(podPath); err != nil {
					t.Fatal(err)
				}
			case "not-ready-replacement":
				var pod deploymentplan.Object
				if readExecutionJSON(podPath, &pod) != nil {
					t.Fatal("original Pod unavailable")
				}
				deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])[0])["ready"] = false
				deploymentplan.Map(pod["status"])["conditions"] = []any{deploymentplan.Object{"type": "Ready", "status": "False"}}
				if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(podPath, pod); err != nil {
					t.Fatal(err)
				}
			case "initial-account-handed-off":
				m.initialAccount = &isolatedAccountRuntime{stack: m.c.cfg.Values["CLOUD_STACK_NAME"], container: "stopped-original-process"}
			}
			raw, err := json.Marshal(records)
			if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
				t.Fatal("unit native observations unavailable", err)
			}
			files, err := filepath.Glob(filepath.Join(m.c.objects, "*"))
			if err != nil {
				t.Fatal(err)
			}
			before := map[string]string{}
			for _, path := range files {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				before[path] = string(raw)
			}
			err = m.VerifyCurrent(t.Context())
			valid := change == "running" || change == "initial-account-handed-off" || change == "not-ready-replacement" || change == "exited-app" || change == "exited-sandbox" || change == "failed-declared-probe"
			if (err == nil) != valid {
				t.Fatal("read-only native observation accepted stale Ready or rejected its actual original generation", err)
			}
			for path, expected := range before {
				raw, readErr := os.ReadFile(path)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if change == "exited-app" || change == "exited-sandbox" || change == "failed-declared-probe" || change == "not-ready-replacement" {
					var original, observed deploymentplan.Object
					if strings.HasSuffix(path, ".json") && json.Unmarshal([]byte(expected), &original) == nil && json.Unmarshal(raw, &observed) == nil {
						if deploymentplan.Digest(deploymentplan.Projection(original)) != deploymentplan.Digest(deploymentplan.Projection(observed)) {
							t.Fatal("negative native observation changed original object identity/spec")
						}
						continue
					}
				}
				if string(raw) != expected {
					t.Fatal("native identity rejection or unchanged readiness mutated inventory")
				}
			}
			if _, existed := before[podPath]; !existed {
				if _, err := os.Lstat(podPath); !os.IsNotExist(err) {
					t.Fatal("read-only native observation recreated a lost Pod")
				}
			}
		})
	}
}

func TestIsolatedNativeDeploymentVerifyInventoryScopesActualActors(t *testing.T) {
	for _, scope := range []struct {
		kind, namespace, name string
		matches               bool
	}{
		{"Deployment", "video-cloud-dev-account-manager", "account-manager", true},
		{"deployment", "video-cloud-dev-account-manager", "", true},
		{"Pod", "video-cloud-dev-account-manager", "account-old-0", true},
		{"ReplicaSet", "video-cloud-dev-account-manager", "account-old", true},
		{"StatefulSet", "video-cloud-dev-account-manager", "", false},
		{"Deployment", "another-original-namespace", "", false},
		{"Deployment", "video-cloud-dev-account-manager", "another-deployment", false},
		{"Pod", "video-cloud-dev-account-manager", "another-pod", false},
		{"Job", "video-cloud-dev-account-manager", "", false},
	} {
		t.Run(scope.kind+"/"+scope.namespace+"/"+scope.name, func(t *testing.T) {
			m, g, records := isolatedNativeCurrentObservationFixture(t, false)
			records[g.Containers["app"].ID][6] = "foreign-runtime-owner"
			raw, err := json.Marshal(records)
			if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
				t.Fatal("unit process observations unavailable", err)
			}
			err = m.VerifyInventory(t.Context(), scope.kind, scope.namespace, scope.name)
			if (err != nil) != scope.matches {
				t.Fatal("inventory read verified the wrong actor scope", err)
			}
		})
	}
}

func TestIsolatedNativeDeploymentReadRetainsCapturedInputBeforeRollout(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false, true)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("unit process observations unavailable", err)
	}
	parts := strings.Split(g.ID, "/")
	path := filepath.Join(m.c.objects, "ConfigMap_"+parts[1]+"_native-observer-config.json")
	var current deploymentplan.Object
	if readExecutionJSON(path, &current) != nil {
		t.Fatal("original config missing")
	}
	deploymentplan.Map(current["data"])["value"] = "new-desired-input-before-rollout"
	if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(path, current); err != nil {
		t.Fatal(err)
	}
	if m.unchanged(g) {
		t.Fatal("fixture did not change an actual referenced input")
	}
	if err := m.VerifyCurrent(t.Context()); err != nil {
		t.Fatal("new desired input prevented reading the original running Pod", err)
	}
	if deploymentplan.Map(g.Inputs["ConfigMap/"+parts[1]+"/native-observer-config"]["data"])["value"] != "captured-original" {
		t.Fatal("read-only observer adopted new desired input bytes")
	}
}

func TestIsolatedNativeDeploymentInitialHandoffReadRetainsCapturedInputs(t *testing.T) {
	c := &isolatedAccountRuntime{}
	object := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": "account-manager", "namespace": "video-cloud-dev-account-manager", "uid": "original-controller"}, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "account-manager", "image": isolatedAccountNativeImage}}}}}}
	secret := deploymentplan.Object{"kind": "Secret", "metadata": deploymentplan.Object{"name": "transport", "namespace": "video-cloud-dev-account-manager", "uid": "original-transport"}, "stringData": deploymentplan.Object{"key": "synthetic-original"}}
	inputs := map[string]deploymentplan.Object{deploymentplan.ID(secret): secret}
	c.captureNativeInputs(object, inputs)
	environmentPKIPod(object)["containers"] = append(certIssuerObjectList(environmentPKIPod(object)["containers"]), deploymentplan.Object{"name": "pkimanagement", "image": isolatedPKINativeImage, "command": []any{"/app/pkimanagement"}})
	deploymentplan.Map(secret["stringData"])["key"] = "synthetic-new-desired"
	c.captureNativeInputs(object, inputs)
	if len(certIssuerObjectList(environmentPKIPod(c.capturedObject)["containers"])) != 1 || deploymentplan.Map(c.capturedInputs[deploymentplan.ID(secret)]["stringData"])["key"] != "synthetic-original" {
		t.Fatal("new desired object or transport replaced the original native capture")
	}
}

func TestIsolatedNativeDeploymentCapturedInputRejectsForeignClaimOwner(t *testing.T) {
	m, _, _, _ := isolatedNativeObservationFixture(t)
	ns := "video-cloud-dev-video-cloud"
	claim := deploymentplan.Object{"kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"name": "native-state", "namespace": ns, "uid": "original-claim"}, "spec": deploymentplan.Object{"volumeName": "original-native-volume"}}
	pv := deploymentplan.Object{"kind": "PersistentVolume", "metadata": deploymentplan.Object{"name": "original-native-volume", "uid": "original-volume"}, "spec": deploymentplan.Object{"claimRef": deploymentplan.Object{"namespace": ns, "name": "native-state", "uid": "original-claim"}, "csi": deploymentplan.Object{"driver": "fixture.csi", "volumeHandle": "original-handle"}}}
	cm := deploymentplan.Object{"kind": "ConfigMap", "metadata": deploymentplan.Object{"name": "native-config", "namespace": ns, "uid": "original-config"}, "data": deploymentplan.Object{"value": "captured"}}
	secret := deploymentplan.Object{"kind": "Secret", "metadata": deploymentplan.Object{"name": "native-secret", "namespace": ns, "uid": "original-secret"}, "stringData": deploymentplan.Object{"value": "synthetic-captured"}}
	inputs := map[string]deploymentplan.Object{}
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	for _, object := range []deploymentplan.Object{claim, pv, cm, secret} {
		id := deploymentplan.ID(object)
		inputs[id] = deploymentplan.Clone(object)
		current := deploymentplan.Clone(object)
		if current["kind"] == "ConfigMap" {
			deploymentplan.Map(current["data"])["value"] = "new-desired"
		}
		if current["kind"] == "Secret" {
			deploymentplan.Map(current["stringData"])["value"] = "synthetic-new-desired"
		}
		parts := strings.Split(id, "/")
		if err := writer.writeObject(filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json"), current); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.verifyCapturedNativeInputIdentities(inputs); err != nil {
		t.Fatal("mutable data with original input UIDs blocked a legitimate pending rollout", err)
	}
	foreign := deploymentplan.Clone(pv)
	deploymentplan.Map(deploymentplan.Map(foreign["spec"])["claimRef"])["uid"] = "foreign-claim"
	path := filepath.Join(m.c.objects, "PersistentVolume__original-native-volume.json")
	if err := writer.writeObject(path, foreign); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.verifyCapturedNativeInputIdentities(inputs); err == nil {
		t.Fatal("same-name/UID PV with a foreign claim owner was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("read-only input identity guard rewrote the foreign binding")
	}
}

// Exercise the actual renderer -> compiler -> API defaulting -> recorded native
// observation -> compiler update -> API readback path. No native readiness or
// PKI result is modeled by this owner-comparison regression.
func TestIsolatedNativeDeploymentReadGuardMaintainedInitialAuthTransition(t *testing.T) {
	cfg, store, release, snapshot := runtimeDependencyFixture(t, "dev")
	image := release.Images["LKE_VIDEO_CLOUD_IMAGE"]
	image.Reference = isolatedPKINativeImage
	release.Images["LKE_VIDEO_CLOUD_IMAGE"] = image
	var definitions []deploymentplan.Definition
	err := withEnvironmentRenderInputs(cfg, store, release, snapshot, func(map[string]string) error {
		var err error
		definitions, err = renderEnvironmentCreateInitialPKIListeners(cfg, release, "11111111-1111-4111-8111-111111111111", snapshot.Operator)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var initial deploymentplan.Definition
	for _, d := range definitions {
		if deploymentplan.ID(d.Object) == "Deployment/"+release.Stack+"-video-cloud/certissuer" {
			initial = d
		}
	}
	if initial.Object == nil {
		t.Fatal("maintained CertIssuer listener missing")
	}
	inputs := deploymentplan.Inputs{Environment: "dev", Stack: release.Stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest(release), BindingsSHA256: deploymentplan.Digest("initial-auth-transition")}
	first, err := deploymentplan.Compile(inputs, []deploymentplan.Definition{initial}, nil)
	if err != nil {
		t.Fatal(err)
	}
	backend, objects, _ := unifiedSessionNativeBackend(t, store, nil, nil)
	body, err := first.Resources[0].Body(nil)
	if err != nil {
		t.Fatal(err)
	}
	captured, err := backend.Write(t.Context(), "create", body, false)
	if err != nil {
		t.Fatal(err)
	}
	captured["status"] = deploymentplan.Object{"replicas": float64(1), "readyReplicas": float64(0)}
	observed := deploymentplan.Clone(captured)
	observed["status"] = deploymentplan.Object{"replicas": float64(1), "readyReplicas": float64(1)}
	meta := deploymentplan.Map(observed["metadata"])
	meta["generation"], meta["creationTimestamp"], meta["managedFields"] = float64(1), "2026-11-22T00:00:00Z", []any{deploymentplan.Object{"manager": "isolated-native-observer"}}
	meta["annotations"] = deploymentplan.Object{"deployment.kubernetes.io/revision": "1"}
	writer := &isolatedAccountRuntime{objects: objects}
	path := filepath.Join(objects, "Deployment_"+deploymentplan.String(meta["namespace"])+"_certissuer.json")
	if err := writer.writeObject(path, observed); err != nil {
		t.Fatal(err)
	}
	_, selected, err := initialCertIssuerAuthDefinitions(cfg, definitions)
	if err != nil {
		t.Fatal(err)
	}
	next, err := deploymentplan.Compile(inputs, selected, []deploymentplan.Object{observed})
	if err != nil {
		t.Fatal(err)
	}
	resource := next.Resources[0]
	if resource.Action != "update" {
		t.Fatal("maintained auth role separation did not compile as an update")
	}
	body, err = resource.Body(observed)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := backend.Write(t.Context(), "update", body, false)
	if err != nil {
		t.Fatal(err)
	}
	actual["status"] = deploymentplan.Object{"replicas": float64(1), "readyReplicas": float64(0)}
	deploymentplan.Map(actual["metadata"])["generation"] = float64(2)
	deploymentplan.Map(deploymentplan.Map(actual["metadata"])["annotations"])["deployment.kubernetes.io/revision"] = "2"
	if environmentPKIPod(actual)["dnsPolicy"] != "ClusterFirst" || environmentPKIPod(resource.Desired)["dnsPolicy"] != nil {
		t.Fatal("actual server-default transition was not exercised")
	}
	g := &isolatedDeploymentGeneration{ID: resource.ID, UID: resource.UID, Object: captured}
	m := &isolatedDeploymentRuntime{c: &isolatedOpenBaoFirstController{objects: objects, cfg: cfg, store: store}}
	if err := writer.writeObject(path, actual); err != nil {
		t.Fatal(err)
	}
	if err := m.verifyNativeReadParent(g); err != nil {
		t.Fatal("legal maintained initial auth update rejected after actual API write", err)
	}
	if _, err := m.admission(actual); err == nil {
		t.Fatal("reading an observed update authorized a new native generation without its frozen child")
	}
	for _, change := range []string{"foreign-uid", "deleting", "missing"} {
		t.Run(change, func(t *testing.T) {
			foreign := deploymentplan.Clone(actual)
			switch change {
			case "foreign-uid":
				deploymentplan.Map(foreign["metadata"])["uid"] = "foreign-owner"
			case "deleting":
				deploymentplan.Map(foreign["metadata"])["deletionTimestamp"] = "2026-11-22T00:00:01Z"
			}
			if err := writer.writeObject(path, foreign); err != nil {
				t.Fatal(err)
			}
			if change == "missing" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.verifyNativeReadParent(g); err == nil {
				t.Fatal("lost, replaced or terminating controller owner was accepted")
			}

		})
	}
}
