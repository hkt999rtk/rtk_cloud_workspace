package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func applicationProductsFixture(t *testing.T, env string, videoRevision ...string) (*environmentCreateExecution, *createApplicationResume, environmentCreateServiceCeremony, *normalTailE2EBackend) {
	t.Helper()
	e, r, backend, apply := applicationResumeFixture(t, env, videoRevision...)
	a := seedApplicationRenewalStages(t, e, true)
	cfg, _, s, second, now := applicationRenewalFixture(t, env)
	second.Session = a.recovery.RenewedIntent.SessionID
	second.Status, second.Expires, second.Installed = "expired", now, []string{factoryACKSubject}
	a.prior = &applicationFactorySession{a.recovery.Review, a.recovery.RenewedIntent, second}
	a.pending = a.products()
	a.recovery.StaleRenewal = &createServiceSessionObserved{}
	a.recovery.OriginalKeySHA = deploymentplan.Digest("original-key")
	a.recovery.OriginalCSRSHA = deploymentplan.Digest("original-csr")
	review := a.prior.productReview()
	session := sessionRenewalUUID(e.Journal.PlanSHA256, review, second.Session)
	s.BootstrapSessionID, s.CustodyReader, s.BootstrapCredentialNamespace, s.BootstrapClaim = session, "pki-bootstrap-custody-"+e.Journal.PlanSHA256[:12], e.Journal.Stack+"-video-cloud", "pki-service-bootstrap-state"
	add := applicationReceiptFixture(e)
	grant := func(account, name string) {
		add("openbao-policy-"+name, deploymentplan.Object{"environment": env, "policy": name, "policy_sha256": deploymentplan.Digest(name)})
		policies := []string{name}
		if account == "pki-controller" {
			policies = environmentCreateControllerPolicies(environmentCreateBootstrapRuntime{Execution: e})
		}
		role := account + "-" + env
		v := deploymentplan.Object{"role": role, "namespace": s.BootstrapCredentialNamespace, "service_accounts": []string{account}, "policies": policies, "audience": "openbao", "ttl": "15m", "no_default_policy": true}
		add("openbao-role-"+role+"-"+deploymentplan.Digest(v)[:12], v)
	}
	grant("pki-service-bootstrap", "rtk-"+env+"-service-bootstrap-"+session)
	add("kubernetes/service-session-original-key-renewal-"+review, nil)
	name := "service-custody-reader-renewal-" + review
	d := renderEnvironmentCreateCustodyReader(cfg, environmentCreateBootstrapPlan{Image: "fixture"}, s)
	environmentPKIPod(d.Object)["nodeSelector"] = deploymentplan.Object{"kubernetes.io/hostname": "original-node"}
	defs := []deploymentplan.Definition{d}
	inputs := r.stages[0].plan.Inputs
	inputs.BindingsSHA256 = environmentCreateStageBindingsSHA(name, defs)
	child, err := deploymentplan.Compile(inputs, defs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.save(); err != nil {
		t.Fatal(err)
	}
	if err = apply(t.Context(), name, child); err != nil {
		t.Fatal(err)
	}
	j, _, err := child.ReadExecution(e.Store.Root)
	if err != nil {
		t.Fatal(err)
	}
	first := &e.Journal.Entries[172]
	receipt := jsonRawObject(first.Receipt)
	receipt["owners"] = j.Owners
	first.Receipt = mustProviderRecoveryJSON(receipt)
	add("kubernetes/service-credential-secrets-renewal-"+review, nil)
	grant("pki-controller", "create-"+session+"-cleanup-controller")
	seedApplicationProductPublications(t, e)
	r.products = completedApplicationProducts(e.Journal)
	if len(e.Journal.Entries) != 217 || r.products == nil {
		t.Fatalf("invalid checkpoint %d", len(e.Journal.Entries))
	}
	next := a.prior.Intent
	next.SessionID, next.Subjects = session, slices.Clone(a.pending)
	if err = a.inheritProductSession(e.Journal.PlanSHA256, r.products, next); err != nil {
		t.Fatal(err)
	}
	r.renewal = a
	r.count, r.prefixSHA = 217, deploymentplan.Digest(e.Journal.Entries)
	return e, r, s, backend
}

func TestApplicationProductsContinuation(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, r, s, b := applicationProductsFixture(t, env)
			ctx := t.Context()
			snapshot := deploymentplan.Digest(e.Journal)
			writes := deploymentplan.Digest(b.writes)

			cfg := deploymentConfig{Environment: env, Adapter: "lke", Values: map[string]string{"CLOUD_STACK_NAME": e.Journal.Stack, "DEPLOYMENT_PREFLIGHT_VALIDITY_SECONDS": "600"}}
			checkpoint, err := inspectCreateRecoveryCheckpoint(cfg, e.Store)
			if err != nil || checkpoint.Profile != applicationResumeProfile || len(checkpoint.Journal.Entries) != 217 {
				t.Fatal("resume profile", err)
			}
			a := r.renewal
			pin, err := bindApplicationProductReader(e, s, a)
			if err != nil {
				t.Fatal(err)
			}
			if pin.SessionID != r.products.session || pin.Review != r.products.review || len(a.pending) != 5 || len(a.source.Installed) != 8 || !slices.Equal(a.prior.State.Installed, []string{factoryACKSubject}) || a.recovery.Candidate != nil {
				t.Fatal("lost session ancestry")
			}
			ca, _, _ := testSigningCA(t, "fixture", nil, nil, 1)
			for _, p := range []*applicationProductBinding{nil, pin} {
				l := &createNormalTailProductLifecycle{ApplicationSession: p, ParentSHA256: e.Journal.PlanSHA256, OwnerSHA256: deploymentplan.Digest(e.owner), Root: s.Root, TransportCAPEM: ca, Bootstrap: environmentCreateBootstrapPlan{Environment: env, Stack: e.Journal.Stack, Image: "fixture"}}
				original := productIdentityScope(l)
				stage, sha, err := productReaderBinding(e, l, s)
				if err != nil || stage != pin.stage() || sha != pin.PlanSHA256 || productIdentityScope(l) != original {
					t.Fatal("reader not inherited", err)
				}
				installed := &environmentProductIdentitySession{Schema: productIdentitySessionSchema, ParentSHA256: l.ParentSHA256, PlanSHA256: original, OwnerSHA256: l.OwnerSHA256, Ceremony: s}
				if _, err = writeProductArtifact(e.Store, productIdentitySessionPath(l), installed); err != nil {
					t.Fatal(err)
				}
				for _, retire := range []bool{false, true} {
					defs, err := productPreparationDefinitions(cfg, e.Store, e, l, installed, retire, true)
					if err != nil || len(defs) != 1 || defs[0].Retire != retire || defs[0].Retain == retire || deploymentplan.Map(defs[0].Object["metadata"])["uid"] != pin.ReaderUID || deploymentplan.Map(environmentPKIPod(defs[0].Object)["nodeSelector"])["kubernetes.io/hostname"] != "original-node" {
						t.Fatal("lost accepted RWO reader recipe", err)
					}
				}
				wrong := s
				wrong.BootstrapSessionID = a.prior.Intent.SessionID
				if _, _, err = productReaderBinding(e, l, wrong); err == nil {
					t.Fatal("accepted previous session")
				}
			}
			before := createBootstrapStateSnapshot(t, e.Store.Root)
			runtime := environmentCreateBootstrapRuntime{Execution: e, applicationResume: r, ServiceCeremony: &s}
			r.productCRLSHA = deploymentplan.Digest("qualified-product-crls")
			r.publicCRLReview, r.routingSHA = deploymentplan.Digest("original-crl"), deploymentplan.Digest("routing")
			r.crls = &applicationCRLs{digests: map[string]string{"issuer": deploymentplan.Digest("crl")}}
			r.records = &applicationProductRecords{readerSHA: pin.PlanSHA256, installed: &environmentProductIdentitySession{Ceremony: s}}
			bindings := environmentIdentityBindings{ProductIdentities: &environmentFreshProductBinding{ParentSHA256: e.Journal.PlanSHA256, ScopeSHA256: r.products.scope, SessionID: pin.SessionID, IssuerID: a.recovery.RenewedIntent.IssuerID}}
			plan := &environmentCreatePlan{Environment: env, Stack: e.Journal.Stack}
			admit := func(expected string) error { return r.authorizeProductWorkload(ctx, runtime, plan, bindings, expected) }
			if err := admit(""); err != nil {
				t.Fatal(err)
			}
			qualified := r.proof
			if _, err = consumeApplicationProducts(ctx, e, runtime); err == nil {
				t.Fatal("qualification alone authorized execution")
			}
			if err := admit(qualified); err != nil {
				t.Fatal(err)
			}
			r.records.readerSHA = deploymentplan.Digest("substitution")
			if admit(qualified) == nil || a.authorized != "" {
				t.Fatal("stale reader approval survived drift")
			}
			r.records.readerSHA = pin.PlanSHA256
			bindings.ProductIdentities.SessionID = a.prior.Intent.SessionID
			if admit("") == nil {
				t.Fatal("wrong binding session")
			}
			bindings.ProductIdentities.SessionID = pin.SessionID
			if err := admit(qualified); err != nil {
				t.Fatal(err)
			}
			replay := func(context.Context, string, *deploymentplan.Plan) error {
				t.Fatal("replayed accepted stage")
				return nil
			}
			if err = r.apply(ctx, e, replay, func() error { t.Fatal("issued new authorization"); return nil }); err == nil {
				t.Fatal("bootstrap replay permitted")
			}
			if skip, err := consumeApplicationProducts(ctx, e, runtime); err != nil || !skip {
				t.Fatal("resume failed", err)
			}
			if _, err = consumeApplicationProducts(ctx, e, runtime); err == nil {
				t.Fatal("authority reusable")
			}
			if deploymentplan.Digest(e.Journal) != snapshot || deploymentplan.Digest(b.writes) != writes || deploymentplan.Digest(before) != deploymentplan.Digest(createBootstrapStateSnapshot(t, e.Store.Root)) || a.recovery.OriginalKeySHA != deploymentplan.Digest("original-key") || a.recovery.OriginalCSRSHA != deploymentplan.Digest("original-csr") {
				t.Fatal("journal, key or original resources changed")
			}
		})
	}
}

