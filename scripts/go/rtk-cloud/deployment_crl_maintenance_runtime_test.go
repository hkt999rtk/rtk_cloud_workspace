package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"strings"
	"testing"
	"time"
)

type maintenanceTestLease struct{}

func (maintenanceTestLease) Check(ctx context.Context) error { return ctx.Err() }
func (maintenanceTestLease) Release(context.Context) error   { return nil }
func (maintenanceTestLease) Owner() deploymentplan.LeaseOwner {
	return deploymentplan.LeaseOwner{UID: "owned"}
}

type maintenanceRuntimeFixture struct {
	r                           *maintenanceRuntime
	item                        crlMaintenanceIssuer
	pod, controller, secret, cm deploymentplan.Object
	latest, installed           createRootCRLRecord
	public                      string
	identity                    []byte
	ack                         bool
	installs, patches           int
}

func maintenanceRuntimeTestFixture(t *testing.T) *maintenanceRuntimeFixture {
	t.Helper()
	item, key, now := maintenanceFixture(t, "staging", time.Now().UTC().Truncate(time.Second).Add(72*time.Hour))
	f := &maintenanceRuntimeFixture{item: item, latest: item.Snapshot.Prior, installed: item.Snapshot.Prior, public: item.Snapshot.Prior.PEM, ack: true}
	ca, _ := parseFirstCertificatePEM([]byte(item.Issuer.Certificate))
	leaf := &x509.Certificate{SerialNumber: big.NewInt(91), Subject: pkix.Name{CommonName: "service:actual-native-consumer"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	f.identity, _ = json.Marshal(map[string]any{"subject": "service:actual-native-consumer", "current": map[string]string{"certificate_chain_pem": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + item.Issuer.Certificate}})
	c := deploymentplan.Object{"name": "app", "env": []any{deploymentplan.Object{"name": "TEST_SERVER_CRL_MANIFEST", "value": "/trust/crls.json"}, deploymentplan.Object{"name": "TEST_CLIENT_IDENTITY_STATE", "value": "/state/client.json"}, deploymentplan.Object{"name": "TEST_CLIENT_CRL", "value": "/public/client.crl"}}, "volumeMounts": []any{deploymentplan.Object{"name": "trust", "mountPath": "/trust", "readOnly": true}, deploymentplan.Object{"name": "state", "mountPath": "/state"}, deploymentplan.Object{"name": "public", "mountPath": "/public", "readOnly": true}}}
	f.pod = deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "display-name-unrelated-abc", "namespace": "video-cloud-staging-video-cloud", "uid": "pod-owned", "labels": deploymentplan.Object{"app": "display-name-unrelated"}}, "spec": deploymentplan.Object{"containers": []any{c}, "volumes": []any{deploymentplan.Object{"name": "trust", "configMap": deploymentplan.Object{"name": "trust"}}, deploymentplan.Object{"name": "state", "persistentVolumeClaim": deploymentplan.Object{"claimName": "original-state"}}, deploymentplan.Object{"name": "public", "secret": deploymentplan.Object{"secretName": "original-public"}}}}, "status": deploymentplan.Object{"phase": "Running", "containerStatuses": []any{deploymentplan.Object{"name": "app", "ready": true}}}}
	f.controller = deploymentplan.Object{"spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "pki-controller", "env": []any{deploymentplan.Object{"name": "PKI_REQUIRED_CONSUMERS_SERVICE", "value": "actual-native-consumer"}}}}}}}}
	manifest, _ := json.Marshal([]any{map[string]any{"issuer": item.Issuer.Document, "state_path": "/state/root-crl.json"}})
	f.cm = deploymentplan.Object{"data": deploymentplan.Object{"crls.json": string(manifest)}}
	f.secret = deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "secret-original", "resourceVersion": "7"}, "data": deploymentplan.Object{"client.crl": base64.StdEncoding.EncodeToString([]byte(f.public)), "tls.key": "never-touch"}}
	f.r = &maintenanceRuntime{cfg: deploymentConfig{Environment: "staging", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-staging"}}, lease: maintenanceTestLease{}, trustBinary: []byte("synthetic pinned installer")}
	f.r.readOverride = func(_ context.Context, id string) (deploymentplan.Object, error) {
		switch {
		case strings.HasPrefix(id, "Pod/"):
			return f.pod, nil
		case strings.HasPrefix(id, "ConfigMap/"):
			return f.cm, nil
		case strings.HasPrefix(id, "Secret/"):
			return f.secret, nil
		case strings.HasSuffix(id, "/pki-controller"):
			return f.controller, nil
		}
		return nil, errors.New("unexpected resource " + id)
	}
	f.r.commandOverride = func(_ context.Context, input []byte, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "crl-writer-access"):
			return []byte("10001 10001 700 10001 10001 yes 10001\n"), nil
		case strings.Contains(joined, "get pods"):
			return json.Marshal(map[string]any{"items": []any{f.pod}})
		case strings.Contains(joined, "json_agg(document"):
			return json.Marshal([]any{item.Issuer.Document})
		case strings.Contains(joined, "json_build_object('prior'"):
			return json.Marshal(createRootCRLNativeSnapshot{Prior: f.latest, Bindings: item.Snapshot.Bindings})
		case strings.Contains(joined, "SELECT EXISTS"):
			if strings.Contains(joined, "pki_service_client_issuances") && (!strings.Contains(joined, "status='succeeded'") || !strings.Contains(joined, "fingerprint='")) {
				t.Fatal("consumer read must match the native succeeded issuance and DER fingerprint")
			}
			if strings.Contains(joined, "pki_crl_acknowledgments") && !f.ack {
				return []byte("f"), nil
			}
			return []byte("t"), nil
		case strings.HasSuffix(joined, "cat /state/client.json"):
			return f.identity, nil
		case strings.HasSuffix(joined, "cat /state/root-crl.json"):
			return json.Marshal(map[string]any{"issuer_fingerprint": item.Issuer.RootFingerprint, "crl": f.installed})
		case strings.HasSuffix(joined, "cat /public/client.crl"):
			return []byte(f.public), nil
		case strings.Contains(joined, `"$directory/pkitrust" apply-crl`):
			lines := strings.Split(string(input), "\n")
			if len(lines) != 4 {
				t.Fatal("native input not exactly binary+issuer+record")
			}
			raw, e := base64.StdEncoding.DecodeString(lines[2])
			if e != nil || json.Unmarshal(raw, &f.installed) != nil {
				t.Fatal("invalid signed input")
			}
			f.installs++
			return nil, nil
		case strings.Contains(joined, "patch secret original-public"):
			var patch []map[string]any
			if json.Unmarshal([]byte(args[len(args)-1]), &patch) != nil || len(patch) != 3 || patch[0]["value"] != "secret-original" || patch[1]["value"] != "7" || patch[2]["path"] != "/data/client.crl" {
				t.Fatal("public patch lacks exact-owner or single-key guard")
			}
			body, e := base64.StdEncoding.DecodeString(patch[2]["value"].(string))
			if e != nil {
				t.Fatal(e)
			}
			f.public = string(body)
			f.patches++
			return nil, nil
		}
		return nil, errors.New("unexpected native command")
	}
	return f
}

