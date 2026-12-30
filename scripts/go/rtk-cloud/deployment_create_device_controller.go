package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func deviceControllerPins(root environmentCreateRegisteredIssuer) map[string]string {
	return map[string]string{"PKI_DEVICE_ROOT_ID": root.ID, "PKI_DEVICE_ROOT_SHA256": root.RootFingerprint, "PKI_FIXED_DEVICE_ROOT_TRUST": "true"}
}

func createDeviceControllerMatches(d deploymentplan.Object, root environmentCreateRegisteredIssuer) bool {
	c := managedNamedField(environmentPKIPod(d)["containers"], "pki-controller")
	want := deviceControllerPins(root)
	seen := map[string]bool{}
	for _, field := range certIssuerObjectList(c["env"]) {
		item := deploymentplan.Map(field)
		name := deploymentplan.String(item["name"])
		if name == "PKI_DEV_FIXED_DEVICE_ROOT_TRUST" {
			return false
		}
		if expected, known := want[name]; known {
			if seen[name] || expected == "" || item["value"] != expected || item["valueFrom"] != nil {
				return false
			}
			seen[name] = true
		}
	}
	return len(seen) == len(want)
}

// Pin only the controller. Keep original recipes immutable and preserve all
// subsequent provider, Service consumer and custody settings through cutover.
func pinCreateDeviceController(cfg deploymentConfig, p environmentCreateBootstrapPlan, root environmentCreateRegisteredIssuer, defs []deploymentplan.Definition) ([]deploymentplan.Definition, error) {
	bad := func() ([]deploymentplan.Definition, error) {
		return nil, environmentCreateBootstrapBlocker("Device CRL worker requires the selected original Root and exact controller")
	}
	if !supportsPKIMaintenance(cfg.Environment) || cfg.Environment != p.Environment || p.Stack != "video-cloud-"+p.Environment || p.Stack != cfg.Values["CLOUD_STACK_NAME"] || validateEnvironmentCreateDeviceRoot(cfg, root) != nil {
		return bad()
	}
	out := append([]deploymentplan.Definition(nil), defs...)
	found := false
	for i, d := range out {
		if deploymentplan.ID(d.Object) != "Deployment/"+p.Stack+"-video-cloud/pki-controller" {
			continue
		}
		if found {
			return bad()
		}
		found = true
		o := deploymentplan.Clone(d.Object)
		pod := environmentPKIPod(o)
		c := managedNamedField(pod["containers"], "pki-controller")
		if len(certIssuerObjectList(pod["containers"])) != 1 || c == nil || c["image"] != p.Image || pod["serviceAccountName"] != "pki-controller" {
			return bad()
		}
		pins := deviceControllerPins(root)
		for _, field := range certIssuerObjectList(c["env"]) {
			name := deploymentplan.String(deploymentplan.Map(field)["name"])
			if _, ok := pins[name]; ok && !createDeviceControllerMatches(o, root) {
				return bad()
			}
		}
		c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(pins))
		if !createDeviceControllerMatches(o, root) {
			return bad()
		}
		out[i].Object = o
	}
	if !found {
		return bad()
	}
	return out, nil
}

func createWatchTarget(env string) string {
	return fmt.Sprintf("gui/%d/%s%s", os.Getuid(), watchLabelPrefix, env)
}

// Check at both fresh qualification and admission, before allocating resources.
// Recovery uses the original execution and never replaces its agent or release.
func checkCreateWatchAgent(ctx context.Context, store secretStore, loaded func(context.Context, string) bool) error {
	if !supportsPKIMaintenance(store.Environment) {
		return nil
	}
	var report watchReport
	now := time.Now().UTC()
	if !loaded(ctx, createWatchTarget(store.Environment)) || maintenanceRead(store, watchPath, &report) != nil ||
		report.WatchEnvironment != store.Environment || report.Checked.After(now) || now.Sub(report.Checked) >= 30*time.Minute ||
		report.CreatePlan != "" || slices.Contains(report.Issues, "notification-failed") {
		return environmentCreateBootstrapBlocker("missing or stale independent Create watchdog for " + store.Environment + "; install crl-schedule install-watch using the durable CLI and verify its first tick")
	}
	return nil
}

func createWatchLoaded(ctx context.Context, target string) bool {
	return exec.CommandContext(ctx, "/bin/launchctl", "print", target).Run() == nil
}

// The durable, independently installed agent must observe this execution
// before activation. Never register the possibly temporary Create executable.
func requireCreateDeviceWatch(ctx context.Context, e *environmentCreateExecution) error {
	return observeCreateDeviceWatch(ctx, e, func(action, target string) bool {
		return exec.CommandContext(ctx, "/bin/launchctl", action, target).Run() == nil
	})
}

func observeCreateDeviceWatch(ctx context.Context, e *environmentCreateExecution, agent func(string, string) bool) error {
	target := createWatchTarget(e.Store.Environment)
	if !agent("print", target) {
		return environmentCreateBootstrapBlocker("independent Create watchdog is not loaded for " + e.Store.Environment)
	}
	if createWatchFresh(e, time.Now().UTC()) {
		return nil
	}
	if agent("kickstart", target) {
		wait, cancel := context.WithTimeout(ctx, 50*time.Second)
		defer cancel()
		for wait.Err() == nil {
			if createWatchFresh(e, time.Now().UTC()) {
				return nil
			}
			select {
			case <-wait.Done():
			case <-time.After(time.Second):
			}
		}
	}
	return environmentCreateBootstrapBlocker("missing current-generation Device CRL watchdog heartbeat")
}

func createWatchFresh(e *environmentCreateExecution, now time.Time) bool {
	var report watchReport
	return maintenanceRead(e.Store, watchPath, &report) == nil && freshCreateWatch(e, report, now)
}
func freshCreateWatch(e *environmentCreateExecution, report watchReport, now time.Time) bool {
	return report.WatchEnvironment == e.Store.Environment && report.CreatePlan == e.Journal.PlanSHA256 && len(report.Issues) == 0 && !report.Checked.Before(e.Journal.AdmittedAt) && !report.Checked.After(now) && now.Sub(report.Checked) < 30*time.Minute
}

func waitCreateDeviceScan(ctx context.Context, r *maintenanceRuntime, root environmentCreateRegisteredIssuer) error {
	wait, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		if err := wait.Err(); err != nil {
			return err
		}
		issues := inspectCreateDeviceController(wait, r, root, time.Now().UTC())
		if len(issues) == 0 {
			// Query PostgreSQL only once, after the worker confirms its scan.
			issues = inspectCreateDeviceCRL(wait, r, root, time.Now().UTC())
			if len(issues) == 0 {
				return wait.Err()
			}
		}
		if len(issues) != 1 || issues[0] != "device-scan-missing-failed-or-stale" || wait.Err() != nil {
			return environmentCreateBootstrapBlocker("Device CRL issuer=" + root.ID + " " + strings.Join(issues, ","))
		}
		select {
		case <-wait.Done():
			return environmentCreateBootstrapBlocker("Device CRL issuer=" + root.ID + " first scan timeout")
		case <-time.After(5 * time.Second):
		}
	}
}
