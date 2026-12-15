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
			err := ensureDevPreflightCRLCoverage(t.Context(), time.Hour, covers, renew, io.Discard)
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
	_, deps, _ := unifiedCLIProfile(t, "dev")
	calls := 0
	deps.PrepareCRLs = func(context.Context, deploymentConfig, io.Writer) error {
		calls++
		return errors.New("original workload did not acknowledge the CRL")
	}
	deps.Compile = func(context.Context, deploymentConfig, string) (*compiledEnvironmentDeployment, error) {
		t.Fatal("complete preflight ran after the failed maintenance")
		return nil, nil
	}
	var out bytes.Buffer
	err := runUnifiedEnvironmentDeploymentWithDependencies(t.Context(), "preflight", []string{"--environment", "dev", "--maintain-crls"}, &out, &out, deps)
	if err != exitCode(1) || calls != 1 || !strings.Contains(out.String(), "deployment.crl.preflight") || !strings.Contains(out.String(), "original workload did not acknowledge the CRL") {
		t.Fatalf("unexpected maintenance failure handling: calls=%d, err=%v, output=%s", calls, err, out.String())
	}
}

func TestDevPreflightCRLMaintenanceOptionIsScopedToDevUpgrade(t *testing.T) {
	for _, tc := range []struct {
		action string
		args   []string
		ok     bool
	}{
		{"preflight", []string{"--environment", "dev", "--maintain-crls"}, true},
		{"preflight", []string{"--environment", "dev", "--maintain-crls", "--read-only"}, false},
		{"preflight", []string{"--environment", "dev", "--operation", "create", "--maintain-crls"}, false},
		{"preflight", []string{"--environment", "staging", "--maintain-crls"}, false},
		{"plan", []string{"--environment", "dev", "--maintain-crls"}, false},
	} {
		if _, err := parseUnifiedDeploymentOptions(tc.action, tc.args, io.Discard); (err == nil) != tc.ok {
			t.Fatalf("%s %v: %v", tc.action, tc.args, err)
		}
	}
}

func TestDevPreflightCRLRegistryWindowUsesOneQuery(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	r := &maintenanceRuntime{store: makeIsolatedTestSecretStore(t, "dev")}
	calls := 0
	r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		calls++
		query := args[len(args)-1]
		for _, required := range []string{"default_transaction_read_only=on", "i.environment='dev'", "ORDER BY number DESC LIMIT 1", "LEFT JOIN LATERAL", "'digest',c.digest"} {
			if !strings.Contains(strings.Join(args, " "), required) {
				t.Fatalf("missing query qualification %q from %q", required, query)
			}
		}
		return json.Marshal([]preflightCRLExpiry{
			{Issuer: "11111111-1111-4111-8111-111111111111", NextUpdate: now.Add(time.Hour), Digest: strings.Repeat("a", 64)},
			{Issuer: "22222222-2222-4222-8222-222222222222", NextUpdate: now.Add(2 * time.Hour), Digest: strings.Repeat("b", 64)},
		})
	}
	r.cfg = deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}
	due, err := r.crlsNeedingMaintenance(t.Context(), now.Add(time.Hour))
	if err != nil || calls != 1 || len(due) != 1 || due[0].Issuer != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("due=%v queries=%d error=%v", due, calls, err)
	}
}

func TestDevPreflightCRLCutoffDoesNotUseScheduledRootRenewalLead(t *testing.T) {
	root, key, now := maintenanceFixture(t, "dev", time.Now().UTC().Truncate(time.Second).Add(2*time.Hour))
	rootDir := t.TempDir()
	if err := os.Chmod(rootDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := newSecretStore(rootDir, "dev")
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
	options := crlMaintenanceOptions{Environment: "dev", ClusterSHA: "fixture", Execute: true, Now: func() time.Time { return now }, RenewBefore: now.Add(time.Hour)}
	if _, err := executeCRLMaintenance(t.Context(), store, options, deps); err != nil || signs != 0 || imports != 0 {
		t.Fatalf("CRL with two hours remaining was renewed for an hour window: signs=%d imports=%d err=%v", signs, imports, err)
	}
	options.RenewBefore = now.Add(2 * time.Hour)
	if _, err := executeCRLMaintenance(t.Context(), store, options, deps); err != nil || signs != 1 || imports != 1 {
		t.Fatalf("CRL at the window boundary was not renewed once: signs=%d imports=%d err=%v", signs, imports, err)
	}
}

func TestDevPreflightResumesPublishedCRLBeforeQualification(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	expiry := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	root, key, now := maintenanceFixture(t, "dev", expiry)
	root.Snapshot.Prior = maintenanceSign(t, root.Issuer, key, createRootCRLRequest{
		IssuerID: root.Issuer.ID, Fingerprint: root.Issuer.RootFingerprint, Number: "3",
		ThisUpdate: expiry.Add(-6 * 24 * time.Hour), NextUpdate: expiry,
	})
	request, err := buildMaintenanceCRLRequest("dev", root, now)
	if err != nil {
		t.Fatal(err)
	}
	published := maintenanceSign(t, root.Issuer, key, request)
	path := crlMaintenanceBase + "/issuers/" + root.Issuer.ID + "/current.json"
	journal := crlMaintenanceJournal{
		Schema: "rtk-crl-maintenance/v1", Environment: "dev", ClusterSHA: "isolated",
		Original: root, Request: request, Signed: published,
	}
	if err := maintenanceWrite(store, path, journal); err != nil {
		t.Fatal(err)
	}

	current := root
	current.Snapshot.Prior = published
	runtime := &maintenanceRuntime{store: store, cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}}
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
			Environment: "dev", ClusterSHA: "isolated", Execute: true, Recover: true,
			RenewBefore: now.Add(window), Now: func() time.Time { return now },
		}, deps)
		return err
	}
	for attempt := 1; attempt <= 2; attempt++ {
		err := ensureDevPreflightCRLCoverage(t.Context(), time.Hour, runtime.crlsNeedingMaintenance, run, io.Discard)
		if attempt == 1 && (err == nil || !strings.Contains(err.Error(), "has not acknowledged v4")) || attempt == 2 && err != nil {
			t.Fatalf("attempt %d produced the wrong qualification outcome: %v", attempt, err)
		}
		if err := maintenanceRead(store, path, &journal); err != nil || journal.Completed != (attempt == 2) || journal.Signed != published {
			t.Fatalf("attempt %d changed the journal before consumer convergence: %v", attempt, err)
		}
	}
	if err := ensureDevPreflightCRLCoverage(t.Context(), time.Hour, runtime.crlsNeedingMaintenance, run, io.Discard); err != nil || reads != 6 || convergences != 2 {
		t.Fatalf("completed journal should use the one-query path: reads=%d convergences=%d err=%v", reads, convergences, err)
	}

	opts := crlMaintenanceOptions{
		Environment: "dev", ClusterSHA: "isolated", Execute: true,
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
