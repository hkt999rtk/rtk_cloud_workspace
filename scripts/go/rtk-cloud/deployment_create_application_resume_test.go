package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func applicationResumeFixture(t *testing.T, env string, videoRevision ...string) (*environmentCreateExecution, *createApplicationResume, *normalTailE2EBackend, applicationResumeExecutor) {
	t.Helper()
	cfg, store, op, a := createStateFixture(t, env, videoRevision...)
	e, err := startEnvironmentCreateExecution(t.Context(), cfg, a, op, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	seedApplicationResumeJournal(t, e)
	c, err := inspectCreateRecoveryCheckpoint(cfg, store)
	if err != nil || c.Profile != applicationResumeProfile || len(c.Journal.Entries) != 168 {
		t.Fatalf("profile %q: %v", c.Profile, err)
	}
	r := &createApplicationResume{count: 168, prefixSHA: deploymentplan.Digest(c.Journal.Entries)}
	backend := &normalTailE2EBackend{e: e, objects: map[string]deploymentplan.Object{}, writes: map[string]int{}}
	b := &completedPublicationBackend{freshStageBackend{backend}}
	for _, stage := range []string{"application-initial-crls", "managed-application-owners"} {
		obj := deploymentplan.Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": deploymentplan.Object{"name": stage, "namespace": e.Journal.Stack + "-video-cloud", "labels": deploymentplan.Object{"rtk.realtek.com/stack": e.Journal.Stack, "app.kubernetes.io/managed-by": "rtk-cloud"}}, "data": deploymentplan.Object{"stage": stage}}
		defs := []deploymentplan.Definition{{Object: obj, Phase: "bootstrap"}}
		child, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: env, Stack: e.Journal.Stack, Operation: "scoped", ConfigurationSHA256: deploymentplan.Digest(cfg), ReleaseSHA256: deploymentplan.Digest("release"), BindingsSHA256: environmentCreateStageBindingsSHA(stage, defs)}, defs, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.stages = append(r.stages, applicationResumeStage{stage, child})
	}
	check := func(ctx context.Context, _ *deploymentplan.Plan) error { return e.Check(ctx) }
	apply := func(ctx context.Context, name string, p *deploymentplan.Plan) error {
		return executeEnvironmentCreateStagePlan(ctx, store, e, name, p, b, check, check, check, func(context.Context) error { return nil }, io.Discard)
	}
	return e, r, backend, apply
}

func TestApplicationResume168OriginalJournal(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, r, b, apply := applicationResumeFixture(t, env)
			if err := r.apply(t.Context(), e, apply); err != nil {
				t.Fatal(err)
			}
			var saved environmentCreateJournal
			if err := readExecutionJSON(e.JournalPath, &saved); err != nil || len(saved.Entries) != 170 || deploymentplan.Digest(saved.Entries[:168]) != r.prefixSHA {
				t.Fatalf("journal readback: %v", err)
			}
			for i, stage := range r.stages {
				key := "kubernetes/" + stage.name
				if saved.Entries[168+i].Key != key || b.writes[stage.plan.Resources[0].ID] != 1 {
					t.Fatal("wrong order or duplicate write", key)
				}
				if _, _, err := managedTransportPostAcceptedStage(e.Store, e, key); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.apply(t.Context(), e, apply); err == nil || len(b.writes) != 2 || applicationResumeCheckpoint(saved) {
				t.Fatal("replayed completed owners")
			}
		})
	}
}