func TestApplicationProductsFailClosed(t *testing.T) {
	e, r, s, _ := applicationProductsFixture(t, "staging")
	pin, err := bindApplicationProductReader(e, s, r.renewal)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"Session", "UID", "Review", "Plan", "Ambiguous"} {
		p := *pin
		l := &createNormalTailProductLifecycle{ApplicationSession: &p}
		switch field {
		case "Session":
			p.SessionID = r.renewal.prior.State.Session
		case "UID":
			p.ReaderUID = s.BootstrapSessionID
		case "Review":
			p.Review = r.products.routing
		case "Plan":
			p.PlanSHA256 = deploymentplan.Digest("drift")
		case "Ambiguous":
			l.FreshResume = &environmentFreshProductResumeBinding{}
		}
		if _, _, err := productReaderBinding(e, l, s); err == nil {
			t.Fatal("accepted drift", field)
		}
	}
	for _, i := range []int{170, 179, 180, 183, 189, 194, 206, 216} {
		j := e.Journal
		j.Entries = slices.Clone(j.Entries)
		j.Entries[i].State = "pending"
		if applicationRecoveryCheckpoint(j) {
			t.Fatal("accepted pending", i)
		}
	}
	j := e.Journal
	j.Entries = slices.Clone(j.Entries)
	j.Entries[205], j.Entries[204] = j.Entries[204], j.Entries[205]
	if applicationRecoveryCheckpoint(j) {
		t.Fatal("accepted reordered receipts")
	}
	j = e.Journal
	j.Environment = "dev"
	if applicationRecoveryCheckpoint(j) {
		t.Fatal("cross environment")
	}
	a := r.renewal
	changed := a.recovery.RenewedIntent
	changed.Subjects = append(slices.Clone(changed.Subjects), factoryACKSubject)
	if a.inheritProductSession(j.PlanSHA256, r.products, changed) == nil {
		t.Fatal("reissued Factory authorization")
	}
	old := a.source
	old.Status, old.OtherActive = "expired", 1
	now := time.Now().UTC()
	live := managedSessionState{Session: s.BootstrapSessionID, Issuer: s.Intermediate.ID, Root: s.Root.RootFingerprint, Subjects: a.pending, Status: "active", Expires: now.Add(time.Hour), Fingerprint: deploymentplan.Digest("product")}
	if err = a.checkPair(s, old, live, now, false); err != nil {
		t.Fatal(err)
	}
	live.OtherActive = 1
	if a.checkPair(s, old, live, now, false) == nil {
		t.Fatal("competing session")
	}
	live.OtherActive = 0
	live.Expires = now.Add(-time.Minute)
	if a.checkPair(s, old, live, now, false) == nil {
		t.Fatal("expired session")
	}
}

