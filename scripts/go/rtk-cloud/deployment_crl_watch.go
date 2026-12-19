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
const watchLabel = "com.rtk-cloud.crl-watch.dev"

// Only public metadata. A missing registry row must not disappear behind
// a successful scheduler exit or a stale local renewal journal.
const watchSQL = "SELECT COALESCE(json_agg(json_build_object('domain',i.domain,'provider',i.document->>'signer_provider','kind',i.kind," +
	"'id',i.id,'digest',c.digest,'expires',c.next_update) ORDER BY i.domain,i.id),'[]'::json) " +
	"FROM pki_issuers i LEFT JOIN LATERAL (SELECT digest,next_update FROM pki_crls WHERE issuer_id=i.id ORDER BY number DESC LIMIT 1) c ON true " +
	"WHERE i.environment='dev' AND i.status IN ('active','retiring')"

type watchedIssuer struct {
	Provider string    `json:"provider"`
	Kind     string    `json:"kind"`
	Domain   string    `json:"domain"`
	ID       string    `json:"id"`
	Digest   string    `json:"digest"`
	Expires  time.Time `json:"expires"`
}

type watchReport struct {
	Checked  time.Time `json:"checked_at"`
	Issues   []string  `json:"issues"`
	Roots    int       `json:"roots"`
	Earliest time.Time `json:"earliest_expiry"`
	Notified time.Time `json:"last_notified,omitempty"`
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
	if maintenanceRead(store, crlMaintenanceBase+"/status.json", &last) != nil || last.Environment != "dev" || !last.Completed || last.Failure != "" || last.Due || last.LastSuccess.IsZero() || last.LastSuccess.After(now) || last.UnconfirmedLease != nil {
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
		if maintenanceRead(store, crlMaintenanceJournalPath(v.ID), &j) != nil || j.Environment != "dev" || !j.Completed || j.Signed.IssuerID != v.ID || j.Signed.Digest != v.Digest || !j.Signed.NextUpdate.Equal(v.Expires) {
			problem(v.Domain + "-journal-incomplete-or-different")
		}
	}
	if len(seen) != 4 {
		problem("root-inventory-incomplete")
	}
}

// A tick may skip the exclusive lease only after a completed maintenance and
// a fresh read of every issuer. This never marks a journal or acceptance GO.
func (r *maintenanceRuntime) devCRLScheduleIdle(ctx context.Context) (bool, error) {
	probe, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	raw, err := r.query(probe, watchSQL)
	if err != nil {
		return false, errors.New("scheduled CRL registry check failed")
	}
	if err := probe.Err(); err != nil {
		return false, err
	}
	return devCRLScheduleIdle(r.store, time.Now().UTC(), raw), nil
}

func devCRLScheduleIdle(store secretStore, now time.Time, raw []byte) bool {
	report := watchReport{Checked: now}
	checkRegistry(store, &report, raw)
	return len(report.Issues) == 0
}

func publishWatch(store secretStore, r watchReport, send func(string) error) error {
	var prior watchReport
	_ = maintenanceRead(store, watchPath, &prior)
	r.Notified = prior.Notified
	if !slices.Equal(prior.Issues, r.Issues) || len(r.Issues) > 0 && (r.Checked.Sub(prior.Notified) >= time.Hour || prior.Notified.After(r.Checked)) {
		msg := strings.Join(r.Issues, ", ")
		if msg == "" {
			msg = "已恢復正常，四組 Root CRL 與續期排程檢查通過。"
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
		return fmt.Errorf("dev CRL watch: %s", strings.Join(r.Issues, ", "))
	}
	return nil
}

func devCRLWatch(action string, command func(context.Context, string, ...string) *exec.Cmd) error {
	store, err := newSecretStore("", "dev")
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
			return errors.New("watch installation requires canonical dev store")
		}
		return installDevCRLWatch(home, exe, func(path string) error {
			return command(context.Background(), "/bin/launchctl", "bootstrap", gui, path).Run()
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	loaded := command(ctx, "/bin/launchctl", "print", gui+"/com.rtk-cloud.crl.dev").Run() == nil
	var raw []byte
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}
	if runtime, e := openCRLMaintenanceRuntime(cfg, 45*time.Second); e == nil {
		raw, _ = runtime.query(ctx, watchSQL)
	}
	return publishWatch(store, checkWatch(store, time.Now().UTC(), loaded, raw), func(msg string) error {
		alert, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		// Only locally defined issue codes may reach the notification.
		return command(alert, "/usr/bin/osascript", "-e", `display notification "`+msg+`" with title "RTK dev CRL" sound name "Glass"`).Run()
	})
}

func installDevCRLWatch(home, exe string, bootstrap func(string) error) error {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(exe)); err != nil {
		return err
	}
	data := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>` + watchLabel + `</string>
<key>ProgramArguments</key><array><string>` + buf.String() + `</string><string>deployment</string><string>crl-schedule</string><string>watch</string><string>--environment</string><string>dev</string></array>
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
