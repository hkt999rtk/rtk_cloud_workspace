package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeCeremonyFailureRetainsPrivateAttemptLogs(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf 'native-stdout-sentinel\\n'\nprintf 'native-stderr-sentinel\\n' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	image := "example.test/native@sha256:" + strings.Repeat("a", 64)
	for i := 0; i < 2; i++ {
		err := runEnvironmentCreatePKICeremony(t.Context(), store, image, "generate")
		if err == nil || strings.Contains(err.Error(), "sentinel") || !strings.Contains(err.Error(), "deployment/diagnostics/pkiceremony-") {
			t.Fatal("native failure did not retain a private diagnostic reference", err)
		}
	}
	attempts, err := filepath.Glob(filepath.Join(store.Root, "deployment/diagnostics/pkiceremony-*"))
	if err != nil || len(attempts) != 2 {
		t.Fatal("attempt diagnostics were overwritten", err)
	}
	for _, dir := range attempts {
		info, err := os.Stat(dir)
		if err != nil || info.Mode().Perm() != 0700 {
			t.Fatal("diagnostic directory is not private", err)
		}
		for name, want := range map[string]string{"stdout.log": "native-stdout-sentinel", "stderr.log": "native-stderr-sentinel"} {
			path := filepath.Join(dir, name)
			raw, err := os.ReadFile(path)
			info, statErr := os.Stat(path)
			if err != nil || statErr != nil || info.Mode().Perm() != 0600 || !strings.Contains(string(raw), want) {
				t.Fatal("native diagnostic was lost or exposed", err, statErr)
			}
		}
	}
}