func TestApplicationResumeStopsBeforeOwners(t *testing.T) {
	e, r, b, apply := applicationResumeFixture(t, "staging")
	stop := errors.New("CRL acceptance blocked")
	calls := 0
	if err := r.apply(t.Context(), e, func(context.Context, string, *deploymentplan.Plan) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Fatal("passed failed CRL stage", err)
	}
	if err := r.apply(t.Context(), e, func(context.Context, string, *deploymentplan.Plan) error { return nil }); err == nil {
		t.Fatal("accepted absent child receipt")
	}
	for _, change := range []func(*environmentCreateJournal){
		func(j *environmentCreateJournal) { j.Entries[167].Receipt = nil },
		func(j *environmentCreateJournal) { j.Entries[157].State = "pending" },
		func(j *environmentCreateJournal) { j.Entries[161].Key = j.Entries[167].Key },
		func(j *environmentCreateJournal) { j.Entries[160].Key = "kubernetes/other" },
		func(j *environmentCreateJournal) { j.Entries[0].Key = "kubernetes/managed-application-owners" },
		func(j *environmentCreateJournal) { j.Environment = "dev" },
		func(j *environmentCreateJournal) { j.PlanSHA256 = deploymentplan.Digest("other") },
		func(j *environmentCreateJournal) { j.CompletedAt = time.Now() },
	} {
		j := e.Journal
		j.Entries = append([]environmentCreateJournalEntry(nil), j.Entries...)
		change(&j)
		if applicationResumeCheckpoint(j) {
			t.Fatal("unsafe checkpoint accepted")
		}
	}
	e.Journal.Entries[0].Receipt = mustProviderRecoveryJSON(map[string]string{"id": "drift"})
	if err := r.apply(t.Context(), e, apply); err == nil || len(b.writes) != 0 || len(e.Journal.Entries) != 168 {
		t.Fatal("drift admitted or wrote resources")
	}
}