func TestCRLMaintenanceNativeDiscoveryInstallationAndRealACK(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	inventory, err := f.r.observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Consumers) != 1 || inventory.Consumers[0].ConsumerID != "actual-native-consumer" || len(inventory.Public) != 1 {
		t.Fatalf("incomplete actual consumer discovery: %+v", inventory)
	}
	records := map[string]createRootCRLRecord{f.item.Issuer.ID: f.latest}
	if err := f.r.converge(context.Background(), inventory, records); err != nil {
		t.Fatal(err)
	}
	if f.installs != 0 || f.patches != 0 {
		t.Fatalf("healthy native convergence: installs=%d patches=%d", f.installs, f.patches)
	}
	f.ack = false
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := f.r.converge(ctx, inventory, records); err == nil || !strings.Contains(err.Error(), "ACK") {
		t.Fatalf("missing actual ACK accepted: %v", err)
	}
	deploymentplan.Map(f.pod["metadata"])["uid"] = "replacement"
	if err := f.r.install(context.Background(), inventory.Consumers[0], f.item.Issuer, f.latest); err == nil {
		t.Fatal("foreign Pod accepted")
	}
}

func TestCRLMaintenancePublishedResumeChecksACKBeforeNativeReadback(t *testing.T) {
	for _, tc := range []struct {
		name, wantCode         string
		ack, stale, verifyOnly bool
		wantReads              int
	}{
		{name: "missing ACK", wantCode: "CRL_ACK_MISSING", wantReads: 1},
		{name: "ACK and stale loaded state", ack: true, stale: true, wantCode: "CRL_STATE_MISMATCH", wantReads: 2},
		{name: "ACK and verified state", ack: true, wantReads: 2},
		{name: "verify installed without ACK", verifyOnly: true, wantCode: "CRL_ACK_MISSING"},
		{name: "verify installed with stale state", verifyOnly: true, ack: true, stale: true, wantCode: "CRL_STATE_MISMATCH", wantReads: 1},
		{name: "verify installed with matching state", verifyOnly: true, ack: true, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := maintenanceRuntimeTestFixture(t)
			inventory, err := f.r.observe(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			issuer := f.item.Issuer.ID
			inventory.ResumeIssuers = map[string]bool{issuer: true}
			f.r.resumePublished = f.latest.Number
			f.r.verifyInstalled = tc.verifyOnly
			otherIssuer := "22222222-2222-4222-8222-222222222222"
			records := map[string]createRootCRLRecord{issuer: f.latest, otherIssuer: f.latest}
			original := f.r.commandOverride
			batches, cacheReads := 0, 0
			f.r.commandOverride = func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
				joined := strings.Join(args, " ")
				if tc.verifyOnly && (strings.Contains(joined, "patch ") || strings.Contains(joined, " apply-crl")) {
					t.Fatalf("verify-only attempted a state change: %s", joined)
				}
				if strings.Contains(joined, "pki_crl_acknowledgments") {
					batches++
					pair := "('" + issuer + "','" + f.latest.Digest + "')"
					if !strings.Contains(joined, "(issuer_id, digest) IN ("+pair+")") || strings.Contains(joined, otherIssuer) {
						t.Fatalf("expected one scoped acknowledgment query, got %s", joined)
					}
					if tc.stale {
						f.installed.Digest = strings.Repeat("0", 64)
					}
					if tc.ack {
						return json.Marshal(map[string][]string{issuer: {"actual-native-consumer"}})
					}
					return []byte("{}"), nil
				}
				if strings.HasSuffix(joined, "cat /state/root-crl.json") {
					cacheReads++
				}
				return original(ctx, input, args...)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err = f.r.converge(ctx, inventory, records)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "["+tc.wantCode+"]") ||
				!strings.Contains(err.Error(), issuer) || !strings.Contains(err.Error(), "actual-native-consumer") {
				t.Fatalf("wrong published resume result: %v", err)
			}
			if batches != 1 || cacheReads != tc.wantReads {
				t.Fatalf("acknowledgment batches=%d, cache reads=%d, expected one batch and %d cache reads", batches, cacheReads, tc.wantReads)
			}
		})
	}
}

