package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// All dependencies are isolated. Reject any Kubernetes mutation, provider
// invocation or request for a different identity, including on takeover.
func testDeviceHandoff(t *testing.T, e *environmentCreateExecution, cfg deploymentConfig, root environmentCreateRegisteredIssuer, record createRootCRLRecord, d deploymentplan.Object, image, sha string) {
	t.Helper()
	ctx := t.Context()
	before := deploymentplan.Digest(e.Journal.Entries)
	tick := func() deviceTick {
		var x deviceTick
		if err := maintenanceRead(e.Store, deviceTickPath, &x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	stored := tick()
	if !stored.Origin.valid(e) || stored.Origin.Count != 180 {
		t.Fatal("original 180 receipts not bound")
	}
	r := &maintenanceRuntime{cfg: cfg, store: e.Store, sourceKubeconfigSHA: sha}
	live := d
	r.readOverride = func(_ context.Context, id string) (deploymentplan.Object, error) {
		if id != deploymentplan.ID(d) {
			t.Fatal(id)
		}
		return live, nil
	}
	loaded := true
	r.agentLoaded = func(_ context.Context, label string) bool {
		return loaded && (label == deviceAgent(cfg.Environment) || label == createWatchTarget(cfg.Environment))
	}
	var logs string
	ack := []string{"pkibroker", "video-cloud-api"}
	r.commandOverride = func(_ context.Context, input []byte, args ...string) ([]byte, error) {
		if len(input) != 0 || args[0] != "--namespace" {
			t.Fatal("unexpected mutation")
		}
		if args[2] == "logs" {
			return []byte(logs), nil
		}
		sql := args[len(args)-1]
		if args[2] != "exec" || !strings.HasPrefix(sql, "SELECT ") {
			t.Fatal(args)
		}
		if strings.Contains(sql, "pki_crl_acknowledgments") {
			return json.Marshal(map[string][]string{root.ID: ack})
		}
		return json.Marshal([]createRootCRLRecord{record})
	}
	run := func(want bool) {
		t.Helper()
		err := r.runDeviceTick(ctx, stored.Plan, image, "", io.Discard, io.Discard)
		if (err == nil) != want || r.device != nil {
			t.Fatal("unexpected maintenance or result", err)
		}
	}
	if requireDeviceContinuity(ctx, e, r.agentLoaded) == nil {
		t.Fatal("missing watchdog accepted")
	}
	report := createDeviceWatch(ctx, e, r, time.Now().UTC())
	if err := publishWatch(e.Store, report, func(string) error { return nil }); err != nil {
		t.Fatal(err, report)
	}
	if err := requireDeviceContinuity(ctx, e, r.agentLoaded); err != nil {
		t.Fatal(err)
	}
	run(true)
	if err := requireDeviceContinuity(ctx, e, r.agentLoaded); err != nil {
		t.Fatal("unchanged tick invalidated watch", err)
	}
	altered := tick()
	altered.Digest = deploymentplan.Digest("different CRL")
	if err := maintenanceWrite(e.Store, deviceTickPath, altered); err != nil {
		t.Fatal(err)
	}
	if requireDeviceContinuity(ctx, e, r.agentLoaded) == nil {
		t.Fatal("watch admitted a different CRL")
	}
	if err := maintenanceWrite(e.Store, deviceTickPath, stored); err != nil {
		t.Fatal(err)
	}
	loaded = false
	if requireDeviceContinuity(ctx, e, r.agentLoaded) == nil {
		t.Fatal("absent agent accepted")
	}
	loaded = true
	next := e.Journal.Entries[179]
	next.Key = "openbao-policy-only-products"
	e.Journal.Entries = append(e.Journal.Entries, next)
	if err := e.save(); err != nil {
		t.Fatal(err)
	}
	run(true)
	if got := createDeviceWatch(ctx, e, r, time.Now().UTC()); len(got.Issues) != 0 || got.DeviceOrigin != stored.Origin.Prefix {
		t.Fatal(got)
	}
	if after := tick(); after.Native || after.Origin != stored.Origin {
		t.Fatal("advanced journal released original bridge")
	}
	// Use the original signed test CRL to exercise the real renewal boundary
	// and recovery selection with a simulated clock and no signer.
	authority, err := originalDeviceRoot(e, r)
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []time.Duration{-24*time.Hour - time.Second, -24 * time.Hour, time.Hour} {
		at := record.NextUpdate.Add(offset)
		args, due, err := maintenanceOnlineArguments(cfg.Environment, authority, record, at, at.Add(24*time.Hour))
		if err != nil || due != (offset >= -24*time.Hour) || due && (len(args) != 6 || args[2] != root.ID || args[3] != root.RootFingerprint || args[4] != root.Reference || args[5] != record.Digest) {
			t.Fatal("renewal boundary", offset, due, err)
		}
		if offset > 0 {
			report := createDeviceWatch(ctx, e, r, at)
			if !slices.Contains(report.Issues, "device-crl-invalid-or-expired") || !slices.Contains(report.Issues, "device-renewal-missing-failed-or-stale") {
				t.Fatal(report)
			}
		}
	}
	// A completed owner moves to its canonical archive. Keep both watchdogs.
	if err := e.CompleteAndReleaseContext(ctx, time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	run(true)
	watch := func(want string) {
		t.Helper()
		report := watchReport{Checked: time.Now().UTC(), Issues: []string{"normal-scheduler-alert"}}
		watchArchivedDevice(ctx, e.Store, r, &report)
		if !slices.Contains(report.Issues, "normal-scheduler-alert") || want == "" && len(report.Issues) != 1 || want != "" && !slices.Contains(report.Issues, want) {
			t.Fatal(want, report)
		}
	}
	watch("")
	loaded = false
	watch("device-renewal-missing-failed-or-stale")
	loaded = true
	// An unaccepted template, different UID, or partial pins are never adopted.
	live = deploymentplan.Clone(d)
	deploymentplan.Map(live["metadata"])["uid"] = "new"
	run(false)
	live = deploymentplan.Clone(d)
	container := managedNamedField(environmentPKIPod(live)["containers"], "pki-controller")
	container["env"] = mergeEnvironmentNamedFields(container["env"], environmentCreateEnv(map[string]string{"PKI_DEVICE_ROOT_ID": root.ID}))
	run(false)
	container["env"] = mergeEnvironmentNamedFields(container["env"], environmentCreateEnv(deviceControllerPins(root)))
	run(false)
	watch("device-scan-missing-failed-or-stale")
	scan := func(when time.Time, result string) string {
		return fmt.Sprintf("%s device_crl_scan environment=%s issuer=%s root_sha256=%s result=%s\n", when.UTC().Format(time.RFC3339), root.Environment, root.ID, root.RootFingerprint, result)
	}
	logs = scan(time.Now().Add(-6*time.Minute), "ok")
	run(false)
	logs = scan(time.Now(), "ok") + scan(time.Now(), "failed")
	run(false)
	logs = scan(time.Now(), "ok")
	container["image"] = "ghcr.io/test/other@sha256:" + strings.Repeat("f", 64)
	run(false)
	watch("device-original-controller-unverified")
	container["image"] = image
	ack = ack[:1]
	run(false)
	watch("device-native-crl-or-acks-unconfirmed")
	if tick().Native {
		t.Fatal("premature handoff")
	}
	ack = append(ack, "video-cloud-api")
	run(true)
	if !tick().Native {
		t.Fatal("verified native scan did not take over")
	}
	loaded = false
	watch("")
	logs = ""
	watch("device-scan-missing-failed-or-stale")
	live = d
	loaded = true
	run(true)
	if tick().Native {
		t.Fatal("rolled back controller left bridge idle")
	}
	if deploymentplan.Digest(e.Journal.Entries[:180]) != before {
		t.Fatal("original history changed")
	}
	if err := os.Mkdir(filepath.Join(e.Store.Root, "deployment/.execution-active"), 0700); err != nil {
		t.Fatal(err)
	}
	run(false)
	watch("device-archive-unverified")
}

// Reproduce the original application prefix followed by the 37 additional
// product and TLS receipts, with Device pins but no Device scan worker.
func testPinnedDeviceBridge(t *testing.T, e *environmentCreateExecution, r *maintenanceRuntime, root environmentCreateRegisteredIssuer, d deploymentplan.Object, b deviceBridge, acks *[]string) {
	t.Helper()
	ctx := t.Context()
	if len(e.Journal.Entries) != 217 || completedApplicationProducts(e.Journal) == nil {
		t.Fatal("expected full product history")
	}
	before := deploymentplan.Digest(e.Journal)
	b.Origin = devicePrefix(e, 180)
	b.Checked = time.Now().UTC().Add(-4 * time.Hour)
	if err := maintenanceWrite(e.Store, deviceTickPath, b.deviceTick); err != nil {
		t.Fatal(err)
	}
	c := managedNamedField(environmentPKIPod(d)["containers"], "pki-controller")
	c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(deviceControllerPins(root)))
	b.Spec = deploymentplan.Digest(d["spec"])
	r.agentLoaded = func(_ context.Context, target string) bool {
		return target == deviceAgent(root.Environment) || target == createWatchTarget(root.Environment)
	}
	run := func(rev string) error { return r.runDeviceTick(ctx, b.Plan, b.Image, rev, io.Discard, io.Discard) }
	if run(strings.Repeat("f", 40)) == nil {
		t.Fatal("foreign helper revision")
	}
	if err := run(preDeviceWorkerRevision); err != nil || r.device != nil {
		t.Fatal("healthy legacy bridge attempted recovery", err)
	}
	var got deviceTick
	if err := maintenanceRead(e.Store, deviceTickPath, &got); err != nil || got.Native || got.Origin != b.Origin || got.Digest != b.Digest || !got.Checked.After(b.Checked) {
		t.Fatal("legacy heartbeat lost", err)
	}
	report := createDeviceWatch(ctx, e, r, time.Now().UTC())
	if len(report.Issues) != 0 || report.DeviceEvidence != got.evidence() {
		t.Fatal("watch failed", report.Issues)
	}
	if err := publishWatch(e.Store, report, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := requireDeviceContinuity(ctx, e, r.agentLoaded); err != nil {
		t.Fatal(err)
	}
	if err := requireDeviceContinuity(ctx, e, func(_ context.Context, label string) bool { return label == createWatchTarget(root.Environment) }); err == nil {
		t.Fatal("accepted missing bridge")
	}
	if _, err := b.manifest(r.cfg, b.Image, mustProviderRecoveryJSON(d)); err == nil {
		t.Fatal("pins alone authorized a helper")
	}
	b.preWorker = true
	if _, err := b.manifest(r.cfg, b.Image, mustProviderRecoveryJSON(d)); err != nil {
		t.Fatal("legacy helper profile", err)
	}
	*acks = (*acks)[:1]
	if report = createDeviceWatch(ctx, e, r, time.Now().UTC()); !slices.Contains(report.Issues, "device-crl-ack-missing") {
		t.Fatal("missing device ACK accepted", report.Issues)
	}
	*acks = append(*acks, "video-cloud-api")
	c["image"] = b.Image + "-changed"
	if run(preDeviceWorkerRevision) == nil {
		t.Fatal("image drift")
	}
	c["image"] = b.Image
	c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"PKI_DEVICE_ROOT_SHA256": deploymentplan.Digest("another root")}))
	if run(preDeviceWorkerRevision) == nil {
		t.Fatal("pin drift")
	}
	c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(deviceControllerPins(root)))
	other := *e
	other.Journal.ArtifactSHA256 = deploymentplan.Digest("other admission")
	if _, err := originalPreWorkerController(&other, d); err == nil {
		t.Fatal("foreign admission")
	}
	got.Native = true
	if err := maintenanceWrite(e.Store, deviceTickPath, got); err != nil {
		t.Fatal(err)
	}
	if run(preDeviceWorkerRevision) == nil {
		t.Fatal("demoted native heartbeat")
	}
	after, err := createWatchOwner(e.Store)
	if err != nil || after == nil || deploymentplan.Digest(after.Journal) != before || deploymentplan.Digest(e.Journal) != before {
		t.Fatal("journal changed", err)
	}
}
