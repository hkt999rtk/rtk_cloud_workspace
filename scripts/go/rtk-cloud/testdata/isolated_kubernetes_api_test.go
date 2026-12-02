package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// These check the fixture boundary itself: accepting a replaced SA, expired
// JWT, unrelated audience or stale DeleteOptions would let native clients
// appear authenticated or cleaned up when the original external owner differs.
func testFixtureAPI(t *testing.T) (*fixtureAPI, *rsa.PrivateKey, func(string, string, any) *httptest.ResponseRecorder) {
	t.Helper()
	root := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	write := func(kind, ns, name string, object any) {
		t.Helper()
		raw, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(root, kind+"_"+ns+"_"+name+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, ns := range []string{"test-secrets", "test-video-cloud", "foreign"} {
		write("Namespace", "", ns, map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": ns, "uid": "namespace-" + ns}})
	}
	for _, sa := range []struct{ ns, name, uid string }{{"test-secrets", "openbao", "reviewer-uid"}, {"test-video-cloud", "pki-controller", "controller-uid"}, {"foreign", "other", "foreign-uid"}} {
		write("ServiceAccount", sa.ns, sa.name, map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": sa.name, "namespace": sa.ns, "uid": sa.uid}})
	}
	write("ClusterRoleBinding", "", "reviewer", map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": map[string]any{"name": "reviewer"}, "roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "system:auth-delegator"}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "openbao", "namespace": "test-secrets"}}})
	write("Secret", "test-video-cloud", "seed", map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "seed", "namespace": "test-video-cloud", "uid": "seed-uid", "resourceVersion": "7"}, "data": map[string]any{"tls.key": "a2V5"}})

	write("Role", "test-video-cloud", "cleanup", map[string]any{"kind": "Role", "metadata": map[string]any{"name": "cleanup", "namespace": "test-video-cloud", "uid": "cleanup-role"}, "rules": []any{map[string]any{"apiGroups": []string{""}, "resources": []string{"secrets"}, "resourceNames": []string{"seed"}, "verbs": []string{"get", "delete"}}}})
	write("RoleBinding", "test-video-cloud", "cleanup", map[string]any{"kind": "RoleBinding", "metadata": map[string]any{"name": "cleanup", "namespace": "test-video-cloud", "uid": "cleanup-binding"}, "roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "cleanup"}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "pki-controller", "namespace": "test-video-cloud"}}})
	api := &fixtureAPI{objects: root, key: &key.PublicKey, admin: "parent-test-token"}
	request := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer parent-test-token")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		return w
	}
	return api, key, request
}
func testFixtureToken(t *testing.T, key *rsa.PrivateKey, ns, name, uid, audience string, expiry int64) string {
	t.Helper()
	now := time.Now().Unix()
	claims := map[string]any{"rtk.test/namespace-uid": "namespace-" + ns, "iss": "https://kubernetes.default.svc.cluster.local", "sub": "system:serviceaccount:" + ns + ":" + name, "aud": []string{audience}, "iat": now - 1, "nbf": now - 1, "exp": expiry, "kubernetes.io": map[string]any{"namespace": ns, "serviceaccount": map[string]any{"name": name, "uid": uid}}}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	raw, _ := json.Marshal(claims)
	data := header + "." + base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(data))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return data + "." + base64.RawURLEncoding.EncodeToString(signature)
}
func TestIsolatedKubernetesTokenReviewRequiresBoundCurrentIdentityAndAudience(t *testing.T) {
	api, key, _ := testFixtureAPI(t)
	reviewer := testFixtureToken(t, key, "test-secrets", "openbao", "reviewer-uid", "https://kubernetes.default.svc.cluster.local", time.Now().Add(time.Hour).Unix())
	for _, tc := range []struct {
		name, uid, aud string
		expires        int64
		ok             bool
	}{{"current", "controller-uid", "openbao", time.Now().Add(time.Hour).Unix(), true}, {"declared3607", "controller-uid", "openbao", time.Now().Add(3606 * time.Second).Unix(), true}, {"expiry-before-issue", "controller-uid", "openbao", time.Now().Add(-2 * time.Second).Unix(), false}, {"replaced", "other-uid", "openbao", time.Now().Add(time.Hour).Unix(), false}, {"audience", "controller-uid", "unrelated", time.Now().Add(time.Hour).Unix(), false}, {"expired", "controller-uid", "openbao", time.Now().Add(-time.Minute).Unix(), false}} {
		t.Run(tc.name, func(t *testing.T) {
			token := testFixtureToken(t, key, "test-video-cloud", "pki-controller", tc.uid, tc.aud, tc.expires)
			raw, _ := json.Marshal(map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "metadata": map[string]any{"creationTimestamp": nil}, "status": map[string]any{"user": map[string]any{}}, "spec": map[string]any{"token": token, "audiences": []string{"openbao"}}})
			req := httptest.NewRequest("POST", "/apis/authentication.k8s.io/v1/tokenreviews", bytes.NewReader(raw))
			req.Header.Set("Authorization", "Bearer "+reviewer)
			w := httptest.NewRecorder()
			api.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Fatalf("review status=%d", w.Code)
			}
			var response struct {
				Status struct {
					Authenticated bool
					Audiences     []string
					User          struct{ Username, UID string }
				}
			}
			if json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Status.Authenticated != tc.ok {
				t.Fatal("unexpected authentication result")
			}
			if tc.ok && (response.Status.User.UID != "controller-uid" || response.Status.User.Username != "system:serviceaccount:test-video-cloud:pki-controller" || len(response.Status.Audiences) != 1 || response.Status.Audiences[0] != "openbao") {
				t.Fatal("identity was not returned exactly")
			}
		})
	}
}
func TestIsolatedKubernetesReviewRejectsUnboundReviewerAndInvalidSignature(t *testing.T) {
	api, key, _ := testFixtureAPI(t)
	current := testFixtureToken(t, key, "test-video-cloud", "pki-controller", "controller-uid", "openbao", time.Now().Add(time.Hour).Unix())
	wrongReviewer := testFixtureToken(t, key, "test-video-cloud", "pki-controller", "controller-uid", "https://kubernetes.default.svc.cluster.local", time.Now().Add(time.Hour).Unix())
	raw, _ := json.Marshal(map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "metadata": map[string]any{"creationTimestamp": nil}, "status": map[string]any{"user": map[string]any{}}, "spec": map[string]any{"token": current, "audiences": []string{"openbao"}}})
	req := httptest.NewRequest("POST", "/apis/authentication.k8s.io/v1/tokenreviews", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+wrongReviewer)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("unbound reviewer status=%d", w.Code)
	}
	reviewer := testFixtureToken(t, key, "test-secrets", "openbao", "reviewer-uid", "https://kubernetes.default.svc.cluster.local", time.Now().Add(time.Hour).Unix())
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	bad := testFixtureToken(t, otherKey, "test-video-cloud", "pki-controller", "controller-uid", "openbao", time.Now().Add(time.Hour).Unix())
	raw, _ = json.Marshal(map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "metadata": map[string]any{"creationTimestamp": nil}, "status": map[string]any{"user": map[string]any{}}, "spec": map[string]any{"token": bad, "audiences": []string{"openbao"}}})
	req = httptest.NewRequest("POST", "/apis/authentication.k8s.io/v1/tokenreviews", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+reviewer)
	w = httptest.NewRecorder()
	api.ServeHTTP(w, req)
	var response struct{ Status struct{ Authenticated bool } }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Status.Authenticated {
		t.Fatal("invalid signature accepted")
	}
}
func TestIsolatedKubernetesCleanupRequiresOwnNamespaceAndCurrentPreconditions(t *testing.T) {
	api, key, request := testFixtureAPI(t)
	actor := testFixtureToken(t, key, "test-video-cloud", "pki-controller", "controller-uid", "https://kubernetes.default.svc.cluster.local", time.Now().Add(time.Hour).Unix())
	invoke := func(method, path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+actor)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		return w
	}
	if w := invoke("GET", "/api/v1/namespaces/test-video-cloud/secrets/seed", nil); w.Code != 200 {
		t.Fatalf("own read status=%d", w.Code)
	}
	if w := invoke("GET", "/api/v1/namespaces/test-secrets/secrets/seed", nil); w.Code != 403 {
		t.Fatalf("cross namespace status=%d", w.Code)
	}

	if w := invoke("DELETE", "/api/v1/namespaces/test-video-cloud/secrets/unrelated", map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": "unrelated", "resourceVersion": "1"}}); w.Code != 403 {
		t.Fatalf("unrelated Secret permission status=%d", w.Code)
	}
	for _, pre := range []map[string]string{{"uid": "replacement", "resourceVersion": "7"}, {"uid": "seed-uid", "resourceVersion": "6"}, {"uid": "seed-uid"}} {
		w := invoke("DELETE", "/api/v1/namespaces/test-video-cloud/secrets/seed", map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": pre})
		if w.Code != 409 && w.Code != 400 {
			t.Fatalf("stale delete status=%d", w.Code)
		}
		if request("GET", "/api/v1/namespaces/test-video-cloud/secrets/seed", nil).Code != 200 {
			t.Fatal("stale delete changed the original Secret")
		}
	}
	if w := invoke("DELETE", "/api/v1/namespaces/test-video-cloud/secrets/seed", map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": "seed-uid", "resourceVersion": "7"}}); w.Code != 200 {
		t.Fatalf("conditional delete status=%d", w.Code)
	}
	if w := request("GET", "/api/v1/namespaces/test-video-cloud/secrets/seed", nil); w.Code != 404 {
		t.Fatal("original Secret deletion was not observable")
	}
}

