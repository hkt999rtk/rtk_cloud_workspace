package main

import (
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedFreshProviderQualifiesFullHealthCredentials(t *testing.T) {
	cfg, operator := createProviderTestFixture(t, "dev")
	operator["LINODE_TOKEN"] = "isolated-provider-token"
	backend := newIsolatedFreshProvider(t, cfg, operator, []byte("isolated-kubeconfig"))
	checker := defaultDeploymentCredentialChecker().withCheckContext(t.Context())
	checker.linodeAPIRoot = backend.server.URL
	if result := checker.checkLinode(operator); !result.Passed {
		t.Fatal("full health cannot authenticate the isolated provider", result.Detail)
	}
	operator["LINODE_TOKEN"] = "foreign-token"
	if checker.checkLinode(operator).Passed {
		t.Fatal("foreign provider credentials qualified")
	}
}

// installIsolatedHealthGHCR supplies authenticated external registry reads. It
// neither serves image layers nor claims an image was pulled or executed.
func installIsolatedHealthGHCR(t *testing.T, operator map[string]string) (map[string]string, int) {
	t.Helper()
	const username, credential = "isolated-user", "isolated-fake-gh-only"
	if operator["GHCR_PULL_USERNAME"] != username || operator["GHCR_PULL_TOKEN"] != credential {
		t.Fatal("health registry fixture requires explicit synthetic credentials")
	}
	tokens := map[string]string{}
	for _, source := range lkeServiceImageSources() {
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			t.Fatal(err)
		}
		tokens["hkt999rtk/"+source.RepoName+"/"+source.Name] = hex.EncodeToString(nonce[:])
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		query := r.URL.Query()
		if r.URL.Path == "/token" {
			user, secret, ok := r.BasicAuth()
			if !ok || !hmac.Equal([]byte(user), []byte(username)) || !hmac.Equal([]byte(secret), []byte(credential)) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			scope := query.Get("scope")
			repository := strings.TrimSuffix(strings.TrimPrefix(scope, "repository:"), ":pull")
			if len(query) != 2 || len(query["scope"]) != 1 || len(query["service"]) != 1 || query.Get("service") != "ghcr.io" || scope != "repository:"+repository+":pull" || tokens[repository] == "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"token": tokens[repository]})
			return
		}
		repository := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/"), "/tags/list")
		token := tokens[repository]
		if r.URL.Path != "/v2/"+repository+"/tags/list" || token == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if len(query) != 1 || len(query["n"]) != 1 || query.Get("n") != "1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": repository, "tags": []string{"isolated-transport-fixture"}})
	}))
	t.Cleanup(server.Close)
	return map[string]string{"RTK_CLOUD_GHCR_TOKEN_ROOT": server.URL + "/token", "RTK_CLOUD_GHCR_REGISTRY_ROOT": server.URL}, server.Listener.Addr().(*net.TCPAddr).Port
}

func TestIsolatedHealthGHCRAuthenticatesExactRepositoryScope(t *testing.T) {
	operator := map[string]string{"GHCR_PULL_USERNAME": "isolated-user", "GHCR_PULL_TOKEN": "isolated-fake-gh-only"}
	env, port := installIsolatedHealthGHCR(t, operator)
	if port < 1 {
		t.Fatal("loopback registry listener unavailable")
	}
	checker := defaultDeploymentCredentialChecker().withCheckContext(t.Context())
	checker.ghcrTokenRoot, checker.ghcrRegistryRoot = env["RTK_CLOUD_GHCR_TOKEN_ROOT"], env["RTK_CLOUD_GHCR_REGISTRY_ROOT"]
	for _, source := range lkeServiceImageSources() {
		repository := "hkt999rtk/" + source.RepoName + "/" + source.Name
		if result := checker.checkGHCRRepository(operator, repository); !result.Passed {
			t.Fatal("official health registry read failed", source.Key, result.Detail)
		}
	}
	repository := "hkt999rtk/" + lkeServiceImageSources()[0].RepoName + "/" + lkeServiceImageSources()[0].Name
	if checker.checkGHCRRepository(map[string]string{"GHCR_PULL_USERNAME": "isolated-user", "GHCR_PULL_TOKEN": "foreign-token"}, repository).Passed {
		t.Fatal("foreign registry credentials qualified")
	}
	if checker.checkGHCRRepository(operator, "hkt999rtk/unselected/image").Passed {
		t.Fatal("unselected repository qualified")
	}
	token, err := checker.exchangeGHCRToken(operator["GHCR_PULL_USERNAME"], operator["GHCR_PULL_TOKEN"], repository)
	if err != nil {
		t.Fatal(err)
	}
	other := lkeServiceImageSources()[1]
	for _, tc := range []struct {
		method, path, token string
		status              int
	}{
		{http.MethodGet, "/v2/hkt999rtk/" + other.RepoName + "/" + other.Name + "/tags/list?n=1", token, http.StatusUnauthorized},
		{http.MethodGet, "/v2/" + repository + "/tags/list?n=1", "", http.StatusUnauthorized},
		{http.MethodGet, "/v2/" + repository + "/tags/list?n=2", token, http.StatusBadRequest},
		{http.MethodPost, "/v2/" + repository + "/tags/list?n=1", token, http.StatusMethodNotAllowed},
	} {
		request, err := http.NewRequestWithContext(t.Context(), tc.method, checker.ghcrRegistryRoot+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+tc.token)
		response, err := checker.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != tc.status {
			t.Fatalf("unexpected registry rejection: got=%d want=%d", response.StatusCode, tc.status)
		}
	}
}

