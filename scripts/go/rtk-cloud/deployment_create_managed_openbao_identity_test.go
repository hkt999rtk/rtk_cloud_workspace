package main

import (
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestRecordedManagedOpenBaoReplacementUsesOriginalOwnerAndUnseal(t *testing.T) {
	set := deploymentplan.Object{"kind": "StatefulSet", "metadata": deploymentplan.Object{"name": "openbao", "namespace": "ns", "uid": "original"}, "spec": deploymentplan.Object{"replicas": float64(1)}, "status": deploymentplan.Object{"updateRevision": "new-revision"}}
	pod := deploymentplan.Object{"metadata": deploymentplan.Object{"uid": "new-pod", "labels": deploymentplan.Object{"controller-revision-hash": "new-revision"}}}
	writes := []activeTransportRenewalResource{{ID: deploymentplan.ID(set), UID: "original", Desired: deploymentplan.Clone(set)}}
	delete(writes[0].Desired, "status")
	intent := deploymentplan.Object{"pod_uid": "new-pod", "controller_uid": "original", "revision": "new-revision", "original_init_sha256": "original-init", "unseal_sha256": environmentPreflightBytesSHA256([]byte("original-share"))}
	receipt := deploymentplan.Object{"pod_uid": "new-pod", "initialized": true, "sealed": false, "revision": "new-revision"}
	j := environmentCreateJournal{Entries: []environmentCreateJournalEntry{{Key: "openbao-managed-unseal-new-pod", Phase: "openbao-unseal", State: "completed", IntentSHA256: deploymentplan.Digest(intent), CompletedAt: time.Now(), Receipt: mustProviderRecoveryJSON(receipt)}}}
	if !recordedManagedOpenBaoReplacement(j, writes, set, pod, "original-init", "original-share") {
		t.Fatal("recorded replacement with original identity rejected")
	}
	if recordedManagedOpenBaoReplacement(j, writes, set, pod, "original-init", "other-share") {
		t.Fatal("accepted a foreign unseal share")
	}
	writes[0].UID = "foreign"
	if recordedManagedOpenBaoReplacement(j, writes, set, pod, "original-init", "original-share") {
		t.Fatal("accepted a replacement StatefulSet owner")
	}
}

// A regular accepted managed-host update replaces the initial Pod without
// creating a storage-forward stage. Exercise real parent and child receipts.
func TestManagedOpenBaoDirectReplacement(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, _, b, apply := applicationResumeFixture(t, env)
			ctx, store := t.Context(), e.Store
			stack := e.Journal.Stack
			cfg := deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": stack}}
			ns := stack + "-secrets"
			setUID, podUID := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
			revision := "openbao-managed"
			init := mustProviderRecoveryJSON(deploymentplan.Object{"root_token": "fixture", "unseal_keys_b64": []string{"fixture-share"}})
			for name, body := range map[string][]byte{"init.json": init, "unseal-key": []byte("fixture-share"), "root-token": []byte("fixture")} {
				if err := store.write("openbao/"+name, body, false); err != nil {
					t.Fatal(err)
				}
			}
			initSHA := environmentPreflightBytesSHA256(init)
			record := func(key, phase string, intent, receipt deploymentplan.Object) {
				t.Helper()
				if err := e.BeginEntry(key, phase, mustProviderRecoveryJSON(intent), time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				if err := e.RecordReceipt(key, mustProviderRecoveryJSON(receipt)); err != nil {
					t.Fatal(err)
				}
				if err := e.CompleteEntry(key, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			record("openbao-initialize", "bootstrap", deploymentplan.Object{"environment": env}, deploymentplan.Object{"init_sha256": initSHA, "pod_uid": "33333333-3333-4333-8333-333333333333", "statefulset_uid": setUID, "root_token_ref": "openbao/root-token", "unseal_ref": "openbao/unseal-key"})
			meta := deploymentplan.Object{"name": "openbao", "namespace": ns, "uid": setUID, "resourceVersion": "1", "labels": deploymentplan.Object{"app.kubernetes.io/managed-by": "rtk-cloud", "rtk.realtek.com/stack": stack}}
			set := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": meta, "spec": deploymentplan.Object{"replicas": float64(1), "template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "openbao", "image": "original"}}}}}}
			id := deploymentplan.ID(set)
			b.objects[id] = set
			desired := deploymentplan.Clone(set)
			deploymentplan.Map(certIssuerObjectList(environmentPKIPod(desired)["containers"])[0])["image"] = "managed"
			stage := "transport-managed-hosts"
			defs := []deploymentplan.Definition{{Phase: "workload", Object: desired}}
			in := deploymentplan.Inputs{Environment: env, Stack: stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest("fixture"), BindingsSHA256: environmentCreateStageBindingsSHA(stage, defs)}
			plan, err := deploymentplan.Compile(in, defs, []deploymentplan.Object{set})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Resources[0].Action != "update" {
				t.Fatal("expected managed update")
			}
			if err := apply(ctx, stage, plan); err != nil {
				t.Fatal(err)
			}
			b.objects[id]["status"] = deploymentplan.Object{"updateRevision": revision}
			pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "openbao-0", "namespace": ns, "uid": podUID, "resourceVersion": "2", "labels": deploymentplan.Object{"controller-revision-hash": revision}, "ownerReferences": []any{deploymentplan.Object{"controller": true, "kind": "StatefulSet", "name": "openbao", "uid": setUID}}}}
			b.objects[deploymentplan.ID(pod)] = pod
			native, _, _ := lateNativeReadContractBackend(t, store, b.objects)
			check := func() error {
				p, s, err := originalCreateOpenBaoFoundationIdentity(ctx, cfg, store, e, native, "kubernetes/foundation")
				if err == nil && (p != podUID || s != setUID) {
					t.Fatal("foreign owner")
				}
				return err
			}
			if err := check(); err == nil {
				t.Fatal("accepted missing unseal receipt")
			}
			record("openbao-managed-unseal-"+podUID, "openbao-unseal", deploymentplan.Object{"pod_uid": podUID, "controller_uid": setUID, "revision": revision, "original_init_sha256": initSHA, "unseal_sha256": environmentPreflightBytesSHA256([]byte("fixture-share"))}, deploymentplan.Object{"pod_uid": podUID, "revision": revision, "initialized": true, "sealed": false})
			before := deploymentplan.Digest(e.Journal)
			if err := check(); err != nil {
				t.Fatal("rejected directly accepted owner", err)
			}
			if deploymentplan.Digest(e.Journal) != before || b.writes[id] != 1 || e.Check(ctx) != nil {
				t.Fatal("verification replayed the original write")
			}
			for _, mode := range []string{"lease", "unseal", "owner", "intent", "forward"} {
				t.Run(mode, func(t *testing.T) {
					snapshot := mustProviderRecoveryJSON(e.Journal)
					t.Cleanup(func() {
						e.Journal = environmentCreateJournal{}
						if err := decodeEnvironmentJSON(snapshot, &e.Journal); err != nil {
							t.Fatal(err)
						}
						if err := e.save(); err != nil {
							t.Fatal(err)
						}
					})
					entry := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/"+stage)
					switch mode {
					case "lease":
						e.Journal.KubernetesLeases = nil
					case "unseal":
						e.Journal.Entries[len(e.Journal.Entries)-1].IntentSHA256 = deploymentplan.Digest("other-share")
					case "owner":
						entry.Receipt = mustProviderRecoveryJSON(deploymentplan.Object{"plan_sha256": plan.SHA256(), "owners": map[string]string{id: podUID}})
					case "intent":
						entry.IntentSHA256 = deploymentplan.Digest("other-plan")
					case "forward":
						if err := saveEnvironmentCreateStageInput(ctx, store, e, managedAllocationForwardStage(plan), plan); err != nil {
							t.Fatal(err)
						}
					}
					if err := e.save(); err != nil {
						t.Fatal(err)
					}
					if err := check(); err == nil {
						t.Fatal("accepted drift", mode)
					}
				})
			}
		})
	}
}
