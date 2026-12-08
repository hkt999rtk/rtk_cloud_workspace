package main

import (
	"bytes"
	"context"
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
	r := &maintenanceRuntime{}
	calls := 0
	r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		calls++
		query := args[len(args)-1]
		for _, required := range []string{"default_transaction_read_only=on", "i.environment='dev'", "ORDER BY number DESC LIMIT 1", "LEFT JOIN LATERAL"} {
			if !strings.Contains(strings.Join(args, " "), required) {
				t.Fatalf("missing query qualification %q from %q", required, query)
			}
		}
		return []byte(`[{"issuer_id":"11111111-1111-4111-8111-111111111111","next_update":"` + now.Add(time.Hour).Format(time.RFC3339) +
			`"},{"issuer_id":"22222222-2222-4222-8222-222222222222","next_update":"` + now.Add(2*time.Hour).Format(time.RFC3339) + `"}]`), nil
	}
	r.cfg = deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}
	due, err := r.crlsExpiringBy(t.Context(), now.Add(time.Hour))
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
