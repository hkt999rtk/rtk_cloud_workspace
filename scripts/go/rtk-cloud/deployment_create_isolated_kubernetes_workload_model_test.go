package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// These observations model only external Kubernetes controllers. Their marked
// Pods and rtk-modeled:// container IDs are not evidence of native processes.
// Native PKI/ACK producers are always refused, including when they share an
// image with an explicitly modeled non-PKI command. No Secret,
// identity file, receipt, ACK, journal, PV or PVC is created by this manager.
const isolatedModeledRuntimeLabel = "rtk.test/modeled-runtime"

type isolatedWorkloadModelTarget struct {
	image        string
	sharedNonPKI bool
}
type isolatedWorkloadModelOwner struct {
	uid        string
	generation float64
	specSHA    string
	children   map[string]string
}
type isolatedKubernetesWorkloadModel struct {
	mu               sync.Mutex
	objects, stack   string
	claims           *isolatedClaimController
	targets          map[string]isolatedWorkloadModelTarget
	selected, native map[string]bool
	owners           map[string]isolatedWorkloadModelOwner
	nodeOwners       map[string]string
}

func newIsolatedKubernetesWorkloadModel(t *testing.T, cfg deploymentConfig, release environmentRelease, objects string, claims *isolatedClaimController) *isolatedKubernetesWorkloadModel {
	t.Helper()
	stack := cfg.Values["CLOUD_STACK_NAME"]
	if (cfg.Environment != "dev" && cfg.Environment != "staging") || stack != "video-cloud-"+cfg.Environment || release.Environment != cfg.Environment || release.Stack != stack || !isolatedMigrationControllerRootValid(objects) || claims == nil || claims.objects != objects || claims.stack != stack {
		t.Fatal("exact isolated workload model inputs required")
	}
	m := &isolatedKubernetesWorkloadModel{objects: objects, stack: stack, claims: claims, targets: map[string]isolatedWorkloadModelTarget{}, selected: map[string]bool{}, native: map[string]bool{}, owners: map[string]isolatedWorkloadModelOwner{}}
	for role, image := range release.Images {
		if !immutableEnvironmentImage.MatchString(image.Reference) {
			t.Fatal("workload model requires immutable selected images")
		}
		m.selected[image.Reference] = true
		if strings.Contains(role, "PKI") || strings.Contains(role, "MQTT") || strings.Contains(role, "VIDEO_CLOUD") || strings.Contains(role, "ACCOUNT_MANAGER") || strings.Contains(role, "OPENBAO") {
			m.native[image.Reference] = true
		}
	}
	add := func(kind, suffix, name, role string) {
		image := release.Images[role].Reference
		if image != "" {
			m.targets[kind+"/"+stack+"-"+suffix+"/"+name] = isolatedWorkloadModelTarget{image: image}
		}
	}
	// Names/image roles are the maintained renderEnvironmentResourceCatalog and
	// k8sWorkloads catalog, with native producers deliberately left out.
	for _, item := range []struct{ kind, suffix, name, role string }{
		{"Deployment", "frontend", "frontend", "LKE_FRONTEND_IMAGE"},
		{"Deployment", "admin", "cloud-admin", "LKE_CLOUD_ADMIN_IMAGE"},
		{"Deployment", "billing", "billing", "LKE_BILLING_IMAGE"},
		{"Deployment", "billing", "billing-payment-worker", "LKE_BILLING_IMAGE"},
		{"Deployment", "logger", "cloud-logger", "LKE_CLOUD_LOGGER_IMAGE"},
		{"Deployment", "platform", "redis-exporter", "LKE_REDIS_EXPORTER_IMAGE"},
		{"StatefulSet", "platform", "fleet-valkey", "LKE_FLEET_VALKEY_IMAGE"},
		{"Deployment", "platform", "fleet-valkey-exporter", "LKE_REDIS_EXPORTER_IMAGE"},
		{"Deployment", "observability", "video-cloud-prometheus", "LKE_PROMETHEUS_IMAGE"},
		{"Deployment", "observability", "video-cloud-loki", "LKE_LOKI_IMAGE"},
		{"Deployment", "observability", "video-cloud-grafana", "LKE_GRAFANA_IMAGE"},
		{"DaemonSet", "observability", "video-cloud-log-collector", "LKE_LOG_COLLECTOR_IMAGE"},
		{"Deployment", "ingress", "ingress-nginx-controller", "LKE_INGRESS_IMAGE"},
	} {
		add(item.kind, item.suffix, item.name, item.role)
	}
	// The clip verifier shares the Video Cloud image but is not a PKI or ACK
	// producer. Model its independently scaled Pods, never native execution.
	clipID := "Deployment/" + stack + "-video-cloud/video-cloud-clipverifier"
	if image := release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference; image != "" {
		m.targets[clipID] = isolatedWorkloadModelTarget{image: image, sharedNonPKI: true}
	}
	if cfg.Values["ACCOUNT_MANAGER_HANDOFF_WORKER_ENABLED"] == "true" {
		add("Deployment", "billing", "billing-settlement-collector", "LKE_BILLING_IMAGE")
	}
	if cfg.Values["TEST_LAB_ENABLED"] == "true" {
		add("Deployment", "billing", "payment-simulator", "LKE_BILLING_IMAGE")
	}
	t.Log("external Kubernetes controller model: marked non-PKI workloads only; native application execution is not claimed")
	return m
}
func (m *isolatedKubernetesWorkloadModel) supports(kind, namespace, name string) bool {
	target, ok := m.targets[kind+"/"+namespace+"/"+name]
	if !ok {
		return false
	}
	controller, err := m.read(kind, namespace, name)
	return err == nil && m.validate(controller, target) == nil
}
func isolatedWorkloadIdentityMarker(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range []string{"pki", "custody", "identity", "serverhost", "crl-refresh", "crl_refresh"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return lower == "ack" || strings.HasPrefix(lower, "ack_") || strings.Contains(lower, "_ack") || strings.Contains(lower, "-ack") || strings.Contains(lower, "/ack")
}
func (m *isolatedKubernetesWorkloadModel) validate(controller deploymentplan.Object, target isolatedWorkloadModelTarget) error {
	meta := deploymentplan.Map(controller["metadata"])
	template := deploymentplan.Map(deploymentplan.Map(controller["spec"])["template"])
	for _, metadata := range []deploymentplan.Object{meta, deploymentplan.Map(template["metadata"])} {
		for _, field := range []string{"labels", "annotations"} {
			for key, value := range deploymentplan.Map(metadata[field]) {
				if isolatedWorkloadIdentityMarker(key) || isolatedWorkloadIdentityMarker(deploymentplan.String(value)) {
					return errors.New("native identity metadata cannot be modeled")
				}
			}
		}
	}
	pod := deploymentplan.Map(template["spec"])
	if len(certIssuerObjectList(pod["containers"])) == 0 || len(certIssuerObjectList(pod["ephemeralContainers"])) != 0 {
		return errors.New("incomplete modeled Pod intent")
	}
	clip := target.sharedNonPKI && controller["kind"] == "Deployment" && meta["namespace"] == m.stack+"-video-cloud" && meta["name"] == "video-cloud-clipverifier"
	if target.sharedNonPKI {
		containers := certIssuerObjectList(pod["containers"])
		if !clip || len(containers) != 1 || len(certIssuerObjectList(pod["initContainers"])) != 0 {
			return errors.New("shared-image model is not the maintained clip verifier")
		}
		container := deploymentplan.Map(containers[0])
		command := certIssuerObjectList(container["command"])
		if container["name"] != "app" || container["image"] != target.image || len(command) != 1 || command[0] != "/app/clipverifier" {
			return errors.New("shared-image model command differs from clip verifier")
		}
		if len(certIssuerObjectList(container["envFrom"])) != 0 {
			return errors.New("shared-image model cannot import unchecked environment sources")
		}
		for _, raw := range certIssuerObjectList(pod["volumes"]) {
			volume := deploymentplan.Map(raw)
			if isolatedWorkloadIdentityMarker(deploymentplan.String(volume["name"])) || volume["secret"] != nil || volume["projected"] != nil {
				return errors.New("native identity volume cannot be modeled")
			}
		}
		for _, raw := range certIssuerObjectList(container["volumeMounts"]) {
			mount := deploymentplan.Map(raw)
			if isolatedWorkloadIdentityMarker(deploymentplan.String(mount["name"])) || isolatedWorkloadIdentityMarker(deploymentplan.String(mount["mountPath"])) {
				return errors.New("native identity mount cannot be modeled")
			}
		}
	}
	main := false
	for _, field := range []string{"containers", "initContainers"} {
		for _, raw := range certIssuerObjectList(pod[field]) {
			container := deploymentplan.Map(raw)
			image := deploymentplan.String(container["image"])
			if !m.selected[image] || (m.native[image] && !(clip && field == "containers" && image == target.image)) || isolatedWorkloadIdentityMarker(deploymentplan.String(container["name"])) {
				return errors.New("native-critical or unselected image cannot be modeled")
			}
			if field == "containers" && image == target.image {
				main = true
			}
			for _, key := range []string{"command", "args"} {
				for _, argument := range certIssuerObjectList(container[key]) {
					if isolatedWorkloadIdentityMarker(deploymentplan.String(argument)) {
						return errors.New("native identity command cannot be modeled")
					}
				}
			}
			for _, raw := range certIssuerObjectList(container["env"]) {
				entry := deploymentplan.Map(raw)
				name := deploymentplan.String(entry["name"])
				// Cloud Admin's documented boolean selects BFF test routes; it
				// carries no runtime identity or ACK state. Keep this exception
				// exact to its maintained primary container and literal boolean.
				// See repos/rtk_cloud_admin/docs/spec.md implementation baseline.
				uiFeature := controller["kind"] == "Deployment" && meta["namespace"] == m.stack+"-admin" && meta["name"] == "cloud-admin" && field == "containers" && container["name"] == "app" && image == target.image && name == "DEVELOPER_PKI_TEST_TOOLS_ENABLED" && len(entry) == 2 && (entry["value"] == "true" || entry["value"] == "false")
				if isolatedWorkloadIdentityMarker(name) && !uiFeature {
					return fmt.Errorf("native identity or ACK environment cannot be modeled: %s", name)
				}
			}
		}
	}
	if !main {
		return errors.New("model differs from its selected catalog image")
	}
	return nil
}
func (m *isolatedKubernetesWorkloadModel) read(kind, namespace, name string) (deploymentplan.Object, error) {
	if !keySet("Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Pod", "PersistentVolumeClaim")[kind] || !regexpSafeIsolatedComponent(namespace) || !regexpSafeIsolatedComponent(name) {
		return nil, errors.New("invalid modeled object path")
	}
	path := filepath.Join(m.objects, kind+"_"+namespace+"_"+name+".json")
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	var object deploymentplan.Object
	err := readExecutionJSON(path, &object)
	return object, err
}
func (m *isolatedKubernetesWorkloadModel) write(object deploymentplan.Object) error {
	meta := deploymentplan.Map(object["metadata"])
	path := filepath.Join(m.objects, fmt.Sprintf("%s_%s_%s.json", object["kind"], deploymentplan.String(meta["namespace"]), meta["name"]))
	raw, err := json.Marshal(object)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(m.objects, ".modeled-workload-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(0600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(raw); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}
func (m *isolatedKubernetesWorkloadModel) claimsSnapshot() (map[string]isolatedClaimAllocation, error) {
	if err := m.claims.reconcile(); err != nil {
		return nil, err
	}
	m.claims.mu.Lock()
	defer m.claims.mu.Unlock()
	if m.claims.failure != nil {
		return nil, m.claims.failure
	}
	result := map[string]isolatedClaimAllocation{}
	for key, value := range m.claims.allocations {
		result[key] = value
	}
	return result, nil
}
func (m *isolatedKubernetesWorkloadModel) verifyClaim(namespace, name string, allocations map[string]isolatedClaimAllocation) error {
	allocation, ok := allocations[namespace+"/"+name]
	if !ok || !isolatedMigrationControllerRootValid(allocation.Root) {
		return errors.New("original modeled CSI allocation unavailable")
	}
	claim, err := m.read("PersistentVolumeClaim", namespace, name)
	if err != nil {
		return err
	}
	spec := deploymentplan.Map(claim["spec"])
	if deploymentplan.Map(claim["metadata"])["uid"] != allocation.UID || spec["volumeName"] != allocation.PVName || spec["storageClassName"] != m.claims.class || deploymentplan.Map(claim["status"])["phase"] != "Bound" {
		return errors.New("original modeled claim owner changed")
	}
	var pv deploymentplan.Object
	if readExecutionJSON(filepath.Join(m.objects, "PersistentVolume__"+allocation.PVName+".json"), &pv) != nil {
		return errors.New("original modeled PV unavailable")
	}
	pspec := deploymentplan.Map(pv["spec"])
	ref, csi := deploymentplan.Map(pspec["claimRef"]), deploymentplan.Map(pspec["csi"])
	if deploymentplan.Map(pv["metadata"])["uid"] != allocation.PVUID || ref["uid"] != allocation.UID || ref["namespace"] != namespace || ref["name"] != name || csi["driver"] != "linodebs.csi.linode.com" || csi["volumeHandle"] != allocation.Handle || deploymentplan.Map(pv["status"])["phase"] != "Bound" {
		return errors.New("original modeled PV binding changed")
	}
	return nil
}
func (m *isolatedKubernetesWorkloadModel) podSpec(controller deploymentplan.Object, namespace, name string, ordinal int, allocations map[string]isolatedClaimAllocation) (deploymentplan.Object, error) {
	pod := deploymentplan.Clone(environmentPKIPod(controller))
	names := map[string]bool{}
	for _, raw := range certIssuerObjectList(pod["volumes"]) {
		volume := deploymentplan.Map(raw)
		names[deploymentplan.String(volume["name"])] = true
		ref := deploymentplan.Map(volume["persistentVolumeClaim"])
		if claim := deploymentplan.String(ref["claimName"]); claim != "" {
			if err := m.verifyClaim(namespace, claim, allocations); err != nil {
				return nil, err
			}
		}
	}
	if controller["kind"] == "StatefulSet" {
		for _, raw := range certIssuerObjectList(deploymentplan.Map(controller["spec"])["volumeClaimTemplates"]) {
			template := deploymentplan.Map(raw)
			volumeName := deploymentplan.String(deploymentplan.Map(template["metadata"])["name"])
			if volumeName == "" || names[volumeName] {
				return nil, errors.New("ambiguous modeled StatefulSet volume")
			}
			claimName := fmt.Sprintf("%s-%s-%d", volumeName, name, ordinal)
			if err := m.verifyClaim(namespace, claimName, allocations); err != nil {
				return nil, err
			}
			claim, _ := m.read("PersistentVolumeClaim", namespace, claimName)
			owners := certIssuerObjectList(deploymentplan.Map(claim["metadata"])["ownerReferences"])
			if len(owners) != 1 || deploymentplan.Map(owners[0])["uid"] != deploymentplan.Map(controller["metadata"])["uid"] {
				return nil, errors.New("StatefulSet claim lost original owner")
			}
			pod["volumes"] = append(certIssuerObjectList(pod["volumes"]), deploymentplan.Object{"name": volumeName, "persistentVolumeClaim": deploymentplan.Object{"claimName": claimName}})
		}
	}
	return pod, nil
}
func (m *isolatedKubernetesWorkloadModel) daemonNodes(pod deploymentplan.Object) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(m.objects, "Node__*.json"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, path := range paths {
		var node deploymentplan.Object
		if readExecutionJSON(path, &node) != nil {
			return nil, errors.New("modeled Node inventory invalid")
		}
		meta := deploymentplan.Map(node["metadata"])
		if deploymentplan.String(meta["uid"]) == "" || deploymentplan.Map(meta["labels"])["rtk.test/synthetic-node"] != "true" {
			return nil, errors.New("modeled DaemonSet requires original synthetic Nodes")
		}
		match := true
		for key, value := range deploymentplan.Map(pod["nodeSelector"]) {
			match = match && deploymentplan.Map(meta["labels"])[key] == value
		}
		if match {
			if m.nodeOwners == nil {
				m.nodeOwners = map[string]string{}
			}
			name, uid := deploymentplan.String(meta["name"]), deploymentplan.String(meta["uid"])
			if previous := m.nodeOwners[name]; previous != "" && previous != uid {
				return nil, errors.New("original modeled DaemonSet Node owner changed")
			}
			m.nodeOwners[name] = uid
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 || len(names) > 256 {
		return nil, errors.New("no bounded eligible modeled nodes")
	}
	return names, nil
}
func isolatedModeledContainerStatus(spec deploymentplan.Object, uid, started string) (containers, initializers []any) {
	for _, field := range []string{"containers", "initContainers"} {
		for _, raw := range certIssuerObjectList(spec[field]) {
			c := deploymentplan.Map(raw)
			name, image := deploymentplan.String(c["name"]), deploymentplan.String(c["image"])
			status := deploymentplan.Object{"name": name, "image": image, "imageID": image, "containerID": "rtk-modeled://" + uid + "/" + name, "ready": true, "started": true, "restartCount": float64(0), "state": deploymentplan.Object{"running": deploymentplan.Object{"startedAt": started}}}
			if field == "initContainers" && c["restartPolicy"] != "Always" {
				status["ready"], status["started"] = false, false
				status["state"] = deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": float64(0), "startedAt": started, "finishedAt": started, "containerID": "rtk-modeled://" + uid + "/" + name}}
			}
			if field == "containers" {
				containers = append(containers, status)
			} else {
				initializers = append(initializers, status)
			}
		}
	}
	return
}
func (m *isolatedKubernetesWorkloadModel) observe(kind, namespace, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := kind + "/" + namespace + "/" + name
	target, ok := m.targets[id]
	if !ok {
		return errors.New("workload is outside explicit external model catalog")
	}
	allocations, err := m.claimsSnapshot()
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(m.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	controller, err := m.read(kind, namespace, name)
	if err != nil {
		return err
	}
	meta, spec := deploymentplan.Map(controller["metadata"]), deploymentplan.Map(controller["spec"])
	generation, ok := meta["generation"].(float64)
	uid := deploymentplan.String(meta["uid"])
	if !ok || generation < 1 || generation != float64(int(generation)) || uid == "" || meta["name"] != name || meta["namespace"] != namespace || controller["kind"] != kind || meta["deletionTimestamp"] != nil {
		return errors.New("original modeled controller owner unavailable")
	}
	if err := m.validate(controller, target); err != nil {
		return err
	}
	specSHA := deploymentplan.Digest(spec)
	original, seen := m.owners[id]
	if seen && (original.uid != uid || generation < original.generation || generation == original.generation && original.specSHA != specSHA) {
		return errors.New("modeled controller UID/generation changed without a formal update")
	}
	count := float64(1)
	if value, exists := spec["replicas"]; exists {
		count, ok = value.(float64)
		if !ok {
			return errors.New("modeled replica count invalid")
		}
	}
	var nodeNames []string
	if kind == "DaemonSet" {
		nodeNames, err = m.daemonNodes(environmentPKIPod(controller))
		if err != nil {
			return err
		}
		count = float64(len(nodeNames))
	}
	if count < 0 || count > 256 || count != float64(int(count)) {
		return errors.New("modeled replica count outside finite envelope")
	}
	same := seen && original.generation == generation
	owner := isolatedWorkloadModelOwner{uid: uid, generation: generation, specSHA: specSHA, children: map[string]string{}}
	if same {
		owner = original
	}
	revision := "rtk-modeled-" + deploymentplan.Digest(deploymentplan.Map(spec["template"]))[:16]
	childKind, childName, childUID := kind, name, uid
	var writes []deploymentplan.Object
	started := time.Now().UTC().Format(time.RFC3339Nano)
	if kind == "Deployment" {
		childKind = "ReplicaSet"
		childName = fmt.Sprintf("%s-modeled-%d", name, int(generation))
		childID := childKind + "/" + namespace + "/" + childName
		childUID = owner.children[childID]
		if childUID == "" {
			childUID, err = isolatedOpenBaoMockUUID()
			if err != nil {
				return err
			}
			owner.children[childID] = childUID
		}
		rs := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": childName, "namespace": namespace, "uid": childUID, "generation": float64(1), "labels": deploymentplan.Object{isolatedModeledRuntimeLabel: "true"}, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": kind, "name": name, "uid": uid, "controller": true}}}, "spec": deploymentplan.Object{"replicas": count, "selector": deploymentplan.Clone(deploymentplan.Map(spec["selector"])), "template": deploymentplan.Clone(deploymentplan.Map(spec["template"]))}, "status": deploymentplan.Object{"observedGeneration": float64(1), "replicas": count, "readyReplicas": count, "availableReplicas": count}}
		writes = append(writes, rs)
	}
	for ordinal := 0; ordinal < int(count); ordinal++ {
		podName := fmt.Sprintf("%s-modeled-%d-%d", name, int(generation), ordinal)
		if kind == "StatefulSet" {
			podName = fmt.Sprintf("%s-%d", name, ordinal)
		}
		podID := "Pod/" + namespace + "/" + podName
		podUID := owner.children[podID]
		if podUID == "" {
			podUID, err = isolatedOpenBaoMockUUID()
			if err != nil {
				return err
			}
			owner.children[podID] = podUID
		}
		podSpec, err := m.podSpec(controller, namespace, name, ordinal, allocations)
		if err != nil {
			return err
		}
		if kind == "DaemonSet" {
			podSpec["nodeName"] = nodeNames[ordinal]
		}
		labels := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(spec["template"])["metadata"])["labels"]))
		if labels == nil {
			labels = deploymentplan.Object{}
		}
		labels[isolatedModeledRuntimeLabel] = "true"
		labels["controller-revision-hash"] = revision
		annotations := deploymentplan.Clone(deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(spec["template"])["metadata"])["annotations"]))
		if annotations == nil {
			annotations = deploymentplan.Object{}
		}
		annotations["rtk.test/model-generation"] = strconv.Itoa(int(generation))
		containers, initializers := isolatedModeledContainerStatus(podSpec, podUID, started)
		pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": podName, "namespace": namespace, "uid": podUID, "labels": labels, "annotations": annotations, "ownerReferences": []any{deploymentplan.Object{"apiVersion": "apps/v1", "kind": childKind, "name": childName, "uid": childUID, "controller": true}}}, "spec": podSpec, "status": deploymentplan.Object{"phase": "Running", "conditions": []any{deploymentplan.Object{"type": "PodScheduled", "status": "True"}, deploymentplan.Object{"type": "Initialized", "status": "True"}, deploymentplan.Object{"type": "Ready", "status": "True"}, deploymentplan.Object{"type": "ContainersReady", "status": "True"}}, "containerStatuses": containers, "initContainerStatuses": initializers}}
		writes = append(writes, pod)
	}
	// Refuse collisions or missing observations for the same formal generation.
	for _, object := range writes {
		childMeta := deploymentplan.Map(object["metadata"])
		current, readErr := m.read(deploymentplan.String(object["kind"]), namespace, deploymentplan.String(childMeta["name"]))
		if readErr == nil {
			existingMeta := deploymentplan.Map(current["metadata"])
			if deploymentplan.Map(existingMeta["labels"])[isolatedModeledRuntimeLabel] != "true" || same && existingMeta["uid"] != childMeta["uid"] || !same && seen && original.children[deploymentplan.ID(current)] == "" || !seen {
				return errors.New("modeled observation collided with another owner")
			}
		} else if !errors.Is(readErr, os.ErrNotExist) || same {
			return errors.New("original modeled observation missing or unreadable")
		}
	}
	if !same && seen {
		for childID, childUID := range original.children {
			if strings.HasPrefix(childID, "ReplicaSet/") {
				parts := strings.Split(childID, "/")
				oldRS, err := m.read(parts[0], parts[1], parts[2])
				if err != nil || deploymentplan.Map(oldRS["metadata"])["uid"] != childUID || deploymentplan.Map(deploymentplan.Map(oldRS["metadata"])["labels"])[isolatedModeledRuntimeLabel] != "true" {
					return errors.New("original modeled ReplicaSet owner changed")
				}
				deploymentplan.Map(oldRS["spec"])["replicas"] = float64(0)
				deploymentplan.Map(oldRS["metadata"])["generation"] = float64(2)
				oldRS["status"] = deploymentplan.Object{"observedGeneration": float64(2), "replicas": float64(0), "readyReplicas": float64(0), "availableReplicas": float64(0)}
				writes = append(writes, oldRS)
				continue
			}
			if !strings.HasPrefix(childID, "Pod/") {
				continue
			}
			parts := strings.Split(childID, "/")
			current, err := m.read(parts[0], parts[1], parts[2])
			if err != nil || deploymentplan.Map(current["metadata"])["uid"] != childUID || deploymentplan.Map(deploymentplan.Map(current["metadata"])["labels"])[isolatedModeledRuntimeLabel] != "true" {
				return errors.New("original modeled Pod owner changed before rollout")
			}
			if err := os.Remove(filepath.Join(m.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json")); err != nil {
				return err
			}
		}
	}
	for _, object := range writes {
		if err := m.write(object); err != nil {
			return err
		}
	}
	status := deploymentplan.Object{"observedGeneration": generation, "replicas": count, "readyReplicas": count, "updatedReplicas": count, "availableReplicas": count, "unavailableReplicas": float64(0)}
	if kind == "StatefulSet" {
		status["currentReplicas"], status["currentRevision"], status["updateRevision"] = count, revision, revision
	}
	if kind == "DaemonSet" {
		status["desiredNumberScheduled"], status["currentNumberScheduled"], status["updatedNumberScheduled"], status["numberReady"], status["numberAvailable"], status["numberUnavailable"] = count, count, count, count, count, float64(0)
	}
	controller["status"] = status
	if err := m.write(controller); err != nil {
		return err
	}
	m.owners[id] = owner
	return nil
}

