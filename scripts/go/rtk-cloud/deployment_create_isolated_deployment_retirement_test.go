package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The native controller observes an authenticated formal conditional DELETE.
// This captured context is the sole exception to requiring a still-live parent
// while retiring its original stopped Pod. It cannot adopt an orphan or a new
// UID. The raw API deletes the parent; this helper stops actual processes and
// models only the resulting garbage collection of their original records.
type isolatedDeploymentRetirement struct {
	Generation          *isolatedDeploymentGeneration
	Controller          deploymentplan.Object
	RequestSHA          string
	Deleting, Completed bool
}

func isolatedNativeDeploymentDeleteOptions(body []byte, uid, version string) (bool, error) {
	var options struct {
		APIVersion    string `json:"apiVersion"`
		Kind          string `json:"kind"`
		Propagation   string `json:"propagationPolicy"`
		Preconditions struct {
			UID     string `json:"uid"`
			Version string `json:"resourceVersion"`
		} `json:"preconditions"`
		DryRun []string `json:"dryRun,omitempty"`
	}
	if len(body) > 64<<10 || decodeEnvironmentJSON(body, &options) != nil || options.APIVersion != "v1" || options.Kind != "DeleteOptions" || options.Propagation != "Foreground" || uid == "" || version == "" || options.Preconditions.UID != uid || options.Preconditions.Version != version || len(options.DryRun) > 1 || len(options.DryRun) == 1 && options.DryRun[0] != "All" {
		return false, errors.New("original native Deployment conditional deletion required")
	}
	return len(options.DryRun) == 1, nil
}

// Prepare does not stop anything. The active generation already proves its
// native image, admitted body, UID, and actual original processes. The formal
// API remains responsible for applying the exact UID/RV preconditions.
func (m *isolatedDeploymentRuntime) prepareDeploymentRetirement(ctx context.Context, namespace, name string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	bad := errors.New("original native Deployment retirement preparation rejected")
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
	if !valid.MatchString(namespace) || !valid.MatchString(name) || !strings.HasPrefix(namespace, m.c.cfg.Values["CLOUD_STACK_NAME"]+"-") {
		return bad
	}
	id := "Deployment/" + namespace + "/" + name
	g := m.active[id]
	if g == nil || g.ID != id || g.Preparing != nil || g.PodUID == "" || g.ReplicaUID == "" || len(g.Containers) == 0 || g.Sandbox == "" {
		return bad
	}
	var controller deploymentplan.Object
	if readExecutionJSON(filepath.Join(m.c.objects, "Deployment_"+namespace+"_"+name+".json"), &controller) != nil || deploymentplan.Map(controller["metadata"])["uid"] != g.UID || deploymentplan.Digest(deploymentplan.Projection(controller)) != deploymentplan.Digest(deploymentplan.Projection(g.Object)) {
		return bad
	}
	if err := m.verifyCapturedNativeInputIdentities(g.Inputs); err != nil {
		return err
	}
	dry, err := isolatedNativeDeploymentDeleteOptions(body, g.UID, deploymentplan.String(deploymentplan.Map(controller["metadata"])["resourceVersion"]))
	if err != nil {
		return err
	}
	if dry {
		return nil
	}
	if previous := m.retirements[id]; previous != nil {
		// A successful API response must be followed by After exactly once.
		// An uncertain stop is never interpreted as permission to replay it.
		if previous.Generation == g && !previous.Deleting && !previous.Completed && previous.RequestSHA == environmentPreflightBytesSHA256(body) && deploymentplan.Digest(previous.Controller) == deploymentplan.Digest(controller) {
			return nil
		}
		return bad
	}
	if err := m.inspectSandbox(ctx, g); err != nil {
		return err
	}
	for _, actual := range g.Containers {
		if err := m.inspectContainer(ctx, g, actual, true); err != nil {
			return err
		}
	}
	for _, actual := range g.Initializers {
		if err := m.inspectContainer(ctx, g, actual, false); err != nil {
			return err
		}
	}
	var pod, replica deploymentplan.Object
	if readExecutionJSON(filepath.Join(m.c.objects, "Pod_"+namespace+"_"+g.PodName+".json"), &pod) != nil || deploymentplan.Map(pod["metadata"])["uid"] != g.PodUID || deploymentplan.Digest(pod["spec"]) != deploymentplan.Digest(environmentPKIPod(g.Object)) || !isolatedAccountControllerOwner(pod, "ReplicaSet", g.ReplicaName, g.ReplicaUID) || readExecutionJSON(filepath.Join(m.c.objects, "ReplicaSet_"+namespace+"_"+g.ReplicaName+".json"), &replica) != nil || deploymentplan.Map(replica["metadata"])["uid"] != g.ReplicaUID || !isolatedAccountControllerOwner(replica, "Deployment", name, g.UID) {
		return bad
	}
	if m.retirements == nil {
		m.retirements = map[string]*isolatedDeploymentRetirement{}
	}
	m.retirements[id] = &isolatedDeploymentRetirement{Generation: g, Controller: deploymentplan.Clone(controller), RequestSHA: environmentPreflightBytesSHA256(body)}
	return nil
}

