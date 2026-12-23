package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDevCRLWatch(t *testing.T) {
	// Let the store create its own 0700 root regardless of the runner umask.
	store, err := newSecretStore(filepath.Join(t.TempDir(), "config"), "dev")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	write := func(name string, v any) {
		t.Helper()
		if err := maintenanceWrite(store, name, v); err != nil {
			t.Fatal(err)
		}
	}
	var roots []watchedIssuer
	for i, d := range []string{"app", "service", "mqtt", "openbao_tls"} {
		v := watchedIssuer{Kind: "root", Provider: "offline", Domain: d, ID: fmt.Sprintf("8d8c2d7e-0c42-4df9-8ab8-e2514a5fd6e%d", i), Digest: strings.Repeat("a", 64), Expires: now.Add(6 * 24 * time.Hour)}
		roots = append(roots, v)
		var j crlMaintenanceJournal
		j.Environment = "dev"
		j.Completed = true
		j.Signed.IssuerID = v.ID
		j.Signed.NextUpdate = v.Expires
		j.Signed.Digest = v.Digest
		write(crlMaintenanceJournalPath(v.ID), j)
	}
	encode := func() []byte { raw, _ := json.Marshal(roots); return raw }
	raw := encode()
	assert := func(r watchReport, issue string) {
		t.Helper()
		if issue == "" && len(r.Issues) > 0 || issue != "" && !strings.Contains(strings.Join(r.Issues, " "), issue) {
			t.Fatalf("expected %q: %+v", issue, r)
		}
	}
	assert(checkWatch(store, now, false, raw), "schedule-not-loaded")
	assert(checkWatch(store, now, true, raw), "success-stale")
	heartbeat := func(when time.Time, rc int) {
		r := crlScheduleResult{FinishedAt: when, ExitCode: rc}
		write("deployment/crl/schedule/last-result.json", r)
		if rc == 0 {
			write("deployment/crl/schedule/last-success.json", r)
		}
	}
	heartbeat(now.Add(-3*time.Hour), 0)
	assert(checkWatch(store, now, true, raw), "success-stale")
	heartbeat(now, 1)
	assert(checkWatch(store, now, true, raw), "run-missing-or-failed")
	heartbeat(now, 0)
	installation := map[string]string{"environment": "dev", "stack": "video-cloud-dev"}
	write("deployment/crl/schedule/installation.json", installation)
	if strings.Contains(strings.Join(checkWatch(store, now, true, raw).Issues, ","), "pki-doctor-failed-or-stale") {
		t.Fatal("legacy runner falsely required new heartbeat")
	}
	installation["doctor_result"] = "doctor-result.json"
	write("deployment/crl/schedule/installation.json", installation)
	assert(checkWatch(store, now, true, raw), "pki-doctor-failed-or-stale")
	write("deployment/crl/schedule/doctor-result.json", crlScheduleResult{FinishedAt: now})
	if crlScheduleIdle(store, now, raw) {
		t.Fatal("missing prior success")
	}
	last := crlMaintenanceStatus{Environment: "dev", Completed: true, LastSuccess: now, Issuers: 4}
	write(crlMaintenanceBase+"/status.json", last)
	if !crlScheduleIdle(store, now, raw) {
		t.Fatal("fresh registry should skip signing")
	}
	if crlScheduleIdle(store, now.Add(4*24*time.Hour), raw) {
		t.Fatal("did not schedule renewal at 48 hours")
	}
	last.Completed = false
	write(crlMaintenanceBase+"/status.json", last)
	if crlScheduleIdle(store, now, raw) {
		t.Fatal("failed maintenance must resume")
	}
	assert(checkWatch(store, now, true, raw), "maintenance-incomplete")
	last.Completed = true
	write(crlMaintenanceBase+"/status.json", last)
	ready := checkWatch(store, now, true, raw)
	assert(ready, "")
	for _, file := range []string{"last-result.json", "last-success.json"} {
		for _, incomplete := range []map[string]any{{"finished_at": now}, {"finished_at": now, "exit_code": nil}, {"exit_code": 0}} {
			write("deployment/crl/schedule/"+file, incomplete)
			if len(checkWatch(store, now, true, raw).Issues) == 0 {
				t.Fatal("incomplete heartbeat accepted")
			}
			heartbeat(now, 0)
		}
	}

	assert(checkWatch(store, now, true, nil), "registry-unavailable")
	online := watchedIssuer{Provider: "openbao", Domain: "service", Kind: "intermediate", ID: "8d8c2d7e-0c42-4df9-8ab8-e2514a5fd6e7", Digest: strings.Repeat("b", 64), Expires: now.Add(time.Hour)}
	last.Issuers = 5
	write(crlMaintenanceBase+"/status.json", last)
	assert(checkWatch(store, now, true, raw), "issuer-inventory-changed")
	if crlScheduleIdle(store, now, raw) {
		t.Fatal("missing online issuer accepted")
	}
	all, _ := json.Marshal(append(roots, online))
	assert(checkWatch(store, now, true, all), "online-issuer-due")
	online.Expires = now.Add(time.Hour + time.Second)
	all, _ = json.Marshal(append(roots, online))
	assert(checkWatch(store, now, true, all), "")
	last.Issuers = 4
	write(crlMaintenanceBase+"/status.json", last)
	roots[0].Expires = now.Add(48 * time.Hour)
	assert(checkWatch(store, now, true, encode()), "app-renewal-due")
	roots[0].Expires = now
	bad := checkWatch(store, now, true, encode())
	assert(bad, "app-expired")
	assert(bad, "journal-incomplete")
	roots = roots[1:]
	assert(checkWatch(store, now, true, encode()), "inventory-incomplete")
	calls := 0
	notify := func(string) error { calls++; return nil }
	if publishWatch(store, bad, notify) == nil || publishWatch(store, bad, notify) == nil || calls != 1 {
		t.Fatal("alert must fail and be deduplicated")
	}
	bad.Checked = now.Add(time.Hour)
	if publishWatch(store, bad, notify) == nil || calls != 2 {
		t.Fatal("missing reminder")
	}
	if publishWatch(store, ready, notify) != nil || calls != 3 {
		t.Fatal("missing recovery")
	}
	if publishWatch(store, bad, func(string) error { return fmt.Errorf("delivery") }) == nil {
		t.Fatal("delivery failure hidden")
	}
	var report watchReport
	if err := maintenanceRead(store, watchPath, &report); err != nil {
		t.Fatal(err)
	}
	assert(report, "notification-failed")
}

