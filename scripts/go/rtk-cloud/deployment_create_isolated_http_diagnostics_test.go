package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestIsolatedAccountHTTPFailureDiagnosticsPreserveNativeResponse(t *testing.T) {
	const privateResponse = `{"error":"bootstrap finalization denied","private":"PRIVATE_RESPONSE_SENTINEL"}`
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("X-Native-Reply", "original-first")
		w.Header().Add("X-Native-Reply", "original-second")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, privateResponse)
	}))
	t.Cleanup(upstream.Close)
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil {
		t.Fatal("private diagnostic root unavailable")
	}
	directory := filepath.Join(root, "account-http")
	proxy := isolatedAccountHTTPProxy(t, func(context.Context) (string, error) { return upstream.URL, nil }, directory)
	request, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/pki/bootstrap/finalize?private=PRIVATE_QUERY_SENTINEL", strings.NewReader("PRIVATE_REQUEST_SENTINEL"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer PRIVATE_AUTHORIZATION_SENTINEL")
	response, err := proxy.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusForbidden || string(actual) != privateResponse || response.Header.Get("Content-Type") != "application/json" || strings.Join(response.Header.Values("X-Native-Reply"), ",") != "original-first,original-second" || requests.Load() != 1 {
		t.Fatal("diagnostic capture changed native response or replayed request", err)
	}
	files, err := filepath.Glob(filepath.Join(directory, "*.log"))
	if err != nil || len(files) != 1 {
		t.Fatal("actual native failure response was not privately retained", err)
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("HTTP diagnostic directory is not private", err)
	}
	info, err = os.Lstat(files[0])
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatal("HTTP diagnostic response is not private", err)
	}
	diagnostic, err := os.ReadFile(files[0])
	if err != nil || !bytes.Contains(diagnostic, []byte(privateResponse)) || !bytes.Contains(diagnostic, []byte("403")) {
		t.Fatal("private log lacks actual upstream status/body", err)
	}
	for _, sentinel := range []string{"PRIVATE_QUERY_SENTINEL", "PRIVATE_REQUEST_SENTINEL", "PRIVATE_AUTHORIZATION_SENTINEL"} {
		if bytes.Contains(diagnostic, []byte(sentinel)) {
			t.Fatal("request credentials entered private response diagnostics")
		}
	}
	retained := t.TempDir()
	if os.Chmod(retained, 0700) != nil {
		t.Fatal("private retention root unavailable")
	}
	(&isolatedMigrationController{root: root}).retainNativeDiagnostics(t, retained)
	copies, err := filepath.Glob(filepath.Join(retained, "native-diagnostic-*.log"))
	if err != nil || len(copies) != 1 {
		t.Fatal("whole-flow retention omitted native HTTP diagnostic", err)
	}
	copied, err := os.ReadFile(copies[0])
	copiedInfo, statErr := os.Lstat(copies[0])
	if err != nil || statErr != nil || !bytes.Equal(copied, diagnostic) || copiedInfo.Mode().Perm() != 0600 {
		t.Fatal("retention changed or exposed original HTTP diagnostic", err, statErr)
	}
	// The successful-flow path retains recovered errors without collecting any
	// unrelated native data, even after the temporary source has disappeared.
	if err := os.WriteFile(filepath.Join(root, "unrelated-native.log"), []byte("UNRELATED_PRIVATE_SENTINEL"), 0600); err != nil {
		t.Fatal(err)
	}
	successEvidence := t.TempDir()
	if os.Chmod(successEvidence, 0700) != nil {
		t.Fatal("private success evidence unavailable")
	}
	(&isolatedMigrationController{root: root}).retainAccountHTTPDiagnostics(t, successEvidence)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	kept, err := filepath.Glob(filepath.Join(successEvidence, "*"))
	if err != nil || len(kept) != 1 || !strings.HasPrefix(filepath.Base(kept[0]), "native-account-http-response-") {
		t.Fatal("successful flow did not retain only native HTTP failure", err)
	}
	actualCopy, err := os.ReadFile(kept[0])
	keptInfo, statErr := os.Lstat(kept[0])
	if err != nil || statErr != nil || !bytes.Equal(actualCopy, diagnostic) || keptInfo.Mode().Perm() != 0600 || bytes.Contains(actualCopy, []byte("UNRELATED_PRIVATE_SENTINEL")) {
		t.Fatal("successful flow lost or exposed private HTTP evidence", err, statErr)
	}
}