// The first three receipts precede both admissions. Bucket and kube access
// precede only the second one. They must still match the archived executions.
func TestApplicationResumeLinkedProviderAdmissions(t *testing.T) {
	cfg, store, operator, a := createStateFixture(t, "staging")
	root, err := startEnvironmentCreateExecution(t.Context(), cfg, a, operator, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	j, p := providerRecoveryJournalFixture()
	p.Environment, p.Stack = cfg.Environment, root.Journal.Stack
	add := func(e *environmentCreateExecution, entries []environmentCreateJournalEntry) {
		for _, entry := range entries {
			entry.StartedAt = time.Now().UTC()
			entry.CompletedAt = entry.StartedAt
			e.Journal.Entries = append(e.Journal.Entries, entry)
		}
		if err := e.save(); err != nil {
			t.Fatal(err)
		}
	}
	fork := func(e *environmentCreateExecution) *environmentCreateExecution {
		next := environmentCreateProviderRecoveryPlan{Schema: "rtk-cloud.provider-create-recovery/v1", OriginalPlanSHA256: e.Journal.PlanSHA256, OriginalJournal: e.owner.Journal, OriginalJournalSHA256: deploymentplan.Digest(e.Journal), OriginalOwnerSHA256: deploymentplan.Digest(e.owner), Plan: p}
		proof := pendingBucketTestAdmission(t, store, next)
		child, err := forkProviderCreateRecovery(e, next, deploymentplan.Digest(next), deploymentplan.Digest(proof))
		if err != nil {
			t.Fatal(err)
		}
		return child
	}
	add(root, j.Entries[:3])
	first := fork(root)
	defer first.Close()
	add(first, j.Entries[3:6])
	second := fork(first)
	defer second.Close()
	for _, entry := range second.Journal.Entries {
		if _, err := openBaoFirstCompletedEntry(second.Journal, entry.Key, "provider"); err == nil {
			t.Fatal("fixture does not exercise pre-handoff receipts")
		}
		got, err := originalCreateProviderEntry(second, entry.Key)
		if err != nil || deploymentplan.Digest(got) != deploymentplan.Digest(entry) {
			t.Fatal(entry.Key, err)
		}
	}
	for _, change := range []func(*environmentCreateJournal){
		func(j *environmentCreateJournal) { j.OriginalJournalSHA256 = deploymentplan.Digest("other") },
		func(j *environmentCreateJournal) { j.ArtifactSHA256 = deploymentplan.Digest("other") },
		func(j *environmentCreateJournal) { j.ProviderMaterialPlanSHA256 = deploymentplan.Digest("other") },
		func(j *environmentCreateJournal) { j.Entries = append(j.Entries, j.Entries[0]) },
	} {
		saved := second.Journal
		change(&second.Journal)
		if _, err := originalCreateProviderEntry(second, "lke"); err == nil {
			t.Fatal("accepted altered admission chain")
		}
		second.Journal = saved
	}
	second.Journal.Entries[0].Receipt = mustProviderRecoveryJSON(map[string]string{"test": "drift"})
	if _, err := originalCreateProviderEntry(second, "lke"); err == nil {
		t.Fatal("accepted changed provider receipt")
	}
}

func TestApplicationResumeKeepsCompletedCRLChild(t *testing.T) {
	e, r, b, apply := applicationResumeFixture(t, "staging")
	if err := apply(t.Context(), r.stages[0].name, r.stages[0].plan); err != nil {
		t.Fatal(err)
	}
	r.prefixSHA = deploymentplan.Digest(e.Journal.Entries)
	r.count = len(e.Journal.Entries)
	if r.count != 169 || !applicationResumeCheckpoint(e.Journal) {
		t.Fatal("lost accepted CRL checkpoint")
	}
	native, _, _ := unifiedSessionNativeBackend(t, e.Store, b.objects, nil)
	runtime := environmentCreateBootstrapRuntime{Execution: e, Backend: native}
	crls := r.stages[0]
	frozen, err := qualifyApplicationResumeStage(t.Context(), deploymentConfig{Environment: "staging"}, nil, runtime, crls.name, nil, nil)
	if err != nil || frozen.SHA256() != crls.plan.SHA256() {
		t.Fatal("lost accepted child input", err)
	}
	if err := r.apply(t.Context(), e, apply); err != nil {
		t.Fatal(err)
	}
	if len(e.Journal.Entries) != 170 || b.writes[r.stages[0].plan.Resources[0].ID] != 1 || b.writes[r.stages[1].plan.Resources[0].ID] != 1 {
		t.Fatal("duplicated CRLs or owners")
	}
}

func TestApplicationResumeRejectsForeignChild(t *testing.T) {
	e, r, b, apply := applicationResumeFixture(t, "staging")
	r.stages[1].plan.Environment = "dev"
	if err := r.apply(t.Context(), e, apply); err == nil || len(b.writes) != 0 {
		t.Fatal("admitted a foreign child")
	}
}

func seedApplicationResumeJournal(t *testing.T, e *environmentCreateExecution) {
	t.Helper()
	add := func(key, phase string) {
		now := time.Now().UTC()
		e.Journal.Entries = append(e.Journal.Entries, environmentCreateJournalEntry{Key: key, Phase: phase, IntentSHA256: deploymentplan.Digest(key), StartedAt: now, CompletedAt: now, State: "completed", Receipt: mustProviderRecoveryJSON(map[string]string{"id": key})})
	}
	for i := len(e.Journal.Entries); i < 156; i++ {
		add(fmt.Sprintf("prior-%d", i), "bootstrap")
	}
	for _, owner := range []string{"video-cloud-api-pki", "video-cloud-api-app-pki"} {
		retire := "retire-pki-export-" + owner + "-" + e.Journal.PlanSHA256[:12]
		add("kubernetes/server-enrollment-"+owner, "server-enrollment-"+owner)
		add("kubernetes/server-custody-"+owner, "server-custody-"+owner)
		add("server-export-"+owner, "bootstrap")
		add(retire, "bootstrap")
		add("kubernetes/"+retire, retire)
		add("kubernetes/server-secret-"+owner, "server-secret-"+owner)
	}
	if err := e.save(); err != nil {
		t.Fatal(err)
	}
}

func TestApplicationResumeReviewOnly(t *testing.T) {
	args := []string{"--environment", "staging", "--parent-plan-sha256", strings.Repeat("a", 64)}
	for _, extra := range [][]string{{"--execute", "--confirm", "video-cloud-staging", "--review-sha256", strings.Repeat("b", 64)}, {"--confirm", "video-cloud-staging"}, {"--review-sha256", strings.Repeat("b", 64)}} {
		if err := runDeployment(append([]string{applicationReviewCommand}, append(args, extra...)...)); err == nil {
			t.Fatal("review accepted execution flags")
		}
	}
	e, r, _, _ := applicationResumeFixture(t, "staging")
	before := createBootstrapStateSnapshot(t, e.Store.Root)
	cfg := deploymentConfig{Environment: "staging", Values: map[string]string{"CLOUD_STACK_NAME": e.Journal.Stack, "PKI_STATE_BACKEND": "openbao"}}
	if err := reviewCreateApplication(t.Context(), cfg, e, nil, io.Discard); err == nil {
		t.Fatal("incomplete plan admitted")
	}
	runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, Backend: environmentKubernetesBackend{Store: e.Store}}
	plan := &environmentCreatePlan{Environment: cfg.Environment, Stack: e.Journal.Stack, OpenBaoFirst: true}
	if err := r.prepare(t.Context(), cfg, plan, nil, &runtime, ""); err == nil {
		t.Fatal("missing issuer files admitted")
	}
	cfg.Environment = "dev"
	if err := reviewCreateApplication(t.Context(), cfg, e, nil, io.Discard); err == nil {
		t.Fatal("cross-environment review")
	}
	assertRecoveryContractReadOnly(t, e.Store, before)
}

