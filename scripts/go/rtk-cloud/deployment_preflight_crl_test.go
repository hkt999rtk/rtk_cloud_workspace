package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestDevPreflightCRLPreparationRunsMaintenanceOnlyForShortCoverage(t *testing.T) {
	for _, tc := range []struct {
		name             string
		before, after    time.Duration
		observe, failure error
		wantRenew, reads int
		wantError        string
	}{
		{name: "covers window", before: 61 * time.Minute, reads: 1},
		{name: "expires at boundary", before: time.Hour, after: 72 * time.Hour, wantRenew: 1, reads: 2},
		{name: "already expired", before: -time.Second, after: 72 * time.Hour, wantRenew: 1, reads: 2},
		{name: "inspection failure", observe: errors.New("registry unavailable"), reads: 1, wantError: "registry unavailable"},
		{name: "maintenance failure", before: time.Minute, failure: errors.New("consumer did not load CRL"), wantRenew: 1, reads: 1, wantError: "consumer did not load CRL"},
		{name: "maintenance did not cover window", before: time.Minute, after: 59 * time.Minute, wantRenew: 1, reads: 2, wantError: "still expires"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			reads, renewals := 0, 0
			covers := func(_ context.Context, cutoff time.Time) ([]preflightCRLExpiry, error) {
				reads++
				if cutoff.Before(now.Add(time.Hour)) {
					t.Fatal("did not inspect the upgrade window")
				}
				lifetime := tc.before
				if reads > 1 {
					lifetime = tc.after
				}
				if lifetime > time.Hour {
					return nil, tc.observe
				}
				return []preflightCRLExpiry{{Issuer: "fixture", NextUpdate: now.Add(lifetime)}}, tc.observe
			}
			renew := func(_ context.Context, window time.Duration) error {
				renewals++
				if window != time.Hour {
					t.Fatal("maintenance did not receive the upgrade window")
				}
				return tc.failure
			}
			err := ensurePreflightCRLCoverage(t.Context(), time.Hour, covers, renew, io.Discard)
			if reads != tc.reads || renewals != tc.wantRenew {
				t.Fatalf("read count %d, renewal count %d: %v", reads, renewals, err)
			}
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("expected error %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestDevPreflightStopsBeforeCompileOnCRLMaintenanceFailure(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) { testPreflightStopsBeforeCompileOnCRLMaintenanceFailure(t, env) })
	}
}

func testPreflightStopsBeforeCompileOnCRLMaintenanceFailure(t *testing.T, env string) {
	_, deps, _ := unifiedCLIProfile(t, env)
	calls := 0
	deps.PrepareCRLs = func(_ context.Context, runtime maintenanceRuntime, _ time.Duration, _ io.Writer) error {
		cfg := runtime.cfg
		if cfg.Environment != env || cfg.Values["CLOUD_STACK_NAME"] != "video-cloud-"+env {
			t.Fatal("maintenance reached a different stack")
		}
		calls++
		return errors.New("original workload did not acknowledge the CRL")
	}
	deps.Compile = func(context.Context, deploymentConfig, string) (*compiledEnvironmentDeployment, error) {
		t.Fatal("complete preflight ran after the failed maintenance")
		return nil, nil
	}
	var out bytes.Buffer
	o, err := parseDeploymentCheckOptions([]string{"--phase", "pre-deploy", "--environment", env}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	err = runUnifiedEnvironmentDeploymentWithDependencies(t.Context(), "preflight", o.preflightArgs(), &out, &out, deps)
	if err != exitCode(1) || calls != 1 || !strings.Contains(out.String(), "deployment.crl.preflight") || !strings.Contains(out.String(), "original workload did not acknowledge the CRL") {
		t.Fatalf("unexpected maintenance failure handling: calls=%d, err=%v, output=%s", calls, err, out.String())
	}
}

func TestDevPreflightCRLMaintenanceOptionIsScopedToManagedUpgrades(t *testing.T) {
	for _, tc := range []struct {
		action string
		args   []string
		ok     bool
	}{
		{"preflight", []string{"--environment", "dev", "--maintain-crls"}, true},
		{"preflight", []string{"--environment", "dev", "--maintain-crls", "--read-only"}, false},
		{"preflight", []string{"--environment", "dev", "--operation", "create", "--maintain-crls"}, false},
		{"preflight", []string{"--environment", "staging", "--maintain-crls"}, true},
		{"preflight", []string{"--environment", "staging", "--maintain-crls", "--read-only"}, false},
		{"preflight", []string{"--environment", "staging", "--operation", "create", "--maintain-crls"}, false},
		{"preflight", []string{"--environment", "prod", "--maintain-crls"}, false},
		{"plan", []string{"--environment", "staging", "--maintain-crls"}, false},
		{"plan", []string{"--environment", "dev", "--maintain-crls"}, false},
	} {
		if _, err := parseUnifiedDeploymentOptions(tc.action, tc.args, io.Discard); (err == nil) != tc.ok {
			t.Fatalf("%s %v: %v", tc.action, tc.args, err)
		}
	}
}

func TestDevPreflightCRLRegistryWindowUsesOneQuery(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) { testPreflightCRLRegistryWindowUsesOneQuery(t, env) })
	}
}

