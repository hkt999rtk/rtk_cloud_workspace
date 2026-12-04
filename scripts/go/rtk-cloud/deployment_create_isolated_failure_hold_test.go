package main

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsolatedFailureDiagnosticsWaitForExplicitRelease(t *testing.T) {
	t.Setenv("RTK_TEST_LIFECYCLE_COMPLETE", "1")
	t.Setenv("RTK_TEST_LIFECYCLE_FAILURE_HOLD", "1")
	root, destination := t.TempDir(), t.TempDir()
	for _, p := range []string{root, destination} {
		if err := os.Chmod(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(destination, "diagnostic-release")
	var released atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(50 * time.Millisecond)
		if err := os.WriteFile(marker, []byte("release isolated diagnostics\n"), 0600); err == nil {
			released.Store(true)
		}
	}()
	(&isolatedMigrationController{root: root}).retainNativeDiagnostics(t, destination)
	observed := released.Load()
	<-done
	if !observed {
		t.Fatal("failure diagnostics returned before the explicit release; runtime cleanup would destroy the diagnosis target")
	}
}
