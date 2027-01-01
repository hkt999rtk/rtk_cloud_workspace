package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Bind the bridge at an exact, reviewed application checkpoint. Later entries
// and lease receipts may accumulate; neither authorizes a new anchor.
type deviceOrigin struct {
	Journal string
	Prefix  string
	Count   int
}

func devicePrefix(e *environmentCreateExecution, count int) deviceOrigin {
	j := e.Journal
	j.Entries = j.Entries[:count]
	j.KubernetesLeases = nil
	j.CompletedAt = time.Time{}
	return deviceOrigin{e.owner.Journal, deploymentplan.Digest([]any{e.owner, j}), count}
}

func (o deviceOrigin) valid(e *environmentCreateExecution) bool {
	if o.Count <= 0 || o.Count > len(e.Journal.Entries) || o != devicePrefix(e, o.Count) {
		return false
	}
	j := e.Journal
	j.Entries = j.Entries[:o.Count]
	j.CompletedAt = time.Time{}
	return applicationResumeCheckpoint(j) || applicationRoutingReview(j) != ""
}

func legacyDeviceCheckpoint(e *environmentCreateExecution) bool {
	if e == nil || !supportsPKIMaintenance(e.Journal.Environment) || e.Store.Environment != e.Journal.Environment {
		return false
	}
	seen := map[string]bool{}
	for _, x := range e.Journal.Entries {
		if x.Key == "" || seen[x.Key] || x.Key == "kubernetes/device-crl-controller" {
			return false
		}
		seen[x.Key] = true
	}
	var t deviceTick
	err := maintenanceRead(e.Store, deviceTickPath, &t)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err == nil && t.Plan == e.Journal.PlanSHA256 && t.Origin != (deviceOrigin{}) {
		return t.Environment == e.Store.Environment && t.Origin.valid(e)
	}
	return e.Journal.CompletedAt.IsZero() && (applicationResumeCheckpoint(e.Journal) || applicationRoutingReview(e.Journal) != "")
}

// Only follow the exact execution recorded by the last successful tick.
// A different active owner always wins, even during archive transitions.
func archivedDeviceOwner(store secretStore, t deviceTick) (*environmentCreateExecution, error) {
	bad := errors.New("Device continuity requires the original archived Create owner")
	if t.Environment != store.Environment || !environmentPreflightDigest.MatchString(t.Plan) || !validDeviceJournalPath(t.Origin.Journal, t.Plan) {
		return nil, bad
	}
	if _, err := os.Lstat(filepath.Join(store.Root, "deployment/.execution-active")); !errors.Is(err, os.ErrNotExist) {
		return nil, bad
	}
	var owner environmentCreateOwner
	if maintenanceRead(store, filepath.Join(filepath.Dir(t.Origin.Journal), "owner/owner.json"), &owner) != nil || owner.Schema != environmentCreateOwnerSchema || owner.Journal != t.Origin.Journal || owner.PlanSHA256 != t.Plan {
		return nil, bad
	}
	e, err := readDeviceOwner(store, owner)
	if err != nil || e.Journal.CompletedAt.IsZero() || !t.Origin.valid(e) || !legacyDeviceCheckpoint(e) {
		return nil, bad
	}
	for _, x := range e.Journal.Entries {
		if x.State != "completed" || x.StartedAt.IsZero() || x.CompletedAt.Before(x.StartedAt) || x.CompletedAt.After(e.Journal.CompletedAt) || len(x.Receipt) == 0 {
			return nil, bad
		}
	}
	return e, nil
}

func validDeviceJournalPath(path, plan string) bool {
	return filepath.Clean(path) == path && filepath.Base(path) == "journal.json" && filepath.Dir(filepath.Dir(path)) == filepath.Join("deployment/create/executions", plan) && strings.HasPrefix(filepath.Base(filepath.Dir(path)), "execution-")
}