func testPreflightCRLRegistryWindowUsesOneQuery(t *testing.T, env string) {
	now := time.Now().UTC().Truncate(time.Second)
	r := &maintenanceRuntime{store: makeIsolatedTestSecretStore(t, env)}
	calls := 0
	r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		calls++
		query := args[len(args)-1]
		for _, required := range []string{"default_transaction_read_only=on", "i.environment='" + env + "'", "ORDER BY number DESC LIMIT 1", "LEFT JOIN LATERAL", "'digest',c.digest"} {
			if !strings.Contains(strings.Join(args, " "), required) {
				t.Fatalf("missing query qualification %q from %q", required, query)
			}
		}
		return json.Marshal([]preflightCRLExpiry{
			{Issuer: "11111111-1111-4111-8111-111111111111", NextUpdate: now.Add(time.Hour), Digest: strings.Repeat("a", 64)},
			{Issuer: "22222222-2222-4222-8222-222222222222", NextUpdate: now.Add(2 * time.Hour), Digest: strings.Repeat("b", 64)},
		})
	}
	r.cfg = deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + env}}
	due, err := r.crlsNeedingMaintenance(t.Context(), now.Add(time.Hour))
	if err != nil || calls != 1 || len(due) != 1 || due[0].Issuer != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("due=%v queries=%d error=%v", due, calls, err)
	}
}

func TestDevPreflightCRLCutoffDoesNotUseScheduledRootRenewalLead(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) { testPreflightCRLCutoffDoesNotUseScheduledRootRenewalLead(t, env) })
	}
}

func testPreflightCRLCutoffDoesNotUseScheduledRootRenewalLead(t *testing.T, env string) {
	root, key, now := maintenanceFixture(t, env, time.Now().UTC().Truncate(time.Second).Add(2*time.Hour))
	rootDir := t.TempDir()
	if err := os.Chmod(rootDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := newSecretStore(rootDir, env)
	if err != nil {
		t.Fatal(err)
	}
	signs, imports := 0, 0
	deps := crlMaintenanceDependencies{
		Observe: func(context.Context) (crlMaintenanceInventory, error) {
			return crlMaintenanceInventory{Issuers: []crlMaintenanceIssuer{root}}, nil
		},
		Sign: func(_ context.Context, item crlMaintenanceIssuer, req createRootCRLRequest, _ string) (createRootCRLRecord, error) {
			signs++
			return maintenanceSign(t, item.Issuer, key, req), nil
		},
		Import: func(context.Context, crlMaintenanceIssuer, createRootCRLRequest, createRootCRLRecord) error {
			imports++
			return nil
		},
		Converge: func(context.Context, crlMaintenanceInventory, map[string]createRootCRLRecord) error {
			return nil
		},
	}
	options := crlMaintenanceOptions{Environment: env, ClusterSHA: "fixture", Execute: true, Now: func() time.Time { return now }, RenewBefore: now.Add(time.Hour)}
	if _, err := executeCRLMaintenance(t.Context(), store, options, deps); err != nil || signs != 0 || imports != 0 {
		t.Fatalf("CRL with two hours remaining was renewed for an hour window: signs=%d imports=%d err=%v", signs, imports, err)
	}
	options.RenewBefore = now.Add(2 * time.Hour)
	if _, err := executeCRLMaintenance(t.Context(), store, options, deps); err != nil || signs != 1 || imports != 1 {
		t.Fatalf("CRL at the window boundary was not renewed once: signs=%d imports=%d err=%v", signs, imports, err)
	}
}

func TestDevPreflightResumesPublishedCRLBeforeQualification(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) { testPreflightResumesPublishedCRLBeforeQualification(t, env) })
	}
}