func TestIsolatedFreshNodesRetainOriginalProviderAllocation(t *testing.T) {
	cfg, operator := createProviderTestFixture(t, "dev")
	cfg.Values["NODE_CLASS_LABEL_KEY"], cfg.Values["MQTT_NODE_CLASS"] = "rtk.io/node-class", "broker"
	operator["LINODE_TOKEN"] = "isolated-provider-token"
	provider := newIsolatedFreshProvider(t, cfg, operator, []byte("isolated-kubeconfig"))
	objects := t.TempDir()
	if err := os.Chmod(objects, 0700); err != nil {
		t.Fatal(err)
	}
	bindIsolatedFreshProviderNodes(t, provider, cfg, objects)
	plan, err := buildEnvironmentCreateProviderPlan(t.Context(), cfg, operator)
	if err != nil {
		t.Fatal(err)
	}
	var cluster environmentCreateProviderResource
	for _, resource := range plan.Resources {
		if resource.Kind == "lke" {
			cluster = resource
		}
	}
	receipt, err := executeEnvironmentCreateProviderResource(t.Context(), cfg, cluster, operator, nil)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(objects, "Node__*.json"))
	if err != nil || len(paths) != 2 {
		t.Fatal("original provider nodes unavailable", len(paths), err)
	}
	snapshots := map[string]string{}
	var nodes []deploymentplan.Object
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var node deploymentplan.Object
		if json.Unmarshal(raw, &node) != nil {
			t.Fatal("invalid original Node")
		}
		meta := deploymentplan.Map(node["metadata"])
		annotation := deploymentplan.Map(meta["annotations"])
		if annotation["rtk.test/provider-cluster-id"] != receipt.NativeID || !environmentBootstrapOwnerUUID.MatchString(deploymentplan.String(meta["uid"])) {
			t.Fatal("synthetic Node lost original cluster generation")
		}
		id := strings.TrimPrefix(deploymentplan.String(deploymentplan.Map(node["spec"])["providerID"]), "linode://")
		original := provider.find("/linode/instances", id)
		if original == nil || original["isolated_worker"] != true {
			t.Fatal("synthetic Node has no original worker")
		}
		for _, address := range certIssuerObjectList(deploymentplan.Map(node["status"])["addresses"]) {
			value := deploymentplan.String(deploymentplan.Map(address)["address"])
			matched := false
			for _, originalIP := range original["ipv4"].([]string) {
				matched = matched || originalIP == value
			}
			if !matched {
				t.Fatal("Node address is outside original worker allocation")
			}
		}
		if deploymentplan.Map(node["status"])["conditions"] != nil {
			t.Fatal("Node transport model fabricated runtime readiness")
		}
		snapshots[path] = string(raw)
		nodes = append(nodes, node)
	}
	if _, err := environmentCreateDataPlaneUpstreams(cfg.Values, mustProviderRecoveryJSON(deploymentplan.Object{"items": nodes})); err != nil {
		t.Fatal("original provider model cannot supply routing discovery", err)
	}
	for range 2 {
		if _, ready, err := verifyEnvironmentCreateProviderResource(t.Context(), cfg, cluster, receipt, operator); err != nil || !ready {
			t.Fatal(err)
		}
		for path, want := range snapshots {
			actual, err := os.ReadFile(path)
			if err != nil || string(actual) != want {
				t.Fatal("provider reads replaced original Node generation", err)
			}
		}
	}
	if _, err := executeEnvironmentCreateProviderResource(t.Context(), cfg, cluster, operator, nil); err == nil {
		t.Fatal("duplicate allocation replaced original nodes")
	}
}
