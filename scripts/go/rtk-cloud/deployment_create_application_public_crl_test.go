package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func seedApplicationRenewalStages(t *testing.T, e *environmentCreateExecution, syntheticRoute bool) *applicationSessionRenewal {
	t.Helper()
	env := e.Journal.Environment
	_, a, _, _, _ := applicationRenewalFixture(t, env)
	review := a.recovery.Review
	id := sessionRenewalUUID(e.Journal.PlanSHA256, review, a.recovery.Intent.SessionID)
	a.recovery.RenewedIntent.SessionID = id
	add := func(key, phase string, v deploymentplan.Object) {
		at := time.Now().UTC()
		e.Journal.Entries = append(e.Journal.Entries, environmentCreateJournalEntry{Key: key, Phase: phase, State: "completed", IntentSHA256: deploymentplan.Digest(v), StartedAt: at, CompletedAt: at, Receipt: mustProviderRecoveryJSON(v)})
	}
	policy := func(name string) {
		add("openbao-policy-"+name, "bootstrap", deploymentplan.Object{"environment": env, "policy": name, "policy_sha256": deploymentplan.Digest(name)})
	}
	role := func(account, name string) {
		role := account + "-" + env
		v := deploymentplan.Object{"role": role, "namespace": e.Journal.Stack + "-video-cloud", "service_accounts": []string{account}, "policies": []string{name}, "audience": "openbao", "ttl": "15m", "no_default_policy": true}
		add("openbao-role-"+role+"-"+deploymentplan.Digest(v)[:12], "bootstrap", v)
	}
	stage := func(name string) {
		// Owner lookup walks each intervening recorded child before the
		// original Controller and CertIssuer. Supply a real, distinct plan.
		child := deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: env, Stack: e.Journal.Stack, Operation: "scoped", BindingsSHA256: deploymentplan.Digest(name)}}
		sha := child.SHA256()
		if err := e.Store.write(filepath.Join("deployment/rollback", sha, "plan.json"), mustProviderRecoveryJSON(child), false); err != nil {
			t.Fatal(err)
		}
		add("kubernetes/"+name, name, deploymentplan.Object{"plan_sha256": sha})
	}
	name := "rtk-" + env + "-service-bootstrap-" + id
	policy(name)
	role("pki-service-bootstrap", name)
	job := applicationRenewalPrefix + review
	add("kubernetes/"+job, job, applicationForwardReceipt(applicationFailedJob{}, job+"-rwo", deploymentplan.Digest(job+"-rwo"), id, "node"))
	stage(job + "-rwo")
	stage("service-custody-reader-renewal-" + review)
	stage("service-credential-secrets-renewal-" + review)
	cleanup := "create-" + id + "-cleanup-controller"
	policy(cleanup)
	role("pki-controller", cleanup)
	stage("application-initial-crls")
	stage("managed-application-owners")
	if syntheticRoute {
		stage("native-app-routing-profile")
		add("native-app-routing-profile-proof", "bootstrap", deploymentplan.Object{"environment": env})
	}

	if err := e.save(); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestApplicationPublicCRLRouting(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, r, _, _ := applicationResumeFixture(t, env)
			a := seedApplicationRenewalStages(t, e, true)
			j := e.Journal
			if len(j.Entries) != 180 || applicationRoutingReview(j) != a.recovery.Review {
				t.Fatal("routing checkpoint not selected")
			}
			if profile, _ := createRecoveryCheckpointProfile(j); profile != applicationResumeProfile {
				t.Fatal(profile)
			}
			for _, i := range []int{167, 168, 169, 170, 171, 172, 173, 174, 175, 176, 177, 178, 179} {
				bad := j
				bad.Entries = append([]environmentCreateJournalEntry(nil), j.Entries...)
				bad.Entries[i].State = "pending"
				if applicationRecoveryCheckpoint(bad) {
					t.Fatal("accepted pending or missing receipt", i)
				}
			}
			r.routed, r.renewal, r.count, r.prefixSHA = true, a, 180, deploymentplan.Digest(j.Entries)
			r.publicCRLReview = deploymentplan.Digest("review")
			r.proof = deploymentplan.Digest("proof")
			a.authorized = r.proof
			before := createBootstrapStateSnapshot(t, e.Store.Root)
			noReplay := func(context.Context, string, *deploymentplan.Plan) error {
				t.Fatal("unexpected owner write")
				return nil
			}
			noSigning := func() error { t.Fatal("unexpected signing"); return nil }
			if err := r.apply(t.Context(), e, noReplay, noSigning); err != nil {
				t.Fatal(err)
			}
			if err := r.apply(t.Context(), e, noReplay, noSigning); err == nil {
				t.Fatal("reused authorization")
			}
			assertRecoveryContractReadOnly(t, e.Store, before)
		})
	}
}