func isolatedWorkloadModelFixture(t *testing.T) (*isolatedKubernetesWorkloadModel, map[string]string) {
	t.Helper()
	root, objects := t.TempDir(), t.TempDir()
	_ = os.Chmod(root, 0700)
	_ = os.Chmod(objects, 0700)
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}
	release := environmentRelease{Environment: "dev", Stack: "video-cloud-dev", Images: map[string]environmentReleaseImage{}}
	env := map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "NODE_CLASS_LABEL_KEY": "rtk.io/node-class", "DEFAULT_WORKLOAD_NODE_CLASS": "general", "LKE_FLEET_VALKEY_STORAGE": "1Gi"}
	for role, char := range map[string]string{"LKE_FRONTEND_IMAGE": "a", "LKE_FLEET_VALKEY_IMAGE": "b", "LKE_LOG_COLLECTOR_IMAGE": "c", "LKE_VIDEO_CLOUD_IMAGE": "d", "LKE_ALPINE_IMAGE": "e"} {
		image := "example.test/isolated/" + strings.ToLower(role) + "@sha256:" + strings.Repeat(char, 64)
		release.Images[role] = environmentReleaseImage{Reference: image}
		env[role] = image
	}
	claims := newIsolatedClaimController(t, objects, root, "video-cloud-dev", "isolated-retain")
	if err := claims.write(isolatedClaimStorageClassFixture("isolated-retain", "WaitForFirstConsumer")); err != nil {
		t.Fatal("selected model StorageClass fixture unavailable", err)
	}
	return newIsolatedKubernetesWorkloadModel(t, cfg, release, objects, claims), env
}
func isolatedWorkloadModelManifest(t *testing.T, manifest, uid string) deploymentplan.Object {
	t.Helper()
	var object deploymentplan.Object
	if yaml.Unmarshal([]byte(manifest), &object) != nil {
		t.Fatal("shared workload renderer output invalid")
	}
	var normalized deploymentplan.Object
	if json.Unmarshal(mustProviderRecoveryJSON(object), &normalized) != nil {
		t.Fatal("shared workload normalization failed")
	}
	meta := deploymentplan.Map(normalized["metadata"])
	meta["uid"], meta["generation"] = uid, float64(1)
	return normalized
}
func TestIsolatedWorkloadModelKeepsOwnersAndMarksExternalRuntime(t *testing.T) {
	m, env := isolatedWorkloadModelFixture(t)
	var workload k8sWorkload
	for _, candidate := range k8sWorkloads(env) {
		if candidate.Key == "frontend" {
			workload = candidate
		}
	}
	object := isolatedWorkloadModelManifest(t, lkeDeploymentManifest(env, workload, nil), "original-frontend-controller")
	spec := deploymentplan.Map(object["spec"])
	spec["replicas"] = float64(2)
	if err := m.write(object); err != nil {
		t.Fatal(err)
	}
	namespace := "video-cloud-dev-frontend"
	if err := m.observe("Deployment", namespace, "frontend"); err != nil {
		t.Fatal(err)
	}
	original := map[string]string{}
	verify := func(want int) {
		t.Helper()
		paths, _ := filepath.Glob(filepath.Join(m.objects, "Pod_"+namespace+"_*.json"))
		if len(paths) != want {
			t.Fatalf("modeled Pod count=%d want=%d", len(paths), want)
		}
		current, err := m.read("Deployment", namespace, "frontend")
		if err != nil {
			t.Fatal(err)
		}
		var health []deploymentplan.Object
		health = append(health, current)
		for _, path := range paths {
			var pod deploymentplan.Object
			if readExecutionJSON(path, &pod) != nil {
				t.Fatal("modeled Pod unreadable")
			}
			meta := deploymentplan.Map(pod["metadata"])
			if deploymentplan.Map(meta["labels"])[isolatedModeledRuntimeLabel] != "true" {
				t.Fatal("external model marker missing")
			}
			id := deploymentplan.String(meta["uid"])
			if prior := original[path]; prior != "" && prior != id {
				t.Fatal("same modeled generation replaced Pod UID")
			}
			original[path] = id
			if err := verifyEnvironmentPodContainers(context.Background(), current, pod, map[string]map[string]bool{}, func(_ context.Context, image string) (map[string]bool, error) {
				_, digest, _ := strings.Cut(image, "@")
				return map[string]bool{digest: true}, nil
			}); err != nil {
				t.Fatal("modeled observation shape rejected", err)
			}
			for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]) {
				if !strings.HasPrefix(deploymentplan.String(deploymentplan.Map(raw)["containerID"]), "rtk-modeled://") {
					t.Fatal("model impersonated a native container")
				}
			}
			health = append(health, pod)
		}
		if err := validateDeploymentWorkloadHealthForStack(m.stack, mustProviderRecoveryJSON(deploymentplan.Object{"items": health})); err != nil {
			t.Fatal(err)
		}
	}
	verify(2)
	if err := m.observe("Deployment", namespace, "frontend"); err != nil {
		t.Fatal(err)
	}
	verify(2)
	current, _ := m.read("Deployment", namespace, "frontend")
	deploymentplan.Map(current["metadata"])["generation"] = float64(2)
	deploymentplan.Map(current["spec"])["replicas"] = float64(1)
	if err := m.write(current); err != nil {
		t.Fatal(err)
	}
	if err := m.observe("Deployment", namespace, "frontend"); err != nil {
		t.Fatal(err)
	}
	verify(1)
	oldRS, err := m.read("ReplicaSet", namespace, "frontend-modeled-1")
	if err != nil || deploymentplan.Map(oldRS["spec"])["replicas"] != float64(0) {
		t.Fatal("old modeled ReplicaSet was not quiesced", err)
	}
	current, _ = m.read("Deployment", namespace, "frontend")
	deploymentplan.Map(current["metadata"])["uid"] = "replacement-controller"
	if err := m.write(current); err != nil {
		t.Fatal(err)
	}
	if err := m.observe("Deployment", namespace, "frontend"); err == nil {
		t.Fatal("replacement controller owner accepted")
	}
}
func TestIsolatedWorkloadModelRefusesNativePKIAndUnknownConsumers(t *testing.T) {
	for _, mode := range []string{"native-image", "identity-label", "ack-env", "misplaced-feature-flag", "native-init", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			m, env := isolatedWorkloadModelFixture(t)
			var workload k8sWorkload
			for _, candidate := range k8sWorkloads(env) {
				if candidate.Key == "frontend" {
					workload = candidate
				}
			}
			object := isolatedWorkloadModelManifest(t, lkeDeploymentManifest(env, workload, nil), "original-controller")
			pod := environmentPKIPod(object)
			name := "frontend"
			switch mode {
			case "native-image":
				deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])["image"] = env["LKE_VIDEO_CLOUD_IMAGE"]
			case "identity-label":
				deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(object["spec"])["template"])["metadata"])["labels"] = deploymentplan.Object{"rtk.cloud/pki-consumer": "true"}
			case "ack-env":
				deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])["env"] = []any{deploymentplan.Object{"name": "SERVICE_SESSION_ACK", "value": "true"}}
			case "misplaced-feature-flag":
				deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])["env"] = []any{deploymentplan.Object{"name": "DEVELOPER_PKI_TEST_TOOLS_ENABLED", "value": "false"}}
			case "native-init":
				pod["initContainers"] = []any{deploymentplan.Object{"name": "bootstrap", "image": env["LKE_VIDEO_CLOUD_IMAGE"]}}
			case "unknown":
				name = "unknown-consumer"
				deploymentplan.Map(object["metadata"])["name"] = name
			}
			if err := m.write(object); err != nil {
				t.Fatal(err)
			}
			if err := m.observe("Deployment", "video-cloud-dev-frontend", name); err == nil {
				t.Fatal("native or unknown consumer received modeled readiness")
			}
			pods, _ := filepath.Glob(filepath.Join(m.objects, "Pod_*.json"))
			rs, _ := filepath.Glob(filepath.Join(m.objects, "ReplicaSet_*.json"))
			if len(pods)+len(rs) != 0 {
				t.Fatal("refused workload produced readiness observations")
			}
		})
	}
}
func TestIsolatedWorkloadModelConsumesOnlyOriginalCSI(t *testing.T) {
	m, env := isolatedWorkloadModelFixture(t)
	object := isolatedWorkloadModelManifest(t, lkeFleetValkeyStatefulSetManifest(env), "original-fleet-controller")
	for _, raw := range certIssuerObjectList(deploymentplan.Map(object["spec"])["volumeClaimTemplates"]) {
		deploymentplan.Map(deploymentplan.Map(raw)["spec"])["storageClassName"] = m.claims.class
	}
	if err := m.write(object); err != nil {
		t.Fatal(err)
	}
	ns := "video-cloud-dev-platform"
	if err := m.observe("StatefulSet", ns, "fleet-valkey"); err != nil {
		t.Fatal(err)
	}
	claim, _ := m.read("PersistentVolumeClaim", ns, "data-fleet-valkey-0")
	before := deploymentplan.Digest(claim)
	if err := m.observe("StatefulSet", ns, "fleet-valkey"); err != nil {
		t.Fatal(err)
	}
	claim, _ = m.read("PersistentVolumeClaim", ns, "data-fleet-valkey-0")
	if deploymentplan.Digest(claim) != before {
		t.Fatal("workload observation replaced original CSI claim")
	}
	pod, err := m.read("Pod", ns, "fleet-valkey-0")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["spec"])["volumes"]) {
		if deploymentplan.Map(deploymentplan.Map(raw)["persistentVolumeClaim"])["claimName"] == "data-fleet-valkey-0" {
			found = true
		}
	}
	if !found {
		t.Fatal("StatefulSet Pod does not consume original modeled claim")
	}
	path := filepath.Join(m.objects, "PersistentVolume__"+deploymentplan.String(deploymentplan.Map(claim["spec"])["volumeName"])+".json")
	var pv deploymentplan.Object
	if readExecutionJSON(path, &pv) != nil {
		t.Fatal("original PV unavailable")
	}
	deploymentplan.Map(deploymentplan.Map(pv["spec"])["csi"])["volumeHandle"] = "foreign-volume"
	if err := os.WriteFile(path, mustProviderRecoveryJSON(pv), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.observe("StatefulSet", ns, "fleet-valkey"); err == nil {
		t.Fatal("changed original CSI identity received modeled readiness")
	}
}
func TestIsolatedWorkloadModelDaemonSetUsesOriginalEligibleNodes(t *testing.T) {
	m, env := isolatedWorkloadModelFixture(t)
	object := isolatedWorkloadModelManifest(t, lkeLogCollectorDaemonSetManifest(env), "original-log-collector")
	if err := m.write(object); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		node := deploymentplan.Object{"apiVersion": "v1", "kind": "Node", "metadata": deploymentplan.Object{"name": fmt.Sprintf("original-node-%d", i), "uid": fmt.Sprintf("original-node-uid-%d", i), "labels": deploymentplan.Object{"rtk.test/synthetic-node": "true"}}}
		if err := m.write(node); err != nil {
			t.Fatal(err)
		}
	}
	ns := "video-cloud-dev-observability"
	if err := m.observe("DaemonSet", ns, "video-cloud-log-collector"); err != nil {
		t.Fatal(err)
	}
	current, _ := m.read("DaemonSet", ns, "video-cloud-log-collector")
	if deploymentplan.Map(current["status"])["desiredNumberScheduled"] != float64(2) {
		t.Fatal("DaemonSet did not use actual modeled Node inventory")
	}
	pods, _ := filepath.Glob(filepath.Join(m.objects, "Pod_"+ns+"_*.json"))
	if len(pods) != 2 {
		t.Fatal("DaemonSet Pod inventory incomplete")
	}
}

