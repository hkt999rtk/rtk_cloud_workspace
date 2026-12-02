package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsolatedProjectionFailureIsScopedToItsOwner(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("native projected token rotation failed")
	api := &isolatedKubernetesAPI{projectionErr: failure, projectionErrors: map[string]error{"account-volume": failure}}
	if api.ProjectedTokenErrorForVolumes([]string{"mqtt-volume"}) != nil {
		t.Fatal("unrelated MQTT volume inherited Account projection failure")
	}
	if api.ProjectedTokenErrorForVolumes([]string{"account-volume"}) == nil {
		t.Fatal("affected original projection failure was ignored")
	}
	m := &isolatedDeploymentRuntime{c: &isolatedOpenBaoFirstController{objects: root, kubeAPI: api}, active: map[string]*isolatedDeploymentGeneration{}}
	if err := m.VerifyInventory(context.Background(), "Deployment", "video-cloud-dev-video-cloud", "mqtt-pki"); err != nil {
		t.Fatalf("unrelated resource read failed: %v", err)
	}
	if api.ProjectedTokenError() == nil {
		t.Fatal("overall lifecycle lost original projection failure")
	}
}

func TestIsolatedProjectionFailureBlocksOnlyAffectedNativeGeneration(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("native observations unavailable", err)
	}
	failure := errors.New("native projected token rotation failed")
	api := &isolatedKubernetesAPI{projectionErr: failure, projectionErrors: map[string]error{"account-volume": failure}}
	m.c.kubeAPI = api
	g.Projector = &isolatedAccountRuntime{volumes: []string{"mqtt-volume"}}
	parts := strings.Split(g.ID, "/")
	if err := m.VerifyInventory(t.Context(), parts[0], parts[1], parts[2]); err != nil {
		t.Fatalf("healthy unrelated generation blocked: %v", err)
	}
	api.projectionErrors["mqtt-volume"] = failure
	if err := m.VerifyInventory(t.Context(), parts[0], parts[1], parts[2]); err == nil || !strings.Contains(err.Error(), "token projection failed") {
		t.Fatalf("affected generation was not blocked: %v", err)
	}
}

func TestIsolatedProjectionDiagnosticRedactsUnexpectedErrors(t *testing.T) {
	if reason := isolatedProjectionFailureReason(errors.New("secret-token-content")); reason != "unclassified" {
		t.Fatalf("unexpected diagnostic reason %q", reason)
	}
	if reason := isolatedProjectionFailureReason(errors.New("projection writer timed out")); reason != "projection writer timed out" {
		t.Fatalf("timeout classification lost: %q", reason)
	}
}

// The failed full run saw two projections fail together. Exercise independent
// owned native volumes concurrently without waiting for their real TTLs.
func TestIsolatedProjectedTokenConcurrentRotation(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_TOKEN_PROJECTION") != "1" {
		t.Skip("explicit owned native projection test required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "rtk-token-concurrent-")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		name   string
		output []byte
		err    error
	}
	results := make(chan result, 3)
	for _, name := range []string{"account", "issuer", "controller"} {
		go func(name string) {
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIsolatedProjectedTokenRotationNativeVolumeAndOriginalNamespace$", "-test.count=1", "-test.timeout=100s", "-test.v")
			output, err := cmd.CombinedOutput()
			results <- result{name, output, err}
		}(name)
	}
	failed := false
	for range 3 {
		r := <-results
		if r.err != nil {
			failed = true
			if err := os.WriteFile(filepath.Join(dir, r.name+".log"), r.output, 0600); err != nil {
				t.Errorf("cannot retain private %s diagnostic: %v", r.name, err)
			}
			t.Errorf("concurrent projection %s failed; private diagnostic: %s", r.name, dir)
		}
	}
	if !failed {
		if err := os.Remove(dir); err != nil {
			t.Fatal("cannot remove empty isolated diagnostic directory", err)
		}
	}
}