func TestApplicationResumeRendersFrozenOwners(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, p, release, runtime, s, roots, intermediates, initial := createApplicationFinalizeFixture(t, env)
			cfg.Values["PKI_STATE_BACKEND"], cfg.Values["PKI_STATE_KV_MOUNT"], cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "identities", "30s"
			e, r, _, _ := applicationResumeFixture(t, env)
			store, generation := e.Store, e.Journal.PlanSHA256
			for _, key := range []string{"emqx-dashboard-password", "mqtt-broker-auth", "emqx-handoff-api-key", "emqx-handoff-api-secret"} {
				if err := store.write("runtime/"+key, []byte("isolated-original-"+key), false); err != nil {
					t.Fatal(err)
				}
			}
			binding, err := createEnvironmentCustodyBinding(cfg, p, generation, "")
			if err != nil {
				t.Fatal(err)
			}
			binding.ServiceRootSHA256 = s.Root.RootFingerprint
			rel := filepath.Join("deployment", "create", "material", generation, "openbao-transport", "ca.crt")
			runtime.OpenBao.CACertPath = filepath.Join(store.Root, rel)
			if err := store.write(rel, []byte(s.Root.Certificate), false); err != nil {
				t.Fatal(err)
			}
			trust, err := renderEnvironmentCustodyTrust(cfg, generation, s.Root.Certificate, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join("deployment", "create", generation, "custody")
			if err := store.write(filepath.Join(dir, "transport.json"), []byte(deploymentplan.String(deploymentplan.Map(trust[0].Object["data"])["transport.json"])), false); err != nil {
				t.Fatal(err)
			}
			intent := mustProviderRecoveryJSON(deploymentplan.Object{"schema": "rtk.custody.bootstrap/v1", "environment": env, "generation": generation, "mount": "identities", "cas_required": true, "owners": binding.Owners})
			if err := store.write(filepath.Join(dir, "owners.json"), intent, false); err != nil {
				t.Fatal(err)
			}
			hash, err := environmentCreatePlanSHA256(intent)
			if err != nil {
				t.Fatal(err)
			}
			entry := &e.Journal.Entries[0]
			entry.Key, entry.IntentSHA256, entry.Receipt = "workload-custody-initialize", hash, mustProviderRecoveryJSON(map[string]string{"scope_sha256": hash})
			if err := e.save(); err != nil {
				t.Fatal(err)
			}
			r.prefixSHA = deploymentplan.Digest(e.Journal.Entries)
			r.roots, r.intermediates = roots, intermediates
			r.crls = &applicationCRLs{digests: map[string]string{s.Root.ID: deploymentplan.Digest("test-crl")}}
			runtime.Execution, runtime.ExecutionSHA256, runtime.Custody, runtime.AcceptedIssuerEnrollment = e, generation, binding, &s
			runtime.Backend, _, _ = unifiedSessionNativeBackend(t, store, map[string]deploymentplan.Object{}, nil)
			plan := &environmentCreatePlan{Environment: env, Stack: p.Stack, ConfigurationSHA256: deploymentplan.Digest(cfg), Release: release, Bootstrap: p}
			ctx := withEnvironmentCreateBootstrapRuntime(t.Context(), runtime)
			if err := ensurePrivateDirectory(filepath.Join(store.Root, "deployment", "tmp")); err != nil {
				t.Fatal(err)
			}
			inventory := func(context.Context, string) ([]deploymentplan.Object, error) { return nil, nil }
			before := createBootstrapStateSnapshot(t, store.Root)
			if err := r.planOwners(ctx, cfg, plan, runtime, initial, inventory, ""); err != nil {
				t.Fatal(err)
			}
			if len(r.stages) != 2 || len(r.stages[0].plan.Resources) < 6 || !environmentPreflightDigest.MatchString(r.proof) {
				t.Fatal("missing CRL or application plans")
			}
			for _, stage := range r.stages {
				for _, obj := range stage.plan.Resources {
					if obj.Action == "retire" || strings.Contains(obj.ID, "pki-export-") || strings.Contains(obj.ID, "server-enrollment-") {
						t.Fatal("forbidden producer", obj.ID)
					}
				}
			}
			proof := r.proof
			if err := r.planOwners(ctx, cfg, plan, runtime, initial, inventory, ""); err != nil || r.proof != proof {
				t.Fatal("unstable qualification", err)
			}
			r.crls.digests[s.Root.ID] = deploymentplan.Digest("new-crl")
			if err := r.admitOwners(ctx, cfg, plan, runtime, initial, inventory, proof, verifyApplicationPublications); err == nil || !strings.Contains(err.Error(), "qualified child inputs changed") {
				t.Fatal("stale CRL admitted", err)
			}
			r.crls.digests[s.Root.ID] = deploymentplan.Digest("test-crl")
			// The fake history omits enrollment. A compiled plan alone
			// must never qualify, including on the first preflight.
			if err := r.admitOwners(ctx, cfg, plan, runtime, initial, inventory, "", verifyApplicationPublications); err == nil || !strings.Contains(err.Error(), "boundary=enrollment") {
				t.Fatal("preflight omitted the original enrollment check", err)
			}
			// With the exact proof we must still reject the missing native
			// enrollment, even after the recipes and input digest matched.
			if err := r.admitOwners(ctx, cfg, plan, runtime, initial, inventory, proof, verifyApplicationPublications); err == nil || !strings.Contains(err.Error(), "boundary=enrollment") {
				t.Fatal("execution omitted the original enrollment check", err)
			}
			r.clients = "changed"
			if err := r.admitOwners(ctx, cfg, plan, runtime, initial, inventory, proof, verifyApplicationPublications); err == nil || !strings.Contains(err.Error(), "qualified child inputs changed") {
				t.Fatal("changed client inventory accepted")
			}
			_, renewal, _, _, _ := applicationRenewalFixture(t, env)
			renewal.source.Session = s.BootstrapSessionID
			renewal.recovery.Intent.SessionID = s.BootstrapSessionID
			renewal.definition = applicationSessionDefinitionFixture(t, env, renewal)
			renewal.mount = applicationMount{Node: "broker-a", ClaimUID: "source-claim", NodeUID: "original-node"}
			if err := renewal.mount.pin(renewal.definition.Object); err != nil {
				t.Fatal(err)
			}
			r.renewal = renewal
			if err := r.planOwners(ctx, cfg, plan, runtime, initial, inventory, ""); err != nil {
				t.Fatal("expired application session qualification", err)
			}
			if renewal.authorized != "" || renewal.recovery.Candidate == nil || r.proof == proof {
				t.Fatal("preflight authorized mutation or omitted renewal input")
			}
			proof = r.proof
			if err := r.planOwners(ctx, cfg, plan, runtime, initial, inventory, ""); err != nil || r.proof != proof {
				t.Fatal("unstable renewal", err)
			}
			renewal.mount.NodeUID = "replacement"
			if err := r.admitOwners(ctx, cfg, plan, runtime, initial, inventory, proof, verifyApplicationPublications); err == nil || !strings.Contains(err.Error(), "qualified child inputs changed") {
				t.Fatal("stale mount approval accepted", err)
			}
			if _, err := renewal.activate(ctx, cfg, p, runtime, nil); err == nil {
				t.Fatal("qualification authorized the successor Job")
			}
			assertRecoveryContractReadOnly(t, store, before)
		})
	}
}