func TestApplicationPublicCRLNineACKs(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg, a, _, next, now := applicationRenewalFixture(t, env)
			old := a.source
			first := old
			first.Installed = nil
			old.Status, old.OtherActive = "expired", 1
			next.Installed = []string{factoryACKSubject}
			before := deploymentplan.Digest([]managedSessionState{old, next})
			pair := func(x, y managedSessionState) (*applicationSessionRenewal, error) {
				return routedSessionPair(cfg, a.recovery.Review, deploymentplan.Digest(env), a.recovery.Intent, a.recovery.RenewedIntent, first, next, x, y, now)
			}
			result, err := pair(old, next)
			if err != nil || len(result.source.Installed) != 8 || len(result.products()) != 5 || before != deploymentplan.Digest([]managedSessionState{old, next}) {
				t.Fatal("original ACKs", err)
			}
			elapsed := next
			elapsed.Expires = now
			original := old
			original.OtherActive = 0
			for _, status := range []string{"active", "expired"} {
				live := elapsed
				live.Status = status
				got, err := routedSessionPair(cfg, a.recovery.Review, deploymentplan.Digest(env), a.recovery.Intent, a.recovery.RenewedIntent, first, elapsed, original, live, now)
				if err != nil || got.prior == nil || !slices.Equal(got.pending, a.products()) || len(got.pending) != 5 {
					t.Fatal("second expiry", status, err)
				}
			}
			assertCode := func(err error, code string) {
				t.Helper()
				b, ok := err.(*deploymentplan.Blocker)
				if !ok || b.ID != "deployment.create.bootstrap.renewal."+code {
					t.Fatal("expected", code, err)
				}
			}
			service := environmentCreateServiceCeremony{BootstrapSessionID: elapsed.Session, Root: environmentCreateRegisteredIssuer{RootFingerprint: elapsed.Root}, Intermediate: environmentCreateRegisteredIssuer{ID: elapsed.Issuer}}
			assertCode(a.checkSuccessor(service, elapsed, now, false), "expired")
			wrong := elapsed
			wrong.Issuer = "foreign"
			assertCode(a.checkSuccessor(service, wrong, now, false), "identity")
			_, err = routedSessionPair(cfg, a.recovery.Review, deploymentplan.Digest(env), a.recovery.Intent, a.recovery.RenewedIntent, first, elapsed, original, wrong, now)
			assertCode(err, "identity")
			wrong = elapsed
			wrong.Installed = nil
			_, err = routedSessionPair(cfg, a.recovery.Review, deploymentplan.Digest(env), a.recovery.Intent, a.recovery.RenewedIntent, first, elapsed, original, wrong, now)
			assertCode(err, "acks")
			for _, mode := range []string{"old-ack", "foreign-ack", "expired", "concurrent", "fingerprint", "wrong-root", "duplicated", "missing", "old-issuer"} {
				x, y := old, next
				switch mode {
				case "old-ack":
					x.Installed = x.Installed[1:]
				case "foreign-ack":
					y.Installed = []string{"service:ota"}
				case "expired":
					y.Expires = now
				case "concurrent":
					x.OtherActive++
				case "fingerprint":
					y.Fingerprint = deploymentplan.Digest("changed")
				case "wrong-root":
					y.Root = deploymentplan.Digest("foreign")
				case "duplicated":
					y.Installed = []string{factoryACKSubject, factoryACKSubject}
				case "missing":
					y.Installed = nil
				case "old-issuer":
					x.Issuer = "other"
				}
				if _, err := pair(x, y); err == nil {
					t.Fatal("accepted", mode)
				}
			}
		})
	}
}