func testFixtureWriteObject(t *testing.T, api *fixtureAPI, kind, namespace, name string, object any) {
	t.Helper()
	raw, err := json.Marshal(object)
	if err != nil || os.WriteFile(filepath.Join(api.objects, kind+"_"+namespace+"_"+name+".json"), raw, 0600) != nil {
		t.Fatal("isolated API object write failed", err)
	}
}

func testFixtureLeaseAPI(t *testing.T) (*fixtureAPI, *rsa.PrivateKey, string, func(string, string, any) *httptest.ResponseRecorder) {
	t.Helper()
	api, key, _ := testFixtureAPI(t)
	const namespace = "test-video-cloud"
	testFixtureWriteObject(t, api, "Lease", namespace, "identity-original", map[string]any{"apiVersion": "coordination.k8s.io/v1", "kind": "Lease", "metadata": map[string]any{"name": "identity-original", "namespace": namespace, "uid": "original-lease-uid", "resourceVersion": "7", "labels": map[string]any{"original": "retained"}}, "spec": map[string]any{"acquireTime": "2026-11-22T00:00:00.000000Z"}})
	testFixtureWriteObject(t, api, "Role", namespace, "lease-owner", map[string]any{"kind": "Role", "metadata": map[string]any{"name": "lease-owner", "namespace": namespace, "uid": "original-lease-role"}, "rules": []any{map[string]any{"apiGroups": []string{"coordination.k8s.io"}, "resources": []string{"leases"}, "resourceNames": []string{"identity-original"}, "verbs": []string{"get", "update"}}}})
	testFixtureWriteObject(t, api, "RoleBinding", namespace, "lease-owner", map[string]any{"kind": "RoleBinding", "metadata": map[string]any{"name": "lease-owner", "namespace": namespace, "uid": "original-lease-binding"}, "roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "lease-owner"}, "subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "pki-controller", "namespace": namespace}}})
	token := testFixtureToken(t, key, namespace, "pki-controller", "controller-uid", fixtureAudience, time.Now().Add(time.Hour).Unix())
	invoke := func(method, path string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		api.ServeHTTP(response, req)
		return response
	}
	return api, key, token, invoke
}