func TestDevCRLWatchInstalledRunner(t *testing.T) {
	root := t.TempDir()
	store, err := newSecretStore(filepath.Join(root, "config"), "dev")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.Root, "deployment/crl/schedule")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "installed tool")
	if err = os.WriteFile(binary, []byte("#!/bin/bash\necho \"$@\" >>\"$RTK_CLOUD_CONFIG_ROOT/observed\"\nexit \"$STATUS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	script := renderCRLScheduleRunner(crlScheduleOptions{workspace: root, environment: "dev", confirm: "video-cloud-dev", image: "fixed", helperRevision: "pinned", binary: binary}, store, os.Getenv("PATH"))
	for _, rc := range []string{"2", "0", "0"} {
		cmd := exec.Command("/bin/bash", "-c", script)
		cmd.Env = append(os.Environ(), "STATUS="+rc)
		err = cmd.Run()
		if (rc == "0") != (err == nil) {
			t.Fatal("unexpected runner exit", rc, err)
		}
		var last crlScheduleResult
		if maintenanceRead(store, "deployment/crl/schedule/last-result.json", &last) != nil || fmt.Sprint(last.ExitCode) != rc {
			t.Fatal(last)
		}
	}
	raw, err := os.ReadFile(filepath.Join(store.ConfigRoot, "observed"))
	if err != nil || strings.Count(string(raw), "renew-crls --scheduled") != 3 || strings.Count(string(raw), "--execute --recover --confirm video-cloud-dev --image fixed --helper-revision pinned") != 3 || strings.Count(string(raw), "pki-doctor --environment dev") != 1 {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestDevCRLWatchInstall(t *testing.T) {
	home := t.TempDir()
	exe := filepath.Join(home, "dev & tools", "rtk-cloud")
	path := filepath.Join(home, "Library/LaunchAgents", watchLabelPrefix+"dev.plist")
	if err := installCRLWatch("dev", home, exe, func(string) error { return fmt.Errorf("unavailable") }); err == nil {
		t.Fatal("ignored launchd failure")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("left failed plist")
	}
	bootstrap := func(got string) error {
		if got != path {
			t.Fatal(got)
		}
		info, err := os.Stat(got)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("non-private plist")
		}
		content, err := os.ReadFile(got)
		if err != nil || !strings.Contains(string(content), "dev &amp; tools") || !strings.Contains(string(content), "<integer>900</integer>") || !strings.Contains(string(content), "<string>watch</string>") || strings.Contains(string(content), "--execute") {
			t.Fatal(string(content), err)
		}
		return nil
	}
	if err := installCRLWatch("dev", home, exe, bootstrap); err != nil {
		t.Fatal(err)
	}
	if err := installCRLWatch("dev", home, exe, bootstrap); err == nil {
		t.Fatal("replaced installed watch")
	}
	if err := bootstrap(path); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"watch", "--environment", "prod"}, {"install-watch", "--environment", "invalid"}, {"install", "--environment", "prod", "--use-installed-binary"}, {"status", "--environment", "dev", "--use-installed-binary"}} {
		if runEnvironmentCRLSchedule(args) == nil {
			t.Fatal(args)
		}
	}
}

func TestDevCRLWatchEntrypoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RTK_CLOUD_CONFIG_ROOT", filepath.Join(home, ".config", "rtk_cloud"))
	var calls []string
	command := func(ctx context.Context, name string, args ...string) *exec.Cmd {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return exec.CommandContext(ctx, "/usr/bin/true")
	}
	if err := runCRLWatch("install-watch", "dev", command); err != nil {
		t.Fatal(err)
	}
	if err := runCRLWatch("watch", "dev", command); err == nil || !strings.Contains(err.Error(), "registry-unavailable") {
		t.Fatal("missing registry hidden", err)
	}
	if len(calls) != 3 || !strings.HasPrefix(calls[0], "/bin/launchctl bootstrap gui/") || !strings.HasPrefix(calls[1], "/bin/launchctl print gui/") || !strings.HasPrefix(calls[2], "/usr/bin/osascript -e display notification") {
		t.Fatal(calls)
	}
	store, err := newSecretStore("", "dev")
	if err != nil {
		t.Fatal(err)
	}
	r := maintenanceRuntime{store: store, cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}}
	r.commandOverride = func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
		if len(input) > 0 || args[len(args)-1] != fmt.Sprintf(watchSQLFormat, "dev") || !strings.Contains(strings.Join(args, " "), "default_transaction_read_only=on") {
			t.Fatal("expected read-only registry query")
		}
		return nil, fmt.Errorf("no connection")
	}
	if idle, err := r.crlScheduleIdle(t.Context()); err == nil || idle {
		t.Fatal("failed query skipped maintenance")
	}
	r.commandOverride = func(context.Context, []byte, ...string) ([]byte, error) { return []byte("[]"), nil }
	if idle, err := r.crlScheduleIdle(t.Context()); err != nil || idle {
		t.Fatal("empty inventory qualified")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if idle, err := r.crlScheduleIdle(ctx); err == nil || idle {
		t.Fatal("ignored cancellation")
	}
	for _, bad := range [][]string{{"dev", "mutable", strings.Repeat("a", 40)}, {"dev", "registry/app@sha256:" + strings.Repeat("a", 64), "main"}, {"prod", "registry/app@sha256:" + strings.Repeat("b", 64), strings.Repeat("a", 40)}} {
		err := runCRLMaintenanceCLI(t.Context(), []string{"--scheduled", "--environment", bad[0], "--image", bad[1], "--helper-revision", bad[2], "--execute", "--recover"}, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "pinned dev or staging recovery") {
			t.Fatal(err)
		}
	}
}
