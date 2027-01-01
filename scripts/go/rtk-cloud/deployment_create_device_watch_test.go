package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCreateDeviceControllerAcrossTransports(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, p, release, rt, service, roots, intermediates, _ := createApplicationFinalizeFixture(t, env)
			rt.OpenBao.CACertPath = filepath.Join(t.TempDir(), "bootstrap-ca.pem")
			if err := os.WriteFile(rt.OpenBao.CACertPath, []byte(service.Root.Certificate), 0600); err != nil {
				t.Fatal(err)
			}
			root := roots["device"]
			root.Status = "ready"
			original := rt.InitialListeners
			before := deploymentplan.Digest(original)
			id := "Deployment/" + p.Stack + "-video-cloud/pki-controller"
			var err error
			rt.InitialListeners, err = pinCreateDeviceController(cfg, p, root, original)
			if err != nil {
				t.Fatal(err)
			}
			if deploymentplan.Digest(original) != before {
				t.Fatal("mutated frozen recipe")
			}
			check := func(defs []deploymentplan.Definition, err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				if !createDeviceControllerMatches(createRecipeObject(t, defs, id), root) {
					t.Fatal("pins lost")
				}
			}
			check(renderEnvironmentCreatePreparedOpenBaoConsumers(t.Context(), cfg, p, rt, service, roots["openbao_tls"], intermediates["openbao_tls"]))
			root.Status = "active"
			check(renderEnvironmentCreateTransportEnrollmentIssuer(t.Context(), cfg, p, rt, service, roots, intermediates))
			check(renderEnvironmentCreateTransportDefinitions(t.Context(), cfg, p, rt, service, roots, intermediates, release))
			check(pinCreateDeviceController(cfg, p, root, rt.InitialListeners))
			other := root
			other.Environment = "prod"
			if _, err := pinCreateDeviceController(cfg, p, other, original); err == nil {
				t.Fatal("foreign environment")
			}
			other = root
			other.RootFingerprint = strings.Repeat("f", 64)
			if _, err := pinCreateDeviceController(cfg, p, other, original); err == nil {
				t.Fatal("foreign fingerprint")
			}
			other = root
			other.ID = "22222222-2222-4222-8222-222222222222"
			other.Reference = "pki-issuers/device/" + other.ID + "/v1"
			if _, err := pinCreateDeviceController(cfg, p, other, rt.InitialListeners); err == nil {
				t.Fatal("replaced pin")
			}
		})
	}
}

