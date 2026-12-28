package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func setupRoutedBootstrap(t *testing.T, cfg *deploymentConfig, store secretStore, p *environmentCreateBootstrapPlan, operator map[string]string) {
	t.Helper()
	cfg.Values["PKI_REQUIRE_USER_MFA"] = "false"
	cfg.Storage.OTAMode = "dedicated"
	for path, target := range map[string]*deploymentStorageTarget{environmentMediaObservationPath: &cfg.Storage.RuntimeMedia, environmentOTAObservationPath: &cfg.Storage.OTAFirmware} {
		bucket := "media-" + cfg.Environment
		if path == environmentOTAObservationPath {
			bucket = "ota-" + cfg.Environment
		}
		target.Region, target.Bucket, target.Prefix = "us-sea", bucket, "environments/"+p.Stack
		o := environmentOTAStorageObservation{Version: 1, Environment: cfg.Environment, Provider: "linode", Bucket: target.Bucket, Region: target.Region, Prefix: target.Prefix, Endpoint: "https://" + bucket + ".example.invalid", EndpointType: "E3"}
		if err := retainEnvironmentCreateStorageObservation(store, path, o, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	for _, flag := range []string{"MQTT_FOUNDATION", "SHADOW_WORKER", "OTA_SERVICE", "VIDEO_STORAGE_SERVICE", "WEBRTC_SERVICE"} {
		cfg.Values[flag+"_REGISTRATION_ENABLED"] = "true"
	}
	operator["ACCOUNT_MANAGER_BOOTSTRAP_PLATFORM_ADMIN_EMAIL"] = "operator@isolated.test"
	operator["ACCOUNT_MANAGER_BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"] = "isolated-password"
	operator["PKI_OPERATOR_SIGNER_REF"] = "isolated-signer"
	p.AppRoutingMode = "internal-service"
	p.Claims = []string{"pki-service-bootstrap-state"}
	p.Templates = map[string]string{}
	for i := 0; i < 8; i++ {
		name := fmt.Sprintf("deploy/pki/template-%d", i)
		writeTestFile(t, filepath.Join(cfg.Workspace, "repos/rtk_video_cloud", name), name)
		p.Templates[name] = environmentPreflightBytesSHA256([]byte(name))
	}
	_, intent, _, _, _ := applicationExpiredFixture(t, cfg.Environment)
	for i, d := range p.Domains {
		switch d.Domain {
		case "service":
			p.Domains[i].ServiceClientIDs = append(intent.Subjects, "service:deployment-bootstrap")
		case "device":
			p.Domains[i].BundleConsumers = []string{"pkibroker"}
		}
	}
	installBootstrapCapabilityFixture(t, "kv-supported")
}

func seedRoutingOwners(objects map[string]deploymentplan.Object, p environmentCreateBootstrapPlan) {
	ns := p.Stack + "-video-cloud"
	service := environmentAppInternalServiceDependencies(map[string]string{"CLOUD_STACK_NAME": p.Stack})[0].Object
	deploymentplan.Map(service["metadata"])["uid"] = "22222222-2222-4222-8222-222222222222"
	listener := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": deploymentplan.Object{"name": "video-cloud-api-app-pki", "namespace": ns, "uid": "33333333-3333-4333-8333-333333333333", "labels": deploymentplan.Object{"rtk.realtek.com/stack": p.Stack}}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "video-cloud-api-app-pki", "image": p.Image}}}}}}
	objects[deploymentplan.ID(service)], objects[deploymentplan.ID(listener)] = service, listener
}

func exerciseRoutedBootstrap(t *testing.T, ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, service environmentCreateServiceCeremony, reads openBaoPublicCRLObservations, operator map[string]string, roots, intermediates map[string]environmentCreateRegisteredIssuer, renewal *applicationSessionRenewal, crls *applicationCRLs) (*createApplicationResume, func(string)) {
	t.Helper()
	e := runtime.Execution
	store := e.Store
	put := func(path string, v any) string {
		raw := mustProviderRecoveryJSON(v)
		if err := store.write(path, raw, false); err != nil {
			t.Fatal(path, err)
		}
		return environmentPreflightBytesSHA256(raw)
	}
	materials := map[string]string{}
	for _, domain := range managedPKIDomains {
		root := roots[domain]
		materials["accepted-service-core-managed-published-"+domain] = put("pki/"+domain+"/issuer.json", root.Document)
		if domain == "device" {
			continue
		}
		put("pki/custody/roots/"+root.ID+"/manifest.json", map[string]string{"schema": "rtk-root-custody/v1", "root_issuer_id": root.ID, "environment": cfg.Environment, "trust_domain": domain})
		put("pki/custody/"+domain+"-root-v1-key-passphrase", "isolated-"+domain)
	}
	app := &createApplicationResume{}
	runtime.applicationResume = app
	original, next := renewal.recovery.Intent, renewal.recovery.RenewedIntent
	old := renewal.source
	original.RootSHA, original.IssuerID = service.Root.RootFingerprint, service.Intermediate.ID
	next.RootSHA, next.IssuerID = original.RootSHA, original.IssuerID
	old.Root, old.Issuer = original.RootSHA, original.IssuerID
	first := old
	first.Installed = nil
	old.Status, old.OtherActive = "expired", 1
	current := managedSessionState{Session: next.SessionID, Issuer: next.IssuerID, Root: next.RootSHA, Subjects: next.Subjects, Status: "active", Fingerprint: deploymentplan.Digest("successor"), Expires: time.Now().UTC().Add(time.Hour), Installed: []string{factoryACKSubject}}
	before := deploymentplan.Digest([]managedSessionState{old, current})
	pki := filepath.Join(store.Root, "pki")
	snapshot := createBootstrapStateSnapshot(t, pki)
	inspected := false
	read := applicationBootstrapReaders{
		history: applicationHistoryReader{
			registry: func() error {
				app.roots, app.intermediates, app.materials, app.crls = roots, intermediates, materials, crls
				return nil
			},
			custody:      func() (*environmentCustodyBinding, error) { return runtime.Custody, nil },
			publications: func(environmentCreateServiceCeremony) error { return nil },
			stage:        func(string) error { return nil },
			clients: func(_ environmentCreateServiceCeremony, subjects []string) (string, error) {
				return deploymentplan.Digest(subjects), nil
			},
			session: func(environmentCreateRegisteredIssuer, bool) (environmentCreateServiceCeremony, error) {
				return service, nil
			},
			routedSession: func(s environmentCreateServiceCeremony) (environmentCreateServiceCeremony, error) {
				a, err := routedSessionPair(cfg, applicationRoutingReview(e.Journal), e.Journal.PlanSHA256, original, next, first, current, old, current, time.Now().UTC())
				if err != nil {
					return s, err
				}
				a.recovery.OriginalKeySHA, a.recovery.OriginalCSRSHA = deploymentplan.Digest("original-key"), deploymentplan.Digest("original-csr")
				app.renewal = a
				s.BootstrapSessionID, s.BootstrapCredentialSecret = next.SessionID, "service-bootstrap-"+next.SessionID
				s.CleanupBinding.SessionID = next.SessionID
				return s, nil
			},
		},
		registered: func(s environmentCreateServiceCeremony) (environmentCreateBootstrapRuntime, error) {
			r := runtime
			r.AcceptedIssuerEnrollment = &s
			return r, nil
		},
		inspect: func(_ context.Context, _ deploymentConfig, _ environmentCreateBootstrapPlan, _ environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, kv bool) error {
			inspected = kv && s.BootstrapSessionID == next.SessionID
			return nil
		},
		crl: []openBaoPublicCRLObservations{reads},
	}
	// Change only whitespace after the native read. Recomputing the digest
	// from the local file here would trust a different publication.
	path := filepath.Join(pki, "app", "routing.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeRoute := func(data []byte) {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Exercise the production entry before substituting remote observations.
	missing := runtime
	missing.Execution = nil
	if err := app.prepare(ctx, cfg, plan, operator, &missing, ""); err == nil || !strings.Contains(err.Error(), "missing application execution") {
		t.Fatal("accepted missing original execution", err)
	}
	foreign := cfg
	if cfg.Environment == "dev" {
		foreign.Environment = "staging"
	} else {
		foreign.Environment = "dev"
	}
	app.routingSHA, app.proof = deploymentplan.Digest("stale route"), deploymentplan.Digest("stale GO")
	if err := app.prepare(ctx, foreign, plan, operator, &runtime, app.proof); err == nil || !strings.Contains(err.Error(), "application continuation requires") || app.routingSHA != "" || app.proof != "" {
		t.Fatal("foreign environment retained prior admission evidence", err)
	}
	writeRoute([]byte("{}"))
	if err := app.prepareWithReaders(ctx, cfg, plan, operator, &runtime, "", read); err == nil || !strings.Contains(err.Error(), "original application routing proof or owners changed") || app.renewal != nil {
		t.Fatal("invalid route reached session recovery", err)
	}
	writeRoute(raw)
	changed := append(append([]byte(nil), raw...), '\n')
	drift := read
	drift.history.routedSession = func(s environmentCreateServiceCeremony) (environmentCreateServiceCeremony, error) {
		writeRoute(changed)
		return read.history.routedSession(s)
	}
	if err := app.prepareWithReaders(ctx, cfg, plan, operator, &runtime, "", drift); err == nil || !strings.Contains(err.Error(), "differs from its verified original native lineage") {
		t.Fatal("routing changed between history and bootstrap", err)
	}
	writeRoute(raw)
	active, err := readEnvironmentPreflightActive(store)
	if err != nil || active.Decision != "NO-GO" || app.proof != "" || inspected {
		t.Fatal("routing drift advanced admission", err)
	}
	if _, err := os.Stat(filepath.Join(store.Root, openBaoPublicCRLBase(e.Journal.PlanSHA256), "selected.json")); !os.IsNotExist(err) {
		t.Fatal("routing drift selected a public CRL qualification")
	}
	if err := app.prepareWithReaders(ctx, cfg, plan, operator, &runtime, "", read); err != nil {
		t.Fatal("routed bootstrap", err)
	}
	if err := verifyCreatePublicTLSIntent(ctx, cfg, store, plan); err != nil {
		t.Fatal(err)
	}
	if !inspected || len(old.Installed) != 8 || len(current.Installed) != 1 || deploymentplan.Digest([]managedSessionState{old, current}) != before || deploymentplan.Digest(snapshot) != deploymentplan.Digest(createBootstrapStateSnapshot(t, pki)) {
		t.Fatal("missing verification or changed original identity")
	}
	if app.routingSHA != environmentPreflightBytesSHA256(raw) {
		t.Fatal("lost exact original routing digest")
	}
	return app, func(expected string) {
		t.Helper()
		missing := *app
		missing.routingSHA = ""
		if err := missing.planOwners(ctx, cfg, plan, runtime, nil, nil, expected); err == nil {
			t.Fatal("missing routing evidence accepted")
		}
		// The original GO must not authorize a resume if the inspected
		// file changes after planning but before the final admission.
		late := read
		late.inspect = func(c context.Context, config deploymentConfig, p environmentCreateBootstrapPlan, rt environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, kv bool) error {
			if err := read.inspect(c, config, p, rt, s, kv); err != nil {
				return err
			}
			writeRoute(changed)
			return nil
		}
		inspected = false
		if err := app.prepareWithReaders(ctx, cfg, plan, operator, &runtime, expected, late); err == nil || !strings.Contains(err.Error(), "differs from its verified original native lineage") || !inspected || app.renewal.authorized != "" {
			t.Fatal("late routing drift did not block saved GO", err)
		}
		writeRoute(raw)
		inspected = false
		if err := app.prepareWithReaders(ctx, cfg, plan, operator, &runtime, expected, read); err != nil || !inspected || app.renewal.authorized != expected {
			t.Fatal("read-only resume did not accept the saved GO", err)
		}
		if before != deploymentplan.Digest([]managedSessionState{old, current}) || deploymentplan.Digest(snapshot) != deploymentplan.Digest(createBootstrapStateSnapshot(t, pki)) {
			t.Fatal("resume changed ACKs or PKI files")
		}
	}
}
