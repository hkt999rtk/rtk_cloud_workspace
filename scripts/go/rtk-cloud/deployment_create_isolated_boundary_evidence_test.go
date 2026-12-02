package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Keep exact fixture failures privately, separately from the public progress
// summary. Request bodies, commands, capabilities and environment are omitted.
func (c *isolatedMigrationController) noteNativeBoundaryFailure(action, kind, namespace, name string, started time.Time, failure error) {
	if failure == nil || (action != "workload-rollout" && action != "native-inventory-verify") {
		return
	}
	resource := isolatedNativeDiagnosticID(kind + "/" + namespace + "/" + name)
	reason := "native-boundary"
	switch {
	case errors.Is(failure, context.Canceled):
		reason = "reader-canceled"
	case errors.Is(failure, context.DeadlineExceeded):
		reason = "deadline"
	case errors.Is(failure, errIsolatedNativeGenerationChanged):
		reason = "generation-changed"
	}
	c.traceMu.Lock()
	c.diagnostic = action + " " + resource + " " + reason
	c.traceMu.Unlock()
	info, err := os.Lstat(c.root)
	if !isolatedScriptTempPath(c.root) || err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return
	}
	file, err := os.CreateTemp(c.root, "native-boundary-*.log")
	if err != nil {
		return
	}
	defer file.Close()
	cause := failure.Error()
	if len(cause) > 4096 {
		cause = cause[:4096]
	}
	record := map[string]any{"action": action, "resource": resource, "reason": reason, "at": time.Now().UTC(), "elapsed_ms": time.Since(started).Milliseconds(), "cause": cause}
	var command *exec.ExitError
	if errors.As(failure, &command) {
		output := command.Stderr
		if len(output) > 4096 {
			output = output[:4096]
		}
		record["private_stderr"] = string(output)
	}
	_ = json.NewEncoder(file).Encode(record)
	if c.deployments != nil && c.deployments.t != nil {
		c.deployments.t.Logf("isolated native boundary: %s %s %s evidence=%s", action, resource, reason, filepath.Base(file.Name()))
	}
}

func TestIsolatedNativeBoundaryFailureRetainsPrivateCause(t *testing.T) {
	c := &isolatedMigrationController{root: t.TempDir(), capability: "test-capability"}
	if err := os.Chmod(c.root, 0700); err != nil {
		t.Fatal(err)
	}
	server, client := net.Pipe()
	defer client.Close()
	go c.handle(server)
	if err := client.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	request := map[string]string{"action": "workload-rollout", "kind": "Deployment", "namespace": "video-cloud-dev-video-cloud", "name": "original", "capability": c.capability}
	if err := json.NewEncoder(client).Encode(request); err != nil {
		t.Fatal(err)
	}
	var result isolatedMigrationResult
	if err := json.NewDecoder(client).Decode(&result); err != nil || !result.Error || result.Code == 0 {
		t.Fatalf("native failure was changed into success: %v %+v", err, result)
	}
	files, err := filepath.Glob(filepath.Join(c.root, "native-boundary-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatal("native failure lost its private cause", err, len(files))
	}
	info, err := os.Stat(files[0])
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("native failure evidence must be private", err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(raw), "native workload controller unavailable") || strings.Contains(string(raw), c.capability) {
		t.Fatal("native cause missing or request capability retained", err)
	}
	c.noteNativeBoundaryFailure("workload-rollout", "Deployment", "original", "original", time.Now(), errors.New("PRIVATE_BOUNDARY_SENTINEL"+strings.Repeat("x", 8192)))
	if strings.Contains(c.diagnostic, "PRIVATE_BOUNDARY_SENTINEL") {
		t.Fatal("private failure entered public summary")
	}
	files, _ = filepath.Glob(filepath.Join(c.root, "native-boundary-*.log"))
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil || info.Size() > 6<<10 {
			t.Fatal("private failure copy exceeded its bound", err)
		}
	}
}