func applicationReceiptFixture(e *environmentCreateExecution) func(string, deploymentplan.Object) {
	add := func(k string, v deploymentplan.Object) {
		phase := "bootstrap"
		if strings.HasPrefix(k, "kubernetes/") {
			phase = strings.TrimPrefix(k, "kubernetes/")
		}
		if v == nil {
			v = deploymentplan.Object{"id": k}
		}
		at := time.Now().UTC()
		e.Journal.Entries = append(e.Journal.Entries, environmentCreateJournalEntry{Key: k, Phase: phase, IntentSHA256: deploymentplan.Digest(v), StartedAt: at, CompletedAt: at, State: "completed", Receipt: mustProviderRecoveryJSON(v)})
	}
	return add
}

func seedApplicationProductPublications(t *testing.T, e *environmentCreateExecution) {
	t.Helper()
	seedApplicationProductStages(t, e, deploymentplan.Digest("approved-program"), nil)
}

func seedApplicationProductStages(t *testing.T, e *environmentCreateExecution, scope string, stage func(string)) {
	t.Helper()
	if len(e.Journal.Entries) != 187 {
		t.Fatalf("unexpected session boundary %d", len(e.Journal.Entries))
	}
	record := applicationReceiptFixture(e)
	add := func(k string, v deploymentplan.Object) {
		if stage != nil && strings.HasPrefix(k, "kubernetes/") {
			if err := e.save(); err != nil {
				t.Fatal(err)
			}
			stage(strings.TrimPrefix(k, "kubernetes/"))
			return
		}
		record(k, v)
	}
	add("kubernetes/service-core-openbao-public-crls", nil)
	add("kubernetes/managed-complete-issuer", nil)
	add("product-identities/fresh", deploymentplan.Object{"program_sha256": scope})
	add("kubernetes/product-identities-"+scope[:12]+"-enrollment-network", nil)
	for _, role := range []string{"mqtt", "ota", "shadow", "video-storage", "webrtc"} {
		add("kubernetes/product-identities-"+scope[:12]+"-enroll-"+role, nil)
		add("product-identities-"+scope+"-observe-"+role, nil)
		add("product-identities-"+scope+"-approve-"+role, nil)
	}
	retire := "retire-pki-export-account-manager-" + e.Journal.PlanSHA256[:12]
	for _, key := range []string{"kubernetes/fresh-product-enrollment-closed", "kubernetes/server-custody-account-manager", "server-export-account-manager", retire, "kubernetes/" + retire, "kubernetes/account-manager-registration", "bootstrap/ingress-admission", "kubernetes/ingress-admission-identity", "kubernetes/ingress-controller", "public-tls/certificate", "kubernetes/public-tls"} {
		add(key, nil)
	}
	if err := e.save(); err != nil {
		t.Fatal(err)
	}
}