func TestApplicationResumeHistory(t *testing.T) {
	e, r, _, _ := applicationResumeFixture(t, "staging")
	ctx := t.Context()
	cfg := deploymentConfig{Environment: "staging", Values: map[string]string{"CLOUD_STACK_NAME": e.Journal.Stack, "PKI_STATE_BACKEND": "openbao"}}
	plan := &environmentCreatePlan{Environment: cfg.Environment, Stack: e.Journal.Stack, OpenBaoFirst: true, Bootstrap: environmentCreateBootstrapPlan{ProductIdentities: []environmentCreateProductIdentity{{Subject: "service:ota"}}}}
	before := createBootstrapStateSnapshot(t, e.Store.Root)
	for _, mode := range []string{"original", "wrong-generation", "wrong-authority", "missing-secret", "changed-owner", "extra-client", "expired", "changed-intermediate"} {
		t.Run(mode, func(t *testing.T) {
			runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, Backend: environmentKubernetesBackend{Store: e.Store}}
			root := environmentCreateRegisteredIssuer{ID: "service", RootFingerprint: deploymentplan.Digest("service")}
			issuer := environmentCreateRegisteredIssuer{ID: "original", Document: map[string]any{"original": true}}
			ca := deploymentplan.Digest("transport")
			fail := errors.New("unverified " + mode)
			var stages []string
			read := applicationHistoryReader{
				registry: func() error {
					r.roots["service"] = root
					r.roots["openbao_tls"] = environmentCreateRegisteredIssuer{RootFingerprint: ca}
					r.intermediates["service"] = issuer
					return nil
				},
				custody: func() (*environmentCustodyBinding, error) {
					c := &environmentCustodyBinding{Generation: e.Journal.PlanSHA256, ServiceRootSHA256: root.RootFingerprint, OpenBaoRootSHA256: ca}
					if mode == "wrong-generation" {
						c.Generation = deploymentplan.Digest("other")
					}
					if mode == "wrong-authority" {
						c.ServiceRootSHA256 = ca
					}
					return c, nil
				},
				publications: func(s environmentCreateServiceCeremony) error {
					if mode == "missing-secret" || s.Root.ID != root.ID {
						return fail
					}
					return nil
				},
				stage: func(name string) error {
					stages = append(stages, name)
					if mode == "changed-owner" {
						return fail
					}
					return nil
				},
				clients: func(_ environmentCreateServiceCeremony, subjects []string) (string, error) {
					if mode == "extra-client" || len(subjects) != 9 {
						return "", fail
					}
					return deploymentplan.Digest(subjects), nil
				},
				session: func(actual environmentCreateRegisteredIssuer, required bool) (environmentCreateServiceCeremony, error) {
					if mode == "expired" || !required || actual.ID != root.ID {
						return environmentCreateServiceCeremony{}, fail
					}
					current := issuer
					if mode == "changed-intermediate" {
						current.Document = map[string]any{"other": true}
					}
					return environmentCreateServiceCeremony{Root: actual, Intermediate: current}, nil
				},
			}
			err := r.verifyHistory(ctx, cfg, plan, &runtime, io.Discard, read)
			if mode == "original" {
				if err != nil || runtime.AcceptedIssuerEnrollment == nil || strings.Join(stages, ",") != "application-client-enrollment,app-intermediate-trust,transport-managed-hosts" {
					t.Fatal(err, stages)
				}
			} else if err == nil || runtime.AcceptedIssuerEnrollment != nil {
				t.Fatal("accepted incomplete lineage")
			}
			assertRecoveryContractReadOnly(t, e.Store, before)
		})
	}
}

