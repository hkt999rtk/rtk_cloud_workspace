package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Exercise the production provider loop against a loopback API, stop the
// executor on the first bucket, and reload its private journal under lock.
func TestPendingBucketRecovery(t *testing.T) {
	for _, mode := range []string{"dev", "staging", "staging-conflict", "staging-cli"} {
		t.Run(mode, func(t *testing.T) {
			env, _, _ := strings.Cut(mode, "-")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			_, _, _, source := createStateFixture(t, env)
			cfg, operator := createProviderTestFixture(t, env)
			cfg.Values["DEPLOYMENT_PREFLIGHT_VALIDITY_SECONDS"] = "600"
			operator["LINODE_TOKEN"] = "isolated-provider-token"
			store, err := newSecretStore("", env)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.write("operator/env/LINODE_TOKEN", []byte(operator["LINODE_TOKEN"]), true); err != nil {
				t.Fatal(err)
			}
			ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
			kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
			providerCfg := cfg
			if strings.Contains(mode, "-") {
				workspace := writeDeploymentFixture(t, env, "lke")
				appendFile(t, filepath.Join(workspace, "cloud_deploy/architectures/kubernetes/architecture.env"), "DEPLOYMENT_PROTECTION_PROFILE=standard\n")
				t.Setenv("RTK_CLOUD_WORKSPACE", workspace)
				writeTestFile(t, filepath.Join(workspace, "cloud_env", env, "storage.env"), fmt.Sprintf("RUNTIME_MEDIA_STORAGE_POLICY=colocated\nRUNTIME_MEDIA_STORAGE_BUCKET=%s\nRUNTIME_MEDIA_STORAGE_PREFIX=%s\nRUNTIME_OTA_STORAGE_MODE=dedicated\nRUNTIME_OTA_STORAGE_POLICY=cross-region\nRUNTIME_OTA_STORAGE_REGION=us-lax\nRUNTIME_OTA_STORAGE_BUCKET=%s\nRUNTIME_OTA_STORAGE_PREFIX=%s\n", cfg.Storage.RuntimeMedia.Bucket, cfg.Storage.RuntimeMedia.Prefix, cfg.Storage.OTAFirmware.Bucket, cfg.Storage.OTAFirmware.Prefix))
				cfg, err = resolveDeploymentConfig(workspace, env, "")
				if err != nil {
					t.Fatal(err)
				}
			}
			provider := newIsolatedFreshProvider(t, cfg, operator, kube)
			kubectl := filepath.Join(t.TempDir(), "kubectl")
			if err := os.WriteFile(kubectl, []byte(`#!/bin/sh
case "$*" in
 *"get namespaces"*) echo '{"apiVersion":"v1","kind":"NamespaceList","items":[{"kind":"Namespace","metadata":{"name":"default"}}]}' ;;
 *"get --raw=/readyz"*) echo ok ;;
 *) exit 5 ;;
esac
`), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("RTK_CLOUD_KUBECTL", kubectl)
			t.Setenv("PATH", filepath.Dir(kubectl)+string(os.PathListSeparator)+os.Getenv("PATH"))
			var fault atomic.Int32
			var posts atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					posts.Add(1)
				}
				if r.URL.Path == "/object-storage/buckets" && r.Method == "POST" && fault.Load() == 429 {
					http.Error(w, "private-provider-response", 429)
					return
				}
				if r.URL.Path == "/object-storage/buckets" && r.Method == "POST" && fault.Load() == 409 {
					http.Error(w, "private-provider-response", 409)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/object-storage/buckets/") && r.Method == "GET" && fault.Load() != 0 && fault.Load() != 429 {
					if fault.Load() == 1 {
						fmt.Fprint(w, "{}")
						return
					}
					http.Error(w, "private-provider-response", int(fault.Load()))
					return
				}
				if r.URL.Path == "/object-storage/buckets" && r.Method == "GET" {
					switch fault.Load() {
					case 2:
						fmt.Fprint(w, `{"data":[],"page":1,"pages":1,"results":1}`)
						return
					case 3:
						fmt.Fprintf(w, `{"data":[{"label":%q,"region":"us-sea"}],"page":1,"pages":1,"results":1}`, cfg.Storage.RuntimeMedia.Bucket)
						return
					}
				}
				provider.serveHTTP(w, r)
			}))
			t.Cleanup(api.Close)
			t.Setenv("RTK_CLOUD_LINODE_API_ROOT", api.URL)
			var plan environmentCreatePlan
			if err = json.Unmarshal(source.Plan, &plan); err != nil {
				t.Fatal(err)
			}
			plan.Provider, err = buildEnvironmentCreateProviderPlan(ctx, providerCfg, operator)
			if err != nil {
				t.Fatal(err)
			}
			plan.ConfigurationSHA256, plan.OperatorSHA256 = deploymentplan.Digest(cfg), deploymentplan.Digest(operator)
			generation, err := invalidateEnvironmentPreflightProofWithToken(cfg)
			if err != nil {
				t.Fatal(err)
			}
			raw := mustProviderRecoveryJSON(plan)
			q := source.Qualification
			q.PlanSHA256, err = environmentCreatePlanSHA256(raw)
			if err != nil {
				t.Fatal(err)
			}
			artifact, err := publishEnvironmentCreateArtifact(ctx, cfg, generation, raw, plan.OperatorSHA256, q, source.ReleaseProofs, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			e, err := startEnvironmentCreateExecution(ctx, cfg, artifact, plan.OperatorSHA256, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			var log, out bytes.Buffer
			receipts := map[string]environmentCreateProviderReceipt{}
			fault.Store(409)
			err = allocateEnvironmentCreateProviders(context.WithValue(ctx, environmentProgressLogKey{}, &log), cfg, plan.Provider.Resources, receipts, store, operator, e, io.Discard)
			var native *environmentCreateProviderHTTPError
			if !errors.As(err, &native) || native.Status != 409 || len(receipts) != 3 || posts.Load() != 4 || len(e.Journal.Entries) != 4 {
				t.Fatal("expected one failed fourth POST", err, posts.Load(), len(receipts))
			}
			report := unifiedDeploymentReport{Decision: "NO-GO", Environment: env, Operation: "create"}
			path := filepath.Join(store.Root, "deployment/reports/provider-error.json")
			_ = emitEnvironmentCreateFailure(&out, io.Discard, unifiedDeploymentOptions{Report: path}, &report, err)
			saved := readTestFile(t, path)
			if !strings.Contains(log.String(), "http_status=409") || !strings.Contains(out.String(), "HTTP 409") || !strings.Contains(out.String(), "bucket-runtime-media") || !strings.Contains(strings.ReplaceAll(saved, " ", ""), `"http_status":409`) || e.Journal.Entries[3].ProviderHTTPStatus != 409 {
				t.Fatal("HTTP failure lost", out.String(), log.String())
			}
			for _, value := range []string{"private-provider-response", operator["LINODE_TOKEN"]} {
				if strings.Contains(saved+log.String()+out.String()+readTestFile(t, e.JournalPath), value) {
					t.Fatal("provider payload leaked")
				}
			}
			if env == "staging" {
				// Legacy failed request had no recorded status. Simulate immediate VM
				// receipts taken before the final running status and IPs appeared.
				e.Journal.Entries[3].ProviderHTTPStatus = 0
				vm := receipts["edge"]
				vm.Status, vm.PrivateIP, vm.PublicIP = "provisioning", "", ""
				e.Journal.Entries[1].Receipt = mustProviderRecoveryJSON(vm)
				if err := e.save(); err != nil {
					t.Fatal(err)
				}
			}
			original := readTestFile(t, e.JournalPath)
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			fault.Store(0)
			if mode == "staging-cli" {
				for _, name := range []string{"git", "gh", "docker"} {
					if err := os.WriteFile(filepath.Join(filepath.Dir(kubectl), name), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("RTK_CLOUD_GODADDY_API_ROOT", api.URL)
				args := []string{"--environment", env, "--original-plan-sha256", q.PlanSHA256, "--report", path}
				fault.Store(403)
				if err := runEnvironmentCreateProviderRecovery(args); err == nil {
					t.Fatal("unverified bucket admitted")
				}
				var denied environmentCreateProviderRecoveryArtifact
				if err := readEnvironmentPreflightJSON(path, &denied); err != nil || denied.Plan.RecoveryProfile != pendingBucketProfile || len(denied.Qualification.Gates) != 6 || denied.Qualification.Gates[0].HTTPStatus != 403 || denied.Qualification.Decision != "NO-GO" {
					t.Fatal("missing CLI failure evidence", err, denied.Qualification)
				}
				sha := deploymentplan.Digest(denied.Plan)
				review := append(args, "--execute", "--confirm", cfg.Values["CLOUD_STACK_NAME"], "--review-sha256", sha)
				if err := runEnvironmentCreateProviderRecovery(review); err == nil {
					t.Fatal("NO-GO admitted")
				}
				pendingBucketTestAdmission(t, store, denied.Plan)
				if err := runEnvironmentCreateProviderRecovery(review); err == nil {
					t.Fatal("incomplete bootstrap admitted")
				}
				if err := runEnvironmentCreateProviderRecovery(args); err == nil {
					t.Fatal("unexpected renewal")
				}
				if _, err := readProviderRecoveryAdmission(filepath.Join(store.Root, "deployment/create/recovery", sha, "qualification.json"), sha, time.Now()); err == nil || posts.Load() != 4 || readTestFile(t, e.JournalPath) != original {
					t.Fatal("stale GO or original changed")
				}
				return
			}
			old, frozen, err := loadStoppedProviderCreate(cfg, store, q.PlanSHA256, false)
			if err != nil {
				t.Fatal(err)
			}
			defer old.Close()
			prefix, kubeSHA, err := providerRecoveryStart(old.Journal, frozen)
			if err != nil || kubeSHA != "" || len(prefix) != 3 {
				t.Fatal("failed to retain compute prefix", err)
			}
			owners, err := verifiedProviderPrefix(old, frozen, prefix)
			if err != nil {
				t.Fatal(err)
			}
			if deploymentplan.Digest(owners) != deploymentplan.Digest(receipts) {
				t.Fatal("lost original provider owners")
			}
			p := environmentCreateProviderRecoveryPlan{Schema: "rtk-cloud.provider-create-recovery/v1", RecoveryProfile: pendingBucketProfile, OriginalPlanSHA256: q.PlanSHA256, OriginalJournal: old.owner.Journal, OriginalJournalSHA256: deploymentplan.Digest(old.Journal), OriginalOwnerSHA256: deploymentplan.Digest(old.owner), Plan: frozen, Receipts: owners}
			for _, failure := range []int32{403, 500, 1, 2, 3} {
				fault.Store(failure)
				if _, err := verifyPendingBucketBaseline(ctx, cfg, store, p, operator); err == nil || failure == 403 && (!errors.As(err, &native) || native.Status != 403) {
					t.Fatal("unsafe absence admitted or status lost", failure, err)
				}
			}
			fault.Store(0)
			for _, edit := range []string{"allocated", "receipt", "extra", "wrong-order", "lease", "foreign", "intent", "missing-host"} {
				changed := old.Journal
				changed.Entries = append([]environmentCreateJournalEntry(nil), changed.Entries...)
				switch edit {
				case "allocated":
					changed.Entries[3].State = "allocated"
				case "receipt":
					changed.Entries[3].Receipt = json.RawMessage(`{}`)
				case "extra":
					changed.Entries = append(changed.Entries, environmentCreateJournalEntry{Key: "activate-storage"})
				case "wrong-order":
					changed.Entries[1], changed.Entries[2] = changed.Entries[2], changed.Entries[1]
				case "lease":
					changed.KubernetesLeases = []deploymentplan.LeaseOwner{{UID: "lease"}}
				case "foreign":
					changed.Environment = "prod"
				case "intent":
					changed.Entries[3].IntentSHA256 = strings.Repeat("f", 64)
				case "missing-host":
					key := filepath.Join(store.Root, "deployment/create/material", q.PlanSHA256, "host-identity/edge/ssh_host_ed25519_key")
					if err := os.Rename(key, key+".held"); err != nil {
						t.Fatal(err)
					}
					if _, err := verifiedProviderPrefix(old, frozen, prefix); err == nil {
						t.Fatal("missing host key allowed")
					}
					if _, err := os.Stat(key); !os.IsNotExist(err) {
						t.Fatal("host key regenerated")
					}
					if err := os.Rename(key+".held", key); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if edit == "intent" {
					before := old.Journal
					old.Journal = changed
					_, err = verifiedProviderPrefix(old, frozen, prefix)
					old.Journal = before
					if err == nil {
						t.Fatal("changed request allowed")
					}
				} else if _, _, err := providerRecoveryStart(changed, frozen); err == nil {
					t.Fatal("unsafe cut admitted", edit)
				}
			}
			if err := qualifyRecoveryStorage(ctx, cfg, operator, p); err != nil {
				t.Fatal(err)
			}
			if err := verifyProviderRecoveryBaseline(ctx, cfg, store, p, operator); err != nil {
				t.Fatal(err)
			}
			access, err := verifyPendingBucketBaseline(ctx, cfg, store, p, operator)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(store.Root, "kube/kubeconfig.yaml")); !os.IsNotExist(err) || posts.Load() != 4 {
				t.Fatal("qualification wrote access or posted")
			}
			sha := deploymentplan.Digest(p)
			admission := pendingBucketTestAdmission(t, store, p)
			if mode == "staging-conflict" {
				fault.Store(403)
				if err := finishProviderRecovery(ctx, cfg, operator, old, admission, path); err == nil || old.Check(ctx) != nil {
					t.Fatal("uncertain read changed owner")
				}
				fault.Store(429)
				if err := finishProviderRecovery(ctx, cfg, operator, old, admission, path); !errors.As(err, &native) || native.Status != 429 {
					t.Fatal("lost HTTP rejection", err)
				}
				result := readTestFile(t, path)
				if !strings.Contains(result, `"http_status":429`) || !strings.Contains(result, `"decision":"NO-GO"`) || strings.Contains(result, "private-provider-response") || posts.Load() != 5 || readTestFile(t, old.JournalPath) != original {
					t.Fatal("invalid failure report or repeated POST")
				}
				return
			}
			changed := p
			changed.Receipts = make(map[string]environmentCreateProviderReceipt)
			for key, r := range p.Receipts {
				changed.Receipts[key] = r
			}
			replaced := changed.Receipts["turn-01"]
			replaced.NativeID = "987654"
			changed.Receipts["turn-01"] = replaced
			if _, err := verifyPendingBucketBaseline(ctx, cfg, store, changed, operator); err == nil {
				t.Fatal("changed TURN identity accepted")
			}
			if _, err := forkProviderCreateRecovery(old, changed, deploymentplan.Digest(changed), deploymentplan.Digest(admission)); err == nil || old.Check(ctx) != nil {
				t.Fatal("handoff accepted altered ledger or lost lock")
			}
			child, err := forkProviderCreateRecovery(old, p, sha, deploymentplan.Digest(admission))
			if err != nil {
				t.Fatal(err)
			}
			defer child.Close()
			loaded, _, err := loadEnvironmentCreateAdmittedGeneration(store, sha, child.Journal.ArtifactSHA256)
			if err != nil || deploymentplan.Digest(loaded) != deploymentplan.Digest(frozen) {
				t.Fatal("could not read admitted original plan from recovery", err)
			}
			if child.Journal.Environment != env || child.owner.Environment != env || environmentCreateHostMaterialPlan(child) != q.PlanSHA256 || child.Journal.OriginalJournal != old.owner.Journal || child.Journal.OriginalJournalSHA256 != deploymentplan.Digest(old.Journal) {
				t.Fatal("lost original identity or lineage")
			}
			all, err := resumePendingBuckets(ctx, cfg, p, operator, child, access, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 5 || len(child.Journal.Entries) != 6 || child.Journal.Entries[5].State != "completed" || readTestFile(t, old.JournalPath) != original || child.Check(ctx) != nil {
				t.Fatal("invalid resumed evidence")
			}
			ledger, err := readEnvironmentCreateLedger(child)
			if err != nil || deploymentplan.Digest(ledger.Provider) != deploymentplan.Digest(all) {
				t.Fatal("invalid child ownership", err)
			}
			for key, receipt := range receipts {
				if all[key] != receipt {
					t.Fatal("retained receipt changed", key)
				}
			}
			if _, err := resumePendingBuckets(ctx, cfg, p, operator, child, access, io.Discard); err == nil {
				t.Fatal("replay allowed")
			}
			calls := string(provider.safeRequestLog())
			if posts.Load() != 6 || strings.Count(calls, "POST /lke/clusters ") != 1 || strings.Count(calls, "POST /linode/instances ") != 2 || strings.Count(calls, "POST /object-storage/buckets ") != 2 {
				t.Fatal("unexpected provider mutations", posts.Load(), calls)
			}
		})
	}
}

// Synthetic gates exercise the admission reader and expiry without invoking
// any release, bootstrap or deployment commands.
func pendingBucketTestAdmission(t *testing.T, store secretStore, p environmentCreateProviderRecoveryPlan) environmentCreateProviderRecoveryArtifact {
	t.Helper()
	now := time.Now().UTC()
	sha := deploymentplan.Digest(p)
	relative := filepath.Join("deployment/create/recovery", sha, "qualification.json")
	path := filepath.Join(store.Root, relative)
	q := deploymentplan.Qualification{PlanSHA256: sha, Decision: "GO"}
	for _, id := range environmentCreateProviderRecoveryRequiredGates {
		q.Gates = append(q.Gates, deploymentplan.GateResult{ID: id, Status: "PASS", Required: true, EvidenceSHA256: sha})
	}
	proof := environmentCreateProviderRecoveryArtifact{Schema: "rtk-cloud.provider-create-recovery-artifact/v1", Plan: p, Qualification: q, QualifiedAt: now, ValidUntil: now.Add(time.Hour)}
	if _, err := prepareEnvironmentCreateDirectories(store, filepath.Dir(relative)); err != nil {
		t.Fatal(err)
	}
	for _, decision := range []string{"NO-GO", "GO"} {
		proof.Qualification.Decision = decision
		if err := store.write(relative, mustProviderRecoveryJSON(proof), true); err != nil {
			t.Fatal(err)
		}
		if _, err := readProviderRecoveryAdmission(path, sha, now); (err == nil) != (decision == "GO") {
			t.Fatal("invalid recovery admission", decision, err)
		}
	}
	if _, err := readProviderRecoveryAdmission(path, sha, proof.ValidUntil); err == nil {
		t.Fatal("expired GO admitted")
	}
	if _, err := readProviderRecoveryAdmission(path, p.OriginalPlanSHA256, now); err == nil {
		t.Fatal("original review reused")
	}
	return proof
}

func TestProviderHTTPFailureWithoutResponse(t *testing.T) {
	for _, err := range []error{context.Canceled, context.DeadlineExceeded, errors.New("private transport detail")} {
		var out bytes.Buffer
		report := unifiedDeploymentReport{Decision: "NO-GO"}
		_ = emitEnvironmentCreateFailure(&out, io.Discard, unifiedDeploymentOptions{}, &report, err)
		if len(report.Gates) != 1 || report.Gates[0].HTTPStatus != 0 || strings.Contains(out.String(), "private transport detail") {
			t.Fatal("transport failure fabricated a status or included private material")
		}
	}
}