func testFixtureLeaseBody(t *testing.T, invoke func(string, string, any) *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	response := invoke("GET", "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original", nil)
	var object map[string]any
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &object) != nil {
		t.Fatal("original Lease read unavailable", response.Code)
	}
	object["spec"].(map[string]any)["holderIdentity"] = "original-pod:original-process"
	object["spec"].(map[string]any)["leaseDurationSeconds"] = float64(30)
	object["spec"].(map[string]any)["leaseTransitions"] = float64(1)
	object["spec"].(map[string]any)["renewTime"] = time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
	return object
}

func TestIsolatedKubernetesLeasePreservesOriginalUIDAndFullResourceCAS(t *testing.T) {
	api, _, _, invoke := testFixtureLeaseAPI(t)
	const endpoint = "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original"
	original := testFixtureLeaseBody(t, invoke)
	response := invoke("PUT", endpoint, original)
	var acquired map[string]any
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &acquired) != nil {
		t.Fatal("native full Lease acquisition failed", response.Code, response.Body.String())
	}
	meta := acquired["metadata"].(map[string]any)
	if meta["uid"] != "original-lease-uid" || meta["resourceVersion"] == "7" || meta["resourceVersion"] == "" || meta["labels"].(map[string]any)["original"] != "retained" || acquired["spec"].(map[string]any)["acquireTime"] != "2026-11-22T00:00:00.000000Z" {
		t.Fatal("Lease PUT replaced original metadata or unrelated fields")
	}
	before, err := os.ReadFile(filepath.Join(api.objects, "Lease_test-video-cloud_identity-original.json"))
	if err != nil {
		t.Fatal(err)
	}
	if response := invoke("PUT", endpoint, original); response.Code != 409 {
		t.Fatal("stale full Lease PUT accepted", response.Code)
	}
	after, _ := os.ReadFile(filepath.Join(api.objects, "Lease_test-video-cloud_identity-original.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("stale PUT changed the original Lease")
	}
	acquired["spec"].(map[string]any)["renewTime"] = time.Now().Add(time.Second).UTC().Format("2006-01-02T15:04:05.000000Z07:00")
	response = invoke("PUT", endpoint, acquired)
	var renewed map[string]any
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &renewed) != nil || renewed["metadata"].(map[string]any)["resourceVersion"] == meta["resourceVersion"] {
		t.Fatal("native Lease renewal failed CAS", response.Code)
	}
	delete(renewed["spec"].(map[string]any), "holderIdentity")
	response = invoke("PUT", endpoint, renewed)
	var released map[string]any
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &released) != nil || released["spec"].(map[string]any)["holderIdentity"] != nil || released["metadata"].(map[string]any)["uid"] != "original-lease-uid" {
		t.Fatal("native Lease release replaced original owner", response.Code)
	}
	info, err := os.Lstat(filepath.Join(api.objects, "Lease_test-video-cloud_identity-original.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("Lease API write is not private", err)
	}
}