// The caller invokes After only after the formal API successfully removed the
// captured parent. Child cleanup requires that definite absence again while
// holding the API lock, as well as actual termination of all original IDs.
func (m *isolatedDeploymentRuntime) afterDeploymentRetirement(ctx context.Context, namespace, name string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	bad := errors.New("original native Deployment retirement completion rejected")
	id := "Deployment/" + namespace + "/" + name
	retirement := m.retirements[id]
	if retirement == nil || retirement.Generation == nil || retirement.RequestSHA != environmentPreflightBytesSHA256(body) {
		// A dry-run deliberately creates no deletion context.
		var controller deploymentplan.Object
		if readExecutionJSON(filepath.Join(m.c.objects, "Deployment_"+namespace+"_"+name+".json"), &controller) == nil {
			if dry, err := isolatedNativeDeploymentDeleteOptions(body, deploymentplan.String(deploymentplan.Map(controller["metadata"])["uid"]), deploymentplan.String(deploymentplan.Map(controller["metadata"])["resourceVersion"])); err == nil && dry {
				return nil
			}
		}
		return bad
	}
	g := retirement.Generation
	if retirement.Completed {
		for _, path := range []string{"Deployment_" + namespace + "_" + name + ".json", "Pod_" + namespace + "_" + g.PodName + ".json", "ReplicaSet_" + namespace + "_" + g.ReplicaName + ".json"} {
			if _, err := os.Lstat(filepath.Join(m.c.objects, path)); !os.IsNotExist(err) {
				return bad
			}
		}
		return nil
	}
	if retirement.Deleting || m.active[id] != g {
		return bad
	}
	if err := m.verifyCapturedNativeInputIdentities(g.Inputs); err != nil {
		return err
	}
	retirement.Deleting = true
	if !m.deletedRetirementParent(g, retirement) {
		return bad
	}
	var pod, replica deploymentplan.Object
	if readExecutionJSON(filepath.Join(m.c.objects, "Pod_"+namespace+"_"+g.PodName+".json"), &pod) != nil || deploymentplan.Map(pod["metadata"])["uid"] != g.PodUID || deploymentplan.Digest(pod["spec"]) != deploymentplan.Digest(environmentPKIPod(g.Object)) || !isolatedAccountControllerOwner(pod, "ReplicaSet", g.ReplicaName, g.ReplicaUID) || readExecutionJSON(filepath.Join(m.c.objects, "ReplicaSet_"+namespace+"_"+g.ReplicaName+".json"), &replica) != nil || deploymentplan.Map(replica["metadata"])["uid"] != g.ReplicaUID || !isolatedAccountControllerOwner(replica, "Deployment", name, g.UID) {
		return bad
	}
	// Validate all original processes before the first stop. An unknown or
	// foreign process cannot cause partial authorized garbage collection.
	if err := m.inspectSandbox(ctx, g); err != nil {
		return err
	}
	for _, actual := range g.Containers {
		if err := m.inspectContainer(ctx, g, actual, true); err != nil {
			return err
		}
	}
	for _, actual := range g.Initializers {
		if err := m.inspectContainer(ctx, g, actual, false); err != nil {
			return err
		}
	}
	if err := m.stopWithRetirement(ctx, g, retirement); err != nil {
		return err
	}
	if err := m.retireDeploymentReplica(retirement); err != nil {
		return err
	}
	retirement.Completed = true
	delete(m.active, id)
	return nil
}

// Caller holds manager.mu, and retirement must be the very context captured by
// Prepare. A missing parent alone never permits stopping or deleting a child.
func (m *isolatedDeploymentRuntime) deletedRetirementParent(g *isolatedDeploymentGeneration, retirement *isolatedDeploymentRetirement) bool {
	if retirement == nil || g == nil || m.retirements[g.ID] != retirement || retirement.Generation != g || !retirement.Deleting || retirement.Completed || deploymentplan.ID(retirement.Controller) != g.ID || deploymentplan.Map(retirement.Controller["metadata"])["uid"] != g.UID || deploymentplan.Digest(deploymentplan.Projection(retirement.Controller)) != deploymentplan.Digest(deploymentplan.Projection(g.Object)) {
		return false
	}
	meta := deploymentplan.Map(retirement.Controller["metadata"])
	_, err := os.Lstat(filepath.Join(m.c.objects, "Deployment_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"))
	return os.IsNotExist(err)
}

