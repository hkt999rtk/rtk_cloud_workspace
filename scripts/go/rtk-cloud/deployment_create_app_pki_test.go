package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCreateAppPKIFinalIssuer(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, p, _, rt, service, roots, issuers, _ := createApplicationFinalizeFixture(t, env)
			p.AppRoutingMode = "internal-service"
			makeIsolatedTestSecretStore(t, env)
			root, err := filepath.Abs("../../..")
			if err != nil {
				t.Fatal(err)
			}
			maintained, err := resolveDeploymentConfig(root, env, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := qualifyCreateAppPKI(maintained, p); err != nil {
				t.Fatal(err)
			}
			cfg.Values["CERT_ISSUER_APP_PKI_ENABLED"] = "true"
			if err := qualifyCreateAppPKI(cfg, p); err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{"false", ""} {
				cfg.Values["CERT_ISSUER_APP_PKI_ENABLED"] = bad
				if qualifyCreateAppPKI(cfg, p) == nil {
					t.Fatal("accepted disabled App PKI")
				}
			}
			cfg.Values["CERT_ISSUER_APP_PKI_ENABLED"] = "true"
			wrong := p
			wrong.Stack = "video-cloud-other"
			if qualifyCreateAppPKI(cfg, wrong) == nil {
				t.Fatal("foreign stack")
			}
			wrong = p
			wrong.Domains = []environmentCreateIssuerPolicy{findEnvironmentCreateDomainPolicy(p, "service"), findEnvironmentCreateDomainPolicy(p, "app")}
			wrong.Domains[0].ServiceClientIDs = []string{"service:factory-enroll"}
			if qualifyCreateAppPKI(cfg, wrong) == nil {
				t.Fatal("missing Account Manager authorization")
			}
			wrong.Domains[0] = findEnvironmentCreateDomainPolicy(p, "service")
			wrong.Domains[0].ServerDNSNames = []string{"certissuer.video-cloud-other-video-cloud.svc"}
			if qualifyCreateAppPKI(cfg, wrong) == nil {
				t.Fatal("foreign issuer DNS")
			}
			roots["service"], issuers["service"] = service.Root, service.Intermediate
			base, err := renderEnvironmentCreateManagedServiceDefinitions(t.Context(), cfg, p, rt, service)
			if err != nil {
				t.Fatal(err)
			}
			final, err := configureEnvironmentCreateFinalIssuer(p, roots, issuers, base)
			if err != nil {
				t.Fatal(err)
			}
			validate := func(d []deploymentplan.Definition) error {
				return validateCreateAppIssuer(p, issuers["app"].Reference, d)
			}
			if err := validate(final); err != nil {
				t.Fatal(err)
			}
			if validate(base) == nil || validate(nil) == nil || validate(append(final, final...)) == nil {
				t.Fatal("accepted enrollment, missing or duplicate issuer")
			}
			obj := createRecipeObject(t, final, "Deployment/"+p.Stack+"-video-cloud/certissuer")
			c := mqttFoundationPrimary(obj)
			fields, err := environmentPKINamedFields(c["env"])
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range map[string]string{
				"CERT_ISSUER_CREATE_SERVICE_ENROLLMENT_ONLY": "true",
				"CERT_ISSUER_APP_PKI_ENABLED":                "false",
				"CERT_ISSUER_APP_SIGNER_PROVIDER":            "local",
				"CERT_ISSUER_APP_OPENBAO_PKI_ROLE":           "service",
				"CERT_ISSUER_APP_OPENBAO_PKI_MOUNT":          issuers["service"].Reference,
				"CERT_ISSUER_APP_CLIENT_CN_PATTERN":          "^service:.*$",
				"CERT_ISSUER_SERVICE_CLIENT_PKI_ENABLED":     "false",
			} {
				f := fields[key]
				orig := f["value"]
				f["value"] = value
				if err := validate(final); err == nil || !strings.Contains(err.Error(), key) {
					t.Fatal(key, err)
				}
				f["value"] = orig
			}
			f := fields["CERT_ISSUER_APP_PKI_ENABLED"]
			f["valueFrom"] = deploymentplan.Object{}
			if validate(final) == nil {
				t.Fatal("accepted indirect flag")
			}
			delete(f, "valueFrom")
			c["env"] = append(certIssuerObjectList(c["env"]), f)
			if validate(final) == nil {
				t.Fatal("accepted duplicate flag")
			}
		})
	}
}