func TestCRLMaintenancePublicProjectionGuardsAndIdempotence(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	inventory, err := f.r.observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	original := inventory.Public[0]
	record := f.latest
	record.PEM = "replacement public bytes"
	records := map[string]createRootCRLRecord{f.item.Issuer.ID: record}
	if err := f.r.publishPublicCRLs(context.Background(), []maintenancePublicCRL{original, original}, records); err != nil {
		t.Fatal(err)
	}
	if f.patches != 1 || deploymentplan.Map(f.secret["data"])["tls.key"] != "never-touch" {
		t.Fatal("public CRL patch mutated private field or duplicated")
	}
	original.Original = record.PEM
	if err := f.r.publishPublicCRLs(context.Background(), []maintenancePublicCRL{original}, records); err != nil || f.patches != 1 {
		t.Fatal("same projection not idempotent")
	}
	if err := f.r.verifyPublicCRLs(context.Background(), []maintenancePublicCRL{original}, records); err != nil {
		t.Fatal(err)
	}
	f.public = "old projection"
	if err := f.r.verifyPublicCRLs(context.Background(), []maintenancePublicCRL{original}, records); err == nil {
		t.Fatal("stale mounted projection accepted")
	}
	if _, err := maintenanceBundleIssuers([]byte("invalid"), map[string]environmentCreateRegisteredIssuer{}); err == nil {
		t.Fatal("invalid bundle accepted")
	}
}

