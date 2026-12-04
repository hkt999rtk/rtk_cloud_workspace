package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// CSI allocation is an explicit external model. Only claims actually written by
// the official CLI receive a synthetic PV according to the original selected
// StorageClass; WaitForFirstConsumer also requires its written consumer. The private path is real native container storage; no managed key, receipt,
// ACK or deployment success is created by this controller.
type isolatedClaimController struct {
	mu                          sync.Mutex
	objects, root, stack, class string
	allocations                 map[string]isolatedClaimAllocation
	classUID                    string
	classPolicy                 deploymentplan.Object
	failure                     error
}
type isolatedClaimAllocation struct{ UID, PVUID, PVName, Handle, Root string }

func newIsolatedClaimController(t *testing.T, objects, root, stack, class string) *isolatedClaimController {
	t.Helper()
	if !isolatedMigrationControllerRootValid(objects) || !isolatedMigrationControllerRootValid(root) || stack == "" || class == "" {
		t.Fatal("isolated claim controller inputs unavailable")
	}
	return &isolatedClaimController{objects: objects, root: root, stack: stack, class: class, allocations: map[string]isolatedClaimAllocation{}}
}

func (c *isolatedClaimController) start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			if err := c.reconcile(); err != nil {
				c.mu.Lock()
				c.failure = err
				c.mu.Unlock()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (c *isolatedClaimController) reconcile() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	lock, err := os.OpenFile(filepath.Join(c.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	files, err := filepath.Glob(filepath.Join(c.objects, "*.json"))
	if err != nil {
		return err
	}
	objects := map[string]deploymentplan.Object{}
	for _, file := range files {
		// CSI consumes only storage objects and their Pod-producing owners.
		// Unrelated Secrets, Leases and fixture control JSON can disappear
		// during native finalization without changing any volume binding.
		kind, _, _ := strings.Cut(filepath.Base(file), "_")
		switch kind {
		case "StorageClass", "PersistentVolume", "PersistentVolumeClaim", "Deployment", "StatefulSet", "Job", "Pod":
		default:
			continue
		}
		obj, err := readIsolatedClaimInventoryObject(file)
		if err != nil {
			return err
		}
		if deploymentplan.ID(obj) != "" {
			objects[deploymentplan.ID(obj)] = obj
		}
	}
	// Read the original selected class under the same inventory lock as the
	// claim. A missing class leaves new claims pending; disappearance or policy
	// replacement after observation cannot authorize another allocation.
	storageClass := objects["StorageClass//"+c.class]
	bindingMode, provisioner, reclaimPolicy := "", "", ""
	if storageClass == nil {
		if c.classUID != "" {
			return errors.New("original isolated StorageClass disappeared")
		}
	} else {
		meta := deploymentplan.Map(storageClass["metadata"])
		uid := deploymentplan.String(meta["uid"])
		if storageClass["apiVersion"] != "storage.k8s.io/v1" || storageClass["kind"] != "StorageClass" || meta["name"] != c.class || deploymentplan.String(meta["namespace"]) != "" || uid == "" || meta["deletionTimestamp"] != nil {
			return errors.New("original isolated StorageClass owner unavailable")
		}
		policy := deploymentplan.Projection(storageClass)
		delete(policy, "metadata")
		if policy["volumeBindingMode"] == nil {
			policy["volumeBindingMode"] = "Immediate"
		}
		if policy["reclaimPolicy"] == nil {
			policy["reclaimPolicy"] = "Delete"
		}
		bindingMode, provisioner, reclaimPolicy = deploymentplan.String(policy["volumeBindingMode"]), deploymentplan.String(policy["provisioner"]), deploymentplan.String(policy["reclaimPolicy"])
		if bindingMode != "Immediate" && bindingMode != "WaitForFirstConsumer" || provisioner == "" || reclaimPolicy != "Delete" && reclaimPolicy != "Retain" {
			return errors.New("isolated StorageClass binding policy invalid")
		}
		if c.classUID == "" {
			c.classUID, c.classPolicy = uid, deploymentplan.Clone(policy)
		} else if c.classUID != uid || deploymentplan.Digest(c.classPolicy) != deploymentplan.Digest(policy) {
			return errors.New("original isolated StorageClass policy changed")
		}
	}
	// Check retained allocations before StatefulSet template expansion can create
	// a new UID in a slot whose original claim or PV has disappeared.
	for key, allocation := range c.allocations {
		claim := objects["PersistentVolumeClaim/"+key]
		pv := objects["PersistentVolume//"+allocation.PVName]
		if claim == nil || pv == nil || deploymentplan.Map(claim["metadata"])["uid"] != allocation.UID || deploymentplan.Map(pv["metadata"])["uid"] != allocation.PVUID {
			return errors.New("original isolated claim or PV owner unavailable")
		}
	}
	consumers := map[string]bool{}
	for _, obj := range objects {
		kind := deploymentplan.String(obj["kind"])
		if kind != "Deployment" && kind != "StatefulSet" && kind != "Job" && kind != "Pod" {
			continue
		}
		meta := deploymentplan.Map(obj["metadata"])
		ns := deploymentplan.String(meta["namespace"])
		if !strings.HasPrefix(ns, c.stack+"-") || deploymentplan.String(meta["uid"]) == "" {
			continue
		}
		spec := deploymentplan.Map(obj["spec"])
		if replicas, ok := spec["replicas"].(float64); ok && replicas == 0 {
			continue
		}
		pod := environmentPKIPod(obj)
		if kind == "Pod" {
			pod = spec
		}
		for _, raw := range certIssuerObjectList(pod["volumes"]) {
			ref := deploymentplan.Map(deploymentplan.Map(raw)["persistentVolumeClaim"])
			if name := deploymentplan.String(ref["claimName"]); name != "" {
				consumers[ns+"/"+name] = true
			}
		}
		if kind != "StatefulSet" || meta["name"] == "openbao" || meta["name"] == "postgresql" {
			continue
		}
		replicaValue, ok := deploymentplan.Map(obj["spec"])["replicas"].(float64)
		if !ok || replicaValue < 1 || replicaValue != float64(int(replicaValue)) {
			return errors.New("isolated StatefulSet replica intent invalid")
		}
		replicas := int(replicaValue)
		for _, raw := range certIssuerObjectList(spec["volumeClaimTemplates"]) {
			template := deploymentplan.Map(raw)
			name := deploymentplan.String(deploymentplan.Map(template["metadata"])["name"])
			for ordinal := 0; ordinal < replicas; ordinal++ {
				claimName := fmt.Sprintf("%s-%s-%d", name, meta["name"], ordinal)
				id := "PersistentVolumeClaim/" + ns + "/" + claimName
				consumers[ns+"/"+claimName] = true
				if objects[id] != nil {
					continue
				}
				uid, err := isolatedOpenBaoMockUUID()
				if err != nil {
					return err
				}
				claim := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"namespace": ns, "name": claimName, "uid": uid, "resourceVersion": "1", "labels": deploymentplan.Object{"rtk.test/mock-csi": "true", "rtk.realtek.com/stack": c.stack}, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": meta["name"], "uid": meta["uid"], "controller": true}}}, "spec": deploymentplan.Clone(deploymentplan.Map(template["spec"]))}
				if err := c.write(claim); err != nil {
					return err
				}
				objects[id] = claim
			}
		}
	}
	for _, obj := range objects {
		if obj["kind"] != "PersistentVolumeClaim" {
			continue
		}
		meta := deploymentplan.Map(obj["metadata"])
		ns, name := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"])
		if !strings.HasPrefix(ns, c.stack+"-") || (ns == c.stack+"-secrets" && (name == "data-openbao-0" || name == "audit-openbao-0")) || ns == c.stack+"-platform" && (name == "redis-data" || strings.Contains(name, "postgresql")) {
			continue
		}
		spec := deploymentplan.Map(obj["spec"])
		uid := deploymentplan.String(meta["uid"])
		key := ns + "/" + name
		allocation, exists := c.allocations[key]
		if spec["storageClassName"] != c.class {
			if exists {
				return errors.New("original isolated claim class changed")
			}
			continue
		}
		if uid == "" || meta["deletionTimestamp"] != nil {
			return errors.New("isolated claim allocation differs from selected original")
		}
		if !exists && (storageClass == nil || bindingMode == "WaitForFirstConsumer" && !consumers[key]) {
			continue
		}
		if !exists {
			if spec["volumeName"] != nil {
				return errors.New("unrecorded isolated claim binding")
			}
			pvUID, err := isolatedOpenBaoMockUUID()
			if err != nil {
				return err
			}
			root, err := os.MkdirTemp(c.root, "claim-")
			if err != nil {
				return err
			}
			if err := os.Chmod(root, 0700); err != nil {
				return err
			}
			allocation = isolatedClaimAllocation{UID: uid, PVUID: pvUID, PVName: "isolated-mock-" + pvUID, Handle: fmt.Sprint(391000 + len(c.allocations)), Root: root}
			c.allocations[key] = allocation
		}
		if uid != allocation.UID || exists && spec["volumeName"] != allocation.PVName {
			return errors.New("original isolated claim owner changed")
		}
		pv := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolume", "metadata": deploymentplan.Object{"name": allocation.PVName, "uid": allocation.PVUID, "resourceVersion": "1", "labels": deploymentplan.Object{"rtk.test/mock-csi": "true"}}, "spec": deploymentplan.Object{"storageClassName": c.class, "persistentVolumeReclaimPolicy": reclaimPolicy, "claimRef": deploymentplan.Object{"namespace": ns, "name": name, "uid": uid}, "csi": deploymentplan.Object{"driver": provisioner, "volumeHandle": allocation.Handle}}, "status": deploymentplan.Object{"phase": "Bound"}}
		if existing := objects[deploymentplan.ID(pv)]; exists && existing == nil || existing != nil && (!exists || !isolatedMockCSIObjectMatches(pv, existing)) {
			return errors.New("original isolated PV owner changed")
		}
		spec["volumeName"] = allocation.PVName
		obj["status"] = deploymentplan.Object{"phase": "Bound"}
		if err := c.write(pv); err != nil {
			return err
		}
		if err := c.write(obj); err != nil {
			return err
		}
	}
	return nil
}

// The native API can delete a listed object between enumeration and open.
// Only definite absence is omitted from this snapshot. The retained allocation
// checks in reconcile still reject every lost original claim or PV.
func readIsolatedClaimInventoryObject(path string) (deploymentplan.Object, error) {
	var object deploymentplan.Object
	if err := readExecutionJSON(path, &object); err != nil {
		if _, statErr := os.Lstat(path); os.IsNotExist(statErr) {
			return nil, nil
		}
		return nil, fmt.Errorf("isolated claim inventory invalid (%s): %w", filepath.Base(path), err)
	}
	return object, nil
}

func (c *isolatedClaimController) write(obj deploymentplan.Object) error {
	meta := deploymentplan.Map(obj["metadata"])
	path := filepath.Join(c.objects, fmt.Sprintf("%s_%s_%s.json", obj["kind"], deploymentplan.String(meta["namespace"]), meta["name"]))
	body, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	// Direct native readers also consume this inventory; never expose truncated JSON.
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, body) {
		return nil
	}
	file, err := os.CreateTemp(c.objects, ".claim-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	_, err = file.Write(body)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

func (c *isolatedClaimController) roots() (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failure != nil {
		return nil, c.failure
	}
	result := map[string]string{}
	for key, allocation := range c.allocations {
		result[key] = allocation.Root
	}
	return result, nil
}

func TestIsolatedClaimsDoNotAllocateWithoutOriginalConsumer(t *testing.T) {
	root, objects := t.TempDir(), t.TempDir()
	_ = os.Chmod(root, 0700)
	_ = os.Chmod(objects, 0700)
	c := newIsolatedClaimController(t, objects, root, "video-cloud-dev", "selected-retain")
	if err := c.write(isolatedClaimStorageClassFixture("selected-retain", "WaitForFirstConsumer")); err != nil {
		t.Fatal(err)
	}
	claim := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"name": "state", "namespace": "video-cloud-dev-video-cloud", "uid": "original-claim"}, "spec": deploymentplan.Object{"storageClassName": "selected-retain"}}
	if err := c.write(claim); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(); err != nil {
		t.Fatal(err)
	}
	paths, err := c.roots()
	if err != nil || len(paths) != 0 {
		t.Fatal("unconsumed claim was allocated", err)
	}
	job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"namespace": "video-cloud-dev-video-cloud", "name": "native", "uid": "original-job"}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"volumes": []any{deploymentplan.Object{"name": "state", "persistentVolumeClaim": deploymentplan.Object{"claimName": "state"}}}}}}}
	if err := c.write(job); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(); err != nil {
		t.Fatal(err)
	}
	paths, err = c.roots()
	if err != nil || len(paths) != 1 {
		t.Fatal("declared original consumer did not bind", err)
	}
	before := paths["video-cloud-dev-video-cloud/state"]
	if err := c.reconcile(); err != nil {
		t.Fatal(err)
	}
	paths, _ = c.roots()
	if paths["video-cloud-dev-video-cloud/state"] != before {
		t.Fatal("read/reconcile replaced original native storage")
	}
	var current deploymentplan.Object
	if readExecutionJSON(filepath.Join(objects, "PersistentVolumeClaim_video-cloud-dev-video-cloud_state.json"), &current) != nil {
		t.Fatal("claim unavailable")
	}
	deploymentplan.Map(current["metadata"])["uid"] = "foreign"
	if err := c.write(current); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(); err == nil {
		t.Fatal("foreign claim owner adopted")
	}
}

