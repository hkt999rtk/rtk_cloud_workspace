package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func deploymentRemovalFixture(t *testing.T, environment string, kube bool) (deploymentConfig, secretStore) {
	t.Helper()
	workspace := writeDeploymentFixture(t, environment, "lke")
	store := makeIsolatedTestSecretStore(t, environment)
	cfg, err := resolveDeploymentConfig(workspace, environment, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := materializeDeploymentRuntime(cfg); err != nil {
		t.Fatal(err)
	}
	owned, _ := json.Marshal(dnsOwnership{Adapter: cfg.DNSAdapter, RootDomain: cfg.Values["CLOUD_DNS_ROOT_DOMAIN"], Environment: environment, Records: []dnsRecordSet{}})
	if err := store.write("deployment/dns/"+cfg.DNSAdapter+"/ownership.json", owned, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LINODE_TOKEN", "isolated-removal-token")
	if kube {
		raw, _ := json.Marshal(map[string]any{
			"apiVersion": "v1", "kind": "Config", "current-context": "selected",
			"contexts": []any{map[string]any{"name": "selected", "context": map[string]any{"cluster": "selected", "user": "operator"}}},
			"clusters": []any{map[string]any{"name": "selected", "cluster": map[string]any{"server": "https://isolated.example:6443", "certificate-authority-data": base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))}}},
			"users":    []any{map[string]any{"name": "operator", "user": map[string]any{"token": "isolated-kubernetes-token"}}},
		})
		if err := store.write("kube/kubeconfig.yaml", raw, true); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("RTK_TEST_REMOVAL_NS", removalNamespaceFixture(t, cfg.Values["CLOUD_STACK_NAME"], cfg.Values["SUPPORT_TICKETS_ENABLED"] == "true"))
	return cfg, store
}

func removalNamespaceFixture(t *testing.T, stack string, support bool) string {
	t.Helper()
	keys := []string{"platform", "billing", "account-manager", "admin", "frontend", "observability", "video-cloud", "ingress", "secrets", "logger"}
	if support {
		keys = append(keys, "support")
	}
	var items []any
	for _, key := range keys {
		name := stack + "-" + key
		items = append(items, map[string]any{"metadata": map[string]string{"name": name, "uid": "test-" + name}})
	}
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func fakeDeploymentRemovalKubectl(t *testing.T, pvJSON, failure string) string {
	t.Helper()
	t.Setenv("RTK_TEST_REMOVAL_PODS", `{"items":[]}`)
	t.Setenv("RTK_TEST_REMOVAL_LEASE", "")
	t.Setenv("RTK_TEST_REMOVAL_STOP", "")
	t.Setenv("RTK_TEST_REMOVAL_DRIFT", "")
	dir := t.TempDir()
	log := filepath.Join(dir, "kubectl.log")
	pv := filepath.Join(dir, "pv.json")
	writeTestFile(t, pv, pvJSON)
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s|%s\n' "${KUBECONFIG:-}" "$*" >> ` + shellSingleQuote(log) + `
kube="${KUBECONFIG:-}"
previous=""
for arg in "$@"; do
  if [[ "$previous" == --kubeconfig ]]; then kube="$arg"; fi
  previous="$arg"
done
if [[ -n "${RTK_REMOVE_REPLACEMENT_SOURCE:-}" && "$*" == *"${RTK_REMOVE_REPLACEMENT_PHASE}"* ]]; then
  cp "$RTK_REMOVE_REPLACEMENT_SOURCE" "$RTK_REMOVE_REPLACEMENT_TARGET"
fi
cp "$kube" ` + shellSingleQuote(log+".kube") + `
log=` + shellSingleQuote(log) + `
if [[ "$*" == *"get namespaces"* ]]; then
  if [[ "${RTK_TEST_REMOVAL_DRIFT}" == uid ]] && grep -q -- '-billing get pods' "$log"; then
    printf '%s' "${RTK_TEST_REMOVAL_NS//test-video-cloud-staging-billing/replaced}"
    exit 0
  fi
  printf '%s' "${RTK_TEST_REMOVAL_NS:?}"
elif [[ "$*" == *"get persistentvolume"* ]]; then
  if [[ ` + shellSingleQuote(failure) + ` == capture ]]; then
    printf 'private-authentication-canary\n' >&2
    exit 1
  fi
  cat ` + shellSingleQuote(pv) + `
elif [[ "$*" == *"get Lease"* ]]; then
  printf '%s' "${RTK_TEST_REMOVAL_LEASE:-}"
elif [[ "$*" == *"-billing get pods"* ]]; then
  if [[ "${RTK_TEST_REMOVAL_DRIFT}" == worker ]] && grep -q -- '-platform delete deployment' "$log"; then
    printf '{"items":[{"metadata":{"name":"billing-payment-worker"}}]}'
    exit 0
  fi
  if [[ "${RTK_TEST_REMOVAL_PODS:-}" == denied ]]; then exit 1; fi
  printf '%s' "${RTK_TEST_REMOVAL_PODS:-}"
elif [[ "$*" == *"-billing delete deployment"* && "${RTK_TEST_REMOVAL_STOP:-}" == fail ]]; then
  exit 1
elif [[ "$*" == *delete* && ` + shellSingleQuote(failure) + ` == purge ]]; then
  exit 1
else
  printf '{"items":[]}'
fi
`
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func emptyRemovalProvider(t *testing.T) string {
	t.Helper()
	return fakeLinodeCurl(t, map[string]string{
		"/lke/clusters?page_size=500":           `{"data":[]}`,
		"/linode/instances?page_size=500":       `{"data":[]}`,
		"/networking/firewalls?page_size=500":   `{"data":[]}`,
		"/vpcs?page_size=500":                   `{"data":[]}`,
		"/object-storage/buckets?page_size=500": `{"data":[]}`,
		"/volumes?page_size=500":                `{"data":[]}`,
	})
}

func assertRemovalProviderNotCalled(t *testing.T, log string) {
	t.Helper()
	if body, err := os.ReadFile(log); err == nil && len(body) != 0 {
		t.Fatalf("provider was called before prerequisite cleanup succeeded: %s", body)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestDeploymentRemovalUsesCanonicalEnvironmentKubeconfig(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		t.Run(environment, func(t *testing.T) {
			cfg, store := deploymentRemovalFixture(t, environment, true)
			// Resolver Values omit CLOUD_ENV_NAME. DNS cleanup must bind the
			// selected environment explicitly, even with a foreign overlay.
			delete(cfg.Values, "CLOUD_ENV_NAME")
			cfg.DNSValues["CLOUD_ENV_NAME"] = "foreign-environment"
			kubeLog := fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "")
			providerLog := emptyRemovalProvider(t)
			foreign := filepath.Join(t.TempDir(), "foreign-kubeconfig")
			writeTestFile(t, foreign, "must-not-be-read")
			writeTestFile(t, filepath.Join(cfg.RuntimeRoot, "state", "kubeconfig.yaml"), "must-not-be-read")
			for _, key := range []string{"KUBECONFIG", "RTK_CLOUD_KUBECONFIG", "RTK_CLOUD_LKE_KUBECONFIG", "CLOUD_STAGING_K8S_KUBECONFIG"} {
				t.Setenv(key, foreign)
			}
			if err := cleanupDeploymentEnvironment(cfg); err != nil {
				t.Fatal(err)
			}
			calls := readTestFile(t, kubeLog)
			frozenPrefix := filepath.Join(store.Root, "deployment", "tmp", "kubernetes-api-")
			if !strings.Contains(calls, "--kubeconfig "+frozenPrefix) || !strings.Contains(calls, "|-n video-cloud-"+environment+"-platform delete pvc") {
				t.Fatalf("canonical capture/purge missing: %s", calls)
			}
			for _, line := range strings.Split(strings.TrimSpace(calls), "\n") {
				if !strings.Contains(line, "--kubeconfig "+frozenPrefix) && !strings.HasPrefix(line, frozenPrefix) {
					t.Fatalf("purge used a foreign kubeconfig: %s", line)
				}
			}
			backend, _, err := deploymentRemovalKubeconfig(cfg)
			if err != nil || readTestFile(t, kubeLog+".kube") != string(backend.KubeconfigContent) {
				t.Fatalf("frozen API identity differs from selected canonical identity: %v", err)
			}
			if directories, _ := filepath.Glob(frozenPrefix + "*"); len(directories) != 0 {
				t.Fatalf("private API identity copies were not cleaned: %v", directories)
			}
			if !strings.Contains(readTestFile(t, providerLog), "GET /lke/clusters") {
				t.Fatal("provider cleanup was not reached")
			}
			proof, known, err := readDeploymentRemovalVolumes(cfg)
			if err != nil || !known || len(proof.VolumeIDs) != 0 {
				t.Fatalf("empty original volume inventory was not recorded: %v %v %v", proof.VolumeIDs, known, err)
			}
		})
	}
}

func TestStagingRemovalDrainsBillingBeforeStorage(t *testing.T) {
	cfg, _ := deploymentRemovalFixture(t, "staging", true)
	log := fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "")
	emptyRemovalProvider(t)
	if err := cleanupDeploymentEnvironment(cfg); err != nil {
		t.Fatal(err)
	}
	calls := readTestFile(t, log)
	billing := strings.Index(calls, "-n video-cloud-staging-billing delete deployment")
	drained := strings.Index(calls, "-n video-cloud-staging-billing get pods")
	platform := strings.Index(calls, "-n video-cloud-staging-platform delete deployment")
	pvc := strings.Index(calls, " delete pvc ")
	if billing < 0 || drained <= billing || platform <= drained || pvc <= platform {
		t.Fatalf("unexpected stop order billing=%d drained=%d platform=%d pvc=%d", billing, drained, platform, pvc)
	}
	for _, ns := range lkeNamespaces(environmentCreateProviderValues(cfg)) {
		drain := strings.Index(calls, "-n "+ns.Name+" get pods --field-selector=status.phase!=Succeeded,status.phase!=Failed")
		if drain < 0 || drain >= pvc || strings.Count(calls, "-n "+ns.Name+" delete pvc ") != 1 {
			t.Fatalf("incomplete drain or storage cleanup: %s", ns.Name)
		}
		if strings.Count(calls, "delete namespace "+ns.Name+" ") != 1 {
			t.Fatalf("missing or repeated namespace %s", ns.Name)
		}
	}
}

func TestDeploymentRemovalStopsBeforeProviderWhenPrerequisitesFail(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		for _, failure := range []string{"capture", "ownership", "missing-dns-ownership", "dns", "purge"} {
			t.Run(environment+"/"+failure, func(t *testing.T) {
				cfg, store := deploymentRemovalFixture(t, environment, true)
				fakeDeploymentRemovalKubectl(t, `{"items":[]}`, failure)
				providerLog := emptyRemovalProvider(t)
				if failure == "missing-dns-ownership" {
					if err := os.Remove(filepath.Join(store.Root, "deployment", "dns", cfg.DNSAdapter, "ownership.json")); err != nil {
						t.Fatal(err)
					}
				}
				if failure == "ownership" || failure == "dns" {
					owned := dnsOwnership{Adapter: cfg.DNSAdapter, RootDomain: cfg.Values["CLOUD_DNS_ROOT_DOMAIN"], Environment: environment, Records: []dnsRecordSet{}}
					if failure == "ownership" {
						owned.Environment = "foreign-environment"
					} else {
						owned.Records = []dnsRecordSet{{Name: "owned.example.test", Type: "A", Values: []string{"192.0.2.1"}, TTL: 600}}
						for _, key := range []string{"GODADDY_KEY", "GODADDY_SECRET"} {
							t.Setenv(key, "")
						}
					}
					raw, _ := json.Marshal(owned)
					if err := store.write("deployment/dns/"+cfg.DNSAdapter+"/ownership.json", raw, true); err != nil {
						t.Fatal(err)
					}
				}
				err := cleanupDeploymentEnvironment(cfg)
				if err == nil || strings.Contains(err.Error(), "private-authentication-canary") {
					t.Fatalf("prerequisite error was lost or leaked private output: %v", err)
				}
				assertRemovalProviderNotCalled(t, providerLog)
			})
		}
	}
}

func TestDeploymentRemovalCapturesAndRetainsOriginalVolumeIDs(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		t.Run(environment, func(t *testing.T) {
			cfg, store := deploymentRemovalFixture(t, environment, true)
			body := fmt.Sprintf(`{"items":[{"spec":{"claimRef":{"namespace":"video-cloud-%s-platform"},"csi":{"driver":"linodebs.csi.linode.com","volumeHandle":"102-pvc-original"}}},{"spec":{"claimRef":{"namespace":"video-cloud-foreign-platform"},"csi":{"volumeHandle":"999"}}}]}`, environment)
			fakeDeploymentRemovalKubectl(t, body, "")
			ids, err := deploymentPersistentVolumeIDs(cfg)
			if err != nil || !reflect.DeepEqual(ids, []string{"102"}) {
				t.Fatalf("original volume IDs = %v, %v", ids, err)
			}
			path := filepath.Join(store.Root, "deployment", "remove-volume-ownership.json")
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("volume ownership file permissions: %v %v", info, err)
			}
			// A partial retry sees no remaining PVC, but may still need to
			// delete a volume captured before the namespace disappeared.
			fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "")
			ids, err = deploymentPersistentVolumeIDs(cfg)
			if err != nil || !reflect.DeepEqual(ids, []string{"102"}) {
				t.Fatalf("retry erased original volume ownership: %v %v", ids, err)
			}
			if err := os.Remove(store.KubeconfigPath()); err != nil {
				t.Fatal(err)
			}
			emptyRemovalProvider(t)
			ids, err = deploymentPersistentVolumeIDs(cfg)
			if err != nil || !reflect.DeepEqual(ids, []string{"102"}) {
				t.Fatalf("absent-cluster retry did not consume original volume ownership: %v %v", ids, err)
			}
		})
	}
}

func TestDeploymentRemovalMissingKubeconfigRequiresLiveClusterAbsence(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		t.Run(environment, func(t *testing.T) {
			cfg, _ := deploymentRemovalFixture(t, environment, false)
			writeTestFile(t, filepath.Join(cfg.RuntimeRoot, "state", "kubeconfig.yaml"), "legacy-must-not-be-used")
			log := fakeLinodeCurl(t, map[string]string{
				"/lke/clusters?page_size=500": fmt.Sprintf(`{"data":[{"id":123,"label":"video-cloud-%s-lke"}]}`, environment),
			})
			err := cleanupDeploymentEnvironment(cfg)
			if err == nil || !strings.Contains(err.Error(), "canonical kubeconfig is missing") {
				t.Fatalf("missing canonical kubeconfig did not block live cluster removal: %v", err)
			}
			if calls := readTestFile(t, log); strings.Contains(calls, "DELETE") || strings.Count(calls, "GET") != 1 {
				t.Fatalf("unexpected provider mutation: %s", calls)
			}
		})
	}
}

func TestDeploymentRemovalPartialRetryDoesNotInventVolumeEvidence(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		t.Run(environment, func(t *testing.T) {
			cfg, store := deploymentRemovalFixture(t, environment, false)
			log := emptyRemovalProvider(t)
			err := cleanupDeploymentEnvironment(cfg)
			if err == nil || !strings.Contains(err.Error(), "persistent volume cleanup cannot be verified") {
				t.Fatalf("absent cluster without volume ownership was called complete: %v", err)
			}
			if !strings.Contains(readTestFile(t, log), "GET /linode/instances") {
				t.Fatal("partial retry did not inspect remaining provider resources")
			}
			if _, err := os.Stat(filepath.Join(store.Root, "deployment", "remove-volume-ownership.json")); !os.IsNotExist(err) {
				t.Fatalf("absent-cluster retry invented volume evidence: %v", err)
			}
		})
	}
}

func TestDeploymentRemovalRejectsUnsupportedOrForeignVolumeEvidence(t *testing.T) {
	for _, handle := range []string{"", "0", "-123", "not-a-volume"} {
		body := fmt.Sprintf(`{"items":[{"spec":{"claimRef":{"namespace":"video-cloud-dev-platform"},"csi":{"volumeHandle":%q}}}]}`, handle)
		if _, err := persistentVolumeIDsForStack([]byte(body), "video-cloud-dev"); err == nil {
			t.Fatalf("unsupported selected-stack volume handle %q was ignored", handle)
		}
	}
	cfg, store := deploymentRemovalFixture(t, "dev", true)
	raw, _ := json.Marshal(deploymentRemovalVolumes{Schema: 1, Environment: "staging", Stack: "video-cloud-staging", VolumeIDs: []string{"999"}})
	if err := store.write("deployment/remove-volume-ownership.json", raw, true); err != nil {
		t.Fatal(err)
	}
	providerLog := emptyRemovalProvider(t)
	if err := cleanupDeploymentEnvironment(cfg); err == nil || !strings.Contains(err.Error(), "selected environment and stack") {
		t.Fatalf("foreign volume ownership was accepted: %v", err)
	}
	assertRemovalProviderNotCalled(t, providerLog)
}

func TestDeploymentRemovalRejectsAnotherClusterGeneration(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		for _, changed := range []string{"cluster", "kubeconfig"} {
			t.Run(environment+"/"+changed, func(t *testing.T) {
				cfg, store := deploymentRemovalFixture(t, environment, true)
				writeTestLKEState(t, environment, "LKE_CLUSTER_ID=123\n")
				fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "")
				if _, err := deploymentPersistentVolumeIDs(cfg); err != nil {
					t.Fatal(err)
				}
				proofPath := filepath.Join(store.Root, "deployment", "remove-volume-ownership.json")
				original := readTestFile(t, proofPath)
				if changed == "cluster" {
					writeTestLKEState(t, environment, "LKE_CLUSTER_ID=456\n")
				} else {
					raw := readTestFile(t, store.KubeconfigPath())
					if err := store.write("kube/kubeconfig.yaml", []byte(strings.ReplaceAll(raw, "isolated-kubernetes-token", "another-identity-token")), true); err != nil {
						t.Fatal(err)
					}
				}
				providerLog := emptyRemovalProvider(t)
				if err := cleanupDeploymentEnvironment(cfg); err == nil || !strings.Contains(err.Error(), "generation") {
					t.Fatalf("another %s generation consumed old ownership: %v", changed, err)
				}
				if err := purgeDeploymentK8s(cfg); err == nil || !strings.Contains(err.Error(), "generation") {
					t.Fatalf("another %s generation was purged after capture: %v", changed, err)
				}
				assertRemovalProviderNotCalled(t, providerLog)
				if readTestFile(t, proofPath) != original {
					t.Fatal("another cluster generation overwrote original removal ownership")
				}
			})
		}
	}
}

func TestDeploymentRemovalCLIBlocksCaptureFailure(t *testing.T) {
	cfg, _ := deploymentRemovalFixture(t, "dev", true)
	fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "capture")
	providerLog := emptyRemovalProvider(t)
	err := runDeployment([]string{"remove", "--workspace", cfg.Workspace, "--environment", cfg.Environment, "--confirm", cfg.Values["CLOUD_STACK_NAME"]})
	if err == nil || !strings.Contains(err.Error(), "persistent volume ownership capture") {
		t.Fatalf("deployment remove did not propagate capture failure: %v", err)
	}
	assertRemovalProviderNotCalled(t, providerLog)
}

func TestDeploymentRemovalRejectsUnsafeCanonicalKubeconfig(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		t.Run(environment, func(t *testing.T) {
			cfg, store := deploymentRemovalFixture(t, environment, true)
			if err := os.Chmod(store.KubeconfigPath(), 0644); err != nil {
				t.Fatal(err)
			}
			providerLog := emptyRemovalProvider(t)
			if err := cleanupDeploymentEnvironment(cfg); err == nil || !strings.Contains(err.Error(), "0600") {
				t.Fatalf("unsafe canonical kubeconfig was accepted: %v", err)
			}
			assertRemovalProviderNotCalled(t, providerLog)
		})
	}
}

func TestDeploymentRemovalFreezesIdentityWhenCanonicalChangesDuringQuery(t *testing.T) {
	for _, phase := range []string{"get persistentvolume", "delete"} {
		t.Run(phase, func(t *testing.T) {
			cfg, store := deploymentRemovalFixture(t, "dev", true)
			original, _, err := deploymentRemovalKubeconfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			replacement := filepath.Join(t.TempDir(), "replacement-kubeconfig")
			writeTestFile(t, replacement, strings.ReplaceAll(readTestFile(t, store.KubeconfigPath()), "isolated-kubernetes-token", "replacement-identity-token"))
			t.Setenv("RTK_REMOVE_REPLACEMENT_SOURCE", replacement)
			t.Setenv("RTK_REMOVE_REPLACEMENT_TARGET", store.KubeconfigPath())
			t.Setenv("RTK_REMOVE_REPLACEMENT_PHASE", phase)
			kubeLog := fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "")
			providerLog := emptyRemovalProvider(t)
			if err := cleanupDeploymentEnvironment(cfg); err == nil || !strings.Contains(err.Error(), "generation") {
				t.Fatalf("concurrent identity replacement reached provider removal: %v", err)
			}
			if readTestFile(t, kubeLog+".kube") != string(original.KubeconfigContent) {
				t.Fatal("kubectl followed mutable canonical path instead of frozen original identity")
			}
			assertRemovalProviderNotCalled(t, providerLog)
		})
	}
}

func TestStagingRemovalBlocksOnBillingFailure(t *testing.T) {
	for _, tc := range []struct{ name, key, value, reason string }{
		{"foreground deletion", "RTK_TEST_REMOVAL_STOP", "fail", "stop writers"},
		{"denied", "RTK_TEST_REMOVAL_PODS", "denied", "verify stopped writers"},
		{"invalid", "RTK_TEST_REMOVAL_PODS", "{}", "invalid Pod inventory"},
		{"incomplete", "RTK_TEST_REMOVAL_PODS", `{"items":[],"metadata":{"continue":"next"}}`, "invalid Pod inventory"},
		{"running", "RTK_TEST_REMOVAL_PODS", `{"items":[{"metadata":{"name":"billing-payment-worker"},"status":{"phase":"Running"}}]}`, "not drained"},
		{"terminating", "RTK_TEST_REMOVAL_PODS", `{"items":[{"metadata":{"deletionTimestamp":"2025-01-01T00:00:00Z","name":"payment-simulator"}}]}`, "not drained"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := deploymentRemovalFixture(t, "staging", true)
			log := fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "")
			provider := emptyRemovalProvider(t)
			t.Setenv(tc.key, tc.value)
			err := cleanupDeploymentEnvironment(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.reason) || !strings.Contains(err.Error(), "video-cloud-staging-billing") {
				t.Fatalf("unexpected failure: %v", err)
			}
			calls := readTestFile(t, log)
			for _, blocked := range []string{"-platform delete", "delete namespace", "delete pvc", "delete service,", "delete configmap,"} {
				if strings.Contains(calls, blocked) {
					t.Fatalf("reached %s after failure", blocked)
				}
			}
			assertRemovalProviderNotCalled(t, provider)
		})
	}
}

func TestStagingRemovalRechecksAfterDrain(t *testing.T) {
	for _, change := range []string{"uid", "worker"} {
		t.Run(change, func(t *testing.T) {
			cfg, _ := deploymentRemovalFixture(t, "staging", true)
			log := fakeDeploymentRemovalKubectl(t, `{"items":[]}`, "")
			provider := emptyRemovalProvider(t)
			t.Setenv("RTK_TEST_REMOVAL_DRIFT", change)
			err := cleanupDeploymentEnvironment(cfg)
			calls := readTestFile(t, log)
			if err == nil || strings.Contains(calls, "delete pvc") || strings.Contains(calls, "delete namespace") || strings.Contains(calls, "delete service,") {
				t.Fatalf("unsafe cleanup on %s drift: %v", change, err)
			}
			if change == "uid" && (!strings.Contains(err.Error(), "namespace identity changed") || strings.Contains(calls, "-platform delete")) {
				t.Fatalf("namespace drift reached platform: %v", err)
			}
			if change == "worker" && (!strings.Contains(err.Error(), "not drained") || !strings.Contains(calls, "-platform delete deployment")) {
				t.Fatalf("missing final worker check: %v", err)
			}
			assertRemovalProviderNotCalled(t, provider)
		})
	}
}

func TestRemovalNamespaceScope(t *testing.T) {
	const stack = "video-cloud-staging"
	t.Setenv("LKE_NAMESPACE_BILLING", "video-cloud-dev-billing")
	t.Setenv("LKE_NAMESPACE_INGRESS", "kube-system")
	for _, withSupport := range []bool{false, true} {
		names := removalNamespaces(stack, fmt.Sprint(withSupport))
		raw := []byte(removalNamespaceFixture(t, stack, withSupport))
		owners := map[string]string{}
		for _, n := range names {
			owners["Namespace//"+n] = "test-" + n
		}
		observed, err := liveRemovalNamespaces(raw, stack, names, owners)
		var got []string
		for _, n := range observed {
			got = append(got, n.Name)
		}
		want := 10
		if withSupport {
			want++
		}
		if err != nil || len(got) != want || !reflect.DeepEqual(got, names) || got[0] != stack+"-billing" || got[len(got)-1] != stack+"-platform" {
			t.Fatalf("scope with support=%t: %v %v", withSupport, got, err)
		}
	}
	names := removalNamespaces(stack, "false")
	raw := []byte(`{"items":[{"metadata":{"name":"video-cloud-staging-billing","uid":"original"}},{"metadata":{"name":"video-cloud-dev-billing","uid":"foreign"}}]}`)
	owners := map[string]string{"Namespace//video-cloud-staging-billing": "original"}
	got, err := liveRemovalNamespaces(raw, stack, names, owners)
	if err != nil || !reflect.DeepEqual(got, []removalNamespace{{stack + "-billing", "original"}}) {
		t.Fatalf("unexpected retry scope: %v %v", got, err)
	}
	for _, bad := range []string{"{}", "null", `{"items":[{}]}`, `{"items":[],"metadata":{"continue":"next"}}`, strings.Replace(string(raw), "original", "replacement", 1), removalNamespaceFixture(t, stack, true)} {
		if _, err := liveRemovalNamespaces([]byte(bad), stack, names, owners); err == nil {
			t.Fatal("unverified namespace inventory was accepted")
		}
	}
}