func TestCRLMaintenancePolicyAndCLIRejectAmbiguousScope(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	p := environmentPKIPod(f.controller)
	c := deploymentplan.Map(certIssuerObjectList(p["containers"])[0])
	c["env"] = []any{deploymentplan.Object{"name": "PKI_REQUIRED_CONSUMERS", "value": "actual-native-consumer"}}
	if _, err := maintenanceRequiredConsumers(f.controller, []crlMaintenanceIssuer{f.item}); err != nil {
		t.Fatal(err)
	}
	c["env"] = append(certIssuerObjectList(c["env"]), deploymentplan.Object{"name": "PKI_REQUIRED_CONSUMERS_SERVICE", "value": "other"})
	if _, err := maintenanceRequiredConsumers(f.controller, []crlMaintenanceIssuer{f.item}); err == nil {
		t.Fatal("mixed policy accepted")
	}
	c["env"] = []any{}
	if _, err := maintenanceRequiredConsumers(f.controller, []crlMaintenanceIssuer{f.item}); err == nil {
		t.Fatal("missing policy accepted")
	}
	for _, args := range [][]string{{}, {"--environment", "other"}, {"--environment", "prod", "--timeout", "0s"}, {"--environment", "staging", "--confirm", "video-cloud-staging"}, {"--environment", "dev", "unexpected"}} {
		if err := runCRLMaintenanceCLI(context.Background(), args, io.Discard, io.Discard); err == nil {
			t.Fatalf("invalid arguments accepted: %v", args)
		}
	}
	if err := runCRLMaintenanceCLI(context.Background(), []string{"--help"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestCRLMaintenancePrivateEvidenceNeverFollowsSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, _ := newSecretStore(root, "staging")
	if err := os.MkdirAll(store.Root, 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(store.Root, "deployment")); err != nil {
		t.Fatal(err)
	}
	if err := maintenanceWrite(store, crlMaintenanceBase+"/status.json", map[string]bool{"changed": true}); err == nil {
		t.Fatal("followed environment symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "crl-maintenance/status.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrote outside canonical store")
	}
}

func TestCRLMaintenanceExpiredRestartNeverTouchesStatefulOwner(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	inventory, err := f.r.observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	meta := deploymentplan.Map(f.pod["metadata"])
	meta["ownerReferences"] = []any{deploymentplan.Object{"kind": "StatefulSet", "name": "openbao", "uid": "original-openbao", "controller": true}}
	calls := 0
	f.r.commandOverride = func(context.Context, []byte, ...string) ([]byte, error) {
		calls++
		return nil, errors.New("stateful mutation prohibited")
	}
	if err := f.r.restartExpiredConsumers(context.Background(), inventory, map[string]createRootCRLRecord{f.item.Issuer.ID: f.latest}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("restarted a stateful trust provider")
	}
	meta["ownerReferences"] = []any{deploymentplan.Object{"kind": "ReplicaSet", "name": "original-rs", "uid": "rs-uid", "controller": true}}
	originalRead := f.r.readOverride
	f.r.readOverride = func(ctx context.Context, id string) (deploymentplan.Object, error) {
		if strings.HasPrefix(id, "ReplicaSet/") {
			return deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "replacement-rs"}}, nil
		}
		return originalRead(ctx, id)
	}
	if err := f.r.restartExpiredConsumers(context.Background(), inventory, map[string]createRootCRLRecord{f.item.Issuer.ID: f.latest}); err == nil {
		t.Fatal("restarted a changed workload owner")
	}
	if calls != 0 {
		t.Fatal("issued mutation after owner mismatch")
	}
}

func TestCRLMaintenanceRestartReportsInterruptedReadWithServiceAndIssuer(t *testing.T) {
	c := crlMaintenanceConsumer{Namespace: "ns", Pod: "api-old", PodUID: "original", Container: "app", ConsumerID: "api", IssuerID: "app-root"}
	pod := deploymentplan.Object{"metadata": deploymentplan.Object{"uid": c.PodUID, "ownerReferences": []any{
		deploymentplan.Object{"kind": "ReplicaSet", "name": "api-rs", "uid": "original-rs", "controller": true},
	}}}
	for _, tc := range []struct {
		name, resource, code string
		stop                 error
		object               deploymentplan.Object
		readErr              error
	}{
		{"pod deadline", "Pod/ns/api-old", "CRL_CONSUMER_TIMEOUT", context.DeadlineExceeded, nil, errors.New("opaque backend read failure")},
		{"owner read timeout", "ReplicaSet/ns/api-rs", "CRL_CONSUMER_TIMEOUT", nil, nil, context.DeadlineExceeded},
		{"pod cancellation", "Pod/ns/api-old", "CHECK_CANCELLED", context.Canceled, nil, errors.New("opaque backend read failure")},
		{"pod API failure", "Pod/ns/api-old", "CRL_RESTART_READ_FAILED", nil, nil, errors.New("opaque backend read failure")},
		{"pod absent", "Pod/ns/api-old", "CRL_RESTART_RESOURCE_MISSING", nil, nil, nil},
		{"pod replaced", "Pod/ns/api-old", "CRL_CONSUMER_CHANGED", nil, deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "replacement"}}, nil},
		{"owner replaced", "ReplicaSet/ns/api-rs", "CRL_RESTART_OWNER_CHANGED", nil, deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "replacement-rs"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := maintenanceRuntime{
				commandOverride: func(context.Context, []byte, ...string) ([]byte, error) {
					t.Fatal("issued a mutation before identifying the original resource")
					return nil, nil
				},
				readOverride: func(_ context.Context, id string) (deploymentplan.Object, error) {
					if id != tc.resource {
						return pod, nil
					}
					if tc.stop == context.Canceled {
						cancel()
					}
					return tc.object, tc.readErr
				},
			}
			if tc.stop == context.DeadlineExceeded {
				deadline, stopDeadline := context.WithDeadline(ctx, time.Now())
				defer stopDeadline()
				ctx = deadline
			}
			err := r.restartExpiredConsumers(ctx, crlMaintenanceInventory{Consumers: []crlMaintenanceConsumer{c}}, nil)
			if err == nil || !strings.Contains(err.Error(), "service api") || !strings.Contains(err.Error(), "issuer app-root") ||
				!strings.Contains(err.Error(), "["+tc.code+"]") || strings.Contains(err.Error(), "opaque backend read failure") {
				t.Fatalf("wrong restart diagnosis: %v", err)
			}
			if tc.code != "CRL_CONSUMER_CHANGED" && strings.Contains(err.Error(), "original Pod changed") {
				t.Fatalf("reported an unobserved Pod change: %v", err)
			}
		})
	}
}