// A pin appearing during rollout is not a successful handoff. Never start
// a second writer against a pinned or partially configured Controller.
func (r *maintenanceRuntime) nativeDeviceReady(ctx context.Context, d deploymentplan.Object, root environmentCreateRegisteredIssuer, c createRootCRLRecord, now time.Time) error {
	if issues := inspectDeviceScan(ctx, r, d, root, now); len(issues) > 0 {
		return errors.New(issues[0])
	}
	if c.IssuerID != root.ID || !c.NextUpdate.After(now.Add(24*time.Hour)) || !r.deviceACKs(ctx, c) {
		return errors.New("device-native-crl-or-acks-unconfirmed")
	}
	return nil
}

func (r *maintenanceRuntime) deviceOwner(plan string) (*environmentCreateExecution, error) {
	e, err := createWatchOwner(r.store)
	if err != nil {
		return nil, err
	}
	if e == nil {
		var tick deviceTick
		if maintenanceRead(r.store, deviceTickPath, &tick) != nil || tick.Plan != plan {
			return nil, errors.New("original Device heartbeat required")
		}
		return archivedDeviceOwner(r.store, tick)
	}
	if e.Journal.PlanSHA256 != plan || !legacyDeviceCheckpoint(e) {
		return nil, errors.New("original legacy Device checkpoint required")
	}
	return e, nil
}

// Keep the independent Device check alongside the normal scheduler and
// Doctor checks. Completion only moves ownership; it is not a scan result.
func watchArchivedDevice(ctx context.Context, store secretStore, r *maintenanceRuntime, report *watchReport) {
	var t deviceTick
	err := maintenanceRead(store, deviceTickPath, &t)
	if errors.Is(err, os.ErrNotExist) || err == nil && t.Origin == (deviceOrigin{}) {
		var prior watchReport
		if maintenanceRead(store, watchPath, &prior) == nil && prior.DeviceOrigin != "" {
			report.DeviceOrigin = prior.DeviceOrigin
			report.Issues = append(report.Issues, "device-continuity-missing")
		}
		return
	}
	e, ownerErr := archivedDeviceOwner(store, t)
	if err != nil || ownerErr != nil {
		report.Issues = append(report.Issues, "device-archive-unverified")
		return
	}
	device := createDeviceWatch(ctx, e, r, report.Checked)
	report.Issues = append(report.Issues, device.Issues...)
	report.DeviceOrigin = device.DeviceOrigin
	report.DeviceEvidence = device.DeviceEvidence
}

// Healthy timer ticks can race the watch. Bind the observations, not the
// wall-clock instant, so an unchanged CRL needs no synchronized schedules.
func (t deviceTick) evidence() string {
	t.Checked = time.Time{}
	return deploymentplan.Digest(t)
}

// Both qualification and execution require the updated bridge and independent
// observer to have acknowledged the same original prefix before appending.
func requireDeviceContinuity(ctx context.Context, e *environmentCreateExecution, loaded func(context.Context, string) bool) error {
	if createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/device-crl-controller") != nil {
		return nil
	}
	// A completed product publication extends the routing checkpoint. It
	// must not start a new maintenance lineage or bypass the original one.
	count := len(e.Journal.Entries)
	if h := applicationProductCheckpoint(e.Journal); h != nil {
		count = h.originCount
	} else if applicationRoutingReview(e.Journal) == "" {
		return nil
	}
	var tick deviceTick
	var report watchReport
	now := time.Now().UTC()
	if maintenanceRead(e.Store, deviceTickPath, &tick) != nil || tick.Plan != e.Journal.PlanSHA256 || tick.Environment != e.Store.Environment ||
		!tick.Origin.valid(e) || tick.Origin.Count != count || tick.Checked.Before(e.Journal.AdmittedAt) || tick.Checked.After(now) || now.Sub(tick.Checked) >= 45*time.Minute ||
		!tick.NextUpdate.After(now.Add(24*time.Hour)) || maintenanceRead(e.Store, watchPath, &report) != nil || report.DeviceOrigin != tick.Origin.Prefix || report.DeviceEvidence != tick.evidence() ||
		!freshCreateWatch(e, report, now) || !loaded(ctx, createWatchTarget(e.Store.Environment)) || !tick.Native && !loaded(ctx, deviceAgent(e.Store.Environment)) {
		return environmentCreateBootstrapBlocker("original Device renewal and independent watch must confirm the routed Create prefix before continuation")
	}
	return nil
}