func TestCreateDeviceInterruptedWatch(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, _, _, _ := applicationResumeFixture(t, env)
			seedApplicationRenewalStages(t, e, true)
			cfg, p, _, rt, _, _, _, _ := createApplicationFinalizeFixture(t, env)
			plan, key, start := deviceRootCRLFixture(t)
			root := plan.Root
			root.Environment = env
			root.Status = "active"
			sha := deploymentplan.Digest("synthetic-kube-" + env)
			e.Journal.Entries[1].Key = "provider-kube-access"
			e.Journal.Entries[1].Phase = "provider"
			e.Journal.Entries[1].Receipt = mustProviderRecoveryJSON(map[string]string{"kubeconfig_sha256": sha})
			e.Journal.Entries[125].Key = "device-root-bootstrap"
			e.Journal.Entries[125].Receipt = mustProviderRecoveryJSON(map[string]string{"issuer_id": root.ID, "root_sha256": root.RootFingerprint, "environment": env, "signer_reference": root.Reference, "bundle_version": root.BundleVersion})
			e.Journal.Entries[131].Key = "kubernetes/device-root-active"
			if err := e.save(); err != nil {
				t.Fatal(err)
			}
			if len(e.Journal.Entries) != 180 {
				t.Fatal("wrong checkpoint")
			}
			doc := map[string]string{"issuer_id": root.ID, "trust_domain": "device", "kind": "root", "status": "active", "environment": env, "signer_provider": "openbao", "signer_reference": root.Reference, "certificate_fingerprint_sha256": root.RootFingerprint, "certificate_pem": root.Certificate, "chain_pem": root.ChainPEM, "trust_bundle_version": root.BundleVersion}
			if err := maintenanceWrite(e.Store, "deployment/create/"+e.Journal.PlanSHA256+"/bootstrap/device/root-active.json", doc); err != nil {
				t.Fatal(err)
			}
			saved := deploymentplan.Digest(e.Journal)
			owner, err := createWatchOwner(e.Store)
			if err != nil || owner == nil {
				t.Fatal("watch owner", err)
			}
			pinned, err := pinCreateDeviceController(cfg, p, root, rt.InitialListeners)
			if err != nil {
				t.Fatal(err)
			}
			id := "Deployment/" + p.Stack + "-video-cloud/pki-controller"
			controller := createRecipeObject(t, pinned, id)
			deploymentplan.Map(controller["metadata"])["generation"] = float64(2)
			deploymentplan.Map(controller["spec"])["replicas"] = float64(1)
			controller["status"] = deploymentplan.Object{"observedGeneration": float64(2), "replicas": float64(1), "updatedReplicas": float64(1), "readyReplicas": float64(1), "availableReplicas": float64(1)}
			r := &maintenanceRuntime{cfg: cfg, store: e.Store, sourceKubeconfigSHA: sha}
			r.readOverride = func(_ context.Context, target string) (deploymentplan.Object, error) {
				if target != id {
					t.Fatal("foreign target", target)
				}
				return controller, nil
			}
			var logs string
			var record createRootCRLRecord
			r.commandOverride = func(_ context.Context, input []byte, args ...string) ([]byte, error) {
				if len(input) != 0 {
					t.Fatal("unexpected write")
				}
				switch args[2] {
				case "logs":
					return []byte(logs), nil
				case "exec":
					if !strings.Contains(strings.Join(args, " "), "default_transaction_read_only=on") || !strings.Contains(args[len(args)-1], "i.environment='"+env+"'") {
						t.Fatal("unsafe query")
					}
					return json.Marshal([]createRootCRLRecord{record})
				}
				t.Fatal("unexpected call", args)
				return nil, nil
			}
			at := start.Add(73 * time.Hour)
			scan := func(when time.Time, result string) string {
				return fmt.Sprintf("%s device_crl_scan environment=%s issuer=%s root_sha256=%s result=%s\n", when.Format(time.RFC3339), env, root.ID, root.RootFingerprint, result)
			}
			record = signedRootCRLFixture(t, root, key, createRootCRLRequest{root.ID, root.RootFingerprint, "3", start, start.Add(72 * time.Hour), nil})
			logs = scan(start, "ok")
			if err := waitCreateDeviceScan(t.Context(), r, root); err != nil {
				t.Fatal(err)
			}
			canceled, cancel := context.WithCancel(t.Context())
			cancel()
			if err := waitCreateDeviceScan(canceled, r, root); err == nil {
				t.Fatal("canceled observation passed")
			}
			logs = scan(at, "ok")
			report := func() watchReport { return createDeviceWatch(t.Context(), owner, r, at) }
			check := func(expected string) watchReport {
				t.Helper()
				got := report()
				if strings.Join(got.Issues, ",") != expected {
					t.Fatalf("expected %s got %+v", expected, got)
				}
				return got
			}
			alerts := 0
			send := func(string) error { alerts++; return nil }
			if publishWatch(e.Store, check("device-crl-invalid-or-expired"), send) == nil || alerts != 1 {
				t.Fatal("expired CRL did not alert")
			}
			record = signedRootCRLFixture(t, root, key, createRootCRLRequest{root.ID, root.RootFingerprint, "4", start.Add(48 * time.Hour), start.Add(120 * time.Hour), nil})
			if err := publishWatch(e.Store, check(""), send); err != nil || alerts != 2 || !createWatchFresh(e, at) || createWatchFresh(e, at.Add(31*time.Minute)) {
				t.Fatal("watch recovery or stale heartbeat", err)
			}
			logs += scan(at, "failed")
			check("device-scan-missing-failed-or-stale")
			logs = scan(at.Add(-5*time.Minute), "ok")
			check("device-scan-missing-failed-or-stale")
			at = start.Add(96 * time.Hour)
			logs = scan(at, "ok")
			check("device-crl-renewal-due")
			record = signedRootCRLFixture(t, root, key, createRootCRLRequest{root.ID, root.RootFingerprint, "5", at, at.Add(72 * time.Hour), nil})
			check("")
			deploymentplan.Map(controller["status"])["observedGeneration"] = float64(1)
			check("device-controller-rollout-incomplete")
			controller = createRecipeObject(t, rt.InitialListeners, id)
			check("device-controller-pins-missing-or-changed")
			r.sourceKubeconfigSHA = deploymentplan.Digest("other")
			check("device-cluster-mismatch")
			after, err := createWatchOwner(e.Store)
			if err != nil || after == nil || deploymentplan.Digest(after.Journal) != saved {
				t.Fatal("journal changed", err)
			}
		})
	}
}