func TestApplicationResumeProductSession(t *testing.T) {
	cfg := deploymentConfig{Environment: "staging", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-staging"}}
	now := time.Now().UTC()
	intent := createServiceSessionIntent{SessionID: "seed", IssuerID: "service", RootSHA: "root", Subjects: []string{"service:certissuer", "service:ota"}}
	original := managedSessionState{Session: intent.SessionID, Issuer: intent.IssuerID, Root: intent.RootSHA, Fingerprint: deploymentplan.Digest("original"), Status: "active", Subjects: intent.Subjects, Expires: now.Add(time.Second), Installed: []string{"service:certissuer"}}
	for _, mode := range []string{"active", "deadline", "expired", "extended", "changed-key", "successor", "extra-active", "wrong-subjects", "already-installed", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			current, at := original, now
			switch mode {
			case "deadline":
				at = current.Expires
			case "expired":
				at = current.Expires.Add(time.Nanosecond)
			case "extended":
				current.Expires = current.Expires.Add(time.Hour)
			case "changed-key":
				current.Fingerprint = deploymentplan.Digest("other")
			case "successor":
				current.Session = "other"
			case "extra-active":
				current.OtherActive = 1
			case "wrong-subjects":
				current.Subjects = []string{"service:ota"}
			case "already-installed":
				current.Installed = intent.Subjects
			case "duplicate":
				current.Installed = []string{"service:certissuer", "service:certissuer"}
			}
			if err := verifyApplicationProductSession(cfg, intent, original, current, at); (err == nil) != (mode == "active") {
				t.Fatal("unexpected product enrollment authorization", err)
			}
		})
	}
}