func testPreflightResumesPublishedCRLBeforeQualification(t *testing.T, env string) {
	store := makeIsolatedTestSecretStore(t, env)
	expiry := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	root, key, now := maintenanceFixture(t, env, expiry)
	root.Snapshot.Prior = maintenanceSign(t, root.Issuer, key, createRootCRLRequest{
		IssuerID: root.Issuer.ID, Fingerprint: root.Issuer.RootFingerprint, Number: "3",
		ThisUpdate: expiry.Add(-6 * 24 * time.Hour), NextUpdate: expiry,
	})
	request, err := buildMaintenanceCRLRequest(env, root, now)
	if err != nil {
		t.Fatal(err)
	}
	published := maintenanceSign(t, root.Issuer, key, request)
	path := crlMaintenanceBase + "/issuers/" + root.Issuer.ID + "/current.json"
	journal := crlMaintenanceJournal{
		Schema: "rtk-crl-maintenance/v1", Environment: env, ClusterSHA: "isolated",
		Original: root, Request: request, Signed: published,
	}
	if err := maintenanceWrite(store, path, journal); err != nil {
		t.Fatal(err)
	}

	current := root
	current.Snapshot.Prior = published
	runtime := &maintenanceRuntime{store: store, cfg: deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + env}}}
	reads := 0
	runtime.commandOverride = func(context.Context, []byte, ...string) ([]byte, error) {
		reads++
		return json.Marshal([]preflightCRLExpiry{{Issuer: root.Issuer.ID, NextUpdate: published.NextUpdate, Digest: published.Digest}})
	}
	convergences := 0
	deps := crlMaintenanceDependencies{
		Observe: func(context.Context) (crlMaintenanceInventory, error) {
			return crlMaintenanceInventory{Issuers: []crlMaintenanceIssuer{current}}, nil
		},
		Converge: func(_ context.Context, inventory crlMaintenanceInventory, records map[string]createRootCRLRecord) error {
			convergences++
			if !inventory.Restart || records[root.Issuer.ID] != published || published.Number != "4" {
				t.Fatal("did not recover consumers with the exact published successor")
			}
			if convergences == 1 {
				return errors.New("consumer has not acknowledged v4")
			}
			return nil
		},
	}
	run := func(ctx context.Context, window time.Duration) error {
		// The executor rechecks under the lock in the real CLI.
		pending, err := runtime.crlsNeedingMaintenance(ctx, now.Add(window))
		if err != nil || len(pending) != 1 {
			t.Fatalf("locked recheck missed the published journal: %v", err)
		}
		_, err = executeCRLMaintenance(ctx, store, crlMaintenanceOptions{
			Environment: env, ClusterSHA: "isolated", Execute: true, Recover: true,
			RenewBefore: now.Add(window), Now: func() time.Time { return now },
		}, deps)
		return err
	}
	for attempt := 1; attempt <= 2; attempt++ {
		err := ensurePreflightCRLCoverage(t.Context(), time.Hour, runtime.crlsNeedingMaintenance, run, io.Discard)
		if attempt == 1 && (err == nil || !strings.Contains(err.Error(), "has not acknowledged v4")) || attempt == 2 && err != nil {
			t.Fatalf("attempt %d produced the wrong qualification outcome: %v", attempt, err)
		}
		if err := maintenanceRead(store, path, &journal); err != nil || journal.Completed != (attempt == 2) || journal.Signed != published {
			t.Fatalf("attempt %d changed the journal before consumer convergence: %v", attempt, err)
		}
	}
	if err := ensurePreflightCRLCoverage(t.Context(), time.Hour, runtime.crlsNeedingMaintenance, run, io.Discard); err != nil || reads != 6 || convergences != 2 {
		t.Fatalf("completed journal should use the one-query path: reads=%d convergences=%d err=%v", reads, convergences, err)
	}

	// The separate manual --resume-published command is still limited to dev.
	if env != "dev" {
		return
	}
	opts := crlMaintenanceOptions{
		Environment: env, ClusterSHA: "isolated", Execute: true,
		ResumePublished: "4", Now: func() time.Time { return now },
	}
	deps.Converge = func(_ context.Context, inventory crlMaintenanceInventory, records map[string]createRootCRLRecord) error {
		convergences++
		if len(inventory.ResumeIssuers) != 1 || !inventory.includesIssuer(root.Issuer.ID) || records[root.Issuer.ID] != published {
			t.Fatal("resume converged a different scope or CRL")
		}
		return nil
	}
	journal.Completed = false
	journal.Signed.Digest = strings.Repeat("a", 64)
	if err := maintenanceWrite(store, path, journal); err != nil {
		t.Fatal(err)
	}
	if _, err := executeCRLMaintenance(t.Context(), store, opts, deps); err == nil || !strings.Contains(err.Error(), "CRL_RESUME_NOT_PUBLISHED") || convergences != 2 {
		t.Fatalf("mismatched journal did not stop before convergence: %v", err)
	}
	journal.Signed = published
	if err := maintenanceWrite(store, path, journal); err != nil {
		t.Fatal(err)
	}
	if status, err := executeCRLMaintenance(t.Context(), store, opts, deps); err != nil || !status.Completed || convergences != 3 {
		t.Fatalf("published-only resume failed: %v", err)
	}
	if err := maintenanceRead(store, path, &journal); err != nil || !journal.Completed || journal.Signed != published {
		t.Fatalf("published-only resume changed v4 or failed to mark it complete: %v", err)
	}
}

