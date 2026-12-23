package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStagingFreshProfile(t *testing.T) {
	workspace, err := workspaceRoot()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := resolveDeploymentConfig(workspace, "staging", "")
	if err != nil {
		t.Fatal(err)
	}
	v := environmentCreateProviderValues(cfg)
	for k, want := range map[string]string{
		"CLOUD_STACK_NAME": "video-cloud-staging", "CLOUD_ENV_NAME": "staging", "DEPLOYMENT_LOCATION": "asia-southeast",
		"CAPACITY_TARGET_CONNECTIONS": "10000", "CAPACITY_ACTIVE_DEVICES": "10000", "MQTT_EFFECTIVE_REPLICAS": "1", "VIDEO_CLOUD_API_EFFECTIVE_REPLICAS": "1",
		"PKI_STATE_BACKEND": "openbao", "PKI_STATE_LEASE_DURATION": "30s", "PKI_STATE_KV_MOUNT": "pki-identities", "OPENBAO_STORAGE_BACKEND": "file",
		"PKI_APP_CRL_WORKER_ENABLED": "true", "PKI_SERVER_CRL_DOMAIN": "service,mqtt,openbao_tls",
		"LKE_ACCOUNT_MANAGER_HANDOFF_WORKER_ENABLED": "true", "LKE_CLOUD_LOGGER_INITIALIZE_BILLING_INBOX": "true", "VIDEO_CLOUD_OTA_STORAGE_PROBE": "marker-v1",
	} {
		if v[k] != want {
			t.Errorf("%s = %q, want %q", k, v[k], want)
		}
	}
	for _, target := range []deploymentStorageTarget{cfg.Storage.RuntimeMedia, cfg.Storage.OTAFirmware} {
		if !strings.HasPrefix(target.Bucket, "rtk-cloud-staging-") || target.Prefix != "environments/video-cloud-staging" {
			t.Fatal("cross-environment storage")
		}
	}
	products, err := environmentCreateProductIdentityIntent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	plan := environmentCreateBootstrapPlan{Environment: "staging", Stack: v["CLOUD_STACK_NAME"], ProductIdentities: products}
	b, err := createEnvironmentCustodyBinding(cfg, plan, strings.Repeat("b", 64), "")
	if err != nil || b == nil || len(b.Owners) != 14 {
		t.Fatalf("want 14 staging owners, got %v (%v)", b, err)
	}
	seen := map[string]bool{}
	for _, o := range b.Owners {
		id := o.Namespace + "/" + o.ServiceAccount
		if seen[id] || !strings.HasPrefix(id, "video-cloud-staging-") || o.ServiceAccount == "default" {
			t.Fatal(id)
		}
		seen[id] = true
		if _, err := environmentCustodyPolicy(cfg.Values, "staging", *b, o); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStagingScheduleAndIndependentWatch(t *testing.T) {
	root := t.TempDir()
	store := makeIsolatedTestSecretStore(t, "staging")
	dir := filepath.Join(store.Root, "deployment/crl/schedule")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(root, "fake tool")
	if err := os.WriteFile(tool, []byte("#!/bin/bash\necho \"$@\" >>\"$RTK_CLOUD_CONFIG_ROOT/calls\"\nif [[ $2 == pki-doctor ]]; then exit 1; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	script := renderCRLScheduleRunner(crlScheduleOptions{workspace: root, binary: tool, environment: "staging", confirm: "video-cloud-staging", image: "fixture", helperRevision: "pinned"}, store, os.Getenv("PATH"))
	for i := 0; i < 2; i++ {
		if out, err := exec.Command("/bin/bash", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("%s %v", out, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(store.ConfigRoot, "calls"))
	if err != nil || strings.Count(string(raw), "renew-crls --scheduled") != 2 || strings.Count(string(raw), "--confirm video-cloud-staging") != 2 || strings.Count(string(raw), "pki-doctor --environment staging") != 1 || strings.Contains(string(raw), "--environment dev") {
		t.Fatalf("%s %v", raw, err)
	}
	report := checkWatch(store, time.Now().UTC(), true, nil)
	if !slices.Contains(report.Issues, "pki-doctor-failed-or-stale") || slices.Contains(report.Issues, "run-missing-or-failed") {
		t.Fatal(report)
	}
	if err := installCRLWatch("staging", root, tool, func(path string) error {
		data, err := os.ReadFile(path)
		if err != nil || !strings.HasSuffix(path, "crl-watch.staging.plist") || !strings.Contains(string(data), "<string>staging</string>") || strings.Contains(string(data), "--execute") {
			t.Fatal(string(data), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r := maintenanceRuntime{store: store, cfg: deploymentConfig{Environment: "staging", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-staging", "PKI_STATE_BACKEND": "openbao"}}}
	r.commandOverride = func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "get deployments") {
			return json.Marshal(map[string]any{"items": []any{map[string]any{
				"metadata": map[string]string{"namespace": "video-cloud-staging-video-cloud", "name": "ota"},
				"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"env": []any{map[string]string{"name": "PKI_STATE_BACKEND", "value": "pvc"}}}}}}},
			}}})
		}
		if !strings.Contains(args[len(args)-1], "i.environment='staging'") || !slices.Contains(args, "video-cloud-staging-platform") {
			t.Fatal("wrong registry scope")
		}
		return json.Marshal([]preflightCRLExpiry{{Issuer: "22222222-2222-4222-8222-222222222222", Digest: strings.Repeat("a", 64), NextUpdate: time.Now().Add(24 * time.Hour)}})
	}
	if _, err := r.watchRegistry(t.Context()); err != nil {
		t.Fatal(err)
	}
	if due, err := r.crlsNeedingMaintenance(t.Context(), time.Now().Add(time.Hour)); err != nil || len(due) != 0 {
		t.Fatal(due, err)
	}
	if err := r.checkMaintenanceCustody(t.Context()); err == nil {
		t.Fatal("accepted generation with no managed owners")
	}
	r.cfg.Environment = "dev"
	if _, err := r.watchRegistry(t.Context()); err == nil {
		t.Fatal("cross-environment registry access")
	}
}

func TestStagingInitialCRLConvergence(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) { checkInitialCRLConvergence(t, env) })
	}
}

func checkInitialCRLConvergence(t *testing.T, env string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	store := makeIsolatedTestSecretStore(t, env)
	i, key, _ := maintenanceFixture(t, env, now.Add(6*24*time.Hour))
	i.Snapshot.Prior = maintenanceSign(t, i.Issuer, key, createRootCRLRequest{IssuerID: i.Issuer.ID, Fingerprint: i.Issuer.RootFingerprint, Number: "1", ThisUpdate: now.Add(-time.Hour), NextUpdate: now.Add(6 * 24 * time.Hour)})
	i.Snapshot.Bindings = nil
	opts := crlMaintenanceOptions{Environment: env, Execute: true, Now: func() time.Time { return now }, ClusterSHA: "fixture"}
	deps := crlMaintenanceDependencies{Observe: func(context.Context) (crlMaintenanceInventory, error) {
		return crlMaintenanceInventory{Issuers: []crlMaintenanceIssuer{i}}, nil
	}, Converge: func(context.Context, crlMaintenanceInventory, map[string]createRootCRLRecord) error {
		return errors.New("missing ACK")
	}}
	if s, err := executeCRLMaintenance(t.Context(), store, opts, deps); err == nil || s.Completed || len(s.InitialRoots) != 0 {
		t.Fatal("missing ACK accepted", s, err)
	}
	deps.Converge = func(context.Context, crlMaintenanceInventory, map[string]createRootCRLRecord) error { return nil }
	status, err := executeCRLMaintenance(t.Context(), store, opts, deps)
	if err != nil || status.InitialRoots[i.Issuer.ID] != i.Snapshot.Prior.Digest {
		t.Fatal(status, err)
	}
	var rows []watchedIssuer
	for n, domain := range []string{"service", "mqtt", "openbao_tls", "app"} {
		id := fmt.Sprintf("8d8c2d7e-0c42-4df9-8ab8-e2514a5fd6e%d", n)
		if n == 0 {
			id = i.Issuer.ID
		}
		rows = append(rows, watchedIssuer{Number: "1", Provider: "offline", Kind: "root", ID: id, Domain: domain, Digest: i.Snapshot.Prior.Digest, Expires: i.Snapshot.Prior.NextUpdate})
		status.InitialRoots[id] = i.Snapshot.Prior.Digest
	}
	status.Issuers = len(rows)
	if err := maintenanceWrite(store, crlMaintenanceBase+"/status.json", status); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rows)
	if !crlScheduleIdle(store, now, raw) {
		var report watchReport
		report.Checked = now
		checkRegistry(store, &report, raw)
		t.Fatal("fresh initial CRLs not recognized", report)
	}
	for _, name := range []string{"last-result", "last-success", "doctor-result"} {
		if err := maintenanceWrite(store, "deployment/crl/schedule/"+name+".json", crlScheduleResult{FinishedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if report := checkWatch(store, now, true, raw); len(report.Issues) > 0 {
		t.Fatal(report)
	}
	if err := maintenanceWrite(store, "deployment/crl/schedule/doctor-result.json", crlScheduleResult{FinishedAt: now.Add(-27 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if report := checkWatch(store, now, true, raw); !slices.Equal(report.Issues, []string{"pki-doctor-failed-or-stale"}) {
		t.Fatal(report)
	}
	changed := slices.Clone(rows)
	changed[0].Number = "2"
	wrongVersion, _ := json.Marshal(changed)
	if crlScheduleIdle(store, now, wrongVersion) {
		t.Fatal("missing renewal journal accepted for v2")
	}
	changed[0].Number = "1"
	changed[0].Digest = strings.Repeat("f", 64)
	other, _ := json.Marshal(changed)
	if crlScheduleIdle(store, now, other) {
		t.Fatal("different initial CRL accepted")
	}
	if crlScheduleIdle(store, now.Add(5*24*time.Hour), raw) {
		t.Fatal("missed lead window")
	}
	if err := maintenanceWrite(store, crlMaintenanceJournalPath(rows[0].ID), crlMaintenanceJournal{Environment: env}); err != nil {
		t.Fatal(err)
	}
	if crlScheduleIdle(store, now, raw) {
		t.Fatal("unfinished renewal hidden by initial evidence")
	}
}

func TestStagingFreshCreatorDependencyCatalog(t *testing.T) {
	cfg, err := resolveDeploymentConfig(mustWorkspaceRoot(t), "staging", "")
	if err != nil {
		t.Fatal(err)
	}
	_, _, release, snapshot := runtimeDependencyFixture(t, "staging")
	store, err := newSecretStore(t.TempDir(), "staging")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(store.Root, "operator", "env"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_CONFIG_ROOT", store.ConfigRoot)
	cfg.RuntimeRoot = t.TempDir()
	for _, purpose := range []string{"MEDIA", "OTA"} {
		snapshot.Operator["LINODE_"+purpose+"_OBJ_ACCESS_KEY_ID"] = "isolated-" + purpose + "-access"
		snapshot.Operator["LINODE_"+purpose+"_OBJ_SECRET_ACCESS_KEY"] = "isolated-" + purpose + "-secret"
	}
	// Exercise future runtime producers without creating a live inventory.
	bootstrap, err := buildEnvironmentCreateBootstrapPlan(t.Context(), cfg, release, store, snapshot.Operator)
	if err != nil {
		t.Fatal(err)
	}
	if len(bootstrap.ProductIdentities) != 5 || len(bootstrap.Claims) != 3 || !environmentCreateOpenBaoFirst(cfg) {
		t.Fatal("unexpected staging identity or storage plan")
	}
	count, err := qualifyEnvironmentCreateDependencyContract(t.Context(), cfg, release, store, snapshot.Operator, bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	if count <= len(bootstrap.Claims) {
		t.Fatal("missing workload allocations")
	}
	for _, path := range []string{"kube/kubeconfig.yaml", "runtime", "inventory.json", "pki/custody", "deployment/create/material"} {
		if _, err := os.Lstat(filepath.Join(store.Root, path)); !os.IsNotExist(err) {
			t.Fatal("unexpected state from dependency validation", path)
		}
	}
}

func TestStagingFreshContinuationBindsOriginalOwner(t *testing.T) {
	cfg, store, operator, artifact := createStateFixture(t, "staging")
	e, err := startEnvironmentCreateExecution(t.Context(), cfg, artifact, operator, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	parent := e.Journal.PlanSHA256
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Values["DEPLOYMENT_PROTECTION_PROFILE"] = "standard"
	cfg.Values["CLOUD_STACK_NAME"] = "video-cloud-dev"
	if _, err := loadCreateNormalTailExecution(t.Context(), cfg, store, parent); err == nil {
		t.Fatal("wrong stack accepted")
	}
	cfg.Values["CLOUD_STACK_NAME"] = "video-cloud-staging"
	resumed, err := loadCreateNormalTailExecution(t.Context(), cfg, store, parent)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if resumed.JournalPath != e.JournalPath {
		t.Fatal("changed journal")
	}
}
