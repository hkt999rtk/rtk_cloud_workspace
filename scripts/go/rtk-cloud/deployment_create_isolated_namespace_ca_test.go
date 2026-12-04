package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func isolatedNamespaceCAFixture(t *testing.T) (*isolatedKubernetesAPI, string, func([]byte, ...string) ([]byte, error)) {
	t.Helper()
	store := makeIsolatedTestSecretStore(t, "dev")
	api := newIsolatedKubernetesAPI(t, "")
	bin := t.TempDir()
	ca := base64.StdEncoding.EncodeToString(api.CAPEM)
	kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
	vars, objects := installIsolatedFreshStatefulKube(t, store, kube, bin)
	if err := api.BindObjects(objects); err != nil {
		t.Fatal(err)
	}
	frozen, err := newEnvironmentKubernetesBackend(string(kube), store.Environment)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(config, frozen.KubeconfigContent, 0600); err != nil {
		t.Fatal(err)
	}
	invoke := func(stdin []byte, args ...string) ([]byte, error) {
		command := exec.Command(filepath.Join(bin, "kubectl"), append([]string{"--kubeconfig", config, "--request-timeout=90s"}, args...)...)
		command.Env = []string{"PATH=/usr/bin:/bin"}
		for key, value := range vars {
			command.Env = append(command.Env, key+"="+value)
		}
		command.Stdin = bytes.NewReader(stdin)
		return command.CombinedOutput()
	}
	return api, objects, invoke
}

func isolatedNamespaceCATokenPod() map[string]any {
	return map[string]any{"serviceAccountName": "openbao", "volumes": []any{map[string]any{"name": "reviewer", "projected": map[string]any{"sources": []any{
		map[string]any{"serviceAccountToken": map[string]any{"path": "token", "expirationSeconds": 900}},
		map[string]any{"configMap": map[string]any{"name": "kube-root-ca.crt", "items": []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}}}},
	}}}}}
}

func TestIsolatedNamespaceCAPublishesOriginalCAOnlyOnCreate(t *testing.T) {
	api, objects, invoke := isolatedNamespaceCAFixture(t)
	const namespace = "video-cloud-dev-secrets"
	caPath := filepath.Join(objects, "ConfigMap_"+namespace+"_kube-root-ca.crt.json")
	body := []byte(`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"` + namespace + `"}}`)
	if _, err := os.Lstat(caPath); !os.IsNotExist(err) {
		t.Fatal("binding created namespace CA inventory before Namespace creation")
	}
	if raw, err := invoke(body, "create", "-f", "-", "-o", "json", "--dry-run=server"); err != nil {
		t.Fatal("Namespace dry-run failed", string(raw), err)
	}
	if _, err := os.Lstat(caPath); !os.IsNotExist(err) {
		t.Fatal("Namespace dry-run published namespace CA inventory")
	}
	created, err := invoke(body, "create", "-f", "-", "-o", "json")
	if err != nil {
		t.Fatal("Namespace creation failed", string(created), err)
	}
	var originalNamespace deploymentplan.Object
	if json.Unmarshal(created, &originalNamespace) != nil {
		t.Fatal("Namespace create response unavailable")
	}
	caRaw, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal("Namespace controller omitted original kube-root-ca.crt inventory", err)
	}
	var config deploymentplan.Object
	if json.Unmarshal(caRaw, &config) != nil || config["kind"] != "ConfigMap" || config["apiVersion"] != "v1" {
		t.Fatal("namespace root CA inventory has an invalid resource shape")
	}
	meta := deploymentplan.Map(config["metadata"])
	info, err := os.Lstat(caPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || meta["name"] != "kube-root-ca.crt" || meta["namespace"] != namespace || !environmentBootstrapOwnerUUID.MatchString(deploymentplan.String(meta["uid"])) || deploymentplan.String(meta["resourceVersion"]) == "" || deploymentplan.Map(config["data"])["ca.crt"] != string(api.CAPEM) {
		t.Fatal("namespace CA is not the private, UID-bound original provider CA")
	}
	account := []byte(`{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"openbao","namespace":"` + namespace + `"}}`)
	if raw, err := invoke(account, "create", "-f", "-", "-o", "json"); err != nil {
		t.Fatal("ServiceAccount creation failed", string(raw), err)
	}
	projection, err := api.ProjectedTokenVolumes(namespace, isolatedNamespaceCATokenPod())
	if err != nil || projection["reviewer"]["ca.crt"] != deploymentplan.Map(config["data"])["ca.crt"] {
		t.Fatal("projected token volume did not read its original inventory CA", err)
	}
	for _, args := range [][]string{{"get", "Namespace", namespace, "-o", "json"}, {"replace", "-f", "-", "-o", "json"}} {
		raw, err := invoke(created, args...)
		if err != nil {
			t.Fatal("original Namespace reuse failed", string(raw), err)
		}
		created = raw
		current, err := os.ReadFile(caPath)
		if err != nil || !bytes.Equal(current, caRaw) {
			t.Fatal("Namespace reuse replaced original CA ConfigMap identity", err)
		}
	}
	var retainedNamespace deploymentplan.Object
	if readExecutionJSON(filepath.Join(objects, "Namespace__"+namespace+".json"), &retainedNamespace) != nil || deploymentplan.Map(retainedNamespace["metadata"])["uid"] != deploymentplan.Map(originalNamespace["metadata"])["uid"] {
		t.Fatal("Namespace reuse replaced original Namespace identity")
	}
	if err := os.Remove(caPath); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"get", "Namespace", namespace, "-o", "json"}, {"replace", "-f", "-", "-o", "json"}} {
		raw, err := invoke(created, args...)
		if err != nil {
			t.Fatal("retained Namespace read/replace failed", string(raw), err)
		}
		created = raw
		if _, err := os.Lstat(caPath); !os.IsNotExist(err) {
			t.Fatal("Namespace read/replace regenerated missing original CA ConfigMap")
		}
	}
	if _, err := api.ProjectedTokenVolumes(namespace, isolatedNamespaceCATokenPod()); err == nil {
		t.Fatal("projected token volume adopted a missing original namespace CA")
	}
}