func (m *isolatedDeploymentRuntime) retireDeploymentReplica(retirement *isolatedDeploymentRetirement) error {
	bad := errors.New("original stopped native ReplicaSet retirement rejected")
	g := retirement.Generation
	meta := deploymentplan.Map(retirement.Controller["metadata"])
	namespace, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
	fd, err := syscall.Open(filepath.Join(m.c.objects, ".lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return bad
	}
	lock := os.NewFile(uintptr(fd), "native ReplicaSet retirement")
	defer lock.Close()
	if syscall.Flock(fd, syscall.LOCK_EX) != nil {
		return bad
	}
	defer syscall.Flock(fd, syscall.LOCK_UN)
	if !m.deletedRetirementParent(g, retirement) {
		return bad
	}
	if _, err := os.Lstat(filepath.Join(m.c.objects, "Pod_"+namespace+"_"+g.PodName+".json")); !os.IsNotExist(err) {
		return bad
	}
	path := filepath.Join(m.c.objects, "ReplicaSet_"+namespace+"_"+g.ReplicaName+".json")
	info, err := os.Lstat(path)
	var replica deploymentplan.Object
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || readExecutionJSON(path, &replica) != nil || deploymentplan.Map(replica["metadata"])["uid"] != g.ReplicaUID || !isolatedAccountControllerOwner(replica, "Deployment", name, g.UID) {
		return bad
	}
	body, err := json.Marshal(deploymentplan.Object{"schema": "rtk.test.retired-native-replicaset/v1", "controller": retirement.Controller, "original": replica, "request_sha256": retirement.RequestSHA})
	if err != nil {
		return bad
	}
	file, err := os.OpenFile(filepath.Join(m.root, "retired-replicaset-"+g.ReplicaUID+".log.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return bad
	}
	_, writeErr := file.Write(body)
	syncErr, closeErr := file.Sync(), file.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return bad
	}
	return os.Remove(path)
}

const isolatedNativeStopObservationProgram = `#!/usr/bin/env python3
import json,os,sys
args=sys.argv[1:]
path=os.path.join(os.path.dirname(__file__),'inspected.json')
with open(path) as f:records=json.load(f)
if len(args)==4 and args[:2]==['inspect','--format']:
 if args[3] not in records:sys.exit(1)
 print(json.dumps(records[args[3]]));sys.exit(0)
if len(args)==4 and args[:2]==['stop','--time'] and args[3] in records:
 r=records[args[3]]
 if r[3] is not True:sys.exit(2)
 r[3]=False
 if len(r)==10:r[5]=137
 with open(path,'w') as f:json.dump(records,f)
 with open(os.path.join(os.path.dirname(__file__),'stopped.log'),'a') as f:f.write(args[3]+'\n')
 sys.exit(0)
sys.exit(19)
`

func isolatedNativeDeletionLifecycleFixture(t *testing.T) (*isolatedDeploymentRuntime, *isolatedDeploymentGeneration, []byte, string) {
	t.Helper()
	m, g, _, records := isolatedPodRetirementFixture(t)
	m.active = map[string]*isolatedDeploymentGeneration{g.ID: g}
	meta := deploymentplan.Map(g.Object["metadata"])
	meta["resourceVersion"] = "original-controller-version"
	ns, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
	parent := filepath.Join(m.c.objects, "Deployment_"+ns+"_"+name+".json")
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	if err := writer.writeObject(parent, g.Object); err != nil {
		t.Fatal(err)
	}
	records[g.Containers["app"].ID][3] = true
	records[g.Sandbox] = []any{g.Sandbox, isolatedPKINativeConfig, isolatedPKINativeImage, true, m.c.foundationOwner, g.UID, g.Template, m.c.foundationNetwork}
	raw, _ := json.Marshal(records)
	if err := os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	// This unit transport records explicit stop transitions; it provides no
	// native readiness, application response, or business lifecycle result.
	if err := os.WriteFile(m.docker, []byte(isolatedNativeStopObservationProgram), 0700); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground", "preconditions": deploymentplan.Object{"uid": g.UID, "resourceVersion": meta["resourceVersion"]}})
	if err != nil {
		t.Fatal(err)
	}
	return m, g, body, parent
}

func TestIsolatedNativeDeploymentFormalRetirement(t *testing.T) {
	for _, change := range []string{"retire", "dry-run", "parent-still-live", "replacement-parent", "changed-request", "foreign-process", "unknown-process", "foreign-pod-uid", "foreign-replica-uid"} {
		t.Run(change, func(t *testing.T) {
			m, g, body, parent := isolatedNativeDeletionLifecycleFixture(t)
			meta := deploymentplan.Map(g.Object["metadata"])
			ns, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
			podPath := filepath.Join(m.c.objects, "Pod_"+ns+"_"+g.PodName+".json")
			replicaPath := filepath.Join(m.c.objects, "ReplicaSet_"+ns+"_"+g.ReplicaName+".json")
			if change == "dry-run" {
				var options deploymentplan.Object
				if json.Unmarshal(body, &options) != nil {
					t.Fatal("fixture options invalid")
				}
				options["dryRun"] = []string{"All"}
				body, _ = json.Marshal(options)
			}
			if err := m.prepareDeploymentRetirement(t.Context(), ns, name, body); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(m.root, "stopped.log")); !os.IsNotExist(err) {
				t.Fatal("preparation stopped a process")
			}
			if change != "dry-run" && change != "parent-still-live" {
				if err := os.Remove(parent); err != nil {
					t.Fatal(err)
				}
			}
			writer := &isolatedAccountRuntime{objects: m.c.objects}
			switch change {
			case "replacement-parent":
				foreign := deploymentplan.Clone(g.Object)
				deploymentplan.Map(foreign["metadata"])["uid"] = "replacement-controller"
				if err := writer.writeObject(parent, foreign); err != nil {
					t.Fatal(err)
				}
			case "changed-request":
				body = append(body, '\n')
			case "foreign-process", "unknown-process":
				var records map[string][]any
				if readExecutionJSON(filepath.Join(m.root, "inspected.json"), &records) != nil {
					t.Fatal("fixture observations unavailable")
				}
				if change == "foreign-process" {
					records[g.Containers["app"].ID][6] = "foreign-owner"
				} else {
					delete(records, g.Containers["app"].ID)
				}
				raw, _ := json.Marshal(records)
				if err := os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			case "foreign-pod-uid", "foreign-replica-uid":
				path := podPath
				if change == "foreign-replica-uid" {
					path = replicaPath
				}
				var foreign deploymentplan.Object
				if readExecutionJSON(path, &foreign) != nil {
					t.Fatal("fixture owner unavailable")
				}
				deploymentplan.Map(foreign["metadata"])["uid"] = "foreign-child"
				if err := writer.writeObject(path, foreign); err != nil {
					t.Fatal(err)
				}
			}
			err := m.afterDeploymentRetirement(t.Context(), ns, name, body)
			if change == "retire" {
				if err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{parent, podPath, replicaPath} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatal("formally retired original controller child remained live", path)
					}
				}
				var observations map[string][]any
				if readExecutionJSON(filepath.Join(m.root, "inspected.json"), &observations) != nil || observations[g.Containers["app"].ID][3] != false || observations[g.Sandbox][3] != false {
					t.Fatal("formal deletion did not stop the original actual IDs")
				}
				stopped, err := os.ReadFile(filepath.Join(m.root, "stopped.log"))
				if err != nil || len(strings.Fields(string(stopped))) != 2 || m.active[g.ID] != nil {
					t.Fatal("native stop or active generation retirement missing")
				}
				archives, _ := filepath.Glob(filepath.Join(m.root, "retired-*.log.json"))
				if len(archives) != 2 {
					t.Fatal("original stopped child observations missing")
				}
				for _, path := range archives {
					info, statErr := os.Stat(path)
					if statErr != nil || info.Mode().Perm() != 0600 {
						t.Fatal("native retirement evidence was not private")
					}
				}
				if err := m.afterDeploymentRetirement(t.Context(), ns, name, body); err != nil {
					t.Fatal("completed exact retirement was not observable", err)
				}
			} else {
				if change == "dry-run" {
					if err != nil || m.retirements[g.ID] != nil {
						t.Fatal("dry-run created a native deletion context", err)
					}
				} else if err == nil {
					t.Fatal("foreign or uncertain retirement accepted")
				}
				for _, path := range []string{podPath, replicaPath} {
					if _, err := os.Lstat(path); err != nil {
						t.Fatal("rejected retirement removed an unverified child")
					}
				}
				if m.active[g.ID] != g {
					t.Fatal("rejected retirement adopted another active generation")
				}
				if _, err := os.Stat(filepath.Join(m.root, "stopped.log")); !os.IsNotExist(err) {
					t.Fatal("rejected or dry-run retirement stopped an unverified process")
				}
			}
		})
	}
}