func TestCreateDeviceWatchAdmission(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			store := makeIsolatedTestSecretStore(t, env)
			check := func(loaded bool, report watchReport, ok bool) {
				t.Helper()
				if err := maintenanceWrite(store, watchPath, report); err != nil {
					t.Fatal(err)
				}
				err := checkCreateWatchAgent(t.Context(), store, func(ctx context.Context, label string) bool {
					return loaded && strings.HasSuffix(label, "/"+watchLabelPrefix+env)
				})
				if (err == nil) != ok {
					t.Fatal(report, err)
				}
			}
			current := watchReport{Checked: time.Now().UTC(), WatchEnvironment: env}
			check(false, current, false)
			check(true, current, true)
			prior := current
			prior.CreatePlan = deploymentplan.Digest("old")
			check(true, prior, false)
			prior = current
			prior.Issues = []string{"notification-failed"}
			check(true, prior, false)
			current.WatchEnvironment = "other"
			check(true, current, false)
			check(true, watchReport{Checked: time.Now().UTC().Add(-31 * time.Minute), WatchEnvironment: env}, false)
		})
	}
}

func TestCreateDeviceBridge(t *testing.T) {
	for _, tc := range []struct {
		env    string
		legacy bool
	}{{"dev", false}, {"staging", false}, {"dev", true}, {"staging", true}} {
		env := tc.env
		name := env
		if tc.legacy {
			name += "-pinned-pre-worker-217"
		}
		t.Run(name, func(t *testing.T) {
			var e *environmentCreateExecution
			if tc.legacy {
				e, _, _, _ = applicationProductsFixture(t, env, preDeviceWorkerRevision)
				// The stale timer heartbeat is four hours old, but must postdate admission.
				e.Journal.AdmittedAt = time.Now().UTC().Add(-96 * time.Hour)
			} else {
				e, _, _, _ = applicationResumeFixture(t, env)
				seedApplicationRenewalStages(t, e, true)
			}
			cfg, _, _, _, _, _, _, _ := createApplicationFinalizeFixture(t, env)
			plan, key, start := deviceRootCRLFixture(t)
			root := plan.Root
			root.Environment = env
			root.Status = "active"
			sha := deploymentplan.Digest("synthetic-kube-" + env)
			e.Journal.Entries[1].Key = "provider-kube-access"
			e.Journal.Entries[1].Phase = "provider"
			e.Journal.Entries[1].Receipt = mustProviderRecoveryJSON(map[string]string{"kubeconfig_sha256": sha})
			e.Journal.Entries[125].Key = "device-root-bootstrap"
			e.Journal.Entries[125].Receipt = mustProviderRecoveryJSON(map[string]string{"issuer_id": root.ID, "root_sha256": root.RootFingerprint, "environment": env, "signer_reference": root.Reference, "bundle_version": root.BundleVersion})
			e.Journal.Entries[131].Key = "kubernetes/device-root-active"

			image := "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("a", 64)
			if tc.legacy {
				image = "ghcr.io/hkt999rtk/rtk_video_cloud/video-cloud-api@sha256:" + strings.Repeat("d", 64)
			}
			fields := []any{map[string]any{"name": "PKI_DATABASE_URL", "valueFrom": map[string]any{"secretKeyRef": map[string]string{"name": "original-db", "key": "url"}}}}
			for k, v := range map[string]string{"PKI_ENVIRONMENT": env, "OPENBAO_AUTH_METHOD": "kubernetes", "OPENBAO_ADDR": "https://original-openbao:8200", "OPENBAO_CACERT": "/original-ca/roots.pem", "OPENBAO_KUBERNETES_ROLE": "original-role", "OPENBAO_SERVICE_ACCOUNT_TOKEN_FILE": "/original-auth/token", "OPENBAO_SERVER_BUNDLE_ROOT_SHA256": root.RootFingerprint, "PKI_STATE_OPENBAO_SERVER_PKI_ROOT_SHA256": root.RootFingerprint, "UNRELATED_SECRET": "never-copy"} {
				fields = append(fields, map[string]string{"name": k, "value": v})
			}
			if tc.legacy {
				// managed-complete-issuer retains the bundle and adds the direct pin.
				fields = append(fields, map[string]string{"name": "OPENBAO_SERVER_PKI_ROOT_SHA256", "value": root.RootFingerprint})
			}
			spec := map[string]any{"serviceAccountName": "pki-controller", "containers": []any{map[string]any{"name": "pki-controller", "image": image, "env": fields, "volumeMounts": []any{map[string]any{"name": "ca", "mountPath": "/original-ca", "readOnly": true}, map[string]any{"name": "auth", "mountPath": "/original-auth", "readOnly": true}, map[string]string{"name": "identity", "mountPath": "/private"}}}}, "volumes": []any{map[string]any{"name": "ca", "configMap": map[string]string{"name": "original-ca"}}, map[string]any{"name": "auth", "projected": map[string]any{"sources": []any{map[string]any{"serviceAccountToken": map[string]any{"audience": "openbao", "path": "token", "expirationSeconds": 3600}}}}}, map[string]any{"name": "identity", "persistentVolumeClaim": map[string]string{"claimName": "do-not-mount"}}}}
			original := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": spec}}}

			ns := e.Journal.Stack + "-video-cloud"
			id := "Deployment/" + ns + "/pki-controller"
			original["kind"] = "Deployment"
			original["apiVersion"] = "apps/v1"
			original["metadata"] = map[string]any{"namespace": ns, "name": "pki-controller", "uid": "uid", "generation": float64(2)}
			deploymentplan.Map(original["spec"])["replicas"] = float64(1)
			original["status"] = deploymentplan.Object{"observedGeneration": float64(2), "replicas": float64(1), "updatedReplicas": float64(1), "readyReplicas": float64(1), "availableReplicas": float64(1)}
			raw, _ := json.Marshal(original)
			var d deploymentplan.Object
			if err := json.Unmarshal(raw, &d); err != nil {
				t.Fatal(err)
			}
			p := deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: env, Stack: e.Journal.Stack, Operation: "scoped"}, Resources: []deploymentplan.Resource{{ID: id, UID: "uid", Desired: deploymentplan.Projection(d)}}}
			owners := map[string]string{id: "uid"}
			j := deploymentplan.Journal{PlanSHA256: p.SHA256(), Accepted: true, AcceptanceStarted: true, Owners: owners, Completed: []string{id}}
			intent, err := environmentCreateKubernetesStageIntent(&p)
			if err != nil {
				t.Fatal(err)
			}
			x := &e.Journal.Entries[132]
			x.Key, x.Phase = "kubernetes/transport-managed-hosts", "transport-managed-hosts"
			x.IntentSHA256, err = environmentCreatePlanSHA256(intent)
			if err != nil {
				t.Fatal(err)
			}
			x.Receipt = mustProviderRecoveryJSON(map[string]any{"plan_sha256": p.SHA256(), "owners": owners})
			for name, v := range map[string]any{"plan": p, "journal": j} {
				if err := maintenanceWrite(e.Store, "deployment/rollback/"+p.SHA256()+"/"+name+".json", v); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.save(); err != nil {
				t.Fatal(err)
			}
			if !tc.legacy && len(e.Journal.Entries) != 180 {
				t.Fatal("wrong checkpoint")
			}
			doc := map[string]string{"issuer_id": root.ID, "trust_domain": "device", "kind": "root", "status": "active", "environment": env, "signer_provider": "openbao", "signer_reference": root.Reference, "certificate_fingerprint_sha256": root.RootFingerprint, "certificate_pem": root.Certificate, "chain_pem": root.ChainPEM, "trust_bundle_version": root.BundleVersion}
			if err := maintenanceWrite(e.Store, "deployment/create/"+e.Journal.PlanSHA256+"/bootstrap/device/root-active.json", doc); err != nil {
				t.Fatal(err)
			}
			saved := deploymentplan.Digest(e.Journal)
			owner, err := createWatchOwner(e.Store)
			if err != nil || owner == nil {
				t.Fatal("watch owner", err)
			}

			// A 217-entry continuation must not be adopted without its earlier tick.
			if legacyDeviceCheckpoint(owner) == tc.legacy {
				t.Fatal("unexpected legacy eligibility before the original heartbeat")
			}
			record := signedRootCRLFixture(t, root, key, createRootCRLRequest{root.ID, root.RootFingerprint, "4", start, start.Add(72 * time.Hour), nil})
			tick := deviceTick{Environment: env, Plan: e.Journal.PlanSHA256, UID: "uid", Issuer: root.ID, Pin: root.RootFingerprint, Digest: record.Digest, Number: record.Number, Checked: time.Now().UTC(), NextUpdate: record.NextUpdate}
			b := deviceBridge{deviceTick: tick, Spec: deploymentplan.Digest(d["spec"]), CA: root, Image: image}
			b.CA.Domain = "openbao_tls"
			h, err := b.manifest(cfg, image, raw)
			if err != nil || !strings.Contains(string(h), "/work/transport.pem") || !strings.Contains(string(h), "original-role") || strings.Contains(string(h), "do-not-mount") || strings.Contains(string(h), "never-copy") {
				t.Fatal("scoped helper", err)
			}
			if tc.legacy {
				testDeviceTransportPins(t, b, d)
			}
			b.CA.Environment = "foreign"
			if _, err := b.manifest(cfg, image, raw); err == nil {
				t.Fatal("foreign transport accepted")
			}
			b.CA.Environment = env
			changed := deploymentplan.Clone(d)
			deploymentplan.Map(changed["metadata"])["uid"] = "other"
			if _, err := b.manifest(cfg, image, mustProviderRecoveryJSON(changed)); err == nil || tick.matches(e, root, changed, record) {
				t.Fatal("foreign UID accepted")
			}
			if err := maintenanceWrite(e.Store, deviceTickPath, tick); err != nil {
				t.Fatal(err)
			}
			r := &maintenanceRuntime{cfg: cfg, store: e.Store, sourceKubeconfigSHA: sha}
			r.readOverride = func(ctx context.Context, target string) (deploymentplan.Object, error) {
				if target != id {
					t.Fatal("unexpected read")
				}
				return d, nil
			}
			t.Run("pending-workload-without-a-recorded-write", func(t *testing.T) {
				// A pending parent on its own grants no authority to switch templates.
				partial := *e
				partial.Journal.Entries = append(append([]environmentCreateJournalEntry(nil), e.Journal.Entries...), environmentCreateJournalEntry{Key: "kubernetes/workload", Phase: "workload", State: "pending"})
				if _, _, err := r.deviceController(t.Context(), &partial, image); err != nil {
					t.Fatal("original Controller", err)
				}
				original := d
				defer func() { d = original }()
				d = deploymentplan.Clone(d)
				c := managedNamedField(environmentPKIPod(d)["containers"], "pki-controller")
				c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"PKI_REQUIRED_CONSUMERS": "unrecorded"}))
				if _, _, err := r.deviceController(t.Context(), &partial, image); err == nil {
					t.Fatal("unrecorded template accepted")
				}
			})
			acks := []string{"pkibroker", "video-cloud-api"}
			r.commandOverride = func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
				query := args[len(args)-1]
				if len(input) != 0 || !strings.HasPrefix(query, "SELECT ") {
					t.Fatal("unexpected write")
				}
				if strings.Contains(query, "pki_certificate_bindings") {
					return json.Marshal(createRootCRLNativeSnapshot{Prior: record})
				}
				if strings.Contains(query, "pki_crl_acknowledgments") {
					if !strings.Contains(query, record.Digest) {
						t.Fatal("queried ACKs for a different CRL")
					}
					return json.Marshal(map[string][]string{root.ID: acks})
				}
				return json.Marshal([]createRootCRLRecord{record})
			}
			if tc.legacy {
				prior := signedRootCRLFixture(t, root, key, createRootCRLRequest{root.ID, root.RootFingerprint, "5", start.Add(-55 * time.Hour), start.Add(17 * time.Hour), nil})
				record = signedRootCRLFixture(t, root, key, createRootCRLRequest{root.ID, root.RootFingerprint, "7", start.Add(-7 * time.Hour), start.Add(65 * time.Hour), nil})
				b.Digest, b.Number, b.NextUpdate = prior.Digest, prior.Number, prior.NextUpdate
				r.device, r.lease = &b, maintenanceTestLease{}
				r.renewBefore = start.Add(24 * time.Hour)
				r.ensureImage = func(context.Context) (string, error) {
					t.Fatal("already published Device CRL must not request a signing helper")
					return "", nil
				}
				item := crlMaintenanceIssuer{Issuer: root, Snapshot: createRootCRLNativeSnapshot{Prior: prior}}
				records := map[string]createRootCRLRecord{}
				if err := r.recoverOnline(t.Context(), crlMaintenanceInventory{Issuers: []crlMaintenanceIssuer{item}}, records); err != nil || records[root.ID].Digest != record.Digest {
					t.Fatal("did not reuse the current Device CRL", err)
				}
				acks = acks[:1]
				if err := r.confirmDeviceRenewal(t.Context(), root, records[root.ID]); err == nil || b.Number != "5" {
					t.Fatal("advanced the heartbeat without both current ACKs")
				}
				acks = append(acks, "video-cloud-api")
				if err := r.confirmDeviceRenewal(t.Context(), root, records[root.ID]); err != nil || b.Number != "7" || b.Digest != record.Digest || !b.NextUpdate.Equal(record.NextUpdate) {
					t.Fatal("failed to confirm the published Device CRL", err)
				}
				r.device, r.lease = nil, nil
				testPinnedDeviceBridge(t, e, r, root, d, b, &acks)
				return
			}
			if err := r.runDeviceTick(t.Context(), "foreign", image, "", io.Discard, io.Discard); err == nil {
				t.Fatal("foreign plan accepted")
			}
			if err := r.runDeviceTick(t.Context(), tick.Plan, image, "", io.Discard, io.Discard); err != nil || r.device != nil {
				t.Fatal("healthy tick attempted renewal", err)
			}
			if !r.deviceACKs(t.Context(), record) {
				t.Fatal("missing real ACKs")
			}
			t.Run("continued", func(t *testing.T) {
				j := e.Journal
				j.Entries = slices.Clone(j.Entries)
				save := func() {
					t.Helper()
					if err := maintenanceWrite(e.Store, e.owner.Journal, j); err != nil {
						t.Fatal(err)
					}
				}
				defer func() { j = e.Journal; save() }()
				original := deploymentplan.Digest(j.Entries)
				entry := j.Entries[len(j.Entries)-1]
				entry.Key = "openbao-policy-product-only"
				j.Entries = append(j.Entries, entry)
				save()
				if err := r.runDeviceTick(t.Context(), tick.Plan, image, "", io.Discard, io.Discard); err != nil || r.device != nil {
					t.Fatal("bridge lost after routing", err)
				}
				after, err := createWatchOwner(e.Store)
				if err != nil || after == nil || len(after.Journal.Entries) != 181 || deploymentplan.Digest(after.Journal.Entries[:180]) != original {
					t.Fatal("changed original prefix", err)
				}
				j.Entries[4].IntentSHA256 = deploymentplan.Digest("drift")
				save()
				if r.runDeviceTick(t.Context(), tick.Plan, image, "", io.Discard, io.Discard) == nil {
					t.Fatal("accepted changed prefix")
				}
			})
			r.device = &deviceBridge{}
			r.lease = &onlineRuntimeTestLease{failAt: 1}
			if err := r.confirmDeviceRenewal(t.Context(), root, record); err == nil || r.device.Digest != "" {
				t.Fatal("lost lease accepted")
			}
			r.lease = maintenanceTestLease{}
			if err := r.confirmDeviceRenewal(t.Context(), root, record); err != nil || r.device.Digest != record.Digest || r.device.NextUpdate.Location() != time.UTC {
				t.Fatal("verified renewal missing", err)
			}
			if err := r.confirmDeviceRenewal(t.Context(), root, createRootCRLRecord{Digest: sha}); err == nil {
				t.Fatal("different successor accepted")
			}
			acks = acks[:1]
			if err := r.confirmDeviceRenewal(t.Context(), root, record); err == nil {
				t.Fatal("unacknowledged successor accepted")
			}
			if r.deviceACKs(t.Context(), record) {
				t.Fatal("missing ACK accepted")
			}
			// The locked path must re-check the owner, issuer and TLS pins,
			// even if the first, lock-free observation was valid.
			b.Origin = devicePrefix(e, len(e.Journal.Entries))
			r.device = &b
			if err := r.renewDevice(t.Context()); err == nil {
				t.Fatal("missing original owner accepted")
			}
			t.Setenv("RTK_CLOUD_CONFIG_ROOT", e.Store.ConfigRoot)
			if err := e.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.createExecution = e
			b.Pin = sha
			if err := r.renewDevice(t.Context()); err == nil || !strings.Contains(err.Error(), "issuer changed") {
				t.Fatal("issuer drift", err)
			}
			b.Pin = root.RootFingerprint
			b.Spec = sha
			if err := r.renewDevice(t.Context()); err == nil || !strings.Contains(err.Error(), "controller changed") {
				t.Fatal("controller drift", err)
			}
			b.Spec = deploymentplan.Digest(d["spec"])
			if err := r.renewDevice(t.Context()); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("missing original anchor", err)
			}
			caPath := "deployment/create/" + tick.Plan + "/bootstrap/openbao_tls/root-active.json"
			if err := maintenanceWrite(e.Store, caPath, map[string]string{"environment": "invalid"}); err != nil {
				t.Fatal(err)
			}
			if err := r.renewDevice(t.Context()); err == nil {
				t.Fatal("malformed anchor accepted")
			}
			if err := maintenanceWrite(e.Store, caPath, doc); err != nil {
				t.Fatal(err)
			}
			if err := r.renewDevice(t.Context()); err == nil || !strings.Contains(err.Error(), "TLS anchor") {
				t.Fatal("Device CA accepted as TLS", err)
			}
			doc["trust_domain"] = "openbao_tls"
			doc["signer_provider"] = "offline"
			if err := maintenanceWrite(e.Store, caPath, doc); err != nil {
				t.Fatal(err)
			}
			if err := r.renewDevice(t.Context()); err == nil || !strings.Contains(err.Error(), "custody") {
				t.Fatal("missing custody receipt", err)
			}
			if err := r.runDeviceTick(t.Context(), tick.Plan, image+"-different", "", io.Discard, io.Discard); err == nil {
				t.Fatal("foreign image")
			}
			r.sourceKubeconfigSHA = deploymentplan.Digest("wrong cluster")
			if err := r.runDeviceTick(t.Context(), tick.Plan, image, "", io.Discard, io.Discard); err == nil {
				t.Fatal("foreign cluster")
			}
			r.sourceKubeconfigSHA = sha
			if report := createDeviceWatch(t.Context(), owner, nil, time.Now()); !slices.Contains(report.Issues, "device-cluster-unavailable") {
				t.Fatal(report)
			}
			broken := *owner
			broken.Journal.Entries = slices.Clone(owner.Journal.Entries)
			broken.Journal.Entries[125].Key = "missing"
			if report := createDeviceWatch(t.Context(), &broken, r, time.Now()); !slices.Contains(report.Issues, "device-owner-missing") {
				t.Fatal(report)
			}
			broken.Journal.Entries[125].Key = "kubernetes/device-crl-controller"
			if legacyDeviceCheckpoint(&broken) {
				t.Fatal("adopted native generation")
			}
			broken.Journal.Entries[125] = broken.Journal.Entries[1]
			if report := createDeviceWatch(t.Context(), &broken, r, time.Now()); !slices.Contains(report.Issues, "create-journal-ambiguous") {
				t.Fatal(report)
			}
			broken.Journal.Entries = nil
			if report := createDeviceWatch(t.Context(), &broken, nil, time.Now()); len(report.Issues) != 0 {
				t.Fatal(report)
			}
			if _, _, err := r.deviceController(t.Context(), &broken, image); err == nil {
				t.Fatal("missing accepted stage")
			}
			r.readOverride = func(context.Context, string) (deploymentplan.Object, error) { return nil, context.DeadlineExceeded }
			if report := createDeviceWatch(t.Context(), owner, r, time.Now()); !slices.Contains(report.Issues, "device-original-controller-unverified") {
				t.Fatal(report)
			}
			r.readOverride = func(context.Context, string) (deploymentplan.Object, error) { return d, nil }
			healthy := record
			record.Digest = sha
			if tick.matches(owner, root, d, record) {
				t.Fatal("stale digest accepted")
			}
			if err := r.checkDeviceTick(t.Context(), owner, root, record, tick, time.Now().Add(time.Hour)); err == nil {
				t.Fatal("stale tick accepted")
			}
			if after, err := createWatchOwner(e.Store); err != nil || after == nil || deploymentplan.Digest(after.Journal) != saved {
				t.Fatal("changed original journal", err)
			}
			inv := crlMaintenanceInventory{Issuers: []crlMaintenanceIssuer{{Issuer: root}}, Required: map[string][]string{"device": {"pkibroker", "video-cloud-api"}}, Consumers: []crlMaintenanceConsumer{{Custody: true, PodUID: "a", IssuerID: root.ID, ConsumerID: "pkibroker", StatePath: "/run/pki-state/device-crl.json"}, {Custody: true, PodUID: "b", IssuerID: root.ID, ConsumerID: "video-cloud-api", StatePath: "/run/pki-state/device-root-crl.json"}}}
			if !validDeviceInventory(inv, root) {
				t.Fatal("original inventory rejected")
			}
			inv.Consumers[1] = inv.Consumers[0]
			if validDeviceInventory(inv, root) {
				t.Fatal("duplicate consumer accepted")
			}
			for _, app := range []string{"video-cloud-api-pki", "video-cloud-api-app-pki", "mqtt-pki"} {
				meta := deploymentplan.Object{"labels": deploymentplan.Object{"rtk.realtek.com/stack": e.Journal.Stack, "app.kubernetes.io/name": app}}
				if deviceManifest(cfg, ns, meta, "app", "VIDEO_CLOUD_AUTH_CRL_MANIFEST") != (app == "video-cloud-api-pki") || deviceManifest(cfg, ns, meta, "pkibroker", "PKI_BROKER_DEVICE_CRL_MANIFEST") != (app == "mqtt-pki") || deviceManifest(cfg, ns+"2", meta, "pkibroker", "PKI_BROKER_DEVICE_CRL_MANIFEST") {
					t.Fatal("foreign selector", app)
				}
			}
			t.Run("handoff", func(t *testing.T) { testDeviceHandoff(t, e, cfg, root, healthy, d, image, sha) })
		})
	}
}

