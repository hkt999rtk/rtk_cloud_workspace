package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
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

// Cache the original admitted parent before native launch/observation. Closure
// removes the active checkpoint, but never selects another journal or generation.
type isolatedNativeBootstrapParent struct {
	parent, artifact, journalPath, owner string
}

func (m *isolatedDeploymentRuntime) rememberNativeBootstrapParent(checkpoint createRecoveryCheckpoint) error {
	original := isolatedNativeBootstrapParent{checkpoint.Journal.PlanSHA256, checkpoint.Journal.ArtifactSHA256, checkpoint.Owner.Journal, checkpoint.Owner.OwnerToken}
	if m.bootstrapParent != nil && *m.bootstrapParent != original {
		return errors.New("original native bootstrap parent changed")
	}
	if m.bootstrapParent == nil {
		m.bootstrapParent = &original
	}
	return nil
}

// Caller holds the API observation lock (or a formal original retirement
// context). This permits observing/stopping retained actors only. The original
// private Secret stays in captured memory; no launch snapshot or API is repaired.
func (m *isolatedDeploymentRuntime) nativeBootstrapSecretRetired(secret deploymentplan.Object) bool {
	a := m.bootstrapParent
	meta := deploymentplan.Map(secret["metadata"])
	namespace, name, uid := deploymentplan.String(meta["namespace"]), deploymentplan.String(meta["name"]), deploymentplan.String(meta["uid"])
	labels := deploymentplan.Map(meta["labels"])
	session := deploymentplan.String(labels["rtk.cloud/bootstrap-session"])
	stack := m.c.cfg.Values["CLOUD_STACK_NAME"]
	if a == nil || secret["kind"] != "Secret" || secret["immutable"] != true || !environmentBootstrapOwnerUUID.MatchString(session) || name != "service-bootstrap-"+session || uid == "" || deploymentplan.String(meta["resourceVersion"]) == "" || labels["rtk.realtek.com/stack"] != stack || !strings.HasPrefix(namespace, stack+"-") {
		return false
	}
	journalPath, err := m.c.store.safePath(a.journalPath)
	var journal environmentCreateJournal
	if err != nil || readExecutionJSON(journalPath, &journal) != nil || journal.Schema != environmentCreateJournalSchema || journal.PlanSHA256 != a.parent || journal.ArtifactSHA256 != a.artifact || journal.OwnerToken != a.owner || journal.Environment != m.c.cfg.Environment || journal.Stack != stack {
		return false
	}
	original, config, err := loadEnvironmentCreateAdmittedGeneration(m.c.store, a.parent, a.artifact)
	if err != nil || config != deploymentplan.Digest(m.c.cfg) || original.ConfigurationSHA256 != config || original.Environment != journal.Environment || original.Stack != stack {
		return false
	}
	completed := func(key string) *environmentCreateJournalEntry {
		e := createOpenBaoACKCompletionEntry(journal, key)
		if e == nil || e.Phase != "bootstrap" || e.State != "completed" || e.StartedAt.IsZero() || e.StartedAt.Before(journal.AdmittedAt) || e.CompletedAt.Before(e.StartedAt) || !environmentPreflightDigest.MatchString(e.IntentSHA256) || len(e.Receipt) == 0 {
			return nil
		}
		return e
	}
	// The immutable original body/UID must belong to an accepted child of this
	// exact parent. A matching name, deletion or receipt alone is insufficient.
	bound := false
	execution := &environmentCreateExecution{Store: m.c.store, Journal: journal}
	for _, entry := range journal.Entries {
		if !strings.HasPrefix(entry.Key, "kubernetes/") || entry.State != "completed" {
			continue
		}
		plan, child, err := originalCreateChildAtIntent(m.c.store, execution, entry)
		if err != nil || !child.Accepted || plan.Environment != journal.Environment || plan.Stack != stack || plan.ConfigurationSHA256 != config || plan.ReleaseSHA256 != deploymentplan.Digest(original.Release) || child.Owners[deploymentplan.ID(secret)] != uid {
			continue
		}
		for _, resource := range plan.Resources {
			if resource.ID != deploymentplan.ID(secret) || resource.Action == "retire" {
				continue
			}
			wanted := deploymentplan.Clone(resource.Desired)
			deploymentplan.Map(wanted["metadata"])["uid"] = uid
			if deploymentplan.Digest(deploymentplan.Projection(wanted)) == deploymentplan.Digest(deploymentplan.Projection(secret)) {
				bound = true
			}
		}
		if bound {
			break
		}
	}
	if !bound {
		return false
	}
	if namespace != stack+"-video-cloud" {
		e := completed("bootstrap-copy-retire-" + namespace + "-" + session)
		var receipt struct {
			ID     string `json:"resource_id"`
			UID    string `json:"uid"`
			Absent bool   `json:"absent"`
		}
		intent := deploymentplan.Object{"resource_id": deploymentplan.ID(secret), "uid": uid, "session_id": session}
		return e != nil && e.IntentSHA256 == activeTransportJournalDigest(intent) && decodeEnvironmentJSON(e.Receipt, &receipt) == nil && receipt.ID == deploymentplan.ID(secret) && receipt.UID == uid && receipt.Absent
	}
	e := completed("service-session-finalize")
	if e == nil {
		return false
	}
	var receipt struct {
		Native environmentCreateBootstrapFinalization `json:"native_finalization"`
		SHA    string                                 `json:"custody_tombstone_sha256"`
		Absent bool                                   `json:"copies_absent"`
	}
	var saved struct {
		Native    environmentCreateBootstrapFinalization `json:"native_finalization"`
		Tombstone json.RawMessage                        `json:"custody_tombstone"`
		UIDs      map[string]string                      `json:"credential_uids"`
	}
	path, err := m.c.store.safePath(filepath.Join("deployment/create", a.parent, "bootstrap/service/finalized.json"))
	if err != nil || readExecutionJSON(path, &saved) != nil || decodeEnvironmentJSON(e.Receipt, &receipt) != nil || !receipt.Absent || saved.UIDs[namespace] != uid || !managedLateFinalizationEqual(receipt.Native, saved.Native) || saved.Native.Environment != journal.Environment || saved.Native.SessionID != session || saved.Native.FinalizedAt.IsZero() || saved.Native.FinalizedAt.Before(e.StartedAt) || saved.Native.FinalizedAt.After(e.CompletedAt) || !environmentPreflightDigest.MatchString(saved.Native.CRLSHA256) || !environmentPreflightDigest.MatchString(saved.Native.CleanupSHA256) {
		return false
	}
	var tombstone managedLateCustodyTombstone
	var compact bytes.Buffer
	if decodeEnvironmentJSON(saved.Tombstone, &tombstone) != nil || tombstone.Schema != "rtk-cloud.bootstrap-credentials/v1" || !managedLateFinalizationEqual(tombstone.Finalization, saved.Native) || len(tombstone.Files) != 3 || json.Compact(&compact, saved.Tombstone) != nil || environmentPreflightBytesSHA256(append(compact.Bytes(), '\n')) != receipt.SHA {
		return false
	}
	values, err := isolatedRenderedObjectValues(secret)
	if err != nil || len(values) != 3 || tombstone.Files["bootstrap.key"] != environmentPreflightBytesSHA256([]byte(values["tls.key"])) || tombstone.Files["bootstrap.crt"] != environmentPreflightBytesSHA256([]byte(values["tls.crt"])) || !environmentPreflightDigest.MatchString(tombstone.Files["bootstrap.csr"]) {
		return false
	}
	leaf, leafErr := parseFirstCertificatePEM([]byte(values["tls.crt"]))
	root, rootErr := parseFirstCertificatePEM([]byte(values["ca.crt"]))
	return leafErr == nil && rootErr == nil && !leaf.IsCA && root.IsCA && leaf.Subject.CommonName == "service:deployment-bootstrap" && environmentPreflightBytesSHA256(leaf.Raw) == saved.Native.LeafSHA256 && environmentPreflightBytesSHA256(root.Raw) == tombstone.Root
}