func TestIsolatedNamespaceCAProjectionRejectsMissingInventory(t *testing.T) {
	api, objects, _ := isolatedNamespaceCAFixture(t)
	for name, body := range map[string]string{
		"Namespace__test-secrets.json":             `{"kind":"Namespace","metadata":{"name":"test-secrets","uid":"namespace-uid"}}`,
		"ServiceAccount_test-secrets_openbao.json": `{"kind":"ServiceAccount","metadata":{"name":"openbao","namespace":"test-secrets","uid":"account-uid"}}`,
	} {
		if err := os.WriteFile(filepath.Join(objects, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := api.ProjectedTokenVolumes("test-secrets", isolatedNamespaceCATokenPod()); err == nil {
		t.Fatal("projected token volume manufactured CA bytes without namespace ConfigMap inventory")
	}
	if _, err := os.Lstat(filepath.Join(objects, "ConfigMap_test-secrets_kube-root-ca.crt.json")); !os.IsNotExist(err) {
		t.Fatal("CA projection read regenerated missing inventory")
	}
}

func TestIsolatedNamespaceCAProjectionRejectsChangedOriginalOwners(t *testing.T) {
	api, objects, invoke := isolatedNamespaceCAFixture(t)
	const namespace = "video-cloud-dev-secrets"
	for _, body := range []string{
		`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"` + namespace + `"}}`,
		`{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"openbao","namespace":"` + namespace + `"}}`,
	} {
		if raw, err := invoke([]byte(body), "create", "-f", "-", "-o", "json"); err != nil {
			t.Fatal("original namespace fixture creation failed", string(raw), err)
		}
	}
	caPath := filepath.Join(objects, "ConfigMap_"+namespace+"_kube-root-ca.crt.json")
	nsPath := filepath.Join(objects, "Namespace__"+namespace+".json")
	caRaw, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal("Namespace controller omitted original CA inventory", err)
	}
	nsRaw, err := os.ReadFile(nsPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.ProjectedTokenVolumes(namespace, isolatedNamespaceCATokenPod()); err != nil {
		t.Fatal("original namespace projection unavailable", err)
	}
	for _, mode := range []string{"different-ca", "different-namespace-uid", "different-configmap-uid", "configmap-deleting", "nonprivate-configmap", "symlink-configmap"} {
		t.Run(mode, func(t *testing.T) {
			defer func() {
				_ = os.Remove(caPath)
				if os.WriteFile(caPath, caRaw, 0600) != nil || os.WriteFile(nsPath, nsRaw, 0600) != nil {
					t.Fatal("restore original isolated inventory")
				}
			}()
			var config, ns deploymentplan.Object
			if json.Unmarshal(caRaw, &config) != nil || json.Unmarshal(nsRaw, &ns) != nil {
				t.Fatal("original namespace fixture JSON invalid")
			}
			switch mode {
			case "different-ca":
				deploymentplan.Map(config["data"])["ca.crt"] = "changed CA bytes"
			case "different-namespace-uid":
				deploymentplan.Map(ns["metadata"])["uid"] = "11111111-1111-4111-8111-111111111111"
			case "different-configmap-uid":
				deploymentplan.Map(config["metadata"])["uid"] = "11111111-1111-4111-8111-111111111111"
			case "configmap-deleting":
				deploymentplan.Map(config["metadata"])["deletionTimestamp"] = "2026-11-24T00:00:00Z"
			case "nonprivate-configmap":
				if err := os.Chmod(caPath, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink-configmap":
				if os.Remove(caPath) != nil || os.Symlink(nsPath, caPath) != nil {
					t.Fatal("prepare unsafe ConfigMap fixture")
				}
			}
			if mode != "nonprivate-configmap" && mode != "symlink-configmap" {
				if os.WriteFile(caPath, mustProviderRecoveryJSON(config), 0600) != nil || os.WriteFile(nsPath, mustProviderRecoveryJSON(ns), 0600) != nil {
					t.Fatal("mutate isolated original owner fixture")
				}
			}
			if _, err := api.ProjectedTokenVolumes(namespace, isolatedNamespaceCATokenPod()); err == nil {
				t.Fatal("projection accepted changed or unsafe original namespace CA", mode)
			}
		})
	}
}