func TestIsolatedKubernetesLeaseRejectsForeignOrUnpreservedWrites(t *testing.T) {
	_, _, _, invoke := testFixtureLeaseAPI(t)
	const endpoint = "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original"
	for _, mode := range []string{"uid", "version", "missing-version", "namespace", "metadata", "unrelated-spec", "extra-object", "duration", "transitions", "timestamp"} {
		t.Run(mode, func(t *testing.T) {
			body := testFixtureLeaseBody(t, invoke)
			want := 400
			switch mode {
			case "uid":
				body["metadata"].(map[string]any)["uid"], want = "replacement", 409
			case "version":
				body["metadata"].(map[string]any)["resourceVersion"], want = "stale", 409
			case "missing-version":
				delete(body["metadata"].(map[string]any), "resourceVersion")
				want = 409
			case "namespace":
				body["metadata"].(map[string]any)["namespace"] = "foreign"
			case "metadata":
				body["metadata"].(map[string]any)["labels"] = map[string]any{"adopted": "foreign"}
			case "unrelated-spec":
				body["spec"].(map[string]any)["acquireTime"] = "changed"
			case "extra-object":
				body["identity"] = "forbidden"
			case "duration":
				body["spec"].(map[string]any)["leaseDurationSeconds"] = "30"
			case "transitions":
				body["spec"].(map[string]any)["leaseTransitions"] = float64(-1)
			case "timestamp":
				body["spec"].(map[string]any)["renewTime"] = "invalid"
			}
			if response := invoke("PUT", endpoint, body); response.Code != want {
				t.Fatal("foreign Lease PUT outcome differs", mode, response.Code, response.Body.String())
			}
			current := invoke("GET", endpoint, nil)
			var object map[string]any
			if current.Code != 200 || json.Unmarshal(current.Body.Bytes(), &object) != nil || object["metadata"].(map[string]any)["resourceVersion"] != "7" {
				t.Fatal("rejected PUT changed original Lease")
			}
		})
	}
	for _, method := range []string{"POST", "PATCH", "DELETE"} {
		if response := invoke(method, endpoint, testFixtureLeaseBody(t, invoke)); response.Code != 405 {
			t.Fatal("unpublished Lease mutation accepted", method, response.Code)
		}
	}
	for _, endpoint := range []string{"/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/unrelated", "/apis/coordination.k8s.io/v1/namespaces/test-secrets/leases/identity-original"} {
		if response := invoke("GET", endpoint, nil); response.Code != 403 {
			t.Fatal("unrelated Lease scope accepted", response.Code)
		}
	}
}