// Render the maintained complete catalog, including its real Pod fields and
// selected image references. No hand-built Pod envelope qualifies a workload.
func TestIsolatedWorkloadModelUsesMaintainedFullCatalog(t *testing.T) {
	t.Setenv("LKE_RUNTIME_SECRET_SEED", "isolated-model-full-catalog")
	env, bindings, release := completeEnvironmentRenderFixture("dev")
	env["NODE_CLASS_LABEL_KEY"], env["DEFAULT_WORKLOAD_NODE_CLASS"] = "rtk.io/node-class", "general"
	bindings.IngressAdmission = &environmentAdmissionBinding{SecretName: "ingress-nginx-admission", CABundle: base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))}
	restore := installAllCredentialEnvironment(env)
	defer restore()
	definitions, err := renderEnvironmentResources(env, bindings, release)
	if err != nil {
		t.Fatal("maintained full catalog did not render", err)
	}
	// These exact storage producers belong to the separate maintained runtime
	// dependency renderer. The production compiler merges them after the main
	// catalog, then binds their selected class before any API creation.
	runtimeClaims, err := decodeEnvironmentCreateManifests(lkeCloudLoggerBillingInboxPVCManifest(env), lkeVideoCloudMQTTUsageCheckpointPVCManifest(env))
	if err != nil {
		t.Fatal("maintained runtime claim producers did not render", err)
	}
	definitions = append(definitions, runtimeClaims...)
	if err := bindEnvironmentNewStorageClasses(definitions, env["DURABLE_DATA_STORAGE_CLASS"], bindings.Owners); err != nil {
		t.Fatal("maintained runtime claims lack their selected storage class", err)
	}
	root, objects := t.TempDir(), t.TempDir()
	if os.Chmod(root, 0700) != nil || os.Chmod(objects, 0700) != nil {
		t.Fatal("private full catalog model roots unavailable")
	}
	claims := newIsolatedClaimController(t, objects, root, release.Stack, env["DURABLE_DATA_STORAGE_CLASS"])
	if err := claims.write(isolatedClaimStorageClassFixture(env["DURABLE_DATA_STORAGE_CLASS"], "WaitForFirstConsumer")); err != nil {
		t.Fatal("selected catalog StorageClass fixture unavailable", err)
	}
	cfg := deploymentConfig{Environment: "dev", Values: env}
	model := newIsolatedKubernetesWorkloadModel(t, cfg, release, objects, claims)
	clipID := "Deployment/" + release.Stack + "-video-cloud/video-cloud-clipverifier"
	if _, ok := model.targets[clipID]; !ok {
		t.Fatal("maintained non-PKI clip verifier is missing from the external Kubernetes model")
	}
	seen, originalClaims := map[string]bool{}, map[string]string{}
	for _, definition := range definitions {
		object := deploymentplan.Clone(definition.Object)
		if deploymentplan.ID(object) == clipID {
			// Exercise the selected four-replica shape without changing the environment.
			deploymentplan.Map(object["spec"])["replicas"] = float64(4)
		}
		meta := deploymentplan.Map(object["metadata"])
		uid, err := isolatedOpenBaoMockUUID()
		if err != nil {
			t.Fatal(err)
		}
		meta["uid"], meta["resourceVersion"], meta["generation"] = uid, "1", float64(1)
		if err := model.write(object); err != nil {
			t.Fatal(err)
		}
		seen[deploymentplan.ID(object)] = true
		if object["kind"] == "PersistentVolumeClaim" {
			originalClaims[deploymentplan.ID(object)] = uid
		}
	}
	node := deploymentplan.Object{"apiVersion": "v1", "kind": "Node", "metadata": deploymentplan.Object{"name": "original-catalog-node", "uid": "original-catalog-node-uid", "labels": deploymentplan.Object{"rtk.test/synthetic-node": "true", env["NODE_CLASS_LABEL_KEY"]: "general"}}}
	if err := model.write(node); err != nil {
		t.Fatal(err)
	}
	var rejected []error
	for id, target := range model.targets {
		if !seen[id] {
			rejected = append(rejected, fmt.Errorf("%s: selected workload absent from maintained full catalog", id))
			continue
		}
		parts := strings.Split(id, "/")
		object, err := model.read(parts[0], parts[1], parts[2])
		if err == nil {
			err = model.validate(object, target)
		}
		if err != nil {
			rejected = append(rejected, fmt.Errorf("%s: %w", id, err))
			continue
		}
		if !model.supports(parts[0], parts[1], parts[2]) {
			rejected = append(rejected, fmt.Errorf("%s: support and validation differ", id))
			continue
		}
		if err := model.observe(parts[0], parts[1], parts[2]); err != nil {
			rejected = append(rejected, fmt.Errorf("%s: %w", id, err))
		}
	}
	if len(rejected) != 0 {
		t.Fatal("maintained full catalog external workload rejections:", errors.Join(rejected...))
	}
	clipNS := release.Stack + "-video-cloud"
	clip, err := model.read("Deployment", clipNS, "video-cloud-clipverifier")
	if err != nil || deploymentplan.Map(clip["status"])["readyReplicas"] != float64(4) {
		t.Fatal("four replica clip verifier model did not preserve selected count", err)
	}
	for i := 0; i < 4; i++ {
		pod, err := model.read("Pod", clipNS, fmt.Sprintf("video-cloud-clipverifier-modeled-1-%d", i))
		if err != nil || deploymentplan.Map(deploymentplan.Map(pod["metadata"])["labels"])[isolatedModeledRuntimeLabel] != "true" {
			t.Fatal("modeled replica is missing its explicit model label", i, err)
		}
	}
	for _, mutation := range []string{"foreign-command", "identity-env", "identity-envfrom", "identity-mount", "identity-volume", "native-init"} {
		copy := deploymentplan.Clone(clip)
		pod := environmentPKIPod(copy)
		container := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
		switch mutation {
		case "foreign-command":
			container["command"] = []any{"/app/pki-controller"}
		case "identity-env":
			container["env"] = []any{deploymentplan.Object{"name": "PKI_BOOTSTRAP_SESSION_ID", "value": "untrusted"}}
		case "identity-envfrom":
			container["envFrom"] = []any{deploymentplan.Object{"secretRef": deploymentplan.Object{"name": "identity"}}}
		case "identity-volume":
			pod["volumes"] = []any{deploymentplan.Object{"name": "opaque", "secret": deploymentplan.Object{"secretName": "identity"}}}
		case "identity-mount":
			container["volumeMounts"] = []any{deploymentplan.Object{"name": "pki-identity", "mountPath": "/run/identity"}}
		case "native-init":
			pod["initContainers"] = []any{deploymentplan.Object{"name": "init", "image": model.targets[clipID].image}}
		}
		if err := model.validate(copy, model.targets[clipID]); err == nil {
			t.Fatal("clip verifier model accepted native identity or a different program", mutation)
		}
	}
	loggerNamespace, loggerClaim := release.Stack+"-logger", "cloud-logger-billing-inbox"
	logger, err := model.read("PersistentVolumeClaim", loggerNamespace, loggerClaim)
	if err != nil || deploymentplan.Map(logger["metadata"])["uid"] != originalClaims["PersistentVolumeClaim/"+loggerNamespace+"/"+loggerClaim] {
		t.Fatal("Cloud Logger lost its original maintained runtime claim", err)
	}
	loggerBefore := deploymentplan.Digest(logger)
	if err := model.observe("Deployment", loggerNamespace, "cloud-logger"); err != nil {
		t.Fatal("Cloud Logger failed to consume its retained original CSI allocation", err)
	}
	logger, err = model.read("PersistentVolumeClaim", loggerNamespace, loggerClaim)
	if err != nil || deploymentplan.Digest(logger) != loggerBefore {
		t.Fatal("Cloud Logger observation replaced its original CSI claim", err)
	}
	adminID := "Deployment/" + release.Stack + "-admin/cloud-admin"
	admin, err := model.read("Deployment", release.Stack+"-admin", "cloud-admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []deploymentplan.Object{
		{"name": "DEVELOPER_PKI_TEST_TOOLS_ENABLED", "value": "false"},
		{"name": "DEVELOPER_PKI_TEST_TOOLS_ENABLED", "value": "true"},
	} {
		copy := deploymentplan.Clone(admin)
		deploymentplan.Map(certIssuerObjectList(environmentPKIPod(copy)["containers"])[0])["env"] = []any{entry}
		if err := model.validate(copy, model.targets[adminID]); err != nil {
			t.Fatal("maintained Cloud Admin boolean feature flag was treated as runtime identity", err)
		}
	}
	for _, entry := range []deploymentplan.Object{
		{"name": "DEVELOPER_PKI_TEST_TOOLS_ENABLED", "valueFrom": deploymentplan.Object{"secretKeyRef": deploymentplan.Object{"name": "identity", "key": "enabled"}}},
		{"name": "DEVELOPER_PKI_TEST_TOOLS_ENABLED", "value": "arbitrary"},
		{"name": "SERVICE_SESSION_ACK", "value": "true"},
		{"name": "PKI_MANAGEMENT_IDENTITY_STATE", "value": "/run/identity/state.json"},
	} {
		copy := deploymentplan.Clone(admin)
		deploymentplan.Map(certIssuerObjectList(environmentPKIPod(copy)["containers"])[0])["env"] = []any{entry}
		if err := model.validate(copy, model.targets[adminID]); err == nil {
			t.Fatal("Cloud Admin feature exception admitted native identity, ACK or nonliteral input", entry["name"])
		}
	}
	for _, id := range []string{"Deployment/" + release.Stack + "-video-cloud/pki-controller", "Deployment/" + release.Stack + "-video-cloud/video-cloud-api-pki", "StatefulSet/" + release.Stack + "-secrets/openbao"} {
		if !seen[id] {
			t.Fatal("full catalog omitted native-critical workload", id)
		}
		parts := strings.Split(id, "/")
		if model.supports(parts[0], parts[1], parts[2]) {
			t.Fatal("native-critical full-catalog workload received external readiness", id)
		}
	}
}