func TestIsolatedClaimsPreserveMissingOriginalPV(t *testing.T) {
	root, objects := t.TempDir(), t.TempDir()
	_ = os.Chmod(root, 0700)
	_ = os.Chmod(objects, 0700)
	c := newIsolatedClaimController(t, objects, root, "video-cloud-dev", "selected-retain")
	if err := c.write(isolatedClaimStorageClassFixture("selected-retain", "Immediate")); err != nil {
		t.Fatal(err)
	}
	claim := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"name": "state", "namespace": "video-cloud-dev-app", "uid": "original-claim"}, "spec": deploymentplan.Object{"storageClassName": "selected-retain"}}
	consumer := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "app", "namespace": "video-cloud-dev-app", "uid": "original-pod"}, "spec": deploymentplan.Object{"volumes": []any{deploymentplan.Object{"name": "state", "persistentVolumeClaim": deploymentplan.Object{"claimName": "state"}}}}}
	for _, obj := range []deploymentplan.Object{claim, consumer} {
		if err := c.write(obj); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.reconcile(); err != nil {
		t.Fatal(err)
	}
	allocation := c.allocations["video-cloud-dev-app/state"]
	pvPath := filepath.Join(objects, "PersistentVolume__"+allocation.PVName+".json")
	if err := os.Remove(pvPath); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(); err == nil {
		t.Fatal("missing original PV silently recreated")
	}
	if _, err := os.Stat(pvPath); !os.IsNotExist(err) {
		t.Fatal("missing original PV was changed", err)
	}
}