func TestIsolatedAccountHTTPFailureDiagnosticsBoundOnlyThePrivateCopy(t *testing.T) {
	body := bytes.Repeat([]byte("actual-native-body-"), 12000)
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Native-Reply", "complete-large-body")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(body)
	}))
	t.Cleanup(upstream.Close)
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal("private diagnostic root unavailable", err)
	}
	directory := filepath.Join(root, "account-http")
	proxy := isolatedAccountHTTPProxy(t, func(context.Context) (string, error) { return upstream.URL, nil }, directory)
	response, err := proxy.Client().Get(proxy.URL + "/v1/pki/bootstrap/finalize")
	if err != nil {
		t.Fatal(err)
	}
	actual, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusForbidden || !bytes.Equal(actual, body) || response.Header.Get("X-Native-Reply") != "complete-large-body" || requests.Load() != 1 {
		t.Fatal("bounded diagnostics truncated or replayed actual native response", err)
	}
	files, err := filepath.Glob(filepath.Join(directory, "*.log"))
	if err != nil || len(files) != 1 {
		t.Fatal("bounded failure diagnostic unavailable", err)
	}
	diagnostic, err := os.ReadFile(files[0])
	if err != nil || len(diagnostic) > 70<<10 || !bytes.Contains(diagnostic, body[:64<<10]) || !bytes.Contains(diagnostic, []byte("truncated=true")) {
		t.Fatal("diagnostic did not retain only bounded actual response prefix", err)
	}
}

func TestIsolatedAccountHTTPDiagnosticsSkipSuccessfulAndUnrelatedResponses(t *testing.T) {
	for _, tc := range []struct {
		path   string
		status int
	}{{"/v1/health", http.StatusOK}, {"/v1/pki/bootstrap/finalize", http.StatusCreated}, {"/other", http.StatusForbidden}} {
		t.Run(tc.path+"/"+http.StatusText(tc.status), func(t *testing.T) {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "original native body")
			}))
			t.Cleanup(upstream.Close)
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal("private diagnostic root unavailable", err)
			}
			directory := filepath.Join(root, "account-http")
			proxy := isolatedAccountHTTPProxy(t, func(context.Context) (string, error) { return upstream.URL, nil }, directory)
			response, err := proxy.Client().Get(proxy.URL + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			actual, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != tc.status || string(actual) != "original native body" || requests.Load() != 1 {
				t.Fatal("uncaptured response changed", err)
			}
			files, err := filepath.Glob(filepath.Join(directory, "*.log"))
			if err != nil || len(files) != 0 {
				t.Fatal("successful or unrelated response produced diagnostics", err)
			}
		})
	}
}

func TestIsolatedAccountHTTPBridgeFailureDoesNotReplay(t *testing.T) {
	for _, scenario := range []string{"endpoint-unavailable", "transport-unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			var resolutions atomic.Int32
			closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected upstream request") }))
			origin := closed.URL
			closed.Close()
			proxy := isolatedAccountHTTPProxy(t, func(context.Context) (string, error) {
				resolutions.Add(1)
				if scenario == "endpoint-unavailable" {
					return "", errors.New("synthetic private endpoint failure")
				}
				return origin, nil
			}, filepath.Join(root, "account-http"))
			response, err := proxy.Client().Post(proxy.URL+"/v1/pki/operations/test/import", "application/json", strings.NewReader("private test request"))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != http.StatusBadGateway || resolutions.Load() != 1 {
				t.Fatal("failure was replayed or status changed", err)
			}
			if scenario == "endpoint-unavailable" && string(body) != "native Account transport unavailable\n" {
				t.Fatal("incorrect pre-dispatch failure")
			}
			if scenario == "transport-unavailable" && string(body) != "native Account response unavailable\n" {
				t.Fatal("incorrect transport failure")
			}
		})
	}
}
