package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestPKIDoctorBeforeCompile(t *testing.T) {
	for _, tc := range []struct {
		env      string
		args     []string
		want     int
		maintain bool
	}{
		{"dev", []string{"--maintain-crls"}, 1, true},
		{"dev", []string{"--read-only"}, 1, false},
		{"dev", nil, 1, false},
		{"staging", nil, 1, false},
		{"staging", []string{"--maintain-crls"}, 1, true},
		{"staging", []string{"--read-only"}, 1, false},
		{"prod", nil, 0, false},
	} {
		_, deps, _ := unifiedCLIProfile(t, tc.env)
		invoked, compiled, invalidated := 0, 0, false
		deps.InvalidateProof = func(deploymentConfig) (string, error) { invalidated = true; return "generation", nil }
		deps.PrepareCRLs = func(context.Context, maintenanceRuntime, time.Duration, io.Writer) error {
			t.Fatal("unexpected signing")
			return nil
		}
		deps.CheckPKI = func(ctx context.Context, cfg deploymentConfig, out io.Writer, prepare upgradeCRLPreparation) error {
			invoked++
			if !invalidated || (prepare != nil) != tc.maintain {
				t.Fatal("stale proof or incorrect maintenance mode")
			}
			return errors.New("ota [LEASE_MISSING]")
		}
		deps.Compile = func(context.Context, deploymentConfig, string) (*compiledEnvironmentDeployment, error) {
			compiled++
			return nil, errors.New("stop fixture")
		}
		var output bytes.Buffer
		err := runUnifiedEnvironmentDeploymentWithDependencies(t.Context(), "preflight", append([]string{"--environment", tc.env}, tc.args...), &output, &output, deps)
		if err == nil || invoked != tc.want || compiled != 1-tc.want || tc.want == 1 && (!strings.Contains(output.String(), "deployment.pki.doctor") || !strings.Contains(output.String(), "NO-GO")) {
			t.Fatalf("%v %s", tc, output.String())
		}
	}
}

func TestPKIDoctorAuditsAndFences(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		repair, sealed, drift, fail bool
		want                        string
	}{
		{"inspection", false, false, false, false, "status check"},
		{"maintenance", true, false, false, false, "status once check"},
		{"sealed", true, true, false, false, "status"},
		{"changed", true, false, true, false, ""},
		{"failed", true, false, false, true, "status once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type M = deploymentplan.Object
			var calls []string
			r := &maintenanceRuntime{cfg: deploymentConfig{Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}}
			r.readOverride = func(ctx context.Context, id string) (M, error) {
				if strings.HasPrefix(id, "StatefulSet/") {
					return M{"metadata": M{"name": "openbao", "uid": "s"}}, nil
				}
				return M{"metadata": M{"uid": "p", "resourceVersion": "1", "ownerReferences": []any{M{"name": "openbao", "uid": "s", "controller": !tc.drift, "kind": "StatefulSet"}}}}, nil
			}
			r.commandOverride = func(ctx context.Context, in []byte, args ...string) ([]byte, error) {
				if slices.Contains(args, "status") {
					calls = append(calls, "status")
					return json.Marshal(M{"initialized": true, "sealed": tc.sealed})
				}
				if string(in) != devOpenBaoAudit {
					t.Fatal("unexpected audit command")
				}
				calls = append(calls, args[len(args)-1])
				if tc.fail {
					return nil, errors.New("sensitive")
				}
				return nil, nil
			}
			err := r.doctorOpenBao(t.Context(), tc.repair)
			if (err != nil) != (tc.sealed || tc.drift || tc.fail) || strings.Join(calls, " ") != tc.want || err != nil && strings.Contains(err.Error(), "sensitive") {
				t.Fatal(calls, err)
			}
		})
	}
}