func TestCRLMaintenanceReadbackAndAckReportInterruptedConsumer(t *testing.T) {
	for _, step := range []string{"installed state readback", "acknowledgment query"} {
		t.Run(step, func(t *testing.T) {
			f := maintenanceRuntimeTestFixture(t)
			inventory, err := f.r.observe(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			original := f.r.commandOverride
			cacheReads := 0
			f.r.commandOverride = func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
				joined := strings.Join(args, " ")
				if strings.HasSuffix(joined, "cat /state/root-crl.json") {
					cacheReads++
				}
				if step == "installed state readback" && cacheReads == 2 ||
					step == "acknowledgment query" && strings.Contains(joined, "pki_crl_acknowledgments") {
					cancel()
					return nil, errors.New("opaque backend read failure")
				}
				return original(ctx, input, args...)
			}
			err = f.r.converge(ctx, inventory, map[string]createRootCRLRecord{f.item.Issuer.ID: f.latest})
			if err == nil || !strings.Contains(err.Error(), step+" interrupted") ||
				!strings.Contains(err.Error(), "actual-native-consumer") || !strings.Contains(err.Error(), f.item.Issuer.ID) ||
				!strings.Contains(err.Error(), "[CHECK_CANCELLED]") || strings.Contains(err.Error(), "opaque backend read failure") {
				t.Fatalf("wrong verification diagnosis: %v", err)
			}
		})
	}
}

