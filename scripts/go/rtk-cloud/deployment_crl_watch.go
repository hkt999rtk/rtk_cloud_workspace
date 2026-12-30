package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const watchPath = "deployment/crl/watch/status.json"
const watchLabelPrefix = "com.rtk-cloud.crl-watch."

// Only public metadata. A missing registry row must not disappear behind
// a successful scheduler exit or a stale local renewal journal.
const watchSQLFormat = "SELECT COALESCE(json_agg(json_build_object('domain',i.domain,'provider',i.document->>'signer_provider','kind',i.kind," +
	"'id',i.id,'number',c.number::text,'digest',c.digest,'expires',c.next_update) ORDER BY i.domain,i.id),'[]'::json) " +
	"FROM pki_issuers i LEFT JOIN LATERAL (SELECT number,digest,next_update FROM pki_crls WHERE issuer_id=i.id ORDER BY number DESC LIMIT 1) c ON true " +
	"WHERE i.environment='%s' AND i.status IN ('active','retiring')"

func (r *maintenanceRuntime) watchRegistry(ctx context.Context) ([]byte, error) {
	return r.queryPKIRegistry(ctx, watchSQLFormat)
}

func (r *maintenanceRuntime) queryPKIRegistry(ctx context.Context, queryFormat string) ([]byte, error) {
	env := r.cfg.Environment
	if !supportsPKIMaintenance(env) || env != r.store.Environment || r.cfg.Values["CLOUD_STACK_NAME"] != "video-cloud-"+env {
		return nil, errors.New("CRL registry environment mismatch")
	}
	return r.query(ctx, fmt.Sprintf(queryFormat, env))
}

func managedPKITarget(cfg deploymentConfig) bool {
	return supportsPKIMaintenance(cfg.Environment) && cfg.Values["CLOUD_STACK_NAME"] == "video-cloud-"+cfg.Environment && cfg.Values["PKI_STATE_BACKEND"] == "openbao"
}

// Automatic maintenance must not adopt an older PVC-based installation.
func (r *maintenanceRuntime) checkMaintenanceCustody(ctx context.Context) error {
	if !managedPKITarget(r.cfg) || r.store.Environment != r.cfg.Environment {
		return errors.New("CRL maintenance requires managed OpenBao custody")
	}
	deployments, err := r.doctorInventory(ctx, "deployments")
	if err != nil {
		return err
	}
	generation, sources, err := environmentCustodyAdmissionWorkloads(r.cfg, deployments)
	if err != nil {
		return err
	}
	if r.device != nil && generation != r.device.Plan {
		return errors.New("Device maintenance custody generation changed")
	}
	binding, err := readEnvironmentCustodyBootstrapBinding(r.cfg, r.store, generation, r.createExecution)
	if err != nil || binding == nil || len(binding.Owners) == 0 {
		return errors.New("CRL maintenance requires the original live OpenBao generation and bootstrap binding")
	}
	for _, o := range binding.Owners {
		if source := sources[o.Namespace+"/"+o.ID]; source == nil || source["serviceAccountName"] != o.ServiceAccount {
			return fmt.Errorf("CRL maintenance: missing or mismatched original OpenBao owner %s", o.ID)
		}
	}
	return nil
}

type watchedIssuer struct {
	Number   string    `json:"number"`
	Provider string    `json:"provider"`
	Kind     string    `json:"kind"`
	Domain   string    `json:"domain"`
	ID       string    `json:"id"`
	Digest   string    `json:"digest"`
	Expires  time.Time `json:"expires"`
}

type watchReport struct {
	DeviceEvidence   string    `json:"device_evidence_sha256,omitempty"`
	DeviceOrigin     string    `json:"device_origin_sha256,omitempty"`
	WatchEnvironment string    `json:"watch_environment,omitempty"`
	CreatePlan       string    `json:"create_plan,omitempty"`
	Checked          time.Time `json:"checked_at"`
	Issues           []string  `json:"issues"`
	Roots            int       `json:"roots"`
	Earliest         time.Time `json:"earliest_expiry"`
	Notified         time.Time `json:"last_notified,omitempty"`
}