func TestIsolatedKubernetesLeaseRequiresOriginalNamespaceSAAndRBAC(t *testing.T) {
	for _, mode := range []string{"namespace", "serviceaccount", "group", "resource-name", "verb", "binding-subject", "role-owner", "binding-owner"} {
		t.Run(mode, func(t *testing.T) {
			api, _, _, invoke := testFixtureLeaseAPI(t)
			kind, namespace, name, want := "Role", "test-video-cloud", "lease-owner", 403
			switch mode {
			case "namespace":
				kind, namespace, name, want = "Namespace", "", "test-video-cloud", 401
			case "serviceaccount":
				kind, name, want = "ServiceAccount", "pki-controller", 401
			case "binding-subject", "binding-owner":
				kind = "RoleBinding"
			}
			file := filepath.Join(api.objects, kind+"_"+namespace+"_"+name+".json")
			raw, err := os.ReadFile(file)
			var object map[string]any
			if err != nil || json.Unmarshal(raw, &object) != nil {
				t.Fatal(err)
			}
			switch mode {
			case "namespace", "serviceaccount":
				object["metadata"].(map[string]any)["uid"] = "replacement"
			case "role-owner", "binding-owner":
				delete(object["metadata"].(map[string]any), "uid")
			case "binding-subject":
				object["subjects"].([]any)[0].(map[string]any)["name"] = "other"
			default:
				rule := object["rules"].([]any)[0].(map[string]any)
				switch mode {
				case "group":
					rule["apiGroups"] = []string{""}
				case "resource-name":
					rule["resourceNames"] = []string{"unrelated"}
				case "verb":
					rule["verbs"] = []string{"create"}
				}
			}
			testFixtureWriteObject(t, api, kind, namespace, name, object)
			if response := invoke("GET", "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original", nil); response.Code != want {
				t.Fatal("Lease authentication/RBAC boundary failed", mode, response.Code)
			}
		})
	}
}

func TestIsolatedKubernetesLeaseSerializesConcurrentCAS(t *testing.T) {
	_, _, _, invoke := testFixtureLeaseAPI(t)
	body := testFixtureLeaseBody(t, invoke)
	results := make(chan int, 2)
	for range 2 {
		go func() {
			results <- invoke("PUT", "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original", body).Code
		}()
	}
	first, second := <-results, <-results
	if !(first == 200 && second == 409 || first == 409 && second == 200) {
		t.Fatal("concurrent Lease CAS accepted more than one original version", first, second)
	}
}