func TestApplicationProductsPreserveDeviceOrigin(t *testing.T) {
	e, _, _, _ := applicationProductsFixture(t, "staging")
	loaded := func(context.Context, string) bool { return true }
	if requireDeviceContinuity(t.Context(), e, loaded) == nil {
		t.Fatal("missing maintenance admitted")
	}
	if devicePrefix(e, 217).valid(e) {
		t.Fatal("re-anchored after public TLS")
	}
	now := time.Now().UTC()
	tick := deviceTick{Origin: devicePrefix(e, 180), Environment: e.Store.Environment, Plan: e.Journal.PlanSHA256, Checked: now, NextUpdate: now.Add(48 * time.Hour)}
	report := watchReport{WatchEnvironment: e.Store.Environment, CreatePlan: tick.Plan, Checked: now, DeviceOrigin: tick.Origin.Prefix, DeviceEvidence: tick.evidence()}
	if err := maintenanceWrite(e.Store, deviceTickPath, tick); err != nil {
		t.Fatal(err)
	}
	if err := maintenanceWrite(e.Store, watchPath, report); err != nil {
		t.Fatal(err)
	}
	if err := requireDeviceContinuity(t.Context(), e, loaded); err != nil {
		t.Fatal(err)
	}
	if requireDeviceContinuity(t.Context(), e, func(context.Context, string) bool { return false }) == nil {
		t.Fatal("missing agent admitted")
	}
}