func TestPKIDoctorAggregatesIndependentOwners(t *testing.T) {
	type M = deploymentplan.Object
	now := time.Now().UTC()
	ns := "video-cloud-dev-video-cloud"
	generation := strings.Repeat("a", 64)
	root := strings.Repeat("b", 64)
	r := &maintenanceRuntime{cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_LEASE_DURATION": "30s", "OTA_SERVICE_REGISTRATION_ENABLED": "true", "WEBRTC_SERVICE_REGISTRATION_ENABLED": "true", "VIDEO_STORAGE_SERVICE_REGISTRATION_ENABLED": "true"}}}
	binding := &environmentCustodyBinding{Generation: generation, ServiceRootSHA256: root}
	sources := map[string]M{}
	inv := doctorInventory{generation: generation, now: now, leaseDate: now, leases: map[string]M{}}
	for _, name := range registrationRenewalWorkloads(r.cfg.Values) {
		prefix := "dev/" + generation + "/" + name
		uid := "pod-" + name
		path := "/state/client.json"
		o := environmentCustodyOwnerBinding{ID: name, Namespace: ns, ServiceAccount: name, Clients: []environmentCustodyClientBinding{{Subject: "service:" + name, StatePath: path}}}
		binding.Owners = append(binding.Owners, o)
		container := M{"name": "app", "env": environmentCreateEnv(map[string]string{"PKI_STATE_RECORD_PREFIX": prefix, "PKI_STATE_OPENBAO_ROLE": environmentCustodyRoleName(prefix)})}
		spec := M{"serviceAccountName": name, "containers": []any{container}}
		sources[ns+"/"+name] = spec
		inv.pods = append(inv.pods, M{"metadata": M{"namespace": ns, "name": name, "uid": uid}, "spec": spec, "status": M{"phase": "Running", "containerStatuses": []any{M{"name": "app", "ready": true}}}})
		inv.leases["Lease/"+ns+"/"+environmentCustodyLeaseName(prefix, path)] = M{"spec": M{"holderIdentity": uid + ":holder", "leaseDurationSeconds": float64(30), "renewTime": now.Format(time.RFC3339Nano)}}
	}
	failing := false
	r.commandOverride = func(ctx context.Context, in []byte, args ...string) ([]byte, error) {
		if slices.Contains(args, doctorRenewalProbe) {
			if failing && slices.Contains(args, "video-cloud-otaservice") {
				return nil, errors.New("private transport error")
			}
			return nil, nil
		}
		var batch environmentCustodyAdmissionBatch
		if !slices.Contains(args, doctorAdmissionProbe) || json.Unmarshal([]byte(args[len(args)-1]), &batch) != nil || !batch.ValidUntil.Equal(now.Add(time.Hour)) || len(batch.Records) != 1 {
			t.Error("incorrect native inspection")
			return nil, errors.New("unexpected command")
		}
		if failing && slices.Contains(args, "video-cloud-videostorage") {
			return []byte("[]"), nil
		}
		return json.Marshal([]environmentCustodyPublicState{{Subject: batch.Records[0].Subject, RootSHA256: root, Fingerprint: root, PublicKeySHA256: root, StateSHA256: root}})
	}
	check := func(ctx context.Context) error {
		return r.inspectDoctorOwners(ctx, inv, binding, sources, "", now.Add(time.Hour), io.Discard)
	}
	if err := check(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A client behind the cluster must not reject every fresh renewal.
	inv.now = now.Add(-4 * time.Second)
	if err := check(t.Context()); err != nil {
		t.Fatalf("local clock four seconds behind: %v", err)
	}
	// A fast client would see every current owner as already expired.
	inv.now = now.Add(35 * time.Second)
	if err := check(t.Context()); err != nil {
		t.Fatalf("fast local clock: %v", err)
	}
	k := "Lease/" + ns + "/" + environmentCustodyLeaseName("dev/"+generation+"/video-cloud-webrtcservice", "/state/client.json")
	spec := deploymentplan.Map(inv.leases[k]["spec"])
	for _, tc := range []struct {
		name   string
		offset time.Duration
		ok     bool
	}{
		{"covers last full second", -29 * time.Second, true},
		{"expires during sampled second", -29*time.Second - time.Nanosecond, false},
		{"exactly expired", -30 * time.Second, false},
		{"genuinely stale", -32 * time.Second, false},
		{"future within skew", 4 * time.Second, true},
		{"future boundary", 10 * time.Second, true},
		{"future outside tolerance", 10*time.Second + time.Nanosecond, false},
	} {
		// A slow local clock would accept the expired samples.
		inv.now = now.Add(-4 * time.Second)
		spec["renewTime"] = now.Add(tc.offset).Format(time.RFC3339Nano)
		err := check(t.Context())
		if (err == nil) != tc.ok || err != nil && !strings.Contains(err.Error(), "LEASE_STALE_OR_INVALID") {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	inv.now = now
	spec["renewTime"] = "malformed"
	if e := check(t.Context()); e == nil || !strings.Contains(e.Error(), "LEASE_STALE_OR_INVALID") {
		t.Fatal(e)
	}
	spec["renewTime"] = now.Format(time.RFC3339Nano)
	spec["leaseDurationSeconds"] = float64(31)
	if e := check(t.Context()); e == nil || !strings.Contains(e.Error(), "LEASE_STALE_OR_INVALID") {
		t.Fatal(e)
	}
	spec["leaseDurationSeconds"] = float64(30)
	failing = true
	spec["renewTime"] = now.Add(-30 * time.Second).Format(time.RFC3339Nano)
	err := check(t.Context())
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	for _, want := range []string{"otaservice step=certissuer", "RENEWAL_TLS_UNREACHABLE", "videostorage step=openbao", "CREDENTIAL_ADMISSION_FAILED", "webrtcservice step=lease", "LEASE_STALE_OR_INVALID"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatal(want, err)
		}
	}
	failing = false
	spec["renewTime"] = now.Add(4 * time.Second).Format(time.RFC3339Nano)
	spec["holderIdentity"] = "wrong:holder"
	if err = check(t.Context()); err == nil || !strings.Contains(err.Error(), "LEASE_HOLDER_MISMATCH") {
		t.Fatal(err)
	}
	delete(inv.leases, k)
	if err = check(t.Context()); err == nil || !strings.Contains(err.Error(), "LEASE_MISSING") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(check(ctx), context.Canceled) {
		t.Fatal("canceled inspection passed")
	}
}

func TestPKIDoctorCredentialDiagnostics(t *testing.T) {
	batch := environmentCustodyAdmissionBatch{Records: []environmentCustodyAdmissionRecord{{Subject: "service:ota"}}}
	hash := strings.Repeat("c", 64)
	response := func(code, issuer string) []byte {
		body, _ := json.Marshal([]map[string]string{{"subject": "service:ota", "code": code, "issuer": issuer}})
		return append([]byte(doctorV1), body...)
	}
	for _, tc := range []struct {
		code, issuer string
		pass, wait   bool
	}{
		{"OK", hash, true, false}, {"CERT_WINDOW_SHORT", hash, false, true}, {"CERT_EXPIRED", "", false, false},
		{"REGISTRY_ADMISSION_DENIED", hash, false, false}, {"CUSTODY_READ_FAILED", "", false, false},
		{"OK", "", false, false}, {"OK", "secret", false, false}, {"unknown-private", hash, false, false},
	} {
		raw := response(tc.code, tc.issuer)
		err, short := decodeDoctorDiagnosis(raw, batch, "ota")
		if (err == nil) != tc.pass || short != tc.wait || err != nil && (strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "unknown-private")) {
			t.Fatal(tc, err)
		}
		if _, err := decodeCustodyAdmission(raw[len(doctorV1):], batch); err == nil {
			t.Fatal("diagnostic approved as deployment evidence")
		}
	}
	batch.Records[0].Domain = "service"
	if err, wait := decodeDoctorDiagnosis(response("CERT_WINDOW_SHORT", hash), batch, "ota"); err == nil || wait {
		t.Fatal("unqualified server renewal")
	}
	for _, raw := range []string{doctorV1 + "[]", doctorV1 + "null", doctorV1 + "[{}]", "{}"} {
		if err, _ := decodeDoctorDiagnosis([]byte(raw), batch, "ota"); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestPKIDoctorOneOwnerCycle(t *testing.T) {
	short := &doctorShortWindow{"ota", errors.New("CERT_WINDOW_SHORT")}
	for _, tc := range []struct {
		name                         string
		diagnostic, waitErr, readErr error
		waits, checks                int
		pass                         bool
	}{
		{"healthy replacement", errors.Join(short), nil, nil, 1, 1, true},
		{"unchanged", errors.Join(short), nil, short, 1, 1, false},
		{"timeout", errors.Join(short), context.DeadlineExceeded, nil, 1, 0, false},
		{"other failures", errors.Join(short, errors.New("route failed")), nil, nil, 0, 0, false},
		{"expired", errors.Join(errors.New("CERT_EXPIRED")), nil, nil, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waits, checks := 0, 0
			err := awaitDoctorRenewal(t.Context(), tc.diagnostic, io.Discard, func(ctx context.Context, d time.Duration) error {
				waits++
				if d != 80*time.Second {
					t.Fatal(d)
				}
				return tc.waitErr
			}, func(owners []string) error {
				checks++
				if !slices.Equal(owners, []string{"ota"}) {
					t.Fatal("incorrect targeted recheck")
				}
				return tc.readErr
			})
			if (err == nil) != tc.pass || waits != tc.waits || checks != tc.checks {
				t.Fatal(err, waits, checks)
			}
		})
	}
}

func TestPKIDoctorRejectsOtherTargets(t *testing.T) {
	for _, args := range [][]string{nil, {"--environment", "staging", "--execute"}, {"--environment", "prod"}, {"--environment", "dev", "--execute"}, {"--environment", "dev", "--timeout", "0s"}} {
		if runPKIDoctorCLI(args) == nil {
			t.Fatal(args)
		}
	}
	for _, env := range []string{"prod", "staging", "dev"} {
		cfg := deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao"}}
		if env == "dev" {
			cfg.Values["CLOUD_STACK_NAME"] = "wrong"
		}
		if checkEnvironmentPKI(t.Context(), cfg, io.Discard, nil) == nil {
			t.Fatal("accepted mismatched target")
		}
	}
}

func TestPKIDoctorPodScripts(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+content), 0700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// No external TLS or cluster calls. Simulate s_client returning a verified
	// peer followed by a timeout, a client challenge or a handshake failure.
	ca := write("timeout", `test "$1 $2 $3" = "5 openssl s_client"
echo 'BEGIN CERTIFICATE'
echo 'Verify return code: 0 (ok)'
echo "$ALERT"
exit "$RC"`)
	helper := write("inspect", `test "$PGOPTIONS" = "-c default_transaction_read_only=on"
test "$PKI_DATABASE_URL" = "fixture"
if test "$1" = "--deployment-capabilities"; then echo "$CAPS"; exit 0; fi
test "$2" = "batch"
echo "$1"`)
	run := func(script, uid, arg string, env ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-ec", script, "doctor", uid, "dev/gen/owner", arg)
		cmd.Env = append([]string{"PATH=" + dir + ":/bin:/usr/bin", "PKI_STATE_POD_UID=pod", "PKI_STATE_RECORD_PREFIX=dev/gen/owner", "PKI_REGISTRATION_RENEWAL_URL=https://certissuer.ns.svc:18445", "PKI_REGISTRATION_RENEWAL_TLS_CA=" + ca, "VIDEO_CLOUD_DB_DSN=fixture"}, env...)
		raw, err := cmd.CombinedOutput()
		return string(raw), err
	}
	for _, tc := range []struct {
		rc, alert string
		pass      bool
	}{
		{"0", "", true}, {"1", "alert certificate required", true}, {"1", "alert handshake failure", false}, {"124", "alert certificate required", false},
	} {
		if out, err := run(doctorRenewalProbe, "pod", "certissuer.ns.svc", "RC="+tc.rc, "ALERT="+tc.alert); (err == nil) != tc.pass || out != "" {
			t.Fatal(tc, out, err)
		}
	}
	if _, err := run(doctorRenewalProbe, "pod", "wrong.ns.svc", "RC=0", "ALERT="); err == nil {
		t.Fatal("wrong peer passed")
	}
	script := strings.ReplaceAll(doctorAdmissionProbe, "/app/serviceidentity-bootstrap", helper)
	for caps, want := range map[string]string{"[]": "inspect-admitted-batch\n", `["dev-pki-diagnostics-v1"]`: doctorV1 + "diagnose-admitted-batch\n"} {
		if out, err := run(script, "pod", "batch", "CAPS="+caps); err != nil || out != want {
			t.Fatal(out, err)
		}
	}
	if out, err := run(script, "changed", "batch", "CAPS=[]"); err == nil || out != "" {
		t.Fatal("changed pod accepted", out)
	}
	if out, err := run(strings.ReplaceAll(script, helper, helper+"-missing"), "pod", "batch"); err != nil || out != "NO_NATIVE_HELPER\n" {
		t.Fatal(out, err)
	}
}

func TestPKIDoctorPublishedServerAndSharedPod(t *testing.T) {
	for _, environment := range []string{"dev", "staging"} {
		t.Run(environment, func(t *testing.T) { checkPublishedServerAndSharedPod(t, environment) })
	}
}

func checkPublishedServerAndSharedPod(t *testing.T, environment string) {
	type M = deploymentplan.Object
	ns := "video-cloud-" + environment + "-video-cloud"
	now := time.Now().UTC()
	digest := strings.Repeat("a", 64)
	r := &maintenanceRuntime{cfg: deploymentConfig{Environment: environment, Values: map[string]string{"PKI_STATE_LEASE_DURATION": "30s"}}}
	binding := &environmentCustodyBinding{Generation: digest, ServiceRootSHA256: digest}
	for _, id := range []string{"video-cloud-api-app-pki", "video-cloud-api-pki", "mqtt-pki"} {
		t.Run(id, func(t *testing.T) {
			prefix := environment + "/" + digest + "/" + id
			sub := id + "." + ns + ".svc"
			domain := "service"
			if id == "mqtt-pki" {
				domain = "mqtt"
			}
			o := environmentCustodyOwnerBinding{ID: id, ServiceAccount: id, Namespace: ns, Servers: []environmentCustodyServerBinding{{Name: sub, Domain: domain, StatePath: "/state/server.json", DNSNames: sub}}}
			container := func(name string) M {
				return M{"name": name, "env": environmentCreateEnv(map[string]string{"PKI_STATE_RECORD_PREFIX": prefix, "PKI_STATE_OPENBAO_ROLE": environmentCustodyRoleName(prefix), "VIDEO_CLOUD_API_TLS_CERT_PATH": "/run/pki-server/tls.crt", "VIDEO_CLOUD_API_TLS_KEY_PATH": "/run/pki-server/tls.key"}), "volumeMounts": []any{M{"name": "pki-server", "mountPath": "/run/pki-server", "readOnly": true}}}
			}
			secret := M{"secretName": id + "-tls"}
			spec := M{"serviceAccountName": id, "volumes": []any{M{"name": "pki-server", "secret": secret}}, "containers": []any{container("app")}}
			status := M{"phase": "Running", "containerStatuses": []any{M{"name": "app", "ready": true}, M{"name": "mqtt", "ready": true}, M{"name": "pkibroker", "ready": true}}}
			pod := M{"metadata": M{"name": "owner", "namespace": ns, "uid": "pod1"}, "spec": spec, "status": status}
			lease := M{"leaseDurationSeconds": float64(30), "renewTime": now.Add(-time.Hour).Format(time.RFC3339Nano)}
			if domain == "mqtt" {
				spec["containers"] = []any{container("mqtt"), container("pkibroker")}
				lease["holderIdentity"] = "pod1:holder"
				lease["renewTime"] = now.Format(time.RFC3339Nano)
			}
			inv := doctorInventory{generation: digest, now: now, leaseDate: now, pods: []M{pod}, leases: map[string]M{"Lease/" + ns + "/" + environmentCustodyLeaseName(prefix, "/state/server.json"): {"spec": lease}}}
			failTLS := false
			probed := false
			r.commandOverride = func(ctx context.Context, in []byte, args ...string) ([]byte, error) {
				if slices.Contains(args, doctorServingProbe) {
					probed = true
					if failTLS || args[len(args)-1] != digest {
						return nil, errors.New("mismatch")
					}
					return nil, nil
				}
				if !slices.Contains(args, doctorAdmissionProbe) || domain == "mqtt" && !slices.Contains(args, "pkibroker") {
					t.Fatal("incorrect inspection target")
				}
				return json.Marshal([]environmentCustodyPublicState{{Subject: sub, RootSHA256: digest, Fingerprint: digest, PublicKeySHA256: digest, StateSHA256: digest}})
			}
			inspect := func() error {
				return r.doctorOwner(t.Context(), inv, binding, o, spec, digest, now.Add(time.Hour), false)
			}
			if e := inspect(); e != nil || probed != (domain == "service") {
				t.Fatal(e, probed)
			}
			if domain == "mqtt" {
				spec["containers"] = []any{container("pkibroker"), container("mqtt")}
				if e := inspect(); e != nil {
					t.Fatal(e)
				}
				other := deploymentplan.Clone(pod)
				other["metadata"] = M{"name": "other", "namespace": ns, "uid": "pod2"}
				inv.pods = append(inv.pods, other)
				if e := inspect(); e == nil || !strings.Contains(e.Error(), "AMBIGUOUS_RUNNING_OWNER") {
					t.Fatal(e)
				}
				return
			}
			failTLS = true
			if e := inspect(); e == nil || !strings.Contains(e.Error(), "SERVER_EXPORT_MISMATCH") {
				t.Fatal(e)
			}
			failTLS = false
			lease["renewTime"] = now.Add(11 * time.Second).Format(time.RFC3339Nano)
			if e := inspect(); e == nil || !strings.Contains(e.Error(), "EXPORT_LEASE_NOT_RELEASED") {
				t.Fatal(e)
			}
			lease["renewTime"] = now.Add(4 * time.Second).Format(time.RFC3339Nano)
			if e := inspect(); e != nil {
				t.Fatal(e)
			}
			lease["holderIdentity"] = "other:holder"
			if e := inspect(); e == nil || !strings.Contains(e.Error(), "EXPORT_LEASE_NOT_RELEASED") {
				t.Fatal(e)
			}
			delete(lease, "holderIdentity")
			secret["secretName"] = "unrelated"
			if e := inspect(); e == nil || !strings.Contains(e.Error(), "LEASE_HOLDER_MISMATCH") {
				t.Fatal(e)
			}
		})
	}
}

func TestPKIDoctorStopsAtSharedFailureAndPreservesReadOnlyMode(t *testing.T) {
	const issuer = "22222222-2222-4222-8222-222222222222"
	type M = deploymentplan.Object
	for _, tc := range []struct {
		mode, calls, failure string
	}{
		{"sealed", "status", "OPENBAO_SEALED"},
		{"audit", "status check", "AUDIT_VOLUME_OR_WRITER_UNHEALTHY"},
		{"registry", "status check registry", "CRL_INVENTORY_FAILED"},
		{"short", "status check registry deployments", "CRL_WINDOW_SHORT"},
		{"maintenance", "status once check prepare", "deployment.crl.preflight: maintenance stopped"},
		{"staging-maintenance", "status check prepare", "deployment.crl.preflight: maintenance stopped"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			env := "dev"
			if tc.mode == "staging-maintenance" {
				env = "staging"
			}
			stack := "video-cloud-" + env
			r := &maintenanceRuntime{cfg: deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": stack}}, store: makeIsolatedTestSecretStore(t, env)}
			r.readOverride = func(_ context.Context, id string) (M, error) {
				switch id {
				case "StatefulSet/" + stack + "-secrets/openbao":
					return M{"metadata": M{"name": "openbao", "uid": "s"}}, nil
				case "Pod/" + stack + "-secrets/openbao-0":
					return M{"metadata": M{"uid": "p", "resourceVersion": "1", "ownerReferences": []any{M{"name": "openbao", "uid": "s", "controller": true, "kind": "StatefulSet"}}}}, nil
				}
				t.Fatalf("unexpected read %s", id)
				return nil, nil
			}
			var calls []string
			r.commandOverride = func(_ context.Context, in []byte, args ...string) ([]byte, error) {
				switch {
				case slices.Contains(args, "status"):
					calls = append(calls, "status")
					return json.Marshal(M{"initialized": true, "sealed": tc.mode == "sealed"})
				case string(in) == devOpenBaoAudit:
					calls = append(calls, args[len(args)-1])
					if tc.mode != "audit" {
						return nil, nil
					}
				case slices.Contains(args, "crl-maintenance-read"):
					calls = append(calls, "registry")
					if tc.mode == "short" {
						return json.Marshal([]preflightCRLExpiry{{Issuer: issuer, NextUpdate: time.Now().Add(time.Minute), Digest: strings.Repeat("a", 64)}})
					}
				case args[0] == "get" && args[1] == "deployments":
					calls = append(calls, "deployments")
				default:
					t.Fatal("unexpected command")
				}
				return nil, errors.New("private-marker")
			}
			var prepare upgradeCRLPreparation
			if tc.mode == "maintenance" || tc.mode == "staging-maintenance" {
				prepare = func(context.Context, maintenanceRuntime, time.Duration, io.Writer) error {
					calls = append(calls, "prepare")
					return errors.New("maintenance stopped")
				}
			}
			var out bytes.Buffer
			err := r.runPKIDoctor(t.Context(), time.Hour, &out, prepare)
			if err == nil || !strings.Contains(err.Error(), tc.failure) || strings.Contains(err.Error()+out.String(), "private-marker") || strings.Contains(out.String(), "READY") || strings.Join(calls, " ") != tc.calls {
				t.Fatal(calls, err, out.String())
			}
			if tc.mode == "short" && (!strings.Contains(err.Error(), issuer) || !strings.Contains(err.Error(), "PKI_INVENTORY_UNAVAILABLE")) {
				t.Fatal("independent failure was lost", err)
			}
		})
	}
}

func TestPKIDoctorSnapshotRequiresBothInventories(t *testing.T) {
	stamp := time.Now().UTC().Truncate(time.Second).Add(4 * time.Second)
	backend := doctorClockFixture(t, http.StatusOK, stamp.Format(http.TimeFormat))
	for _, failure := range []string{"pods", "leases.coordination.k8s.io", "lease-clock", ""} {
		r := &maintenanceRuntime{backend: backend}
		if failure == "lease-clock" {
			r.backend.KubeconfigContent = nil
		}
		var reads []string
		r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
			kind := args[1]
			reads = append(reads, kind)
			if kind == failure {
				return []byte(`{"items":[]}`), nil
			}
			if kind == "pods" {
				return []byte(`{"items":[{"kind":"Pod"}]}`), nil
			}
			return []byte(`{"items":[{"kind":"Lease","metadata":{"namespace":"ns","name":"original"}}]}`), nil
		}
		inv, err := r.doctorSnapshot(t.Context(), "generation", true)
		if failure == "lease-clock" {
			if err == nil || !strings.Contains(err.Error(), "LEASE_CLOCK_UNAVAILABLE") || len(inv.pods) != 0 || len(inv.leases) != 0 {
				t.Fatal(err, inv)
			}
		} else if failure != "" {
			if err == nil || !strings.Contains(err.Error(), "step="+failure) || len(inv.pods) != 0 || reads[len(reads)-1] != failure {
				t.Fatal(failure, reads, err)
			}
		} else if err != nil || len(inv.pods) != 1 || inv.leases["Lease/ns/original"] == nil || inv.generation != "generation" || !inv.maintain || inv.now.IsZero() || !inv.leaseDate.Equal(stamp) {
			t.Fatal(inv, err)
		}
	}
}
