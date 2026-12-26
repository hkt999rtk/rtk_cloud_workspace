package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const pendingBucketProfile = "pending-runtime-bucket"

func providerRecoveryEnvironment(env string) bool { return env == "dev" || env == "staging" }

// This cut is before Kubernetes access, storage activation and all bootstrap
// writes. A pending VM, a bucket receipt or any later entry is not this cut.
func validatePendingBucketJournal(j environmentCreateJournal, p environmentCreatePlan) (map[string]environmentCreateProviderReceipt, string, error) {
	resources := p.Provider.Resources
	n := len(resources) - 2
	if n < 3 || len(j.Entries) != n+1 || resources[n].Key != "bucket-runtime-media" || resources[n+1].Key != "bucket-ota-firmware" || resources[n].Kind != "bucket" || resources[n+1].Kind != "bucket" || j.AdmittedAt.IsZero() {
		return nil, "", createProviderRecoveryBlock("expected a completed compute prefix and only the pending first bucket")
	}
	receipts := map[string]environmentCreateProviderReceipt{}
	seen := map[string]bool{}
	for i, entry := range j.Entries {
		r := resources[i]
		if entry.Key != r.Key || entry.Phase != "provider" || entry.StartedAt.Before(j.AdmittedAt) || !environmentPreflightDigest.MatchString(entry.IntentSHA256) {
			return nil, "", createProviderRecoveryBlock("provider order or original intent is invalid")
		}
		if i == n {
			if entry.State != "pending" || len(entry.Receipt) != 0 || !entry.CompletedAt.IsZero() || entry.ProviderHTTPStatus != 0 && (entry.ProviderHTTPStatus < 300 || entry.ProviderHTTPStatus > 599) {
				return nil, "", createProviderRecoveryBlock("first bucket is not an unreceipted pending request")
			}
			break
		}
		expected := fmt.Sprintf("turn-%02d", i-1)
		if i == 0 {
			expected = "lke"
		} else if i == 1 {
			expected = "edge"
		}
		var receipt environmentCreateProviderReceipt
		if r.Key != expected || i == 0 && r.Kind != "lke" || i > 0 && r.Kind != "instance" || entry.State != "completed" || entry.ProviderHTTPStatus != 0 || entry.CompletedAt.Before(entry.StartedAt) || decodeEnvironmentJSON(entry.Receipt, &receipt) != nil || receipt.Key != r.Key || receipt.Name != r.Name || receipt.Region != r.Region || receipt.Kind != r.Kind || receipt.NativeID == "" || seen[r.Kind+"/"+receipt.NativeID] {
			return nil, "", createProviderRecoveryBlock("original compute receipts are incomplete, duplicated or changed")
		}
		seen[r.Kind+"/"+receipt.NativeID] = true
		receipts[r.Key] = receipt
	}
	return receipts, "", nil
}

// The journal stores the immediate POST response. The owner ledger contains
// the final readback (including addresses assigned during provisioning).
func verifiedProviderPrefix(old *environmentCreateExecution, plan environmentCreatePlan, receipts map[string]environmentCreateProviderReceipt) (map[string]environmentCreateProviderReceipt, error) {
	ledger, err := readEnvironmentCreateLedger(old)
	if err != nil {
		return nil, err
	}
	var active managedTransportVolumeLedgerActive
	if readExecutionJSON(filepath.Join(old.Store.Root, "deployment/resources/active.json"), &active) != nil || validateManagedTransportVolumeLedger(ledger, active) != nil || len(ledger.Kubernetes) != 0 || len(ledger.Volumes) != 0 || len(ledger.Provider) != len(receipts) {
		return nil, createProviderRecoveryBlock("active provider ownership ledger is missing or changed")
	}
	for i, entry := range old.Journal.Entries {
		r := plan.Provider.Resources[i]
		var material map[string]string
		if r.Kind == "instance" {
			rel := filepath.Join("deployment", "create", "material", old.Journal.PlanSHA256, "host-identity", r.Key, "ssh_host_ed25519_key")
			private, readErr := old.Store.read(rel)
			public, pubErr := old.Store.read(rel + ".pub")
			material, err = environmentCreateVMHostMaterial(private)
			if readErr != nil || pubErr != nil || err != nil || strings.TrimSpace(public) != material["host_public_key"] {
				return nil, createProviderRecoveryBlock("original VM identity is missing or inconsistent: " + r.Key)
			}
		}
		intent, encodeErr := environmentCreateProviderIntent(r, material)
		sha, digestErr := environmentCreatePlanSHA256(intent)
		if encodeErr != nil || digestErr != nil || sha != entry.IntentSHA256 {
			return nil, createProviderRecoveryBlock("original provider intent changed: " + r.Key)
		}
		if entry.State == "pending" {
			continue
		}
		before, after := receipts[r.Key], ledger.Provider[r.Key]
		if before.Key != after.Key || before.Name != after.Name || before.NativeID != after.NativeID || before.Kind != after.Kind || before.Region != after.Region || before.PublicIP != "" && before.PublicIP != after.PublicIP || before.PrivateIP != "" && before.PrivateIP != after.PrivateIP {
			return nil, createProviderRecoveryBlock("journal and allocation owner disagree: " + r.Key)
		}
	}
	return ledger.Provider, nil
}