func TestUpgradeCRLWrapperScope(t *testing.T) {
	for _, env := range []string{"dev", "staging", "prod"} {
		for _, option := range [][]string{nil, {"--read-only"}, {"--operation", "create"}} {
			args := append([]string{"--phase", "pre-deploy", "--environment", env}, option...)
			o, err := parseDeploymentCheckOptions(args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			got, err := parseUnifiedDeploymentOptions("preflight", o.preflightArgs(), io.Discard)
			if err != nil || got.Environment != env || got.MaintainCRLs != (env != "prod" && len(option) == 0) {
				t.Fatalf("args=%v forwarded=%v err=%v", args, o.preflightArgs(), err)
			}
		}
	}
}

func TestUpgradeCRLRejectsMismatchedTarget(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		other := map[string]string{"dev": "staging", "staging": "dev"}[env]
		_, deps, _ := unifiedCLIProfile(t, other)
		deps.InvalidateProof = func(deploymentConfig) (string, error) { t.Fatal("touched foreign proof"); return "", nil }
		deps.CheckPKI = func(context.Context, deploymentConfig, io.Writer, upgradeCRLPreparation) error {
			t.Fatal("reached foreign PKI")
			return nil
		}
		if err := runUnifiedEnvironmentDeploymentWithDependencies(t.Context(), "preflight", []string{"--environment", env, "--maintain-crls"}, io.Discard, io.Discard, deps); err != exitCode(2) {
			t.Fatalf("accepted wrong environment: %v", err)
		}
		cfg := deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + env, "PKI_STATE_BACKEND": "openbao"}}
		if !managedPKITarget(cfg) {
			t.Fatal("rejected managed target")
		}
		r := maintenanceRuntime{cfg: cfg, store: makeIsolatedTestSecretStore(t, other)}
		r.commandOverride = func(context.Context, []byte, ...string) ([]byte, error) {
			t.Fatal("queried foreign store")
			return nil, nil
		}
		if _, err := r.crlsNeedingMaintenance(t.Context(), time.Now()); err == nil || r.checkMaintenanceCustody(t.Context()) == nil {
			t.Fatal("accepted foreign store")
		}
		for _, key := range []string{"CLOUD_STACK_NAME", "PKI_STATE_BACKEND"} {
			original := cfg.Values[key]
			cfg.Values[key] = map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + other, "PKI_STATE_BACKEND": "pvc"}[key]
			if managedPKITarget(cfg) || prepareUpgradeCRLs(t.Context(), maintenanceRuntime{cfg: cfg}, time.Hour, io.Discard) == nil || checkEnvironmentPKI(t.Context(), cfg, io.Discard, prepareUpgradeCRLs) == nil {
				t.Fatalf("accepted %s mismatch", key)
			}
			cfg.Values[key] = original
		}
	}
}

func TestUpgradeCRLUsesDoctorsFrozenTarget(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			cfg := deploymentConfig{Environment: env, Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + env, "PKI_STATE_BACKEND": "openbao"}}
			kube, err := yaml.Marshal(frozenKubernetesFixture(t))
			if err != nil {
				t.Fatal(err)
			}
			// The Kubernetes fixture selects its own test root. Select ours last.
			store := makeIsolatedTestSecretStore(t, env)
			if err := store.write("kube/kubeconfig.yaml", kube, false); err != nil {
				t.Fatal(err)
			}
			r, err := openCRLMaintenanceRuntime(cfg, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.write("kube/kubeconfig.yaml", []byte("replacement"), true); err != nil {
				t.Fatal(err)
			}
			reads := 0
			r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
				reads++
				if !strings.Contains(args[len(args)-1], "i.environment='"+env+"'") {
					t.Fatal("wrong registry")
				}
				return json.Marshal([]preflightCRLExpiry{{Issuer: "11111111-1111-4111-8111-111111111111", NextUpdate: time.Now().Add(2 * time.Hour), Digest: strings.Repeat("a", 64)}})
			}
			if err := prepareUpgradeCRLs(t.Context(), *r, time.Hour, io.Discard); err != nil || reads != 1 || r.backend.RolloutTimeout != time.Minute {
				t.Fatalf("frozen target changed: reads=%d err=%v", reads, err)
			}
			r.backend.Store = makeIsolatedTestSecretStore(t, env)
			if err := prepareUpgradeCRLs(t.Context(), *r, time.Hour, io.Discard); err == nil || reads != 1 {
				t.Fatal("accepted another generation store")
			}
		})
	}
}
