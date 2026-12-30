package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Observe without taking the execution lock. The watchdog must run while
// Create holds it and after that process has exited.
func createWatchOwner(store secretStore) (*environmentCreateExecution, error) {
	var owner environmentCreateOwner
	err := maintenanceRead(store, "deployment/.execution-active/owner.json", &owner)
	if errors.Is(err, os.ErrNotExist) || err == nil && owner.Schema != environmentCreateOwnerSchema {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e, err := readDeviceOwner(store, owner)
	if err != nil || !e.Journal.CompletedAt.IsZero() {
		return nil, err
	}
	return e, nil
}

func readDeviceOwner(store secretStore, owner environmentCreateOwner) (*environmentCreateExecution, error) {
	invalid := func() (*environmentCreateExecution, error) { return nil, fmt.Errorf("invalid Create watchdog owner") }
	if owner.Environment != store.Environment || owner.Stack != "video-cloud-"+store.Environment ||
		!environmentPreflightDigest.MatchString(owner.PlanSHA256) || !environmentPreflightDigest.MatchString(owner.OwnerToken) ||
		!validDeviceJournalPath(owner.Journal, owner.PlanSHA256) {
		return invalid()
	}
	e := &environmentCreateExecution{Store: store, owner: owner, JournalPath: filepath.Join(store.Root, owner.Journal)}
	e.Directory = filepath.Dir(e.JournalPath)
	if maintenanceRead(store, owner.Journal, &e.Journal) != nil ||
		e.Journal.Schema != environmentCreateJournalSchema || e.Journal.OwnerToken != owner.OwnerToken || e.Journal.PlanSHA256 != owner.PlanSHA256 ||
		e.Journal.Environment != owner.Environment || e.Journal.Stack != owner.Stack {
		return invalid()
	}
	return e, nil
}

func createDeviceWatch(ctx context.Context, e *environmentCreateExecution, r *maintenanceRuntime, now time.Time) watchReport {
	report := watchReport{Checked: now, CreatePlan: e.Journal.PlanSHA256, Issues: []string{}}
	fail := func(code string) watchReport { report.Issues = append(report.Issues, code); return report }
	entry := createOpenBaoACKCompletionEntry(e.Journal, "device-root-bootstrap")
	active := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/device-root-active")
	seen := map[string]bool{}
	for _, row := range e.Journal.Entries {
		if seen[row.Key] {
			return fail("create-journal-ambiguous")
		}
		seen[row.Key] = true
	}
	if entry == nil && active == nil && !seen["kubernetes/transport-managed-hosts"] {
		return report
	}
	if entry == nil {
		return fail("device-owner-missing")
	}
	if active == nil && entry.State != "completed" && !seen["kubernetes/transport-managed-hosts"] {
		return report
	}
	if r == nil || r.cfg.Environment != e.Journal.Environment || r.store.Root != e.Store.Root || r.cfg.Values["CLOUD_STACK_NAME"] != e.Journal.Stack {
		return fail("device-cluster-unavailable")
	}
	root, err := originalDeviceRoot(e, r)
	if err != nil {
		return fail(err.Error())
	}
	current, issues := readDeviceCRL(ctx, r, root, now)
	report.Issues = issues
	if current.IssuerID == root.ID {
		report.Roots = 1
		report.Earliest = current.NextUpdate
	}
	var tick deviceTick
	if maintenanceRead(e.Store, deviceTickPath, &tick) == nil && tick.Plan == e.Journal.PlanSHA256 {
		if !legacyDeviceCheckpoint(e) {
			return fail("device-original-checkpoint-changed")
		}
		report.DeviceOrigin = tick.Origin.Prefix
		if err := r.checkDeviceTick(ctx, e, root, current, tick, now); err != nil {
			return fail(err.Error())
		}
		if tick.Digest == current.Digest && tick.Number == current.Number && tick.NextUpdate.Equal(current.NextUpdate) {
			report.DeviceEvidence = tick.evidence()
		}
	} else {
		report.Issues = append(report.Issues, inspectCreateDeviceController(ctx, r, root, now)...)
	}
	return report
}

func originalDeviceRoot(e *environmentCreateExecution, r *maintenanceRuntime) (environmentCreateRegisteredIssuer, error) {
	entry := createOpenBaoACKCompletionEntry(e.Journal, "device-root-bootstrap")
	if entry == nil {
		return environmentCreateRegisteredIssuer{}, errors.New("device-owner-missing")
	}
	access, err := originalCreateProviderEntry(e, "provider-kube-access")
	if err != nil || !environmentPreflightDigest.MatchString(r.sourceKubeconfigSHA) || jsonRawObject(access.Receipt)["kubeconfig_sha256"] != r.sourceKubeconfigSHA {
		return environmentCreateRegisteredIssuer{}, errors.New("device-cluster-mismatch")
	}
	var doc map[string]any
	if maintenanceRead(e.Store, "deployment/create/"+e.Journal.PlanSHA256+"/bootstrap/device/root-active.json", &doc) != nil {
		return environmentCreateRegisteredIssuer{}, errors.New("device-activation-unconfirmed")
	}
	root, err := environmentCreateRegisteredIssuerFromMap(doc, "")
	receipt := jsonRawObject(entry.Receipt)
	if err != nil || validateEnvironmentCreateDeviceRoot(r.cfg, root) != nil || root.Status != "active" ||
		receipt["issuer_id"] != root.ID || receipt["environment"] != root.Environment || receipt["root_sha256"] != root.RootFingerprint ||
		receipt["signer_reference"] != root.Reference || receipt["bundle_version"] != root.BundleVersion {
		return environmentCreateRegisteredIssuer{}, errors.New("device-identity-mismatch")
	}
	return root, nil
}

// A positive scan and a signed current registry CRL are independent evidence.
// Never ask the provider to sign, rotate a key or manufacture an ACK here.
func inspectCreateDeviceController(ctx context.Context, r *maintenanceRuntime, root environmentCreateRegisteredIssuer, now time.Time) []string {
	d, err := r.read(ctx, "Deployment/"+r.cfg.Values["CLOUD_STACK_NAME"]+"-video-cloud/pki-controller")
	if err != nil {
		return []string{"device-controller-pins-missing-or-changed"}
	}
	return inspectDeviceScan(ctx, r, d, root, now)
}

func inspectDeviceScan(ctx context.Context, r *maintenanceRuntime, d deploymentplan.Object, root environmentCreateRegisteredIssuer, now time.Time) []string {
	issues := []string{}
	ns := r.cfg.Values["CLOUD_STACK_NAME"] + "-video-cloud"
	if deploymentplan.ID(d) != "Deployment/"+ns+"/pki-controller" || !createDeviceControllerMatches(d, root) {
		issues = append(issues, "device-controller-pins-missing-or-changed")
	} else if environmentPKIPod(d)["serviceAccountName"] != "pki-controller" || deploymentplan.Map(d["metadata"])["deletionTimestamp"] != nil ||
		deploymentplan.Map(d["spec"])["replicas"] != float64(1) || deploymentplan.Map(d["spec"])["paused"] == true || !retainedSnapshotReady(d) {
		issues = append(issues, "device-controller-rollout-incomplete")
	} else {
		log, err := r.command(ctx, nil, "--namespace", ns, "logs", "deployment/pki-controller", "--container", "pki-controller", "--timestamps=true", "--since=5m", "--limit-bytes=262144")
		if err != nil || !deviceScanCurrent(log, root, now) {
			issues = append(issues, "device-scan-missing-failed-or-stale")
		}
	}
	return issues
}

func inspectCreateDeviceCRL(ctx context.Context, r *maintenanceRuntime, root environmentCreateRegisteredIssuer, now time.Time) []string {
	_, issues := readDeviceCRL(ctx, r, root, now)
	return issues
}

func readDeviceCRL(ctx context.Context, r *maintenanceRuntime, root environmentCreateRegisteredIssuer, now time.Time) (createRootCRLRecord, []string) {
	issues := []string{}
	const sql = "SELECT COALESCE(json_agg(json_build_object('issuer_id',i.id,'crl_sha256',c.digest,'crl_number',c.number::text,'crl_pem',c.pem,'this_update',c.this_update,'next_update',c.next_update)),'[]'::json) FROM pki_issuers i LEFT JOIN LATERAL (SELECT * FROM pki_crls WHERE issuer_id=i.id ORDER BY number DESC LIMIT 1) c ON true WHERE i.environment='%s' AND i.domain='device' AND i.kind='root' AND i.status='active' AND i.document->>'signer_provider'='openbao'"
	raw, err := r.queryPKIRegistry(ctx, sql)
	var records []createRootCRLRecord
	if err != nil || json.Unmarshal(raw, &records) != nil || len(records) != 1 {
		return createRootCRLRecord{}, append(issues, "device-registry-unavailable-or-ambiguous")
	}
	if _, err := checkApplicationCRLs(r.cfg.Environment, []environmentCreateRegisteredIssuer{root}, records, now, now.Add(time.Second)); err != nil {
		return createRootCRLRecord{}, append(issues, "device-crl-invalid-or-expired")
	}
	if !records[0].NextUpdate.After(now.Add(24 * time.Hour)) {
		issues = append(issues, "device-crl-renewal-due")
	}
	return records[0], issues
}

func deviceScanCurrent(raw []byte, root environmentCreateRegisteredIssuer, now time.Time) bool {
	want := "device_crl_scan environment=" + root.Environment + " issuer=" + root.ID + " root_sha256=" + root.RootFingerprint + " result=ok"
	lines := strings.Split(string(raw), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		stamp, msg, ok := strings.Cut(lines[i], " ")
		if !ok || !strings.HasPrefix(msg, "device_crl_scan ") {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		return err == nil && msg == want && !at.After(now) && now.Sub(at) < 5*time.Minute
	}
	return false
}