func TestCreateDeviceBridgeRejectsUnscopedInvocation(t *testing.T) {
	args := []string{"--environment", "staging", "--execute", "--recover", "--confirm", "video-cloud-staging", "--image", "ghcr.io/test/api@sha256:" + strings.Repeat("a", 64), "--helper-revision", strings.Repeat("b", 40)}
	plan := "--create-device-plan=" + strings.Repeat("a", 64)
	for _, extra := range [][]string{{"--create-device-plan="}, {"--create-device-plan=bad"}, {plan, "--environment", "prod"}, {plan, "--scheduled"}, {plan, "--status"}, {plan, "--verify-installed"}, {plan, "--recover=false"}, {plan, "--image=latest"}, {plan, "--helper-revision=HEAD"}} {
		if err := runCRLMaintenanceCLI(t.Context(), append(args, extra...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "Create Device maintenance requires") {
			t.Fatalf("unsafe invocation %v: %v", extra, err)
		}
	}
}

func TestCreateDeviceWatchActivation(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		e, _, _, _ := applicationResumeFixture(t, env)
		loaded := false
		kick := false
		calls := 0
		agent := func(action, target string) bool {
			if target != createWatchTarget(env) {
				t.Fatal(target)
			}
			if action == "print" {
				return loaded
			}
			if action != "kickstart" {
				t.Fatal(action)
			}
			calls++
			if !kick {
				return false
			}
			if err := maintenanceWrite(e.Store, watchPath, watchReport{Checked: time.Now().UTC(), WatchEnvironment: env, CreatePlan: e.Journal.PlanSHA256}); err != nil {
				t.Fatal(err)
			}
			return true
		}
		if observeCreateDeviceWatch(t.Context(), e, agent) == nil || calls != 0 {
			t.Fatal("missing watchdog accepted")
		}
		loaded = true
		if observeCreateDeviceWatch(t.Context(), e, agent) == nil || calls != 1 {
			t.Fatal("failed kickstart accepted")
		}
		kick = true
		for range 2 {
			if err := observeCreateDeviceWatch(t.Context(), e, agent); err != nil || calls != 2 {
				t.Fatal("watchdog fresh tick or reuse failed", err, calls)
			}
		}
	}
}