// Exercise the external API's actual UID/RV conditional DELETE and the ordinary
// production receipt writer. Native process inspections remain the explicitly
// synthetic observation fixture; no application/registry success is claimed.
func TestIsolatedNativeBootstrapSecretRetirement(t *testing.T) {
	for _, mode := range []string{"source", "copy", "post-closure", "retire", "probe-down", "missing-proof", "pending-proof", "wrong-uid", "wrong-session", "changed-input", "wrong-parent", "replacement", "dry-run", "stale-rv"} {
		t.Run(mode, func(t *testing.T) {
			cfg, store, operatorSHA, artifact := createStateFixture(t, "dev")
			execution, err := startEnvironmentCreateExecution(t.Context(), cfg, artifact, operatorSHA, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = execution.Close() })
			var selected environmentCreatePlan
			if json.Unmarshal(artifact.Plan, &selected) != nil {
				t.Fatal("original selected parent unavailable")
			}
			m, g, records := isolatedNativeCurrentObservationFixture(t, false)
			if os.WriteFile(filepath.Join(m.root, "inspected.json"), mustProviderRecoveryJSON(records), 0600) != nil {
				t.Fatal("original running process observations unavailable")
			}
			deploymentplan.Map(g.Object["metadata"])["resourceVersion"] = "original-controller-version"
			if os.WriteFile(m.docker, []byte(isolatedNativeStopObservationProgram), 0700) != nil {
				t.Fatal("stop observation fixture unavailable")
			}
			oldObjects := m.c.objects
			oldNS := deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["namespace"])
			namespace := selected.Stack + "-video-cloud"
			if mode == "copy" {
				namespace = selected.Stack + "-account-manager"
			}
			bin := t.TempDir()
			ca := base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))
			kube := []byte("apiVersion: v1\nkind: Config\ncurrent-context: isolated\nclusters:\n- name: isolated\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: " + ca + "\ncontexts:\n- name: isolated\n  context:\n    cluster: isolated\n    user: isolated\nusers:\n- name: isolated\n  user:\n    token: isolated-kubernetes-token\n")
			vars, objects := installIsolatedFreshStatefulKube(t, store, kube, bin)
			for key, value := range vars {
				t.Setenv(key, value)
			}
			t.Setenv("RTK_CLOUD_KUBECTL", filepath.Join(bin, "kubectl"))
			backend, err := newEnvironmentKubernetesBackend(string(kube), cfg.Environment)
			if err != nil {
				t.Fatal(err)
			}
			m.c.cfg, m.c.store, m.c.objects = cfg, store, objects
			writer := &isolatedAccountRuntime{objects: objects}
			files, err := filepath.Glob(filepath.Join(oldObjects, "*.json"))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				var object deploymentplan.Object
				if readExecutionJSON(file, &object) != nil {
					t.Fatal("original actor unavailable")
				}
				meta := deploymentplan.Map(object["metadata"])
				if meta["namespace"] == oldNS {
					meta["namespace"] = namespace
				}
				if object["kind"] == "Namespace" && meta["name"] == oldNS {
					meta["name"], meta["uid"] = namespace, "44444444-4444-4444-8444-444444444444"
				}
				if writer.writeObject(filepath.Join(objects, deploymentplan.String(object["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json"), object) != nil {
					t.Fatal("original actor publication failed")
				}
			}
			deploymentplan.Map(g.Object["metadata"])["namespace"] = namespace
			g.ID = deploymentplan.ID(g.Object)
			m.active = map[string]*isolatedDeploymentGeneration{g.ID: g}
			const session = "11111111-1111-4111-8111-111111111111"
			material, err := createEnvironmentTransport(store, execution.Journal.PlanSHA256, "retirement-unit", map[string][]string{"service:deployment-bootstrap": nil}, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			identity := material.Identities["service:deployment-bootstrap"]
			name := "service-bootstrap-" + session
			definition := environmentCreateSecret(namespace, name, map[string]string{"tls.key": identity.Key, "tls.crt": identity.Certificate, "ca.crt": material.CACert})
			definition.Object["immutable"] = true
			deploymentplan.Map(definition.Object["metadata"])["labels"] = deploymentplan.Object{"rtk.realtek.com/stack": selected.Stack, "rtk.cloud/bootstrap-session": session}
			creation, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: cfg.Environment, Stack: selected.Stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest(selected.Release), BindingsSHA256: deploymentplan.Digest("original-bootstrap-credential")}, []deploymentplan.Definition{definition}, nil)
			if err != nil {
				t.Fatal(err)
			}
			definition.Object = creation.Resources[0].Desired
			raw, err := backend.command(t.Context(), mustProviderRecoveryJSON(definition.Object), "create", "-f", "-", "-o", "json")
			var original deploymentplan.Object
			if err != nil || json.Unmarshal(raw, &original) != nil {
				t.Fatal("original seed creation failed", err)
			}
			originalID := deploymentplan.ID(original)
			meta := deploymentplan.Map(original["metadata"])
			uid := deploymentplan.String(meta["uid"])
			definition.Object = deploymentplan.Projection(original)
			frozen, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: cfg.Environment, Stack: selected.Stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest(selected.Release), BindingsSHA256: environmentCreateStageBindingsSHA("unit-bootstrap-credential", []deploymentplan.Definition{definition})}, []deploymentplan.Definition{definition}, []deploymentplan.Object{original})
			if err != nil {
				t.Fatal(err)
			}
			memory := freshStageBackend{&normalTailE2EBackend{e: execution, objects: map[string]deploymentplan.Object{originalID: original}, writes: map[string]int{}}}
			ciEnrollmentAcceptStage(t, store, execution, frozen, memory, "unit-bootstrap-credential")
			pod := environmentPKIPod(g.Object)
			pod["volumes"] = append(certIssuerObjectList(pod["volumes"]), deploymentplan.Object{"name": "bootstrap", "secret": deploymentplan.Object{"secretName": name}})
			var probeStatus atomic.Int32
			probeStatus.Store(http.StatusOK)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(int(probeStatus.Load())) }))
			defer server.Close()
			app := deploymentplan.Map(certIssuerObjectList(pod["containers"])[0])
			app["readinessProbe"] = deploymentplan.Object{"httpGet": deploymentplan.Object{"path": "/readyz", "port": float64(12345)}}
			g.Targets[12345] = strings.TrimPrefix(server.URL, "http://")
			parentPath := filepath.Join(objects, "Deployment_"+namespace+"_"+deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"])+".json")
			podPath := filepath.Join(objects, "Pod_"+namespace+"_"+g.PodName+".json")
			var observed deploymentplan.Object
			if readExecutionJSON(podPath, &observed) != nil {
				t.Fatal("original Pod absent")
			}
			observed["spec"] = deploymentplan.Clone(pod)
			if writer.writeObject(parentPath, g.Object) != nil || writer.writeObject(podPath, observed) != nil || writer.writeObject(filepath.Join(objects, "ReplicaSet_"+namespace+"_"+g.ReplicaName+".json"), isolatedNativeReplicaObservation(g)) != nil {
				t.Fatal("original seed consumer unavailable")
			}
			_, g.Inputs, g.Snapshot, err = m.load("Deployment", namespace, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"]))
			if err != nil {
				t.Fatal(err)
			}
			captured := deploymentplan.Digest(g.Inputs[originalID])
			if err := m.VerifyInventory(t.Context(), "Deployment", namespace, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"])); err != nil {
				t.Fatal("original actor verification failed", err)
			}
			sourceNS := selected.Stack + "-video-cloud"
			root, err := parseFirstCertificatePEM([]byte(material.CACert))
			if err != nil {
				t.Fatal(err)
			}
			ceremony := environmentCreateServiceCeremony{BootstrapSessionID: session, BootstrapCredentialNamespace: sourceNS, BootstrapCredentialNamespaces: []string{sourceNS, namespace}, BootstrapCredentialSecret: name, CredentialUIDs: map[string]string{namespace: uid}, Root: environmentCreateRegisteredIssuer{RootFingerprint: environmentPreflightBytesSHA256(root.Raw)}, Intermediate: environmentCreateRegisteredIssuer{ID: "22222222-2222-4222-8222-222222222222"}}
			ceremony.CleanupBinding = environmentBootstrapCleanupBinding{Version: 1, Environment: cfg.Environment, SessionID: session, NamespaceUID: "44444444-4444-4444-8444-444444444444", SecretUID: uid, PolicySHA256: strings.Repeat("a", 64), KubernetesCA: ca}
			if err := validateEnvironmentBootstrapCleanupBinding(&ceremony.CleanupBinding, cfg.Environment); err != nil {
				t.Fatal(err)
			}
			runtime := environmentCreateBootstrapRuntime{Execution: execution, ExecutionSHA256: execution.Journal.PlanSHA256, Backend: backend}
			options := deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": deploymentplan.Object{"uid": uid, "resourceVersion": meta["resourceVersion"]}}
			if mode == "dry-run" {
				options["dryRun"] = []any{"All"}
			}
			if mode == "stale-rv" {
				deploymentplan.Map(options["preconditions"])["resourceVersion"] = "stale"
			}
			if mode == "copy" {
				if err := removeEnvironmentCreateCredentialCopy(t.Context(), cfg, runtime, ceremony, namespace); err != nil {
					t.Fatal(err)
				}
			} else {
				_, err = backend.command(t.Context(), mustProviderRecoveryJSON(options), "delete", "--raw=/api/v1/namespaces/"+namespace+"/secrets/"+name, "-f", "-")
				if (err != nil) != (mode == "stale-rv") {
					t.Fatal("conditional native model DELETE differs", err)
				}
				if mode != "missing-proof" && mode != "dry-run" && mode != "stale-rv" {
					leaf, err := parseFirstCertificatePEM([]byte(identity.Certificate))
					if err != nil {
						t.Fatal(err)
					}
					finalized := environmentCreateBootstrapFinalization{Environment: cfg.Environment, SessionID: session, LeafSHA256: environmentPreflightBytesSHA256(leaf.Raw), CRLSHA256: strings.Repeat("b", 64), CleanupSHA256: strings.Repeat("c", 64), FinalizedAt: time.Now().UTC()}
					intent := deploymentplan.Object{"session_id": session, "issuer_id": ceremony.Intermediate.ID, "cleanup_binding": ceremony.CleanupBinding}
					if err := execution.BeginEntry("service-session-finalize", "bootstrap", mustProviderRecoveryJSON(intent), time.Now().UTC()); err != nil {
						t.Fatal(err)
					}
					finalized.FinalizedAt = time.Now().UTC()
					marker := managedLateCustodyTombstone{Schema: "rtk-cloud.bootstrap-credentials/v1", Finalization: finalized, Root: ceremony.Root.RootFingerprint, Files: map[string]string{"bootstrap.key": environmentPreflightBytesSHA256([]byte(identity.Key)), "bootstrap.crt": environmentPreflightBytesSHA256([]byte(identity.Certificate)), "bootstrap.csr": strings.Repeat("d", 64)}}
					markerBytes, err := json.Marshal(marker)
					if err != nil {
						t.Fatal(err)
					}
					markerBytes = append(markerBytes, '\n')
					if err := recordEnvironmentCreateServiceFinalization(t.Context(), cfg, store, runtime, ceremony, finalized, markerBytes); err != nil {
						t.Fatal(err)
					}
					proofPath := filepath.Join(store.Root, "deployment/create", execution.Journal.PlanSHA256, "bootstrap/service/finalized.json")
					var proof deploymentplan.Object
					if readExecutionJSON(proofPath, &proof) != nil {
						t.Fatal("production finalization writer failed")
					}
					switch mode {
					case "pending-proof":
						createOpenBaoACKCompletionEntry(execution.Journal, "service-session-finalize").State = "pending"
						if execution.save() != nil {
							t.Fatal("pending proof unavailable")
						}
					case "wrong-uid":
						deploymentplan.Map(proof["credential_uids"])[namespace] = "foreign-secret"
					case "wrong-session":
						deploymentplan.Map(proof["native_finalization"])["session_id"] = "33333333-3333-4333-8333-333333333333"
					case "changed-input":
						deploymentplan.Map(g.Inputs[originalID]["data"])["tls.key"] = base64.StdEncoding.EncodeToString([]byte("foreign-private-unit-key"))
					case "wrong-parent":
						execution.Journal.PlanSHA256 = strings.Repeat("e", 64)
						if execution.save() != nil {
							t.Fatal("foreign journal unavailable")
						}
					}
					if mode == "wrong-uid" || mode == "wrong-session" {
						if os.WriteFile(proofPath, mustProviderRecoveryJSON(proof), 0600) != nil {
							t.Fatal("negative proof unavailable")
						}
					}
				}
			}
			if mode == "replacement" {
				if _, err := backend.command(t.Context(), mustProviderRecoveryJSON(definition.Object), "create", "-f", "-", "-o", "json"); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "post-closure" {
				if err := execution.CompleteAndReleaseContext(t.Context(), time.Now().UTC()); err != nil {
					t.Fatal("original closure failed", err)
				}
			}
			valid := mode == "source" || mode == "copy" || mode == "post-closure" || mode == "retire" || mode == "probe-down" || mode == "dry-run" || mode == "stale-rv"
			if mode == "probe-down" {
				probeStatus.Store(http.StatusServiceUnavailable)
			}
			for range 2 {
				err := m.VerifyInventory(t.Context(), "Deployment", namespace, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"]))
				if (err == nil) != valid {
					t.Fatal("retained seed consumer read differed from exact retirement authority", err)
				}
			}
			if !valid {
				body := mustProviderRecoveryJSON(deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground", "preconditions": deploymentplan.Object{"uid": g.UID, "resourceVersion": deploymentplan.Map(g.Object["metadata"])["resourceVersion"]}})
				if m.prepareDeploymentRetirement(t.Context(), namespace, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"]), body) == nil {
					t.Fatal("unproved or foreign input authorized native retirement")
				}
				if _, err := os.Lstat(filepath.Join(m.root, "stopped.log")); !os.IsNotExist(err) {
					t.Fatal("input identity refusal stopped a process")
				}
			}
			if valid && mode != "dry-run" && mode != "stale-rv" && m.unchanged(g) {
				t.Fatal("retirement proof repaired a missing launch input")
			}
			if mode != "changed-input" && deploymentplan.Digest(g.Inputs[originalID]) != captured {
				t.Fatal("retirement adopted or rewrote original private input")
			}
			if valid && mode != "dry-run" && mode != "stale-rv" {
				if _, err := os.Lstat(filepath.Join(objects, "Secret_"+namespace+"_"+name+".json")); !os.IsNotExist(err) {
					t.Fatal("retired Secret was resurrected")
				}
			}
			if mode == "probe-down" {
				probeStatus.Store(http.StatusOK)
				if m.VerifyInventory(t.Context(), "Deployment", namespace, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"])) != nil {
					t.Fatal("retained negative status unreadable")
				}
				if readExecutionJSON(podPath, &observed) != nil || managedNamedField(deploymentplan.Map(observed["status"])["containerStatuses"], "app")["ready"] != false {
					t.Fatal("retired source authorized new positive readiness")
				}
			}
			if mode == "retire" {
				body := mustProviderRecoveryJSON(deploymentplan.Object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground", "preconditions": deploymentplan.Object{"uid": g.UID, "resourceVersion": deploymentplan.Map(g.Object["metadata"])["resourceVersion"]}})
				if err := m.prepareDeploymentRetirement(t.Context(), namespace, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"]), body); err != nil {
					t.Fatal(err)
				}
				if _, err := backend.command(t.Context(), body, "delete", "--raw=/apis/apps/v1/namespaces/"+namespace+"/deployments/"+deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"]), "-f", "-"); err != nil {
					t.Fatal(err)
				}
				if err := m.afterDeploymentRetirement(t.Context(), namespace, deploymentplan.String(deploymentplan.Map(g.Object["metadata"])["name"]), body); err != nil {
					t.Fatal("authenticated original consumer could not stop", err)
				}
				if _, err := os.Lstat(podPath); !os.IsNotExist(err) {
					t.Fatal("retired original Pod remains live")
				}
			}
		})
	}
}