func TestCRLMaintenanceStaticClientCertificateUsesNativeReceipt(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	var state struct {
		Current struct {
			Chain string `json:"certificate_chain_pem"`
		} `json:"current"`
	}
	if json.Unmarshal(f.identity, &state) != nil {
		t.Fatal("fixture")
	}
	original := f.r.commandOverride
	f.r.commandOverride = func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
		if strings.HasSuffix(strings.Join(args, " "), "cat /original/client.crt") {
			return []byte(state.Current.Chain), nil
		}
		return original(ctx, input, args...)
	}
	c := deploymentplan.Object{"env": []any{deploymentplan.Object{"name": "VIDEO_CLOUD_MQTT_FOUNDATION_CLIENT_CERT", "value": "/original/client.crt"}, deploymentplan.Object{"name": "VIDEO_CLOUD_MQTT_FOUNDATION_CLIENT_KEY", "value": "/original/client.key"}}}
	id, err := f.r.consumerID(context.Background(), "ns", "pod", "mqttfoundation", c)
	if err != nil || id != "actual-native-consumer" {
		t.Fatalf("actual static identity %q %v", id, err)
	}
	f.r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if strings.HasSuffix(strings.Join(args, " "), "cat /original/client.crt") {
			return []byte(state.Current.Chain), nil
		}
		return []byte("f"), nil
	}
	if _, err := f.r.consumerID(context.Background(), "ns", "pod", "mqttfoundation", c); err == nil {
		t.Fatal("unregistered static identity accepted")
	}
}

func TestCRLMaintenancePendingDeploymentRestartPreservesConfigurationAndRetries(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	inventory, err := f.r.observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	deploymentplan.Map(f.pod["metadata"])["ownerReferences"] = []any{deploymentplan.Object{"kind": "ReplicaSet", "name": "original-rs", "uid": "rs-uid", "controller": true}}
	rs := deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "rs-uid", "ownerReferences": []any{deploymentplan.Object{"kind": "Deployment", "name": "original-service", "uid": "deployment-uid", "controller": true}}}}
	originalSpec := deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "app", "env": []any{deploymentplan.Object{"name": "PKI_BOOTSTRAP_SESSION_ID", "value": "original-sealed-session"}}, "volumeMounts": []any{deploymentplan.Object{"name": "original-identity", "mountPath": "/state"}}}}, "volumes": []any{deploymentplan.Object{"name": "original-identity", "persistentVolumeClaim": deploymentplan.Object{"claimName": "original-claim"}}}}
	owner := deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "deployment-uid", "resourceVersion": "8"}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"metadata": deploymentplan.Object{"annotations": deploymentplan.Object{"keep": "original"}}, "spec": originalSpec}}}
	originalDigest := deploymentplan.Digest(originalSpec)
	readOriginal := f.r.readOverride
	f.r.readOverride = func(ctx context.Context, id string) (deploymentplan.Object, error) {
		if strings.HasPrefix(id, "ReplicaSet/") {
			return rs, nil
		}
		if strings.HasSuffix(id, "/original-service") {
			return owner, nil
		}
		return readOriginal(ctx, id)
	}
	patches, waits := 0, 0
	f.r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "patch deployment original-service") {
			var patch []map[string]any
			if json.Unmarshal([]byte(args[len(args)-1]), &patch) != nil || len(patch) != 3 || patch[0]["value"] != "deployment-uid" || patch[1]["value"] != "8" || patch[2]["path"] != "/spec/template/metadata/annotations" {
				t.Fatal("unguarded or broad restart patch")
			}
			annotations := patch[2]["value"].(map[string]any)
			if annotations["keep"] != "original" {
				t.Fatal("lost existing annotation")
			}
			deploymentplan.Map(deploymentplan.Map(deploymentplan.Map(owner["spec"])["template"])["metadata"])["annotations"] = annotations
			patches++
			return nil, nil
		}
		if strings.Contains(joined, "rollout status deployment/original-service") {
			waits++
			return nil, nil
		}
		return nil, errors.New("unexpected recovery mutation")
	}
	records := map[string]createRootCRLRecord{f.item.Issuer.ID: f.latest}
	for n := 0; n < 2; n++ {
		if err := f.r.restartExpiredConsumers(context.Background(), inventory, records); err != nil {
			t.Fatal(err)
		}
	}
	if patches != 1 || waits != 2 || deploymentplan.Digest(originalSpec) != originalDigest {
		t.Fatalf("restart replay mutated configuration: patches=%d waits=%d", patches, waits)
	}
}