func isolatedClaimStorageClassFixture(name, mode string) deploymentplan.Object {
	object := deploymentplan.Object{"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass", "metadata": deploymentplan.Object{"name": name, "uid": "original-storage-class", "resourceVersion": "1"}, "provisioner": "linodebs.csi.linode.com", "reclaimPolicy": "Retain"}
	if mode != "" {
		object["volumeBindingMode"] = mode
	}
	return object
}

func TestIsolatedClaimsHonorOriginalStorageClassBindingMode(t *testing.T) {
	for _, mode := range []string{"Immediate", "default", "WaitForFirstConsumer", "missing"} {
		t.Run(mode, func(t *testing.T) {
			root, objects := t.TempDir(), t.TempDir()
			_ = os.Chmod(root, 0700)
			_ = os.Chmod(objects, 0700)
			const stack, class, namespace = "video-cloud-dev", "linode-block-storage-retain", "video-cloud-dev-video-cloud"
			c := newIsolatedClaimController(t, objects, root, stack, class)
			cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": stack, "LKE_STORAGE_CLASS": class}}
			claim := environmentCreateServiceClaimDefinition(cfg, namespace, "mqtt-pki-data").Object
			deploymentplan.Map(claim["metadata"])["uid"] = "original-transport-claim"
			if err := c.write(claim); err != nil {
				t.Fatal(err)
			}
			classMode := mode
			if classMode == "default" {
				classMode = ""
			}
			storageClass := isolatedClaimStorageClassFixture(class, classMode)
			if mode == "default" {
				delete(storageClass, "reclaimPolicy")
				storageClass["provisioner"] = "selected.csi.example.test"
			}
			if mode != "missing" {
				if err := c.write(storageClass); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.reconcile(); err != nil {
				t.Fatal(err)
			}
			immediate := mode == "Immediate" || mode == "default"
			if (len(c.allocations) == 1) != immediate {
				t.Fatal("written native transport claim did not follow original class binding mode", mode)
			}
			consumer := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "native-mqtt", "namespace": namespace, "uid": "original-mqtt-pod"}, "spec": deploymentplan.Object{"volumes": []any{deploymentplan.Object{"name": "data", "persistentVolumeClaim": deploymentplan.Object{"claimName": "mqtt-pki-data"}}}}}
			if err := c.write(consumer); err != nil {
				t.Fatal(err)
			}
			if err := c.reconcile(); err != nil {
				t.Fatal(err)
			}
			if mode == "missing" {
				if len(c.allocations) != 0 {
					t.Fatal("missing StorageClass allocated despite written consumer")
				}
				storageClass = isolatedClaimStorageClassFixture(class, "Immediate")
				if err := c.write(storageClass); err != nil {
					t.Fatal(err)
				}
				if err := c.reconcile(); err != nil {
					t.Fatal(err)
				}
			}
			allocation, ok := c.allocations[namespace+"/mqtt-pki-data"]
			if !ok || allocation.UID != "original-transport-claim" || allocation.PVUID == "" {
				t.Fatal("original written claim did not obtain one exact binding")
			}
			if err := c.reconcile(); err != nil {
				t.Fatal(err)
			}
			if c.allocations[namespace+"/mqtt-pki-data"] != allocation {
				t.Fatal("reconcile changed original allocation")
			}
			var actualPV deploymentplan.Object
			if readExecutionJSON(filepath.Join(objects, "PersistentVolume__"+allocation.PVName+".json"), &actualPV) != nil {
				t.Fatal("original PV unavailable")
			}
			pvSpec := deploymentplan.Map(actualPV["spec"])
			wantReclaim := deploymentplan.String(storageClass["reclaimPolicy"])
			if wantReclaim == "" {
				wantReclaim = "Delete"
			}
			if pvSpec["persistentVolumeReclaimPolicy"] != wantReclaim || deploymentplan.Map(pvSpec["csi"])["driver"] != storageClass["provisioner"] {
				t.Fatal("PV did not preserve the original class reclaim policy/provisioner")
			}
			if mode != "Immediate" {
				return
			}
			claimPath := filepath.Join(objects, "PersistentVolumeClaim_"+namespace+"_mqtt-pki-data.json")
			pvPath := filepath.Join(objects, "PersistentVolume__"+allocation.PVName+".json")
			claimBefore, _ := os.ReadFile(claimPath)
			pvBefore, _ := os.ReadFile(pvPath)
			classPath := filepath.Join(objects, "StorageClass__"+class+".json")
			for _, change := range []string{"uid", "policy", "missing"} {
				foreign := deploymentplan.Clone(storageClass)
				switch change {
				case "uid":
					deploymentplan.Map(foreign["metadata"])["uid"] = "replacement-class"
				case "policy":
					foreign["volumeBindingMode"] = "WaitForFirstConsumer"
				case "missing":
				}
				if change == "missing" {
					if err := os.Remove(classPath); err != nil {
						t.Fatal(err)
					}
				} else if err := c.write(foreign); err != nil {
					t.Fatal(err)
				}
				if err := c.reconcile(); err == nil {
					t.Fatal("changed or missing original StorageClass accepted", change)
				}
				claimAfter, _ := os.ReadFile(claimPath)
				pvAfter, _ := os.ReadFile(pvPath)
				if !bytes.Equal(claimBefore, claimAfter) || !bytes.Equal(pvBefore, pvAfter) || c.allocations[namespace+"/mqtt-pki-data"] != allocation {
					t.Fatal("class refusal rewrote original claim or PV")
				}
				if err := c.write(storageClass); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestIsolatedClaimsNeverRecreateDeletedAllocatedStatefulClaim(t *testing.T) {
	root, objects := t.TempDir(), t.TempDir()
	_ = os.Chmod(root, 0700)
	_ = os.Chmod(objects, 0700)
	c := newIsolatedClaimController(t, objects, root, "video-cloud-dev", "selected-retain")
	storageClass := isolatedClaimStorageClassFixture("selected-retain", "Immediate")
	stateful := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": deploymentplan.Object{"name": "native-store", "namespace": "video-cloud-dev-app", "uid": "original-stateful-owner"}, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "native", "image": "synthetic"}}}}, "volumeClaimTemplates": []any{deploymentplan.Object{"metadata": deploymentplan.Object{"name": "data"}, "spec": deploymentplan.Object{"storageClassName": "selected-retain", "accessModes": []any{"ReadWriteOnce"}, "resources": deploymentplan.Object{"requests": deploymentplan.Object{"storage": "1Gi"}}}}}}}
	for _, object := range []deploymentplan.Object{storageClass, stateful} {
		if err := c.write(object); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.reconcile(); err != nil {
		t.Fatal(err)
	}
	claimPath := filepath.Join(objects, "PersistentVolumeClaim_video-cloud-dev-app_data-native-store-0.json")
	if err := os.Remove(claimPath); err != nil {
		t.Fatal(err)
	}
	if err := c.reconcile(); err == nil {
		t.Fatal("deleted original StatefulSet claim accepted")
	}
	if _, err := os.Lstat(claimPath); !os.IsNotExist(err) {
		t.Fatal("deleted allocated StatefulSet claim resurrected", err)
	}
}
