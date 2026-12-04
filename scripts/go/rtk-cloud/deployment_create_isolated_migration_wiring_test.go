package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsolatedMigrationWrapperForwardsOnlyKnownFoundation(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	if err := store.write("kube/kubeconfig.yaml", []byte("isolated-selected"), false); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fallback := filepath.Join(bin, "kubectl")
	if err := os.WriteFile(fallback, []byte("#!/bin/sh\nprintf foundation-forwarded\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", fallback)
	image := "ghcr.io/example/test@sha256:" + strings.Repeat("a", 64)
	selected := map[string]string{"pki-migrate": image, "pki-grants": image, "pki-create-database-logins": image, "account-manager-migrate": image}
	objects, stateRoot := t.TempDir(), t.TempDir()
	if err := os.Chmod(stateRoot, 0700); err != nil {
		t.Fatal(err)
	}
	installIsolatedMigrationController(t, store, objects, "/usr/bin/true", strings.Repeat("a", 64), "isolated-owner", "video-cloud-dev", selected, stateRoot)
	run := func(args ...string) (string, error) {
		cmd := exec.Command(os.Getenv("RTK_CLOUD_KUBECTL"), append([]string{"--kubeconfig", store.KubeconfigPath(), "--request-timeout=90s"}, args...)...)
		out, err := cmd.Output()
		return string(out), err
	}
	for _, args := range [][]string{
		{"--namespace", "video-cloud-dev-platform", "rollout", "status", "Deployment/redis", "--timeout=37s"},
		{"--namespace", "video-cloud-dev-platform", "rollout", "status", "StatefulSet/postgresql", "--timeout=37s"},
		{"--namespace", "video-cloud-dev-platform", "wait", "--for=jsonpath={.status.phase}=Bound", "PersistentVolumeClaim/redis-data", "--timeout=37s"},
	} {
		if out, err := run(args...); err != nil || out != "foundation-forwarded" {
			t.Fatal("known foundation operation did not reach original controller", err)
		}
	}
	for _, args := range [][]string{
		{"--namespace", "video-cloud-dev-platform", "rollout", "status", "StatefulSet/foreign", "--timeout=37s"},
		{"--namespace", "video-cloud-dev-foreign", "rollout", "status", "Deployment/redis", "--timeout=37s"},
		{"--namespace", "video-cloud-dev-platform", "wait", "--for=condition=complete", "Job/foreign", "--timeout=37s"},
	} {
		if _, err := run(args...); err == nil {
			t.Fatal("unknown workload operation was accepted")
		}
	}
	intent := filepath.Join(stateRoot, "intent-original-uid")
	if err := os.WriteFile(intent, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", fallback)
	restarted, _ := installIsolatedMigrationController(t, store, objects, "/usr/bin/true", strings.Repeat("a", 64), "isolated-owner", "video-cloud-dev", selected, stateRoot)
	if raw, err := os.ReadFile(intent); err != nil || string(raw) != "original" || restarted.root != stateRoot {
		t.Fatal("reconstructed controller lost the original intent", err)
	}
	original := map[string]string{"RTK_FRESH_EXPECTED_KUBECONFIG": store.KubeconfigPath()}
	observed := map[string]string{"RTK_FRESH_EXPECTED_KUBECONFIG": store.KubeconfigPath(), "RTK_CLOUD_KUBECTL": os.Getenv("RTK_CLOUD_KUBECTL")}
	for _, key := range []string{"RTK_TEST_JOB_FALLBACK", "RTK_TEST_JOB_KUBECONFIG", "RTK_TEST_JOB_BRIDGE", "RTK_TEST_JOB_CAPABILITY", "RTK_TEST_JOB_PLATFORM_NAMESPACE"} {
		observed[key] = os.Getenv(key)
	}
	foundation := &isolatedOpenBaoFirstController{cfg: deploymentConfig{Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}, foundationNetwork: strings.Repeat("a", 64), foundationOwner: "isolated-owner"}
	if !isolatedProofBridgeMatches(observed, original, fallback, objects, foundation, restarted) {
		t.Fatal("original bridge identity was rejected")
	}
	for _, key := range []string{"RTK_CLOUD_KUBECTL", "RTK_TEST_JOB_KUBECONFIG", "RTK_TEST_JOB_CAPABILITY", "RTK_TEST_JOB_BRIDGE", "RTK_TEST_JOB_FALLBACK"} {
		old := observed[key]
		observed[key] = "foreign"
		if isolatedProofBridgeMatches(observed, original, fallback, objects, foundation, restarted) {
			t.Fatal("foreign bridge component accepted", key)
		}
		observed[key] = old
	}
	foundation.foundationOwner = "foreign-owner"
	if isolatedProofBridgeMatches(observed, original, fallback, objects, foundation, restarted) {
		t.Fatal("foreign network owner accepted")
	}
}

func TestIsolatedMigrationControllerRootRejectsUnsafeWithoutRemovingIntent(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	intent := filepath.Join(root, "intent-original")
	if err := os.WriteFile(intent, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if !isolatedMigrationControllerRootValid(root) {
		t.Fatal("private fixture root rejected")
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	if isolatedMigrationControllerRootValid(root) {
		t.Fatal("unsafe fixture root accepted")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "foreign-root")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if isolatedMigrationControllerRootValid(link) {
		t.Fatal("symlink fixture root accepted")
	}
	if raw, err := os.ReadFile(intent); err != nil || string(raw) != "original" {
		t.Fatal("rejected root inspection changed original intent", err)
	}
}

// The maintained closure uses exec-first --namespace; public probes use -n.
// Both must reach the authenticated native bridge, which still refuses an
// absent original process instead of forwarding to a successful fake exec.
func TestIsolatedNativeExecEquivalentNamespaceFormsKeepOwnerChecks(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	if err := store.write("kube/kubeconfig.yaml", []byte("isolated-selected"), false); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fallback := filepath.Join(bin, "kubectl")
	if err := os.WriteFile(fallback, []byte("#!/bin/sh\nprintf unexpected-fallback\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", fallback)
	image := "ghcr.io/example/test@sha256:" + strings.Repeat("a", 64)
	selected := map[string]string{"pki-migrate": image, "pki-grants": image, "pki-create-database-logins": image, "account-manager-migrate": image}
	objects, private := t.TempDir(), t.TempDir()
	if err := os.Chmod(private, 0700); err != nil {
		t.Fatal(err)
	}
	controller, _ := installIsolatedMigrationController(t, store, objects, "/usr/bin/true", strings.Repeat("a", 64), "isolated-owner", "video-cloud-dev", selected, private)
	forms := [][]string{
		{"--namespace", "video-cloud-dev-platform", "exec", "redis-original", "-c", "redis", "--", "valkey-cli", "--raw", "INFO", "persistence"},
		{"exec", "--namespace", "video-cloud-dev-platform", "redis-original", "-c", "redis", "--", "valkey-cli", "--raw", "INFO", "persistence"},
		{"-n", "video-cloud-dev-account-manager", "exec", "account-original", "-c", "app", "--", "sh", "-c", "printf value"},
		{"-n", "video-cloud-dev-platform", "exec", "postgresql-0", "--", "psql", "-At", "-c", "select 1"},
	}
	for _, args := range forms {
		cmd := exec.Command(os.Getenv("RTK_CLOUD_KUBECTL"), append([]string{"--kubeconfig", store.KubeconfigPath(), "--request-timeout=90s"}, args...)...)
		out, err := cmd.Output()
		if err == nil || strings.Contains(string(out), "unexpected-fallback") {
			t.Fatal("native command escaped original-owner rejection", args)
		}
	}
	controller.traceMu.Lock()
	defer controller.traceMu.Unlock()
	if controller.authenticated != len(forms) || controller.diagnostic != "native fixture unavailable" {
		t.Fatal("equivalent native calls did not reach the authenticated boundary", controller.authenticated, controller.diagnostic)
	}
}

// A label-filtered Job Pod list must not probe every workload in its namespace.
func TestIsolatedFilteredPodReadUsesOnlyReturnedOriginalActor(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Dir(t.TempDir()))
	store := makeIsolatedTestSecretStore(t, "dev")
	if err := store.write("kube/kubeconfig.yaml", []byte("selected-original"), false); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil {
		t.Fatal("private root")
	}
	payload := filepath.Join(root, "pods.json")
	fallback := filepath.Join(root, "kubectl-fallback")
	if os.WriteFile(fallback, []byte("#!/bin/sh\ncat '"+payload+"'\n"), 0700) != nil {
		t.Fatal("fallback")
	}
	t.Setenv("RTK_CLOUD_KUBECTL", fallback)
	image := "image@sha256:" + strings.Repeat("a", 64)
	c, _ := installIsolatedMigrationController(t, store, t.TempDir(), "/usr/bin/true", strings.Repeat("a", 64), "original-owner", "video-cloud-dev", map[string]string{"pki-migrate": image, "pki-grants": image, "pki-create-database-logins": image, "account-manager-migrate": image}, root)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	calls := make(chan string, 8)
	original := "pki-custody-inspect-" + strings.Repeat("a", 32) + "-native-0"
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			var req map[string]string
			err = json.NewDecoder(conn).Decode(&req)
			code := 1
			if err == nil && req["capability"] == c.capability && req["action"] == "native-inventory-verify" {
				calls <- req["kind"] + "/" + req["namespace"] + "/" + req["name"]
				if req["kind"] == "Pod" && req["namespace"] == "video-cloud-dev-video-cloud" && req["name"] == original {
					code = 0
				}
			}
			json.NewEncoder(conn).Encode(map[string]int{"code": code})
			conn.Close()
		}
	}()
	t.Setenv("RTK_TEST_JOB_BRIDGE", listener.Addr().String())
	for _, scenario := range []string{"matched", "empty", "foreign"} {
		t.Run(scenario, func(t *testing.T) {
			name := original
			if scenario == "foreign" {
				name = "foreign-native-0"
			}
			items := []any{}
			if scenario != "empty" {
				items = append(items, map[string]any{"kind": "Pod", "metadata": map[string]string{"name": name, "namespace": "video-cloud-dev-video-cloud", "uid": "original-pod-uid"}})
			}
			raw, _ := json.Marshal(map[string]any{"kind": "List", "items": items})
			if os.WriteFile(payload, raw, 0600) != nil {
				t.Fatal("payload")
			}
			cmd := exec.Command(os.Getenv("RTK_CLOUD_KUBECTL"), "--kubeconfig", store.KubeconfigPath(), "--request-timeout=5s", "--namespace", "video-cloud-dev-video-cloud", "get", "pods", "--selector", "batch.kubernetes.io/controller-uid=original-job-uid", "-o", "json")
			output, err := cmd.Output()
			if scenario == "foreign" {
				if err == nil {
					t.Fatal("foreign actor accepted")
				}
			} else if err != nil || strings.TrimSpace(string(output)) != string(raw) {
				t.Fatalf("filtered original Pod list incorrectly probed unrelated workloads: %v", err)
			}
			if scenario == "empty" {
				select {
				case request := <-calls:
					t.Fatal("empty result probed unrelated actor", request)
				default:
				}
			} else {
				request := <-calls
				if request != "Pod/video-cloud-dev-video-cloud/"+name {
					t.Fatal("selector widened native observation to unrelated workload", request)
				}
			}
		})
	}
}