func TestCRLMaintenancePublicBundleMatchesNativeIssuerOrderAndDelimiters(t *testing.T) {
	projection := maintenancePublicCRL{Producer: "pkimanagement", Issuers: []string{"root", "intermediate"}}
	records := map[string]createRootCRLRecord{
		"root":         {PEM: "root PEM\n"},
		"intermediate": {PEM: "intermediate PEM"},
	}
	bundle, err := maintenancePublicBundle(projection, records)
	if err != nil || bundle != "intermediate PEM\nroot PEM\n" {
		t.Fatalf("native bundle differs: %q, %v", bundle, err)
	}
	if projection.Issuers[0] != "root" {
		t.Fatal("mutated the observed manifest order")
	}
}

func TestCRLMaintenanceNativePublicExportUsesOriginalWriterAndPVC(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	podSpec := deploymentplan.Map(f.pod["spec"])
	for _, raw := range certIssuerObjectList(podSpec["volumes"]) {
		v := deploymentplan.Map(raw)
		if v["name"] == "public" {
			delete(v, "secret")
			v["emptyDir"] = deploymentplan.Object{}
		}
	}
	writer := deploymentplan.Object{"name": "pkimanagement", "env": []any{deploymentplan.Object{"name": "TEST_SERVICE_CLIENT_PUBLIC_CRL_BUNDLE", "value": "/export/client.crl"}, deploymentplan.Object{"name": "TEST_SERVICE_CLIENT_SERVER_CRL_MANIFEST", "value": "/trust/crls.json"}}, "volumeMounts": []any{deploymentplan.Object{"name": "public", "mountPath": "/export"}, deploymentplan.Object{"name": "trust", "mountPath": "/trust", "readOnly": true}, deploymentplan.Object{"name": "state", "mountPath": "/state"}}}
	podSpec["containers"] = append(certIssuerObjectList(podSpec["containers"]), writer)
	deploymentplan.Map(f.pod["status"])["containerStatuses"] = append(certIssuerObjectList(deploymentplan.Map(f.pod["status"])["containerStatuses"]), deploymentplan.Object{"name": "pkimanagement", "ready": true})
	originalRead := f.r.readOverride
	claim := deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "original-state-claim"}}
	f.r.readOverride = func(ctx context.Context, id string) (deploymentplan.Object, error) {
		if strings.HasPrefix(id, "PersistentVolumeClaim/") {
			return claim, nil
		}
		return originalRead(ctx, id)
	}
	app := deploymentplan.Map(certIssuerObjectList(podSpec["containers"])[0])
	projection, err := f.r.publicProjection(context.Background(), f.pod, app, "/public/client.crl", map[string]environmentCreateRegisteredIssuer{f.item.Issuer.ID: f.item.Issuer})
	if err != nil {
		t.Fatal(err)
	}
	// OpenBao can return a valid PEM CRL without a trailing newline. The
	// native writer adds it when publishing the same signed record.
	registryRecord := f.latest
	registryRecord.PEM = strings.TrimSuffix(registryRecord.PEM, "\n")
	records := map[string]createRootCRLRecord{f.item.Issuer.ID: registryRecord}
	if err := f.r.publishPublicCRLs(context.Background(), []maintenancePublicCRL{projection}, records); err != nil {
		t.Fatal(err)
	}
	if f.patches != 0 {
		t.Fatal("manually patched native producer output")
	}
	if err := f.r.verifyPublicCRLs(context.Background(), []maintenancePublicCRL{projection}, records); err != nil {
		t.Fatal(err)
	}
	statuses := certIssuerObjectList(deploymentplan.Map(f.pod["status"])["containerStatuses"])
	deploymentplan.Map(statuses[1])["ready"] = false
	if err := f.r.verifyPublicCRLs(context.Background(), []maintenancePublicCRL{projection}, records); err == nil {
		t.Fatal("unready native writer accepted")
	}
	deploymentplan.Map(statuses[1])["ready"] = true
	// A durable exported-file volume is also supported and pinned separately.
	for _, raw := range certIssuerObjectList(podSpec["volumes"]) {
		v := deploymentplan.Map(raw)
		if v["name"] == "public" {
			delete(v, "emptyDir")
			v["persistentVolumeClaim"] = deploymentplan.Object{"claimName": "original-export"}
		}
	}
	projection, err = f.r.publicProjection(context.Background(), f.pod, app, "/public/client.crl", map[string]environmentCreateRegisteredIssuer{f.item.Issuer.ID: f.item.Issuer})
	if err != nil || len(projection.Claims) != 2 {
		t.Fatalf("runtime output PVC not pinned: %v", err)
	}
	f.public = "stale runtime export"
	if err := f.r.verifyPublicCRLs(context.Background(), []maintenancePublicCRL{projection}, records); err == nil {
		t.Fatal("stale native export accepted")
	}
	f.public = f.latest.PEM
	deploymentplan.Map(claim["metadata"])["uid"] = "replacement-claim"
	if err := f.r.verifyPublicCRLs(context.Background(), []maintenancePublicCRL{projection}, records); err == nil {
		t.Fatal("replacement producer PVC accepted")
	}
	writer["env"] = []any{}
	if _, err := f.r.publicProjection(context.Background(), f.pod, app, "/public/client.crl", map[string]environmentCreateRegisteredIssuer{f.item.Issuer.ID: f.item.Issuer}); err == nil {
		t.Fatal("unowned runtime output accepted")
	}
}