func checkWatch(store secretStore, now time.Time, loaded bool, raw []byte) watchReport {
	r := watchReport{Checked: now, Issues: []string{}}
	problem := func(s string) { r.Issues = append(r.Issues, s) }
	if !loaded {
		problem("schedule-not-loaded")
	}
	var result, success crlScheduleResult
	const dir = "deployment/crl/schedule/"
	if maintenanceRead(store, dir+"last-result.json", &result) != nil || result.FinishedAt.IsZero() || result.FinishedAt.After(now) || result.ExitCode != 0 {
		problem("run-missing-or-failed")
	}
	if maintenanceRead(store, dir+"last-success.json", &success) != nil || success.ExitCode != 0 || success.FinishedAt.After(now) || now.Sub(success.FinishedAt) > 2*time.Hour || !success.FinishedAt.Equal(result.FinishedAt) {
		problem("success-stale-or-missing")
	}
	// Older runners predate Doctor heartbeats. Require the record for
	// all new installations and keep observing it once it exists.
	var installation map[string]string
	var doctor crlScheduleResult
	doctorErr := maintenanceRead(store, dir+"doctor-result.json", &doctor)
	legacy := errors.Is(doctorErr, os.ErrNotExist) && maintenanceRead(store, dir+"installation.json", &installation) == nil &&
		installation["environment"] == store.Environment && installation["stack"] == "video-cloud-"+store.Environment && installation["doctor_result"] == ""
	if !legacy && (doctorErr != nil || doctor.ExitCode != 0 || doctor.FinishedAt.After(now) || now.Sub(doctor.FinishedAt) > 26*time.Hour) {
		problem("pki-doctor-failed-or-stale")
	}
	checkRegistry(store, &r, raw)
	return r
}

func checkRegistry(store secretStore, r *watchReport, raw []byte) {
	now := r.Checked
	problem := func(s string) { r.Issues = append(r.Issues, s) }
	var rows []watchedIssuer
	if json.Unmarshal(raw, &rows) != nil || len(rows) == 0 {
		problem("registry-unavailable")
		return
	}
	var last crlMaintenanceStatus
	if maintenanceRead(store, crlMaintenanceBase+"/status.json", &last) != nil || last.Environment != store.Environment || !last.Completed || last.Failure != "" || last.Due || last.LastSuccess.IsZero() || last.LastSuccess.After(now) || last.UnconfirmedLease != nil {
		problem("maintenance-incomplete")
	} else if len(rows) != last.Issuers {
		problem("issuer-inventory-changed")
	}
	seen := map[string]bool{}
	for _, v := range rows {
		if v.Provider == "openbao" {
			if !environmentBootstrapOwnerUUID.MatchString(v.ID) || !environmentPreflightDigest.MatchString(v.Digest) || !v.Expires.After(now.Add(time.Hour)) {
				problem("online-issuer-due-or-invalid")
			}
			continue
		}
		if v.Provider != "offline" || v.Kind != "root" || !slices.Contains([]string{"service", "openbao_tls", "mqtt", "app"}, v.Domain) || !environmentBootstrapOwnerUUID.MatchString(v.ID) || !environmentPreflightDigest.MatchString(v.Digest) || v.Expires.IsZero() {
			problem("invalid-root-record")
			continue
		}
		seen[v.Domain] = true
		r.Roots++
		if r.Earliest.IsZero() || v.Expires.Before(r.Earliest) {
			r.Earliest = v.Expires
		}
		if !v.Expires.After(now) {
			problem(v.Domain + "-expired")
		} else if !v.Expires.After(now.Add(crlMaintenanceLead)) {
			problem(v.Domain + "-renewal-due")
		}
		var j crlMaintenanceJournal
		err := maintenanceRead(store, crlMaintenanceJournalPath(v.ID), &j)
		if errors.Is(err, os.ErrNotExist) && v.Number == "1" && last.InitialRoots[v.ID] == v.Digest {
			continue
		}
		if err != nil || j.Environment != store.Environment || !j.Completed || j.Signed.IssuerID != v.ID || j.Signed.Digest != v.Digest || !j.Signed.NextUpdate.Equal(v.Expires) {
			problem(v.Domain + "-journal-incomplete-or-different")
		}
	}
	if len(seen) != 4 {
		problem("root-inventory-incomplete")
	}
}

// A tick may skip the exclusive lease only after a completed maintenance and
// a fresh read of every issuer. This never marks a journal or acceptance GO.
func (r *maintenanceRuntime) crlScheduleIdle(ctx context.Context) (bool, error) {
	probe, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	raw, err := r.watchRegistry(probe)
	if err != nil {
		return false, errors.New("scheduled CRL registry check failed")
	}
	if err := probe.Err(); err != nil {
		return false, err
	}
	return crlScheduleIdle(r.store, time.Now().UTC(), raw), nil
}