func TestApplicationResumeReviewFences(t *testing.T) {
	e, r, _, _ := applicationResumeFixture(t, "staging")
	var out strings.Builder
	if err := reportApplicationReview(t.Context(), e, &out, func() error { return r.check(t.Context(), e) }); err != nil || !strings.Contains(out.String(), "PASS scope=application-resume") || !strings.Contains(out.String(), "completed=168") || !strings.Contains(out.String(), "deployment_authorized=false") {
		t.Fatal(err, out.String())
	}
	out.Reset()
	if err := reportApplicationReview(t.Context(), e, &out, func() error { e.Journal.Entries[0].Receipt = nil; return nil }); err == nil || strings.Contains(out.String(), "PASS") {
		t.Fatal("lost journal fence")
	}
}

func TestApplicationResumeOrphanInput(t *testing.T) {
	e, r, _, _ := applicationResumeFixture(t, "staging")
	first := r.stages[0]
	if err := saveEnvironmentCreateStageInput(t.Context(), e.Store, e, first.name, first.plan); err != nil {
		t.Fatal(err)
	}
	if _, err := qualifyApplicationResumeStage(t.Context(), deploymentConfig{}, nil, environmentCreateBootstrapRuntime{Execution: e}, first.name, nil, nil); err == nil || !strings.Contains(err.Error(), "without a parent receipt") {
		t.Fatal("orphaned child admitted", err)
	}
}

func TestApplicationResumeProofReadback(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, store, operator, prior := createStateFixture(t, env)
			gen, err := invalidateEnvironmentPreflightProofWithToken(cfg)
			if err != nil {
				t.Fatal(err)
			}
			publish := func(proof string, q deploymentplan.Qualification) (*environmentCreateArtifact, error) {
				return publishOpenBaoFirstQualification(t.Context(), cfg, gen, prior.Plan, operator, q, prior.ReleaseProofs, proof)
			}
			proof := deploymentplan.Digest("frozen application stages")
			for _, invalid := range []string{"", prior.PlanSHA256} {
				if _, err := publish(invalid, prior.Qualification); err == nil {
					t.Fatal("missing checkpoint binding")
				}
			}
			incomplete := prior.Qualification
			incomplete.Gates = incomplete.Gates[:5]
			if _, err := publish(proof, incomplete); err == nil {
				t.Fatal("missing sixth gate")
			}
			if active, err := readEnvironmentPreflightActive(store); err != nil || active.Decision != "NO-GO" {
				t.Fatal("stale authorization", err)
			}
			a, err := publish(proof, prior.Qualification)
			if err != nil {
				t.Fatal(err)
			}
			if a.Generation != gen || len(a.Qualification.Gates) != 6 || a.PlanSHA256 != prior.PlanSHA256 {
				t.Fatal("wrong GO")
			}
			for _, gate := range a.Qualification.Gates {
				if gate.ID == "deployment.create.bootstrap" && gate.EvidenceSHA256 != proof {
					t.Fatal("GO lost application binding")
				}
			}
		})
	}
}

