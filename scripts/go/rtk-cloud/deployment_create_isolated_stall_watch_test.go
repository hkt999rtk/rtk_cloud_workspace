package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Keep test-only goroutine stacks in the isolated private diagnostic root.
// This does not alter readiness or the request's original deadline.
func startIsolatedReadinessStallDiagnostic(root string, delay time.Duration) func() {
	if !isolatedScriptTempPath(root) || delay <= 0 {
		return func() {}
	}
	timer := time.AfterFunc(delay, func() {
		f, err := os.CreateTemp(root, ".native-readiness-stall-*")
		if err != nil {
			return
		}
		path := f.Name()
		defer os.Remove(path)
		stack := make([]byte, 2<<20)
		n := runtime.Stack(stack, true)
		if _, err := f.Write(stack[:n]); err != nil {
			_ = f.Close()
			return
		}
		if err := f.Close(); err != nil {
			return
		}
		_ = os.Rename(path, filepath.Join(root, strings.TrimPrefix(filepath.Base(path), ".")+".log"))
	})
	return func() { timer.Stop() }
}