func TestIsolatedKubernetesLeaseRequiresAudienceAndNamespaceProvenance(t *testing.T) {
	api, key, token, _ := testFixtureLeaseAPI(t)
	for _, mode := range []string{"missing-provenance", "foreign-provenance", "wrong-audience", "parent-admin"} {
		t.Run(mode, func(t *testing.T) {
			selected, want := token, 403
			if mode == "parent-admin" {
				selected = api.admin
			} else {
				parts := strings.Split(token, ".")
				raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
				var claims map[string]any
				if json.Unmarshal(raw, &claims) != nil {
					t.Fatal("signed fixture claims unreadable")
				}
				switch mode {
				case "missing-provenance":
					delete(claims, "rtk.test/namespace-uid")
				case "foreign-provenance":
					claims["rtk.test/namespace-uid"], want = "replaced-namespace", 401
				case "wrong-audience":
					claims["aud"], want = []string{"openbao"}, 401
				}
				raw, _ = json.Marshal(claims)
				data := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw)
				sum := sha256.Sum256([]byte(data))
				signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
				if err != nil {
					t.Fatal(err)
				}
				selected = data + "." + base64.RawURLEncoding.EncodeToString(signature)
			}
			req := httptest.NewRequest("GET", "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original", nil)
			req.Header.Set("Authorization", "Bearer "+selected)
			response := httptest.NewRecorder()
			api.ServeHTTP(response, req)
			if response.Code != want {
				t.Fatal("Lease original token provenance boundary failed", mode, response.Code)
			}
		})
	}
}

// Native OpenBao constructs the typed TokenReview client request with Spec
// only. The endpoint determines omitted TypeMeta; contradictory explicit
// TypeMeta must still be rejected before authenticating the requested token.
func TestIsolatedKubernetesTokenReviewTypedEndpointDefaultsOnlyOmittedTypeMeta(t *testing.T) {
	api, key, _ := testFixtureAPI(t)
	reviewer := testFixtureToken(t, key, "test-secrets", "openbao", "reviewer-uid", fixtureAudience, time.Now().Add(time.Hour).Unix())
	workload := testFixtureToken(t, key, "test-video-cloud", "pki-controller", "controller-uid", "openbao", time.Now().Add(time.Hour).Unix())
	for _, tc := range []struct {
		name, version, kind string
		want                int
	}{
		{"omitted", "", "", 200},
		{"explicit", "authentication.k8s.io/v1", "TokenReview", 200},
		{"version-only", "authentication.k8s.io/v1", "", 200},
		{"kind-only", "", "TokenReview", 200},
		{"foreign-version", "authentication.k8s.io/v1beta1", "TokenReview", 400},
		{"foreign-kind", "authentication.k8s.io/v1", "SubjectAccessReview", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"spec": map[string]any{"token": workload, "audiences": []string{"openbao"}}}
			if tc.version != "" {
				body["apiVersion"] = tc.version
			}
			if tc.kind != "" {
				body["kind"] = tc.kind
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/apis/authentication.k8s.io/v1/tokenreviews", bytes.NewReader(raw))
			req.Header.Set("Authorization", "Bearer "+reviewer)
			response := httptest.NewRecorder()
			api.ServeHTTP(response, req)
			if response.Code != tc.want {
				t.Fatalf("typed TokenReview status=%d want=%d", response.Code, tc.want)
			}
			if tc.want == 200 {
				var result struct {
					Status struct {
						Authenticated bool
						User          struct{ Username, UID string }
					}
				}
				if json.Unmarshal(response.Body.Bytes(), &result) != nil || !result.Status.Authenticated || result.Status.User.Username != "system:serviceaccount:test-video-cloud:pki-controller" || result.Status.User.UID != "controller-uid" {
					t.Fatal("typed endpoint defaults changed the authenticated native workload identity")
				}
			}
		})
	}
}

