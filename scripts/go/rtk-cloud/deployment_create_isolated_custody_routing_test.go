package main

import (
	"os"
	"path/filepath"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"testing"
	"time"
)

func TestIsolatedCustodyRoutingDoesNotBlockUnrelatedExec(t *testing.T) {
	name := "pki-custody-inspect-0123456789abcdef0123456789abcdef"
	namespace := "video-cloud-dev-video-cloud"
	h := &isolatedCustodyJobs{jobs: map[string]*isolatedCustodyJob{namespace + "/" + name: {Object: deploymentplan.Object{"metadata": deploymentplan.Object{"namespace": namespace}}, PodName: name + "-native-0"}}}
	if !h.Owns(namespace, name) || !h.Owns(namespace, "pod/"+name+"-native-0") || h.Owns("foreign", name) {
		t.Fatal("custody routing lost original namespace or owner")
	}
	h.mu.Lock()
	result := make(chan bool, 1)
	go func() { result <- h.Owns("video-cloud-dev-account-manager", "account-manager-native-original-0") }()
	select {
	case got := <-result:
		h.mu.Unlock()
		if got {
			t.Fatal("unrelated account Pod routed to custody")
		}
	case <-time.After(250 * time.Millisecond):
		h.mu.Unlock()
		<-result
		t.Fatal("unrelated account exec blocked on custody Job lock")
	}
}

func TestIsolatedFailureDiagnosticsRetainNativeExecStderr(t *testing.T) {
	root := t.TempDir()
	destination := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(destination, 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte("native-exec-failure-diagnostic")
	if err := os.WriteFile(filepath.Join(root, "native-exec-stderr-123"), original, 0600); err != nil {
		t.Fatal(err)
	}
	(&isolatedMigrationController{root: root}).retainNativeDiagnostics(t, destination)
	copies, err := filepath.Glob(filepath.Join(destination, "native-diagnostic-*-native-exec-stderr-123"))
	if err != nil || len(copies) != 1 {
		t.Fatal("native exec failure evidence omitted")
	}
	got, err := os.ReadFile(copies[0])
	if err != nil || string(got) != string(original) {
		t.Fatal("native exec evidence changed")
	}
	info, err := os.Lstat(copies[0])
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("native exec evidence not private")
	}
}