func crlScheduleIdle(store secretStore, now time.Time, raw []byte) bool {
	report := watchReport{Checked: now}
	checkRegistry(store, &report, raw)
	return len(report.Issues) == 0
}

func publishWatch(store secretStore, r watchReport, send func(string) error) error {
	r.WatchEnvironment = store.Environment
	var prior watchReport
	_ = maintenanceRead(store, watchPath, &prior)
	r.Notified = prior.Notified
	if !slices.Equal(prior.Issues, r.Issues) || len(r.Issues) > 0 && (r.Checked.Sub(prior.Notified) >= time.Hour || prior.Notified.After(r.Checked)) {
		msg := strings.Join(r.Issues, ", ")
		if msg == "" {
			msg = "本次 CRL 監控檢查已恢復正常。"
		}
		if err := send(msg); err != nil {
			r.Notified = time.Time{}
			r.Issues = append(r.Issues, "notification-failed")
		} else {
			r.Notified = r.Checked
		}
	}
	if err := maintenanceWrite(store, watchPath, r); err != nil {
		return err
	}
	if len(r.Issues) > 0 {
		if err := maintenanceWrite(store, "deployment/crl/watch/last-alert.json", r); err != nil {
			return err
		}
		return fmt.Errorf("%s CRL watch: %s", store.Environment, strings.Join(r.Issues, ", "))
	}
	return nil
}

func runCRLWatch(action, environment string, command func(context.Context, string, ...string) *exec.Cmd) error {
	if !supportsPKIMaintenance(environment) {
		return errors.New("unsupported CRL watch environment")
	}
	store, err := newSecretStore("", environment)
	if err != nil {
		return err
	}
	gui := fmt.Sprintf("gui/%d", os.Getuid())
	if action == "install-watch" {
		// Independent of checkout, Go, Docker, and the signing task.
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if store.ConfigRoot != filepath.Join(home, ".config", "rtk_cloud") {
			return errors.New("watch installation requires canonical environment store")
		}
		return installCRLWatch(environment, home, exe, func(path string) error {
			return command(context.Background(), "/bin/launchctl", "bootstrap", gui, path).Run()
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	loaded := command(ctx, "/bin/launchctl", "print", gui+"/com.rtk-cloud.crl."+environment).Run() == nil
	cfg := deploymentConfig{Environment: environment, Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-" + environment}}
	runtime, _ := openCRLMaintenanceRuntime(cfg, 45*time.Second)
	var report watchReport
	if e, err := createWatchOwner(store); err != nil {
		report = watchReport{Checked: time.Now().UTC(), Issues: []string{"create-owner-invalid"}}
	} else if e != nil {
		report = createDeviceWatch(ctx, e, runtime, time.Now().UTC())
	} else {
		var raw []byte
		if runtime != nil {
			raw, _ = runtime.watchRegistry(ctx)
		}
		report = checkWatch(store, time.Now().UTC(), loaded, raw)
		watchArchivedDevice(ctx, store, runtime, &report)
	}
	return publishWatch(store, report, func(msg string) error {
		alert, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		// Only locally defined issue codes may reach the notification.
		return command(alert, "/usr/bin/osascript", "-e", `display notification "`+msg+`" with title "RTK `+environment+` CRL" sound name "Glass"`).Run()
	})
}

func installCRLWatch(environment, home, exe string, bootstrap func(string) error) error {
	if !supportsPKIMaintenance(environment) {
		return errors.New("unsupported CRL watch environment")
	}
	watchLabel := watchLabelPrefix + environment
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(exe)); err != nil {
		return err
	}
	data := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>` + watchLabel + `</string>
<key>ProgramArguments</key><array><string>` + buf.String() + `</string><string>deployment</string><string>crl-schedule</string><string>watch</string><string>--environment</string><string>` + environment + `</string></array>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>RunAtLoad</key><true/><key>StartInterval</key><integer>900</integer><key>Umask</key><integer>63</integer>
</dict></plist>`
	path := filepath.Join(home, "Library", "LaunchAgents", watchLabel+".plist")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	// Roll back only a plist created by this call so an interrupted
	// bootstrap does not block the next installation.
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(path)
		}
	}()
	_, err = f.WriteString(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	err = bootstrap(path)
	installed = err == nil
	return err
}
