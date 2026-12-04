package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsolatedReadinessStallDiagnostic(t *testing.T) {
	root := t.TempDir()
	stop := startIsolatedReadinessStallDiagnostic(root, 20*time.Millisecond)
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for {
		paths, err := filepath.Glob(filepath.Join(root, "native-readiness-stall-*.log"))
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) == 1 {
			data, err := os.ReadFile(paths[0])
			info, statErr := os.Stat(paths[0])
			if err != nil || statErr != nil {
				t.Fatal(err, statErr)
			}
			if info.Mode().Perm() != 0600 || !strings.Contains(string(data), "goroutine ") {
				t.Fatal("private goroutine diagnostic missing")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("stalled readiness did not retain diagnostic")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