// Stop at the very first inventory read. An attempt to enter a provider,
// bootstrap or ACME executor instead of that read must fail the test.
func TestApplicationProductsDispatch(t *testing.T) {
	e, r, s, _ := applicationProductsFixture(t, "staging")
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(`#!/bin/sh
case " $* " in
 *" get namespace -o json "*) echo intentionally-invalid-inventory ;;
 *) exit 42 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := deploymentConfig{Environment: e.Journal.Environment, Values: map[string]string{"CLOUD_STACK_NAME": e.Journal.Stack}}
	plan := &environmentCreatePlan{Environment: cfg.Environment, Stack: e.Journal.Stack, PublicTLS: &environmentPublicTLSPlan{}}
	rt := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, applicationResume: r, ServiceCeremony: &s, Backend: environmentKubernetesBackend{Store: e.Store, KubeconfigContent: []byte("fixture")}}
	r.proof = deploymentplan.Digest("approved")
	r.renewal.authorized = r.proof
	before := deploymentplan.Digest(e.Journal)
	apply := func(context.Context, string, []deploymentplan.Definition) error {
		t.Fatal("attempted bootstrap or publication")
		return nil
	}
	err := executeEnvironmentCreateWithRuntime(t.Context(), cfg, plan, nil, e.Store, nil, e, io.Discard, rt, apply)
	if err == nil || !strings.Contains(err.Error(), "cannot decode namespace inventory") || before != deploymentplan.Digest(e.Journal) || r.renewal.authorized != "" {
		t.Fatal("did not resume at inventory", err)
	}
}

func TestApplicationProductsCleanup(t *testing.T) {
	cfg, h, release, live := normalTailCleanupBindingFixture(t)
	b, err := observeEnvironmentBindings(cfg.Environment, release, live)
	if err != nil || b.BootstrapCleanup == nil || b.BootstrapCleanup.ConfigMapName != "" {
		t.Fatal("missing historical cleanup", err)
	}
	want := *h.Bindings.BootstrapCleanup
	s := environmentCreateServiceCeremony{BootstrapSessionID: want.SessionID, CleanupBinding: want, CredentialUIDs: map[string]string{b.Stack + "-video-cloud": want.SecretUID}}
	before := deploymentplan.Digest(live)
	for _, id := range []string{deploymentplan.ID(live[0]), deploymentplan.ID(live[1])} {
		owners := appendMap(b.Owners, map[string]string{id: "33333333-3333-4333-8333-333333333333"})
		if bindApplicationProductCleanup(&b, live, s, owners) == nil {
			t.Fatal("accepted replacement owner", id)
		}
	}
	wrong := s
	wrong.BootstrapSessionID = b.BootstrapCleanup.SessionID
	if bindApplicationProductCleanup(&b, live, wrong, b.Owners) == nil {
		t.Fatal("accepted old session")
	}
	if err = bindApplicationProductCleanup(&b, live, s, b.Owners); err != nil || deploymentplan.Digest(b.BootstrapCleanup) != deploymentplan.Digest(want) || deploymentplan.Digest(live) != before {
		t.Fatal("cleanup did not follow original Controller", err)
	}
}

func TestApplicationProductsOriginalIssuance(t *testing.T) {
	l := &createNormalTailProductLifecycle{NativeRegistration: true}
	for _, role := range []string{"mqtt", "ota", "shadow", "video-storage", "webrtc"} {
		t.Run(role, func(t *testing.T) {
			p := environmentCreateProductIdentity{ID: "id-" + role, Subject: "service:" + role, Service: role, IssuerID: "issuer"}
			c := managedSessionClient{Subject: p.Subject, Issuer: p.IssuerID, Fingerprint: deploymentplan.Digest(role), Certificate: "original"}
			proof := environmentProductIdentityProof{Subject: p.Subject, OwnerUID: "11111111-1111-4111-8111-111111111111", Row: c, StateSHA256: deploymentplan.Digest("state")}
			receipt := environmentProductIdentityReceipt{Subject: p.Subject, ResourceID: p.ID, EnrollmentUID: proof.OwnerUID, CertificateSHA256: c.Fingerprint, Custody: &environmentCustodyStateReference{}}
			intent := deploymentplan.Object{"product_sha256": deploymentplan.Digest(p), "owner_uid": proof.OwnerUID, "state_sha256": proof.StateSHA256}
			entry := environmentCreateJournalEntry{Phase: "bootstrap", State: "completed", IntentSHA256: activeTransportJournalDigest(intent), Receipt: mustProviderRecoveryJSON(proof)}
			verify := func(rows ...managedSessionClient) error {
				return verifyApplicationProductReceipt(l, p, receipt, proof, &entry, rows)
			}
			if err := verify(c); err != nil {
				t.Fatal(err)
			}
			other := c
			other.Certificate = "replacement"
			if verify() == nil || verify(c, c) == nil || verify(other) == nil {
				t.Fatal("missing, repeated or changed certificate accepted")
			}
			entry.State = "allocated"
			if verify(c) == nil {
				t.Fatal("incomplete receipt accepted")
			}
			entry.State = "completed"
			entry.Receipt = mustProviderRecoveryJSON(environmentProductIdentityProof{})
			if verify(c) == nil {
				t.Fatal("changed receipt accepted")
			}
		})
	}
}

func TestApplicationProductsNativeProgram(t *testing.T) {
	f, s, _ := startFreshProductProtocol(t, false)
	ctx := t.Context()
	f.cfg.Values["PKI_STATE_BACKEND"], f.cfg.Values["PKI_STATE_KV_MOUNT"], f.cfg.Values["PKI_STATE_LEASE_DURATION"] = "openbao", "identities", "30s"
	binding, err := createEnvironmentCustodyBinding(f.cfg, f.p, f.e.Journal.PlanSHA256, "")
	if err != nil {
		t.Fatal(err)
	}
	f.runtime.Custody = binding

	e := f.e
	review := deploymentplan.Digest("accepted renewal")
	a := &applicationSessionRenewal{}
	for _, product := range f.p.ProductIdentities {
		a.pending = append(a.pending, product.Subject)
	}
	a.recovery.Review = review
	a.recovery.RenewedIntent = createServiceSessionIntent{SessionID: s.BootstrapSessionID, Subjects: slices.Clone(a.pending)}
	f.runtime.applicationResume = &createApplicationResume{renewal: a}
	add := applicationReceiptFixture(e)
	add("kubernetes/"+applicationRenewalPrefix+review, nil)
	if err := e.save(); err != nil {
		t.Fatal(err)
	}
	if err := f.apply(ctx, "service-custody-reader-renewal-"+review, []deploymentplan.Definition{renderEnvironmentCreateCustodyReader(f.cfg, f.p, s)}); err != nil {
		t.Fatal(err)
	}
	add("kubernetes/service-credential-secrets-renewal-"+review, nil)
	if err := e.save(); err != nil {
		t.Fatal(err)
	}
	// The isolated backend deliberately lacks a live OpenBao inspection profile.
	// The producer must stop after persisting all five outputs, before live acceptance.
	if err := executeEnvironmentCreateFreshProductIdentities(ctx, f.cfg, f.p, environmentRelease{}, f.store, f.runtime, s, f.apply); err == nil || !strings.Contains(err.Error(), "product inspection cannot resolve its original completed enrollment profile") {
		t.Fatal("expected missing live custody profile", err)
	}
	program, err := readFreshProductProgram(f.store, e)
	if err != nil {
		t.Fatal(err)
	}
	l := &program.Lifecycle
	if l.ApplicationSession == nil || l.ApplicationSession.Review != review {
		t.Fatal("lost accepted reader")
	}
	h := &applicationProducts{scope: productIdentityScope(l), session: s.BootstrapSessionID, review: review}
	var rows []managedSessionClient
	for _, p := range l.Outputs {
		rows = append(rows, f.rows[p.Subject])
	}
	before := createBootstrapStateSnapshot(t, e.Store.Root)
	records, err := readApplicationProductRecords(e, h, rows)
	if err != nil || records.readerSHA != l.ApplicationSession.PlanSHA256 || len(records.installed.Outputs) != 5 {
		t.Fatal("original five receipts", err)
	}
	// A second entry into the producer may only recheck the stored outputs.
	writes := deploymentplan.Digest(f.b.writes)
	retry := func(context.Context, string, []deploymentplan.Definition) error {
		t.Fatal("repeated provisioning")
		return nil
	}
	err = executeEnvironmentCreateFreshProductIdentities(ctx, f.cfg, f.p, environmentRelease{}, f.store, f.runtime, s, retry)
	if err == nil || !strings.Contains(err.Error(), "product inspection cannot resolve its original completed enrollment profile") || deploymentplan.Digest(f.b.writes) != writes {
		t.Fatal("repeated or skipped custody inspection", err)
	}
	if _, err = authenticatedFreshPreparationOwners(ctx, f.cfg, f.runtime, nil, nil); err == nil {
		t.Fatal("unprojected enrollment profile allowed owner exclusion")
	}
	var b environmentIdentityBindings
	if err = applyEnvironmentFreshProductBindings(ctx, f.cfg, e, &b); err == nil || !strings.Contains(err.Error(), "missing approved cleanup session") {
		t.Fatal("missing context", err)
	}
	if err = applyEnvironmentFreshProductBindings(withEnvironmentCreateBootstrapRuntime(ctx, f.runtime), f.cfg, e, &b, nil); err == nil || b.ProductIdentities != nil {
		t.Fatal("missing original core owner")
	}
	for _, field := range []string{"scope", "session", "reader", "certificate"} {
		changed := *h
		clients := slices.Clone(rows)
		switch field {
		case "scope":
			changed.scope = deploymentplan.Digest("other")
		case "session":
			changed.session = "foreign"
		case "reader":
			changed.review = deploymentplan.Digest("other")
		case "certificate":
			clients[4].Certificate = clients[0].Certificate
		}
		if _, err = readApplicationProductRecords(e, &changed, clients); err == nil {
			t.Fatal("accepted changed", field)
		}
	}
	assertRecoveryContractReadOnly(t, e.Store, before)
}

func TestApplicationProductsUntrustedHistory(t *testing.T) {
	e, r, s, _ := applicationProductsFixture(t, "staging")
	a := r.renewal
	ctx := t.Context()
	cfg := deploymentConfig{Environment: e.Journal.Environment, Values: map[string]string{"CLOUD_STACK_NAME": e.Journal.Stack}}
	rt := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, ServiceCeremony: &s, applicationResume: r, Backend: environmentKubernetesBackend{Store: e.Store}}
	before := createBootstrapStateSnapshot(t, e.Store.Root)
	for _, field := range []string{"route", "session", "role", "grant", "public-tls", "reader", "secret", "reader-plan"} {
		j := e.Journal
		j.Entries = slices.Clone(j.Entries)
		birth := false
		switch field {
		case "route":
			j.Entries[179].Phase = "other"
		case "session":
			j.Entries[180].Key += "x"
		case "role":
			j.Entries[181].Receipt = mustProviderRecoveryJSON(deploymentplan.Object{"audience": "other"})
		case "grant":
			j.Entries[185].Phase = "other"
		case "public-tls":
			j.Entries = j.Entries[:216]
		case "reader":
			birth = true
			j.Entries[183].Key += "x"
		case "secret":
			birth = true
			j.Entries[184].Key += "x"
		case "reader-plan":
			birth = true
			j.Entries[183].Receipt = mustProviderRecoveryJSON(deploymentplan.Object{})
		}
		if birth {
			if _, err := applicationProductBirth(j, s, nil); err == nil {
				t.Fatal("accepted changed", field)
			}
		} else if completedApplicationProducts(j) != nil {
			t.Fatal("accepted changed", field)
		}
	}
	if _, err := bindApplicationProductReader(e, s, nil); err != nil {
		t.Fatal(err)
	}
	missing := *a
	missing.pending = missing.pending[1:]
	if _, err := bindApplicationProductReader(e, s, &missing); err == nil {
		t.Fatal("missing product")
	}
	if missing.inheritProductSession(e.Journal.PlanSHA256, r.products, a.recovery.RenewedIntent) == nil {
		t.Fatal("missing subject")
	}
	if _, err := r.restoreRoutedSession(ctx, cfg, &environmentCreatePlan{}, rt, s); err == nil {
		t.Fatal("missing source")
	}
	if _, err := r.restoreProductSession(ctx, cfg, rt, s, 1); err == nil {
		t.Fatal("missing renewal records")
	}
	if _, err := readApplicationProductRecords(e, r.products, nil); err == nil {
		t.Fatal("missing program")
	}
	if _, err := consumeApplicationProducts(ctx, nil, rt); err == nil {
		t.Fatal("missing execution")
	}
	if err := verifyApplicationTLS(ctx, e, &environmentPublicTLSPlan{Environment: cfg.Environment, Stack: e.Journal.Stack}); err == nil {
		t.Fatal("missing public TLS")
	}
	plan := &environmentCreatePlan{Environment: cfg.Environment, Stack: e.Journal.Stack, PublicTLS: &environmentPublicTLSPlan{}}
	check := func(reason string) {
		t.Helper()
		err := r.prepareProducts(ctx, cfg, plan, nil, rt, "")
		if err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatal("wanted", reason, err)
		}
	}
	check("incomplete application evidence")
	r.records = &applicationProductRecords{}
	r.allClients = deploymentplan.Digest("clients")
	r.crls = &applicationCRLs{}
	check("wrong PKI client owner")
	rt.PKIClient = &environmentCreatePKIClient{Execution: &environmentCreateExecution{}}
	check("wrong PKI client owner")
	rt.PKIClient = &environmentCreatePKIClient{}
	check("Create requires enabled App PKI")
	cfg.Values["CERT_ISSUER_APP_PKI_ENABLED"] = "true"
	plan.Bootstrap = environmentCreateBootstrapPlan{Environment: cfg.Environment, Stack: e.Journal.Stack, AppRoutingMode: "internal-service", Domains: []environmentCreateIssuerPolicy{{Domain: "app"}, {Domain: "service", ServiceClientIDs: []string{"service:account-manager"}, ServerDNSNames: []string{"certissuer." + e.Journal.Stack + "-video-cloud.svc"}}}}
	if err := qualifyCreateAppPKI(cfg, plan.Bootstrap); err != nil {
		t.Fatal(err)
	}
	if err := r.prepareProducts(ctx, cfg, plan, nil, rt, ""); err == nil || r.proof != "" {
		t.Fatal("missing renewal child authorized workload")
	}
	pin, err := bindApplicationProductReader(e, s, a)
	if err != nil {
		t.Fatal(err)
	}
	l := &createNormalTailProductLifecycle{ApplicationSession: pin}
	finalizer := func(ctx context.Context) error {
		_, err := freshProductFinalizerRuntime(ctx, cfg, l, e, rt.Backend, rt.PKIClient, s)
		return err
	}
	if finalizer(ctx) == nil {
		t.Fatal("missing session context")
	}
	pin.ReaderUID = s.BootstrapSessionID
	if finalizer(withEnvironmentCreateBootstrapRuntime(ctx, rt)) == nil {
		t.Fatal("foreign reader")
	}
	if err := reportApplicationReview(ctx, e, io.Discard, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertRecoveryContractReadOnly(t, e.Store, before)
}
