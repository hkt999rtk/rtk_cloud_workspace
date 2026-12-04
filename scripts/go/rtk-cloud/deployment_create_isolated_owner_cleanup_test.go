package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Final owner-scoped cleanup is independent of the per-generation cleanup budget.
func cleanupIsolatedFoundationOwner(ctx context.Context, docker, network, owner string) error {
	bad := errors.New("isolated owner cleanup could not verify the original scope")
	if !regexp.MustCompile(`^rtk-foundation-test-[a-f0-9]{24}$`).MatchString(owner) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(network) {
		return bad
	}
	raw, err := exec.CommandContext(ctx, docker, "ps", "--all", "--quiet", "--no-trunc", "--filter", "label=rtk.test.owner="+owner).Output()
	if err != nil {
		return bad
	}
	ids := strings.Fields(string(raw))
	for _, id := range ids {
		if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(id) {
			return bad
		}
	}
	if len(ids) > 0 {
		args := append([]string{"inspect", "--format", `{{.Id}}|{{index .Config.Labels "rtk.test.owner"}}`}, ids...)
		raw, err = exec.CommandContext(ctx, docker, args...).Output()
		if err != nil {
			return bad
		}
		seen := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			parts := strings.Split(line, "|")
			if len(parts) != 2 || parts[1] != owner || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(parts[0]) || seen[parts[0]] {
				return bad
			}
			seen[parts[0]] = true
		}
		for _, id := range ids {
			if !seen[id] {
				return bad
			}
		}
		args = append([]string{"rm", "--force", "--volumes"}, ids...)
		if err := exec.CommandContext(ctx, docker, args...).Run(); err != nil {
			return bad
		}
	}
	raw, err = exec.CommandContext(ctx, docker, "network", "ls", "--quiet", "--no-trunc", "--filter", "id="+network).Output()
	if err != nil {
		return bad
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	if strings.TrimSpace(string(raw)) != network {
		return bad
	}
	raw, err = exec.CommandContext(ctx, docker, "network", "inspect", "--format", "{{json .}}", network).Output()
	var observed struct {
		ID         string
		Name       string
		Internal   bool
		Labels     map[string]string
		Containers map[string]json.RawMessage
	}
	if err != nil || json.Unmarshal(raw, &observed) != nil || observed.ID != network || observed.Name != owner || !observed.Internal || observed.Labels["rtk.test.owner"] != owner || len(observed.Containers) != 0 {
		return bad
	}
	if err := exec.CommandContext(ctx, docker, "network", "rm", network).Run(); err != nil {
		return bad
	}
	return nil
}

func TestIsolatedFoundationOwnerCleanupPreservesForeignContainers(t *testing.T) {
	if os.Getenv("RTK_TEST_REAL_NATIVE_TCP") != "1" {
		t.Skip("requires isolated Docker")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	owner := "rtk-foundation-test-" + hex.EncodeToString(nonce[:])
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	run := func(args ...string) string {
		t.Helper()
		raw, err := exec.CommandContext(ctx, docker, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker fixture %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(raw))
	}
	network := run("network", "create", "--internal", "--label", "rtk.test.owner="+owner, owner)
	var owned, foreign string
	t.Cleanup(func() {
		if owned != "" {
			_ = exec.Command(docker, "rm", "--force", owned).Run()
		}
		if foreign != "" {
			_ = exec.Command(docker, "rm", "--force", foreign).Run()
		}
		_ = exec.Command(docker, "network", "rm", network).Run()
	})
	owned = run("run", "--detach", "--pull=never", "--name", owner+"-owned", "--label", "rtk.test.owner="+owner, "--network", network, "--entrypoint", "sleep", "postgres:16-alpine", "300")
	foreign = run("run", "--detach", "--pull=never", "--name", owner+"-foreign", "--label", "rtk.test.owner=foreign-owner", "--network", network, "--entrypoint", "sleep", "postgres:16-alpine", "300")
	if err := cleanupIsolatedFoundationOwner(ctx, docker, network, owner); err == nil {
		t.Fatal("foreign network attachment was not reported")
	}
	if exec.CommandContext(ctx, docker, "inspect", owned).Run() == nil {
		t.Fatal("owned container leaked")
	}
	if exec.CommandContext(ctx, docker, "inspect", foreign).Run() != nil {
		t.Fatal("foreign container was removed")
	}
	if exec.CommandContext(ctx, docker, "network", "inspect", network).Run() != nil {
		t.Fatal("network with foreign container was removed")
	}
	run("rm", "--force", foreign)
	foreign = ""
	if err := cleanupIsolatedFoundationOwner(ctx, docker, network, owner); err != nil {
		t.Fatal(err)
	}
	if exec.CommandContext(ctx, docker, "network", "inspect", network).Run() == nil {
		t.Fatal("empty owned network leaked")
	}
}

func TestIsolatedFoundationOwnerCleanupBatchesAndRejectsForeignOwner(t *testing.T) {
	root := t.TempDir()
	owner := "rtk-foundation-test-" + strings.Repeat("a", 24)
	network := strings.Repeat("f", 64)
	var ids []string
	for i := 1; i <= 120; i++ {
		ids = append(ids, fmt.Sprintf("%064x", i))
	}
	candidates := filepath.Join(root, "ids")
	if err := os.WriteFile(candidates, []byte(strings.Join(ids, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "remove-count")
	docker := filepath.Join(root, "docker")
	script := `#!/bin/sh
case "$1" in
  ps) cat "$RTK_CLEANUP_TEST_IDS" ;;
  inspect) shift 3; for id in "$@"; do if [ "$id" = "$RTK_CLEANUP_TEST_FOREIGN" ]; then printf '%s|foreign\n' "$id"; else printf '%s|%s\n' "$id" "$RTK_CLEANUP_TEST_OWNER"; fi; done ;;
  rm) printf '%s\n' "$#" > "$RTK_CLEANUP_TEST_LOG" ;;
  network) exit 0 ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLEANUP_TEST_IDS", candidates)
	t.Setenv("RTK_CLEANUP_TEST_OWNER", owner)
	t.Setenv("RTK_CLEANUP_TEST_LOG", log)
	t.Setenv("RTK_CLEANUP_TEST_FOREIGN", ids[0])
	if err := cleanupIsolatedFoundationOwner(context.Background(), docker, network, owner); err == nil {
		t.Fatal("foreign owner was accepted")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("foreign container triggered removal")
	}
	t.Setenv("RTK_CLEANUP_TEST_FOREIGN", "")
	if err := cleanupIsolatedFoundationOwner(context.Background(), docker, network, owner); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil || strings.TrimSpace(string(raw)) != "123" {
		t.Fatalf("expected one batch of 120 containers: %q, %v", raw, err)
	}
}