func qualifyRecoveryStorage(ctx context.Context, cfg deploymentConfig, operator map[string]string, p environmentCreateProviderRecoveryPlan) error {
	if p.RecoveryProfile != pendingBucketProfile {
		return qualifyProviderRecoveryStorage(ctx, cfg, operator)
	}
	// Real S3 ACL, policy and signed canary checks remain in storage activation.
	if err := environmentCreateStorageAllocationAbsent(cfg); err != nil {
		return err
	}
	if err := qualifyEnvironmentCreateStorage(ctx, cfg, operator); err != nil {
		return err
	}
	return qualifyEnvironmentCreateProviderCapabilities(ctx, operator["LINODE_TOKEN"], p.Plan.Provider.Resources[len(p.Receipts):])
}

func requireBucketAbsent(ctx context.Context, token string, r environmentCreateProviderResource) error {
	path := r.Path + "/" + url.PathEscape(r.Region) + "/" + url.PathEscape(r.Name)
	_, err := environmentCreateProviderRequest(ctx, token, http.MethodGet, path, nil)
	if err == nil {
		return createProviderRecoveryBlock("unreceipted bucket already exists: " + r.Key)
	}
	var native *environmentCreateProviderHTTPError
	if !errors.As(err, &native) || native.Status != http.StatusNotFound {
		return fmt.Errorf("%s absence unverified: %w", r.Key, err)
	}
	return ctx.Err()
}