func TestCreateDeviceWatchRejectsForeignOwner(t *testing.T) {
	e, _, _, _ := applicationResumeFixture(t, "staging")
	const path = "deployment/.execution-active/owner.json"
	var owner environmentCreateOwner
	if err := maintenanceRead(e.Store, path, &owner); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*environmentCreateOwner){
		func(o *environmentCreateOwner) { o.Environment = "dev" },
		func(o *environmentCreateOwner) { o.Journal = "../journal.json" },
		func(o *environmentCreateOwner) { o.OwnerToken = deploymentplan.Digest("another execution") },
	} {
		v := owner
		mutate(&v)
		if err := maintenanceWrite(e.Store, path, v); err != nil {
			t.Fatal(err)
		}
		if _, err := createWatchOwner(e.Store); err == nil {
			t.Fatal("foreign owner accepted")
		}
	}
}

func testDeviceTransportPins(t *testing.T, b deviceBridge, d deploymentplan.Object) {
	t.Helper()
	const bundle = "OPENBAO_SERVER_BUNDLE_ROOT_SHA256"
	const direct = "OPENBAO_SERVER_PKI_ROOT_SHA256"
	const state = "PKI_STATE_OPENBAO_SERVER_PKI_ROOT_SHA256"
	pin := func(name string) any { return map[string]any{"name": name, "value": b.CA.RootFingerprint} }
	check := func(want bool, fields ...any) {
		t.Helper()
		copy := deploymentplan.Clone(d)
		c := managedNamedField(environmentPKIPod(copy)["containers"], "pki-controller")
		c["env"] = fields
		if err := b.checkTransport(copy); (err == nil) != want {
			t.Fatalf("transport pins %v, want accepted=%t, got %v", fields, want, err)
		}
	}
	check(true, pin(state), pin(direct))
	check(true, pin(state), pin(bundle))
	check(true, pin(state), pin(bundle), pin(direct))
	check(false, pin(state))
	check(false, pin(bundle), pin(direct))
	for _, name := range []string{state, direct, bundle} {
		fields := []any{pin(state), pin(bundle), pin(direct)}
		check(false, append(fields, pin(name))...)
		for _, f := range fields {
			v := deploymentplan.Map(f)
			if v["name"] != name {
				continue
			}
			v["value"] = deploymentplan.Digest("foreign")
			check(false, fields...)
			v["value"] = b.CA.RootFingerprint
			v["valueFrom"] = map[string]any{"fieldRef": map[string]any{"fieldPath": "metadata.name"}}
			check(false, fields...)
		}
	}
}