func exerciseApplicationPublicCRLReadback(t *testing.T, capture context.Context, admitted *environmentCreateArtifact, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, service environmentCreateServiceCeremony, core []deploymentplan.Definition, reads openBaoPublicCRLObservations, operator map[string]string, roots, intermediates map[string]environmentCreateRegisteredIssuer, renewal *applicationSessionRenewal) {
	t.Helper()
	e := runtime.Execution
	if len(e.Journal.Entries) != 180 || applicationRoutingReview(e.Journal) == "" {
		t.Fatal("missing checkpoint")
	}
	app := &createApplicationResume{count: 180, prefixSHA: deploymentplan.Digest(e.Journal.Entries), routed: true}
	app.renewal = renewal
	runtime.applicationResume = app
	records, err := reads.records(t.Context(), cfg, runtime, nil)
	if err != nil {
		t.Fatal(err)
	}
	app.crls = &applicationCRLs{digests: map[string]string{}}
	for _, record := range records {
		app.crls.digests[record.IssuerID] = record.Digest
	}
	before := deploymentplan.Digest(e.Journal)
	bind := func(write bool) error {
		return app.bindPublicCRLs(capture, cfg, plan, runtime, service, core, write, reads)
	}
	if err := bind(false); err == nil {
		t.Fatal("deployment created its own qualification")
	}
	if err := app.bindPublicCRLs(t.Context(), cfg, plan, runtime, service, core, true, reads); err == nil {
		t.Fatal("missing release gate publication")
	}
	gen, err := invalidateEnvironmentPreflightProofWithToken(cfg)
	if err != nil {
		t.Fatal(err)
	}
	app, checkResume := exerciseRoutedBootstrap(t, capture, cfg, plan, runtime, service, reads, operator, roots, intermediates, renewal, app.crls)
	runtime.applicationResume = app
	service.BootstrapSessionID = renewal.recovery.RenewedIntent.SessionID
	service.BootstrapCredentialSecret = "service-bootstrap-" + service.BootstrapSessionID
	review := app.publicCRLReview
	artifact, err := publishOpenBaoFirstQualification(t.Context(), cfg, gen, admitted.Plan, plan.OperatorSHA256, admitted.Qualification, admitted.ReleaseProofs, app.proof)
	if err != nil {
		t.Fatal("bootstrap GO readback", err)
	}
	var expected string
	for _, gate := range artifact.Qualification.Gates {
		if gate.ID == "deployment.create.bootstrap" {
			expected = gate.EvidenceSHA256
		}
	}
	if artifact.Qualification.Decision != "GO" || len(artifact.Qualification.Gates) != 6 || expected == "" || expected != app.proof {
		t.Fatal("lost bootstrap qualification")
	}
	checkResume(expected)
	if err := bind(false); err != nil || app.publicCRLReview != review {
		t.Fatal("reopened selected qualification", err)
	}
	q, ref, err := readSelectedOpenBaoPublicCRL(e.Store, e)
	if err != nil || q == nil || ref != review || q.SourcePlanSHA != "" || len(q.SourceJournal.Entries) != 180 || deploymentplan.Digest(q.SourceJournal) != before {
		t.Fatal("requires a future failed issuer or lost original receipts", err)
	}
	jobs := 0
	for _, resource := range q.Plan.Resources {
		if resource.Desired["kind"] != "Job" {
			continue
		}
		jobs++
		containers := certIssuerObjectList(environmentPKIPod(resource.Desired)["containers"])
		if len(containers) != 1 {
			t.Fatal("unexpected container")
		}
		command := certIssuerObjectList(deploymentplan.Map(containers[0])["command"])
		if len(command) < 2 || command[1] != "initialize-public-crl" {
			t.Fatal("not a public cache job", resource.ID)
		}
	}
	if jobs != 2 {
		t.Fatalf("expected two cache Jobs, got %d", jobs)
	}
	if _, exists, err := q.Plan.ReadExecution(e.Store.Root); err != nil || exists {
		t.Fatal("preflight started producer", err)
	}
	if err := app.planOwners(t.Context(), cfg, plan, runtime, nil, nil, expected); err != nil {
		t.Fatal(err)
	}
	for _, field := range []*string{&app.routingSHA, &app.renewal.recovery.OriginalKeySHA, &app.renewal.recovery.OriginalCSRSHA} {
		original := *field
		*field = deploymentplan.Digest("changed")
		if err := app.planOwners(t.Context(), cfg, plan, runtime, nil, nil, expected); err == nil {
			t.Fatal("GO accepted changed routing or key custody")
		}
		*field = original
	}
	app.publicCRLReview = deploymentplan.Digest("foreign")
	if err := app.planOwners(t.Context(), cfg, plan, runtime, nil, nil, expected); err == nil {
		t.Fatal("GO did not bind selected qualification")
	}
	if err := ensureEnvironmentCreateOpenBaoPublicCRLsWithObservations(t.Context(), cfg, e.Store, plan, runtime, service, core, []openBaoPublicCRLObservations{reads}); err == nil {
		t.Fatal("mismatched GO authorized execution")
	}
	path := filepath.Join(e.Store.Root, openBaoPublicCRLBase(q.Parent), ref, "qualification.json")
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) <= 256<<10 {
		t.Fatal(err, len(raw))
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := bind(false); err == nil {
		t.Fatal("tampered qualification admitted")
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := bind(false); err != nil || before != deploymentplan.Digest(e.Journal) {
		t.Fatal("journal changed", err)
	}
}