func verifyPendingBucketBaseline(ctx context.Context, cfg deploymentConfig, store secretStore, p environmentCreateProviderRecoveryPlan, operator map[string]string) ([]byte, error) {
	if err := validateEnvironmentCreatePlan(cfg, &p.Plan, operator); err != nil {
		return nil, err
	}
	resources := p.Plan.Provider.Resources
	n := len(resources) - 2
	if p.RecoveryProfile != pendingBucketProfile || !providerRecoveryEnvironment(cfg.Environment) || store.Environment != cfg.Environment || len(p.Receipts) != n || p.KubeconfigSHA256 != "" {
		return nil, createProviderRecoveryBlock("invalid pending bucket profile")
	}
	for i, target := range []deploymentStorageTarget{cfg.Storage.RuntimeMedia, cfg.Storage.OTAFirmware} {
		r := resources[n+i]
		body := map[string]any{"label": target.Bucket, "region": target.Region}
		if i == 1 {
			body["endpoint_type"] = "E3"
		}
		if r.Kind != "bucket" || r.Key != "bucket-"+target.Purpose || deploymentplan.Digest(body) != deploymentplan.Digest(r.Body) {
			return nil, createProviderRecoveryBlock("frozen bucket differs from the selected storage target")
		}
	}
	if err := checkGenerationArchiveIdle(store); err != nil {
		return nil, err
	}
	if err := checkGenerationRemovalIdle(store.Root); err != nil {
		return nil, err
	}
	if _, err := environmentCreateSSHIdentity(store, p.Plan.Provider); err != nil {
		return nil, err
	}
	path, err := privateDeploymentStatePath(cfg.Environment, "kube/kubeconfig.yaml")
	if err != nil {
		return nil, err
	}
	if _, err = os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil, createProviderRecoveryBlock("canonical cluster access already exists or cannot be inspected")
	}
	if state, err := readLKEProviderState(cfg.Environment, p.Plan.Stack); err != nil || len(state) != 0 {
		return nil, createProviderRecoveryBlock("original provider state already exists or cannot be inspected")
	}
	for _, r := range resources[:n] {
		original := p.Receipts[r.Key]
		actual, ready, err := verifyEnvironmentCreateProviderResource(ctx, cfg, r, original, operator)
		if err != nil {
			return nil, fmt.Errorf("%s readback: %w", r.Key, err)
		}
		if !ready || actual.PublicIP != original.PublicIP || actual.PrivateIP != original.PrivateIP || r.Kind == "lke" && actual.Status != "ready" && actual.Status != "running" {
			return nil, createProviderRecoveryBlock("original allocation changed or is not ready: " + r.Key)
		}
	}
	if err := verifyRecoveryInventory(ctx, cfg, p, operator); err != nil {
		return nil, err
	}
	for _, r := range resources[n:] {
		if err := requireBucketAbsent(ctx, operator["LINODE_TOKEN"], r); err != nil {
			return nil, err
		}
	}
	// No local kubeconfig exists yet. Inspect the original cluster in memory;
	// execution publishes only the same access it just checked.
	access, err := fetchEnvironmentCreateKubeconfig(ctx, cfg, p.Receipts["lke"], operator)
	if err != nil {
		return nil, err
	}
	if err := verifyRecoveryNamespaces(ctx, cfg, p.Plan.Stack, access); err != nil {
		return nil, err
	}
	return access, nil
}

func resumePendingBuckets(ctx context.Context, cfg deploymentConfig, p environmentCreateProviderRecoveryPlan, operator map[string]string, e *environmentCreateExecution, access []byte, out io.Writer) (map[string]environmentCreateProviderReceipt, error) {
	if err := e.Check(ctx); err != nil {
		return nil, err
	}
	n := len(p.Receipts)
	if p.RecoveryProfile != pendingBucketProfile || e.Journal.PlanSHA256 != deploymentplan.Digest(p) || e.Journal.OriginalJournalSHA256 != p.OriginalJournalSHA256 || e.Journal.Environment != cfg.Environment || len(e.Journal.Entries) != n || len(p.Plan.Provider.Resources) != n+2 || len(access) == 0 || validateEnvironmentCreatePlan(cfg, &p.Plan, operator) != nil {
		return nil, createProviderRecoveryBlock("pending bucket handoff does not match the reviewed recovery")
	}
	receipts := maps.Clone(p.Receipts)
	ledger, err := readEnvironmentCreateLedger(e)
	if err != nil || len(ledger.Provider)+len(ledger.Kubernetes)+len(ledger.Volumes) != 0 {
		return nil, createProviderRecoveryBlock("recovery ledger is not empty")
	}
	ledger.Provider = maps.Clone(receipts)
	if err := saveEnvironmentCreateLedger(ctx, e, ledger); err != nil {
		return nil, err
	}
	for _, r := range p.Plan.Provider.Resources[n:] {
		if r.Kind != "bucket" || receipts[r.Key].NativeID != "" {
			return nil, createProviderRecoveryBlock("only missing buckets may be allocated")
		}
		if err := requireBucketAbsent(ctx, operator["LINODE_TOKEN"], r); err != nil {
			return nil, err
		}
		if err := allocateEnvironmentCreateProviders(ctx, cfg, []environmentCreateProviderResource{r}, receipts, e.Store, operator, e, out); err != nil {
			return nil, err
		}
	}
	if err := beginEnvironmentCreateKubeconfig(e, receipts["lke"]); err != nil {
		return nil, err
	}
	if err := publishEnvironmentCreateKubeconfig(ctx, cfg, e.Store, receipts["lke"], operator, e, access); err != nil {
		return nil, err
	}
	return receipts, nil
}
