package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// A port-forward reaches the actual app process. A different container's
// readiness must not suppress a real request or invent its response.
func TestIsolatedNativeEndpointDoesNotRequireUnrelatedContainerReadiness(t *testing.T) {
	root := t.TempDir()
	objects := filepath.Join(root, "objects")
	if err := os.Mkdir(objects, 0700); err != nil {
		t.Fatal(err)
	}
	ns, uid, owner, template := "video-cloud-dev-account-manager", "original-uid", "test-owner", "original-template"
	sandbox, app, sidecar := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	c := &isolatedOpenBaoFirstController{objects: objects, foundationOwner: owner, foundationNetwork: "original-network", cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}}
	m := &isolatedDeploymentRuntime{root: root, docker: filepath.Join(root, "docker"), c: c, active: map[string]*isolatedDeploymentGeneration{}}
	write := func(kind, n, name string, x deploymentplan.Object) {
		b, _ := json.Marshal(x)
		if err := os.WriteFile(filepath.Join(objects, kind+"_"+n+"_"+name+".json"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("Namespace", "", ns, deploymentplan.Object{"kind": "Namespace", "metadata": deploymentplan.Object{"name": ns, "uid": "namespace-uid"}})
	o := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"namespace": ns, "name": "account-manager", "uid": uid, "generation": float64(1), "labels": deploymentplan.Object{"rtk.realtek.com/stack": "video-cloud-dev"}}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "app"}, deploymentplan.Object{"name": "pkimanagement"}}}}}}
	write("Deployment", ns, "account-manager", o)
	_, inputs, snapshot, err := m.load("Deployment", ns, "account-manager")
	if err != nil {
		t.Fatal(err)
	}
	g := &isolatedDeploymentGeneration{ID: deploymentplan.ID(o), UID: uid, Template: template, Snapshot: snapshot, Object: o, Inputs: inputs, Sandbox: sandbox, Attempted: true, Targets: map[int]string{8080: "127.0.0.1:12345"}, Containers: map[string]isolatedDeploymentContainer{"app": {ID: app, Name: "app", Image: "image", ImageID: "image-id", StartedAt: "2026-11-24T10:00:00Z"}, "pkimanagement": {ID: sidecar, Name: "pkimanagement", Image: "sidecar", ImageID: "sidecar-id", StartedAt: "2026-11-24T10:00:00Z"}}}
	m.active[g.ID] = g
	states := map[string][]any{sandbox: {sandbox, isolatedPKINativeConfig, isolatedPKINativeImage, true, owner, uid, template, "original-network"}, app: {app, "image-id", "image", true, "2026-11-24T10:00:00Z", 0, owner, uid, template, "container:" + sandbox}, sidecar: {sidecar, "sidecar-id", "sidecar", false, "2026-11-24T10:00:00Z", 1, owner, uid, template, "container:" + sandbox}}
	b, _ := json.Marshal(states)
	if err := os.WriteFile(filepath.Join(root, "states.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/usr/bin/env python3
import json,os,sys
s=json.load(open(os.path.join(os.path.dirname(__file__),'states.json')));a=sys.argv[1:]
if len(a)==4 and a[:2]==['inspect','--format'] and a[3] in s:print(json.dumps(s[a[3]]))
else:sys.exit(19)
`
	if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := m.endpoint(context.Background(), ns, "deployment/account-manager", 8080)
	if err != nil || got != "http://127.0.0.1:12345" {
		t.Fatalf("running original app endpoint rejected due to unrelated readiness: %q %v", got, err)
	}
	// Kubernetes may advance controller generation without changing a running
	// Pod's spec or any source input. Preserve its actual verified endpoint.
	deploymentplan.Map(o["metadata"])["generation"] = float64(2)
	write("Deployment", ns, "account-manager", o)
	if _, err := m.endpoint(context.Background(), ns, "deployment/account-manager", 8080); err != nil {
		t.Fatalf("generation-only update disrupted original endpoint: %v", err)
	}
	podContainer := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(o)["containers"])[0])
	podContainer["image"] = "foreign-image"
	write("Deployment", ns, "account-manager", o)
	if _, err := m.endpoint(context.Background(), ns, "deployment/account-manager", 8080); err != nil {
		t.Fatal("pending desired image blocked the retained original process", err)
	}
	deploymentplan.Map(o["metadata"])["uid"] = "foreign-controller"
	write("Deployment", ns, "account-manager", o)
	if _, err := m.endpoint(context.Background(), ns, "deployment/account-manager", 8080); err == nil {
		t.Fatal("pending target permitted a foreign controller")
	}
	deploymentplan.Map(o["metadata"])["uid"] = uid
	delete(podContainer, "image")
	write("Deployment", ns, "account-manager", o)
	states[app][6] = "foreign-owner"
	b, _ = json.Marshal(states)
	if err := os.WriteFile(filepath.Join(root, "states.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.endpoint(context.Background(), ns, "deployment/account-manager", 8080); err == nil {
		t.Fatal("foreign app accepted")
	}
	states[app][6], states[app][3] = owner, false
	b, _ = json.Marshal(states)
	if err := os.WriteFile(filepath.Join(root, "states.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.endpoint(context.Background(), ns, "deployment/account-manager", 8080); err == nil {
		t.Fatal("stopped app accepted")
	}
	if _, err := m.endpoint(context.Background(), ns, "deployment/account-manager", 9999); err == nil {
		t.Fatal("unrecorded port accepted")
	}
}

func TestIsolatedNativeEndpointRetainsPublishedOriginalPod(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, _ := json.Marshal(records)
	if err := os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(g.ID, "/")
	g.Targets[8080] = "127.0.0.1:12345"
	endpoint := func() error {
		_, err := m.endpoint(t.Context(), parts[1], "deployment/"+parts[2], 8080)
		return err
	}
	if err := endpoint(); err != nil {
		t.Fatal("original published endpoint unavailable", err)
	}
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	next := deploymentplan.Clone(g.Object)
	deploymentplan.Map(certIssuerObjectList(environmentPKIPod(next)["containers"])[0])["image"] = "pending-target-image"
	if err := writer.writeObject(filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json"), next); err != nil {
		t.Fatal(err)
	}
	if err := endpoint(); err != nil {
		t.Fatal("pending successor blocked the published original Pod", err)
	}
	podPath := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
	var pod deploymentplan.Object
	if err := readExecutionJSON(podPath, &pod); err != nil {
		t.Fatal(err)
	}
	deploymentplan.Map(pod["metadata"])["uid"] = "foreign-pod"
	if err := writer.writeObject(podPath, pod); err != nil {
		t.Fatal(err)
	}
	if err := endpoint(); err == nil {
		t.Fatal("pending successor permitted a replaced original Pod")
	}
}
