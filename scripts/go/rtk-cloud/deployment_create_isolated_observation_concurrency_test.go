package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// A rollout with a failing real declared probe must not monopolize the shared
// controller lock while other services need observation and reconciliation.
func TestIsolatedNativeRolloutWaitAllowsOtherObservations(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, true)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("native observations unavailable", err)
	}
	m.lastNativeReconcile = time.Now()
	parts := strings.Split(g.ID, "/")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	started, done := make(chan struct{}), make(chan error, 1)
	go func() { close(started); done <- m.observe(ctx, parts[0], parts[1], parts[2]) }()
	<-started
	time.Sleep(300 * time.Millisecond)
	acquired := make(chan struct{})
	go func() { m.mu.Lock(); m.mu.Unlock(); close(acquired) }()
	select {
	case <-acquired:
		select {
		case err := <-done:
			t.Fatalf("unready rollout unexpectedly finished: %v", err)
		default:
		}
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		<-acquired
		t.Fatal("unready rollout blocked unrelated native observation for its whole deadline")
	}
	cancel()
	<-done
}

// An inventory readiness probe may call another service through the native
// bridge, which also needs m.mu. The observation must not starve that bridge.
func TestIsolatedInventoryProbeAllowsNativeBridge(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("native observations unavailable", err)
	}
	started, acquired := make(chan struct{}, 1), make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		m.mu.Lock()
		m.mu.Unlock()
		acquired <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0])
	container["readinessProbe"] = deploymentplan.Object{"httpGet": deploymentplan.Object{"port": float64(12345), "path": "/ready"}}
	g.Targets[12345] = strings.TrimPrefix(server.URL, "http://")
	parts := strings.Split(g.ID, "/")
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	if err := writer.writeObject(filepath.Join(m.c.objects, "Deployment_"+parts[1]+"_"+parts[2]+".json"), g.Object); err != nil {
		t.Fatal(err)
	}
	podPath := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
	var pod deploymentplan.Object
	if err := readExecutionJSON(podPath, &pod); err != nil {
		t.Fatal(err)
	}
	pod["spec"] = deploymentplan.Clone(environmentPKIPod(g.Object))
	if err := writer.writeObject(podPath, pod); err != nil {
		t.Fatal(err)
	}
	_, inputs, snapshot, err := m.load(parts[0], parts[1], parts[2])
	if err != nil {
		t.Fatal(err)
	}
	g.Inputs, g.Snapshot = inputs, snapshot
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.VerifyInventory(ctx, parts[0], parts[1], parts[2]) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("observation ended before probe: %v", err)
	case <-ctx.Done():
		t.Fatal("probe was not invoked")
	}
	select {
	case <-acquired:
	case <-time.After(1500 * time.Millisecond):
		cancel()
		<-done
		t.Fatal("inventory probe prevented its native bridge from acquiring the shared lock")
	}
	if err := <-done; err != nil {
		t.Fatalf("original inventory observation failed: %v", err)
	}
}

func TestIsolatedProbeRejectsChangedGenerationDuringBridge(t *testing.T) {
	m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		delete(m.active, g.ID)
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	g.Targets[12345] = strings.TrimPrefix(server.URL, "http://")
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0])
	probe := deploymentplan.Object{"httpGet": deploymentplan.Object{"port": float64(12345), "path": "/ready"}}
	m.mu.Lock()
	err := m.probeAllowNativeBridge(t.Context(), g, container, probe)
	m.mu.Unlock()
	if !errors.Is(err, errIsolatedNativeGenerationChanged) {
		t.Fatalf("changed original generation was accepted after probe: %v", err)
	}
}

func TestIsolatedProbeAllowsSameGenerationPublication(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("native observations unavailable", err)
	}
	g.PodPublished = false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		g.PodPublished = true
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	g.Targets[12345] = strings.TrimPrefix(server.URL, "http://")
	container := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0])
	probe := deploymentplan.Object{"httpGet": deploymentplan.Object{"port": float64(12345), "path": "/ready"}}
	m.mu.Lock()
	err = m.probeAllowNativeBridge(t.Context(), g, container, probe)
	m.mu.Unlock()
	if err != nil {
		t.Fatalf("same-generation observation publication was mistaken for replacement: %v", err)
	}
}

func TestIsolatedNativeBridgeEndpointsCanInspectConcurrently(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("native observations unavailable", err)
	}
	g.Targets[8080] = "127.0.0.1:12345"
	script, err := os.ReadFile(m.docker)
	if err != nil {
		t.Fatal(err)
	}
	barrier := `import time
root=os.path.dirname(__file__)
first=os.path.join(root,'bridge-first')
second=os.path.join(root,'bridge-second')
try:
 fd=os.open(first,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600);os.close(fd)
 until=time.monotonic()+2
 while not os.path.exists(second) and time.monotonic()<until:time.sleep(0.01)
 if not os.path.exists(second):sys.exit(20)
except FileExistsError:
 open(second,'a').close()
`
	content := strings.Replace(string(script), "import json,os,sys\n", "import json,os,sys\n"+barrier, 1)
	if content == string(script) || os.WriteFile(m.docker, []byte(content), 0700) != nil {
		t.Fatal("could not install native inspection barrier")
	}
	parts := strings.Split(g.ID, "/")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := m.endpoint(ctx, parts[1], "deployment/"+parts[2], 8080)
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatalf("concurrent native endpoint inspection was serialized: %v", err)
		}
	}
}

func TestIsolatedNativeBridgeRejectsReplacedGeneration(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("native observations unavailable", err)
	}
	g.Targets[8080] = "127.0.0.1:12345"
	script, err := os.ReadFile(m.docker)
	if err != nil {
		t.Fatal(err)
	}
	barrier := `import time
root=os.path.dirname(__file__)
open(os.path.join(root,'inspect-started'),'a').close()
until=time.monotonic()+5
while not os.path.exists(os.path.join(root,'inspect-continue')) and time.monotonic()<until:time.sleep(0.01)
if not os.path.exists(os.path.join(root,'inspect-continue')):sys.exit(20)
`
	content := strings.Replace(string(script), "import json,os,sys\n", "import json,os,sys\n"+barrier, 1)
	if content == string(script) || os.WriteFile(m.docker, []byte(content), 0700) != nil {
		t.Fatal("could not install native inspection barrier")
	}
	parts := strings.Split(g.ID, "/")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := m.endpoint(ctx, parts[1], "deployment/"+parts[2], 8080); done <- err }()
	for {
		if _, err := os.Stat(filepath.Join(m.root, "inspect-started")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("native inspection ended before replacement: %v", err)
		case <-ctx.Done():
			t.Fatal("native inspection did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	m.mu.Lock()
	delete(m.active, g.ID)
	m.mu.Unlock()
	if err := os.WriteFile(filepath.Join(m.root, "inspect-continue"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("native bridge accepted a replaced generation")
	}
}
