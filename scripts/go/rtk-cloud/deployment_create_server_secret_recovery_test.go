package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func serverSecretFixture(t *testing.T, e *environmentCreateExecution, name string) environmentCreateOwnedServerMaterial {
	t.Helper()
	cert := publicationCertificateFactory(t)
	root, rk, rp := cert("service-root", true, nil, nil)
	issuer, ik, ip := cert("service-intermediate", true, root, rk)
	_, key, leaf := cert(name, false, issuer, ik)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	sha := environmentPreflightBytesSHA256
	add := func(kind, id, parent, cert, chain, fp string) {
		doc := deploymentplan.Object{"issuer_id": id, "parent_issuer_id": parent, "environment": e.Journal.Environment, "kind": kind, "status": "active", "trust_domain": "service", "certificate_pem": cert, "chain_pem": chain, "trust_bundle_version": sha([]byte(chain)), "certificate_fingerprint_sha256": fp}
		k := "pki-activate-" + id
		if err := e.BeginEntry(k, "bootstrap", mustProviderRecoveryJSON(doc), time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		if err := e.RecordReceipt(k, mustProviderRecoveryJSON(doc)); err != nil {
			t.Fatal(err)
		}
		if err := e.CompleteEntry(k, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	const rid = "11111111-1111-4111-8111-111111111111"
	add("root", rid, "", rp, rp, sha(root.Raw))
	add("intermediate", "22222222-1111-4111-8111-111111111111", rid, ip, ip+rp, sha(issuer.Raw))
	return environmentCreateOwnedServerMaterial{Certificate: leaf + ip + rp, Key: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), Name: name, Environment: e.Journal.Environment, Root: sha(root.Raw)}
}

func configurePublicationHost(host deploymentplan.Object, e *environmentCreateExecution, owner, image, root string) {
	spec := environmentPKIPod(host)
	spec["serviceAccountName"] = owner
	prefix := e.Journal.Environment + "/" + e.Journal.PlanSHA256 + "/" + owner
	addr := "openbao." + e.Journal.Stack + "-secrets.svc"
	env := environmentCreateEnv(map[string]string{"VIDEO_CLOUD_CONTROLLER_IDENTITY_STATE": "/var/lib/video-cloud-app-service/private/client.json", "VIDEO_CLOUD_CONTROLLER_IDENTITY_ROOT_SHA256": root, "PKI_ENVIRONMENT": e.Journal.Environment, "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_RECORD_PREFIX": prefix, "PKI_STATE_OPENBAO_ROLE": environmentCustodyRoleName(prefix), "OPENBAO_ADDR": "https://" + addr + ":8200", "PKI_STATE_OPENBAO_SERVER_PKI_NAME": addr, "PKI_STATE_BOOTSTRAP_ROOT_SHA256": strings.Repeat("d", 64), "PKI_STATE_TRANSPORT_TRUST": environmentCustodyTrustPath + "/transport.json"})
	db := deploymentplan.Map(environmentCreateServiceDatabaseEnv("pki-verifier-database"))
	db["name"] = "VIDEO_CLOUD_DB_DSN"
	spec["containers"] = []any{deploymentplan.Object{"name": "app", "image": image, "env": append(env, db)}}
}

func (b *interruptedReaderBackend) BeforeWrite(ctx context.Context, action string, body deploymentplan.Object) error {
	if ctx.Value(publicationWriteGuardKey{}) != nil {
		return (environmentCreateKubernetesBackend{}).BeforeWrite(ctx, action, body)
	}
	return nil
}

func testServerSecretRecovery(t *testing.T, cfg deploymentConfig, e *environmentCreateExecution, parent *environmentCreatePlan, retired *deploymentplan.Plan, binding *environmentCustodyBinding, b *interruptedReaderBackend, material environmentCreateOwnedServerMaterial, owner string) {
	t.Helper()
	ctx := t.Context()
	prefix := deploymentplan.Digest(e.Journal.Entries)
	if profile, _ := createRecoveryCheckpointProfile(e.Journal); profile != serverSecretRecoveryCommand {
		t.Fatal("missing recovery routing", profile)
	}
	if err := publishEnvironmentCreateApplicationServers(ctx, cfg, parent.Bootstrap, environmentCreateBootstrapRuntime{Execution: e}, environmentCreateServiceCeremony{}, nil); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatal("missing replay guard", err)
	}
	broken := &environmentCreateExecution{Journal: e.Journal}
	broken.Journal.Entries = append(append([]environmentCreateJournalEntry(nil), e.Journal.Entries...), environmentCreateJournalEntry{Key: "kubernetes/server-secret-" + owner, State: "pending", Phase: "foreign"})
	if _, ok := serverSecretCheckpoint(broken.Journal); ok {
		t.Fatal("invalid successor allowed")
	}
	if err := publishEnvironmentCreateApplicationServers(ctx, cfg, parent.Bootstrap, environmentCreateBootstrapRuntime{Execution: broken}, environmentCreateServiceCeremony{}, nil); err == nil || !strings.Contains(err.Error(), "inconsistent publication history") {
		t.Fatal("malformed suffix reached normal enrollment", err)
	}
	ns := e.Journal.Stack + "-video-cloud"
	id := "Secret/" + ns + "/" + owner + "-tls"
	host := b.objects["Deployment/"+ns+"/"+owner]
	uid := deploymentplan.Map(host["metadata"])["uid"]
	const rsUID = "33333333-1111-4111-8111-111111111111"
	ref := func(kind, name string, uid any) []any {
		return []any{deploymentplan.Object{"kind": kind, "name": name, "controller": true, "uid": uid}}
	}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "owner-pod", "namespace": ns, "uid": "44444444-1111-4111-8111-111111111111", "ownerReferences": ref("ReplicaSet", "owner-rs", rsUID)}, "spec": environmentPKIPod(host), "status": deploymentplan.Object{"phase": "Running"}}
	rs := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": deploymentplan.Object{"name": "owner-rs", "namespace": ns, "uid": rsUID, "ownerReferences": ref("Deployment", owner, uid)}}
	dir := t.TempDir()
	save := func(file string, data any) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), mustProviderRecoveryJSON(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("pod", pod)
	save("rs", rs)
	save("host", host)
	save("list", deploymentplan.Object{"items": []any{pod}})
	save("material", material)
	t.Setenv("MOCK_PUBLICATION", dir)
	t.Setenv("MOCK_NS", ns)
	t.Setenv("MOCK_OWNER", owner)
	deploymentRuntimeTestKubectl(t, `cd "$MOCK_PUBLICATION" || exit 1
 case " $* " in
 *" --namespace $MOCK_NS "*) ;;
 *) exit 2 ;;
 esac
 case " $* " in
 *" get pods "*"app.kubernetes.io/name=$MOCK_OWNER "*) cat list ;;
 *" get Pod owner-pod "*) cat pod ;;
 *" get ReplicaSet owner-rs "*) cat rs ;;
 *" get Deployment pki-export-$MOCK_OWNER-"*) exit 0 ;;
 *" get Deployment $MOCK_OWNER "*) cat host ;;
 *" get Secret $MOCK_OWNER-tls "*) if test -f secret; then cat secret; fi ;;
 *" exec pod/owner-pod --container app "*" /app/serviceidentity-bootstrap export-server /var/lib/video-cloud-app-service/private/server.json service service:video-cloud-api "*) echo export >> exports; cat material ;;
 *) echo rejected >> unexpected; exit 3 ;;
 esac
 `)
	t.Setenv("PATH", filepath.Dir(os.Getenv("RTK_CLOUD_KUBECTL"))+string(os.PathListSeparator)+os.Getenv("PATH"))
	native := environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("isolated-native-api"), RolloutTimeout: time.Minute}
	var out bytes.Buffer
	stop := errors.New("stop after create")
	interrupt := cfg.Environment == "staging"
	check := func(ctx context.Context, _ *deploymentplan.Plan) error { return e.Check(ctx) }
	run := func(review string) error {
		out.Reset()
		return recoverCreateServerSecret(ctx, cfg, e, parent, retired, binding, native, review, &out, func(ctx context.Context, stage string, p *deploymentplan.Plan) error {
			if stage != "server-secret-"+owner || len(p.Resources) != 1 || p.Resources[0].Action != "create" || p.Resources[0].ID != id {
				t.Fatal("unexpected mutation")
			}
			err := executeEnvironmentCreateStagePlan(ctx, e.Store, e, stage, p, b, check, check, check, func(context.Context) error {
				if interrupt {
					return stop
				}
				return nil
			}, io.Discard)
			if live := b.objects[id]; live != nil {
				save("secret", live)
			}
			return err
		})
	}
	review := func() string {
		t.Helper()
		if err := run(""); err != nil {
			t.Fatal("review", err)
		}
		_, sha, ok := strings.Cut(out.String(), "review-sha256=")
		if !ok || !environmentPreflightDigest.MatchString(strings.TrimSpace(sha)) {
			t.Fatal("missing review")
		}
		return strings.TrimSpace(sha)
	}
	digest := review()
	// A valid foreign Secret is not evidence for the original child.
	save("secret", deploymentplan.Object{"kind": "Secret", "apiVersion": "v1", "metadata": deploymentplan.Object{"name": owner + "-tls", "namespace": ns, "uid": rsUID}})
	if err := run(digest); err == nil || !strings.Contains(err.Error(), "unrecorded") {
		t.Fatal("unowned Secret accepted", err)
	}
	if err := os.Rename(filepath.Join(dir, "secret"), filepath.Join(dir, "foreign")); err != nil {
		t.Fatal(err)
	}
	foreignPod := deploymentplan.Clone(pod)
	deploymentplan.Map(foreignPod["metadata"])["uid"] = rsUID
	save("pod", foreignPod)
	if err := run(digest); err == nil {
		t.Fatal("replaced Pod accepted")
	}
	save("pod", pod)
	binding.Generation = deploymentplan.Digest("another-generation")
	if err := run(digest); err == nil {
		t.Fatal("foreign custody generation accepted")
	}
	binding.Generation = e.Journal.PlanSHA256
	if run(deploymentplan.Digest("stale")) == nil {
		t.Fatal("stale review accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "exports")); !os.IsNotExist(err) {
		t.Fatal("review exported material")
	}
	service, err := exportServiceAuthorities(e.Journal, material.Root)
	if err != nil {
		t.Fatal(err)
	}
	invalid := material
	invalid.Name = "foreign.invalid"
	if verifyExportedServerIdentity(invalid, service) == nil {
		t.Fatal("wrong DNS accepted")
	}
	invalid = material
	invalid.Certificate += "\n"
	save("material", invalid)
	if err := run(digest); err == nil || b.writes[id] != 0 {
		t.Fatal("changed certificate proof accepted")
	}
	invalid = material
	invalid.Environment = "foreign"
	save("material", invalid)
	if err := run(digest); err == nil || b.writes[id] != 0 {
		t.Fatal("foreign environment accepted")
	}
	invalid = material
	invalid.Key = "invalid-key-marker"
	save("material", invalid)
	if err := run(digest); err == nil || strings.Contains(err.Error(), "invalid-key-marker") || b.writes[id] != 0 {
		t.Fatal("invalid export accepted or disclosed")
	}
	save("material", material)
	if interrupt {
		if err := run(digest); !errors.Is(err, stop) || b.writes[id] != 1 {
			t.Fatal("interrupted create", err, b.writes[id])
		}
		interrupt = false
		changed := deploymentplan.Clone(b.objects[id])
		deploymentplan.Map(changed["data"])["tls.key"] = "Y2hhbmdlZA=="
		save("secret", changed)
		if err := run(""); err == nil || b.writes[id] != 1 {
			t.Fatal("drifted Secret admitted")
		}
		save("secret", b.objects[id])
		digest = review()
	}
	if err := run(digest); err != nil {
		t.Fatal("publication", err)
	}
	if len(e.Journal.Entries) != 168 || deploymentplan.Digest(e.Journal.Entries[:167]) != prefix || e.Journal.Entries[167].State != "completed" || bytes.Contains(mustProviderRecoveryJSON(e.Journal), []byte("PRIVATE KEY")) {
		t.Fatal("history changed, missing receipt or key leaked")
	}
	if run(digest) == nil || b.writes[id] != 1 || len(b.writes) != 4 || b.writes["Job/"+ns+"/enroll"] != 1 || b.requests != 2 || b.writes["Deployment/"+ns+"/"+owner] != 1 {
		t.Fatal("replayed provisioning, signing, retirement or publication", b.writes)
	}
	var disk environmentCreateJournal
	if readExecutionJSON(e.JournalPath, &disk) != nil || deploymentplan.Digest(disk) != deploymentplan.Digest(e.Journal) || disk.Entries[167].Key != "kubernetes/server-secret-"+owner {
		t.Fatal("parent receipt did not round trip")
	}
	if _, err := os.Stat(filepath.Join(dir, "unexpected")); !os.IsNotExist(err) {
		t.Fatal("unexpected native mutation")
	}
}