const appProbeKubectl = `
set -eu
test "$1" = --kubeconfig && test "$(cat "$2")" = "frozen-$PROBE_ENV" || exit 8
printf '%s' "$2" > "$RTK_CHECK_CALLS.path"
case "$*" in *"video-cloud-$PROBE_ENV-account-manager "*) ;; *) exit 9 ;; esac
case "$*" in
 *"get pods"*) echo '{"items":[{"metadata":{"name":"am-1"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]}}]}' ;;
 *"APP_CERT_ISSUER_SOCKET"*) printf '%s' "$PROBE_SOCKET" ;;
 *"exec -i am-1 -c app -- perl - certissuer.video-cloud-$PROBE_ENV-video-cloud.svc:18445")
    script="$(cat)"
    case "$script" in *"POST /v1/certificates/app/issue HTTP/1.1"*"Content-Length: 2"*"\\r\\n\\r\\n{}"*) ;; *) exit 10 ;; esac
    if test -n "$PROBE_FAILURE"; then echo "$PROBE_FAILURE" >&2; exit 1; fi
    printf '%s' "$PROBE_REPLY" ;;
 *) exit 11 ;;
esac
`

func TestCreateAppMTLSOriginalIdentity(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_DEPLOY_CHECKER_ROOT", root)
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, _, _, _ := applicationResumeFixture(t, env)
			cfg := deploymentConfig{Environment: env, Workspace: t.TempDir(), Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + env}}
			rt := environmentCreateBootstrapRuntime{Execution: e, Backend: environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("frozen-" + env)}}
			t.Setenv("PROBE_ENV", env)
			t.Setenv("PROBE_SOCKET", "/run/account-pki/private/controller.sock")
			calls := deploymentRuntimeTestKubectl(t, appProbeKubectl)
			const stage = "managed-complete-issuer"
			const key = "kubernetes/" + stage
			incomplete := func() {
				t.Helper()
				if err := verifyCreateAppMTLS(t.Context(), cfg, rt); err == nil || !strings.Contains(err.Error(), "managed-complete-issuer") {
					t.Fatal("premature probe", err)
				}
				if _, err := os.Stat(calls); !os.IsNotExist(err) {
					t.Fatal("called kubectl before stage completion")
				}
			}
			incomplete()
			if err := e.BeginEntry(key, stage, []byte(`{"fixture":"intent"}`), time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			incomplete()
			if err := e.RecordReceipt(key, []byte(`{"fixture":"accepted"}`)); err != nil {
				t.Fatal(err)
			}
			incomplete()
			if err := e.CompleteEntry(key, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			before := deploymentplan.Digest(e.Journal)
			foreign := rt
			foreign.Backend.Store.Environment = "other"
			if verifyCreateAppMTLS(t.Context(), cfg, foreign) == nil {
				t.Fatal("foreign store")
			}
			if _, err := os.Stat(calls); !os.IsNotExist(err) {
				t.Fatal("foreign probe was started")
			}
			for _, tc := range []struct {
				name                          string
				status                        int
				body, transport, code, detail string
			}{
				{"validation", 400, `{"error":{"code":"user_id_required"}}`, "", "", ""},
				{"registry", 403, "registry-only issuance route denied\n", "", "APP_ROUTE_DISABLED", "HTTP 403 code=registry_only_issuance_route_denied"},
				{"management", 403, "management route denied\n", "", "MANAGEMENT_ROUTE_DENIED", "HTTP 403 code=management_route_denied"},
				{"caller", 403, `{"error":{"code":"client_denied","message":"secret-sentinel"}}`, "", "AUTH_REJECTED", "HTTP 403 code=client_denied"},
				{"unauthorized", 401, "secret-sentinel", "", "AUTH_REJECTED", "HTTP 401"},
				{"unavailable", 503, `{"error":{"code":"issuer_unavailable"}}`, "", "UPSTREAM_UNAVAILABLE", "HTTP 503 code=issuer_unavailable"},
				{"other400", 400, `{"error":{"code":"invalid_csr"}}`, "", "VALIDATION_CONTRACT_MISMATCH", "HTTP 400 code=invalid_csr"},
				{"unexpected", 200, `{"error":{"code":"user_id_required"}}`, "", "VALIDATION_CONTRACT_MISMATCH", "HTTP 200"},
				{"truncated", 503, "", "", "RESPONSE_INVALID", "HTTP 503"},
				{"timeout", 0, "", "CERTISSUER_SOCKET_TIMEOUT", "PROBE_TIMEOUT", "at socket"},
				{"kubernetes", 0, "", "Forbidden secret-sentinel", "K8S_FORBIDDEN", ""},
				{"unsafeCode", 403, `{"error":{"code":"secret-sentinel redacted"}}`, "", "AUTH_REJECTED", "HTTP 403"},
				{"malformed", 400, "secret-sentinel", "", "RESPONSE_JSON_INVALID", "HTTP 400"},
				{"tls", 0, "", "CERTISSUER_TLS_HANDSHAKE_FAILED secret-sentinel", "TLS_HANDSHAKE_FAILED", ""},
				{"socket", 0, "", "", "CONFIG_INVALID", ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Setenv("PROBE_FAILURE", tc.transport)
					if tc.name == "socket" {
						t.Setenv("PROBE_SOCKET", "")
					}
					t.Setenv("PROBE_REPLY", fmt.Sprintf("HTTP/1.1 %d Response\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", tc.status, len(tc.body), tc.body))
					if tc.name == "truncated" {
						t.Setenv("PROBE_REPLY", "HTTP/1.1 503 Response\r\nTransfer-Encoding: chunked\r\n\r\nff\r\nshort")
					}
					if tc.name == "registry" {
						t.Setenv("PROBE_REPLY", "HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain\r\n\r\n"+tc.body)
					}
					calls := deploymentRuntimeTestKubectl(t, appProbeKubectl)
					err := verifyCreateAppMTLS(t.Context(), cfg, rt)
					if tc.code == "" {
						if err != nil {
							t.Fatal(err)
						}
					} else {
						var b *deploymentplan.Blocker
						if !errors.As(err, &b) || b.Code != tc.code || !strings.Contains(b.Cause, tc.detail) || strings.Contains(err.Error(), "secret-sentinel") {
							t.Fatalf("unexpected diagnostic %v", err)
						}
						var report unifiedDeploymentReport
						_ = emitEnvironmentCreateFailure(io.Discard, io.Discard, unifiedDeploymentOptions{}, &report, err)
						if len(report.Gates) != 1 || report.Gates[0].HTTPStatus != tc.status || report.Gates[0].Cause != b.Cause {
							t.Fatalf("lost diagnostic %+v", report.Gates)
						}
					}
					count := 3
					if tc.name == "socket" {
						count = 2
					}
					if deploymentRuntimeCallCount(t, calls) != count {
						t.Fatal("unexpected kubectl call count")
					}
					path, err := os.ReadFile(calls + ".path")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(string(path)); !os.IsNotExist(err) {
						t.Fatal("probe retained temporary identity")
					}
				})
			}
			if before != deploymentplan.Digest(e.Journal) {
				t.Fatal("probe changed journal")
			}
		})
	}
}
