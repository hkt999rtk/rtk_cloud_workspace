package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A slow Docker helper must not fail a valid projection merely because the
// host takes longer than the old 20-second process budget.
func TestIsolatedProjectedTokenSlowWriterCanFinish(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "docker")
	script := "#!/bin/sh\nif [ \"$1\" = volume ]; then printf '%s\\n' fixture-owner; exit 0; fi\nif [ \"$1\" = run ]; then sleep 21; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	p := &isolatedTokenProjection{
		docker: docker, image: "fixture-image", volume: "fixture-volume", owner: "fixture-owner",
		files: map[string]string{}, tokens: map[string]*isolatedProjectedToken{},
	}
	if err := p.publish(ctx, "check", nil); err != nil {
		t.Fatalf("valid but slow projection could not finish: %v", err)
	}
	if p.generation == "" {
		t.Fatal("successful projection did not record its generation")
	}
}