func TestCRLMaintenanceInstallerQualifiedBytesOriginalPodAndNoop(t *testing.T) {
	f := maintenanceRuntimeTestFixture(t)
	inventory, err := f.r.observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	consumer := inventory.Consumers[0]
	// The exact valid native state needs no installer/image, even if unavailable.
	f.r.trustBinary = nil
	if err := f.r.install(context.Background(), consumer, f.item.Issuer, f.latest); err != nil || f.installs != 0 {
		t.Fatalf("healthy install was not a no-op: %v", err)
	}
	// Absent old state must use the transferred image-bound binary, never /app.
	f.installed = createRootCRLRecord{}
	f.r.trustBinary = []byte("synthetic pinned installer")
	if err := f.r.install(context.Background(), consumer, f.item.Issuer, f.latest); err != nil || f.installs != 1 || f.installed.Digest != f.latest.Digest {
		t.Fatalf("transferred installer: %v", err)
	}
	f.installed = createRootCRLRecord{}
	originalRead := f.r.readOverride
	reads := 0
	f.r.readOverride = func(ctx context.Context, id string) (deploymentplan.Object, error) {
		obj, err := originalRead(ctx, id)
		if strings.HasPrefix(id, "Pod/") {
			reads++
			if reads == 2 {
				deploymentplan.Map(f.pod["metadata"])["uid"] = "replacement"
			}
		}
		return obj, err
	}
	if err := f.r.install(context.Background(), consumer, f.item.Issuer, f.latest); err == nil || f.installs != 1 {
		t.Fatal("installer ran after original Pod changed")
	}
}