// Inventory readers must not queue renewal reads behind other readers. Writes
// still use the shared exclusive inventory fence and the original full CAS.
func TestIsolatedKubernetesLeaseReadAllowsPeerReaders(t *testing.T) {
	api, _, _, invoke := testFixtureLeaseAPI(t)
	file, err := os.OpenFile(filepath.Join(api.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	defer func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); _ = file.Close(); <-done }()
	go func() {
		done <- invoke("GET", "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original", nil)
	}()
	select {
	case result := <-done:
		done <- result
		if result.Code != 200 {
			t.Fatal("original renewal read rejected", result.Code)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("read-only renewal queued behind another inventory reader")
	}
}

func TestIsolatedKubernetesCanceledLeaseRequestLeavesNoQueuedWork(t *testing.T) {
	for _, method := range []string{"GET", "PUT"} {
		t.Run(method, func(t *testing.T) {
			api, _, token, invoke := testFixtureLeaseAPI(t)
			original := testFixtureLeaseBody(t, invoke)
			before, err := os.ReadFile(filepath.Join(api.objects, "Lease_test-video-cloud_identity-original.json"))
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(filepath.Join(api.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			var body []byte
			if method == "PUT" {
				body, _ = json.Marshal(original)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := httptest.NewRequest(method, "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original", bytes.NewReader(body)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+token)
			done := make(chan struct{})
			defer func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
				<-done
				after, err := os.ReadFile(filepath.Join(api.objects, "Lease_test-video-cloud_identity-original.json"))
				if err != nil || !bytes.Equal(before, after) {
					t.Error("canceled queued request changed the original Lease")
				}
			}()
			go func() { defer close(done); api.ServeHTTP(httptest.NewRecorder(), req) }()
			cancel()
			select {
			case <-done:
			case <-time.After(250 * time.Millisecond):
				t.Fatal("canceled renewal retained work behind the inventory lock")
			}
		})
	}
}

func TestIsolatedKubernetesTokenReviewAllowsPeerReaders(t *testing.T) {
	api, _, token, _ := testFixtureLeaseAPI(t)
	file, err := os.OpenFile(filepath.Join(api.objects, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"spec": map[string]any{"token": token}})
	req := httptest.NewRequest("POST", "/apis/authentication.k8s.io/v1/tokenreviews", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+api.admin)
	done := make(chan struct{})
	defer func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); _ = file.Close(); <-done }()
	response := httptest.NewRecorder()
	go func() { defer close(done); api.ServeHTTP(response, req) }()
	select {
	case <-done:
		if response.Code != 200 {
			t.Fatal("native TokenReview read rejected", response.Code)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("read-only TokenReview queued behind an inventory reader")
	}
}

func TestIsolatedKubernetesLeaseWritesProgressWithConcurrentReaders(t *testing.T) {
	api, _, token, invoke := testFixtureLeaseAPI(t)
	const endpoint = "/apis/coordination.k8s.io/v1/namespaces/test-video-cloud/leases/identity-original"
	start := make(chan struct{})
	failures := make(chan int, 8)
	var readers sync.WaitGroup
	for i := 0; i < 8; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			<-start
			for j := 0; j < 12; j++ {
				if response := invoke("GET", endpoint, nil); response.Code != 200 {
					failures <- response.Code
					return
				}
			}
		}()
	}
	defer readers.Wait()
	close(start)
	for i := 0; i < 3; i++ {
		original := testFixtureLeaseBody(t, invoke)
		raw, _ := json.Marshal(original)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req := httptest.NewRequest("PUT", endpoint, bytes.NewReader(raw)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		api.ServeHTTP(response, req)
		cancel()
		if response.Code != 200 {
			t.Fatal("original renewal write starved or lost its CAS", response.Code)
		}
	}
	readers.Wait()
	select {
	case code := <-failures:
		t.Fatal("peer original renewal read failed", code)
	default:
	}
}