func TestApplicationResumeExpiredRegistrySession(t *testing.T) {
	e, _, _, _ := applicationResumeFixture(t, "staging")
	cfg := deploymentConfig{Environment: "staging", Values: map[string]string{"CLOUD_STACK_NAME": e.Journal.Stack}}
	subjects, err := environmentCreateBootstrapSubjects(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stack := e.Journal.Stack
	intent := createServiceSessionIntent{SessionID: "11111111-1111-4111-8111-111111111111", IssuerID: "issuer", RootSHA: deploymentplan.Digest("root"), Subjects: subjects, Namespaces: []string{stack + "-video-cloud", stack + "-account-manager", stack + "-secrets"}}
	state := managedSessionState{Session: intent.SessionID, Issuer: intent.IssuerID, Root: intent.RootSHA, Fingerprint: deploymentplan.Digest("original"), Subjects: subjects, Status: "active", Expires: time.Now().UTC().Add(-time.Minute)}
	cleanup := environmentBootstrapCleanupBinding{Version: 1, Environment: cfg.Environment, SessionID: intent.SessionID, NamespaceUID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", SecretUID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", PolicySHA256: deploymentplan.Digest("policy"), KubernetesCA: base64.StdEncoding.EncodeToString(testOpenBaoCAPEM(t))}
	observed := createServiceSessionObserved{Cleanup: cleanup, Reader: "pki-bootstrap-custody-" + e.Journal.PlanSHA256[:12], UIDs: map[string]string{}, Session: mustProviderRecoveryJSON(state)}
	for i, ns := range intent.Namespaces {
		observed.UIDs[ns] = []string{cleanup.SecretUID, "cccccccc-cccc-4ccc-8ccc-cccccccccccc", "dddddddd-dddd-4ddd-8ddd-dddddddddddd"}[i]
	}
	for file, value := range map[string]any{"session-intent": intent, "session-observed": observed, "intermediate-active": map[string]string{"issuer_id": intent.IssuerID}} {
		if err := e.Store.write(filepath.Join("deployment/create", e.Journal.PlanSHA256, "bootstrap/service", file+".json"), mustProviderRecoveryJSON(value), false); err != nil {
			t.Fatal(err)
		}
	}
	deploymentRuntimeTestKubectl(t, "case \"$*\" in\n *'PGOPTIONS=-c default_transaction_read_only=on'*'registry-read SELECT '*'pki_deployment_bootstrap_sessions'*) printf '%s' '"+string(mustProviderRecoveryJSON(state))+"' ;;\n *) exit 99 ;;\nesac\n")
	b := environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("isolated fixture")}
	if err := ensurePrivateDirectory(filepath.Join(e.Store.Root, "deployment", "tmp")); err != nil {
		t.Fatal(err)
	}
	before := createBootstrapStateSnapshot(t, e.Store.Root)
	_, err = restoreRegisteredServiceSession(t.Context(), cfg, e.Store, e, b, environmentCreatePlan{Stack: stack}, environmentCreateRegisteredIssuer{RootFingerprint: intent.RootSHA}, &createApplicationResume{}, true)
	if err == nil || !strings.Contains(err.Error(), "original product enrollment session expired or changed") {
		t.Fatal("did not check live session expiry", err)
	}
	assertRecoveryContractReadOnly(t, e.Store, before)
}
