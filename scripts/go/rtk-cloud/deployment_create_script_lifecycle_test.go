package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// One bounded test execution window covers native create and original-parent
// resume. This does not change any maintained environment timeout setting.
const isolatedLifecycleExecutionTimeout = "360m"

func isolatedLifecycleBuildsMatch(calls, hash []byte) bool {
	want := strings.TrimSpace(string(hash))
	lines := strings.Fields(string(calls))
	if !environmentPreflightDigest.MatchString(want) || len(lines) < 2 {
		return false
	}
	for _, line := range lines {
		if line != want {
			return false
		}
	}
	return true
}

func isolatedLifecycleCreateDecision(output string, err error) error {
	if err != nil || strings.Contains(output, "NO-GO environment=") {
		return errors.New("official create returned NO-GO or a nonzero exit")
	}
	if !regexp.MustCompile(`(?m)^GO environment=dev operation=create scope=[^\s]+ completed=true$`).MatchString(output) {
		return errors.New("official create has no completed=true result")
	}
	return nil
}

func TestIsolatedLifecycleRequiresCompletedCreate(t *testing.T) {
	for _, tc := range []struct {
		text string
		err  error
		ok   bool
	}{
		{"NO-GO environment=dev operation=create scope=environment-bootstrap completed=false\n", errors.New("exit 1"), false},
		{"GO environment=dev operation=create scope=environment-bootstrap completed=false\n", nil, false},
		{"GO environment=dev operation=create scope=original-generation-recovery completed=true\n", errors.New("exit 1"), false},
		{"GO environment=dev operation=create scope=original-generation-recovery completed=true\n", nil, true},
	} {
		if got := isolatedLifecycleCreateDecision(tc.text, tc.err); (got == nil) != tc.ok {
			t.Fatalf("invalid completion result: %v", got)
		}
	}
	if isolatedLifecycleBuildsMatch([]byte("abc\nabc"), []byte("abc")) {
		t.Fatal("invalid binary digest accepted")
	}
	hash := strings.Repeat("a", 64)
	if !isolatedLifecycleBuildsMatch([]byte(strings.Repeat(hash+"\n", 5)), []byte(hash)) || isolatedLifecycleBuildsMatch([]byte(hash+"\n"+strings.Repeat("b", 64)), []byte(hash)) {
		t.Fatal("CLI changed across official script invocations")
	}
}

// Run the maintained shell and compiled CLI unchanged. Only the existing
// synthetic provider/Kubernetes adapters and loopback trust overlay are used.
func runIsolatedLifecycleScript(t *testing.T, root, profile string, env []string, script string, args ...string) (string, error) {
	t.Helper()
	ctx := t.Context()
	argv := append([]string{"-p", profile, "/bin/bash", filepath.Join(root, "scripts", script)}, args...)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", argv...)
	cmd.Env, cmd.Dir = append([]string(nil), env...), root
	if script == "check-deployment-preflight.sh" || script == "check-deployment-health.sh" {
		cmd.Env = append(cmd.Env, "RTK_FIRST_BAO_READ_ONLY=1")
	}

	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
	log, err := os.CreateTemp("", "rtk-isolated-lifecycle-*.log")
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Chmod(0600); err != nil {
		log.Close()
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.MultiWriter(log, &output), io.MultiWriter(log, &output)
	err = cmd.Run()
	if closeErr := log.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	t.Log("official script", script, "private log:", log.Name(), "exit:", err)
	if ctx.Err() != nil {
		t.Fatal("official script timed out", ctx.Err())
	}
	return output.String(), err
}

func isolatedLifecycleJournal(t *testing.T, store secretStore) (string, environmentCreateJournal) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(store.Root, "deployment/create/executions/*/execution-*/journal.json"))
	if err != nil || len(paths) != 1 {
		t.Fatal("full script flow requires exactly one original parent journal", err, len(paths))
	}
	var journal environmentCreateJournal
	if err := readEnvironmentPreflightJSON(paths[0], &journal); err != nil {
		t.Fatal(err)
	}
	if journal.Environment != store.Environment || !environmentPreflightDigest.MatchString(journal.PlanSHA256) {
		t.Fatal("original parent scope differs")
	}
	return paths[0], journal
}

func verifyIsolatedCompleteScriptLifecycle(t *testing.T, store secretStore, cfg deploymentConfig, root, workspace, environmentRoot, profile string, env []string, output string, runErr error) {
	t.Helper()
	if !isolatedScriptTempPath(store.Root) || !isolatedScriptTempPath(workspace) {
		t.Fatal("full flow requires isolated roots")
	}
	if os.Getenv(isolatedCustodyStopEnv) != "1" {
		t.Fatal("complete flow requires its intentional interruption")
	}
	common := []string{"--environment", cfg.Environment, "--workspace", workspace, "--environment-root", environmentRoot}
	journalPath, original := isolatedLifecycleJournal(t, store)
	var initialState []byte
	if os.Getenv(isolatedCustodyStopEnv) == "1" {
		if runErr == nil || !strings.Contains(output, isolatedCustodyStopMessage) || !original.CompletedAt.IsZero() {
			t.Fatal("create did not stop at its declared original boundary")
		}
		var err error
		initialState, err = readBoundedEnvironmentFile(filepath.Join(store.Root, "openbao/init.json"), true)
		if err != nil {
			t.Fatal("interruption lacks the original OpenBao initialization", err)
		}
		// Keep the exact binary/overlay, settings, original parent and native state.
		// Removing only the test stop lets the official recovery dispatcher resume.
		next := []string{}
		for _, item := range env {
			if !strings.HasPrefix(item, isolatedCustodyStopEnv+"=") {
				next = append(next, item)
			}
		}
		env = next
		preflight, err := runIsolatedLifecycleScript(t, root, profile, env, "check-deployment-preflight.sh", append(append([]string{}, common...), "--operation", "create")...)
		if err != nil || strings.Contains(preflight, "NO-GO environment=") {
			t.Fatal("interrupted create did not requalify through the official script", err)
		}
		active, err := readEnvironmentPreflightActive(store)
		if err != nil || active.Decision != "GO" || active.Environment != cfg.Environment || !environmentPreflightDigest.MatchString(active.PlanSHA256) {
			t.Fatal("resume lacks its actual complete GO", err)
		}
		args := append([]string{"create"}, common...)
		args = append(args, "--confirm", cfg.Values["CLOUD_STACK_NAME"], "--plan-sha256", active.PlanSHA256, "--timeout", isolatedLifecycleExecutionTimeout)
		started := time.Now()
		output, runErr = runIsolatedLifecycleScript(t, root, profile, env, "deploy-environment.sh", args...)
		finished := time.Now()
		var observed environmentCreateJournal
		if err := readEnvironmentPreflightJSON(journalPath, &observed); err == nil && observed.OwnerToken == original.OwnerToken && observed.PlanSHA256 == original.PlanSHA256 {
			var timing strings.Builder
			writeIsolatedResumeTiming(&timing, observed.Entries, started, finished)
			t.Log(timing.String())
		} else {
			t.Log("isolated resume timing unavailable: cannot attribute entries to original journal")
		}
	}
	if err := isolatedLifecycleCreateDecision(output, runErr); err != nil {
		t.Fatal(err)
	}
	var completed environmentCreateJournal
	if err := readEnvironmentPreflightJSON(journalPath, &completed); err != nil || completed.CompletedAt.IsZero() || completed.PlanSHA256 != original.PlanSHA256 || completed.OwnerToken != original.OwnerToken {
		t.Fatal("official resume did not complete the same original parent", err)
	}
	if initialState != nil {
		actual, err := readBoundedEnvironmentFile(filepath.Join(store.Root, "openbao/init.json"), true)
		if err != nil || !bytes.Equal(actual, initialState) {
			t.Fatal("resume replaced original OpenBao state", err)
		}
	}
	actualCfg, err := resolveDeploymentConfig(workspace, cfg.Environment, environmentRoot)
	if err != nil || deploymentplan.Digest(actualCfg) != deploymentplan.Digest(cfg) {
		t.Fatal("script flow changed selected settings", err)
	}
	health, err := runIsolatedLifecycleScript(t, root, profile, env, "check-deployment-health.sh", common...)
	summary := regexp.MustCompile(`(?m)^overall: PASS required=([1-9][0-9]*) pass=([1-9][0-9]*) fail=0 error=0 blocked=0 skipped=[0-9]+ duration=[0-9]+ms$`).FindStringSubmatch(health)
	if err != nil || len(summary) != 3 || summary[1] != summary[2] || strings.Contains(health, "[FAIL]") || strings.Contains(health, "[BLOCKED]") {
		t.Fatal("official post-closure health failed", err)
	}
	t.Log("COMPLETE: official preflight/create/interruption/resume/health; original parent and OpenBao state retained")
}

// Generated reports and Python caches are outputs, never CLI build inputs.
const isolatedScriptSourceFingerprint = `import hashlib, os, sys
root, overlay = sys.argv[1:]
h = hashlib.sha256()
def add(path, label):
    if os.path.islink(path) or not os.path.isfile(path): raise SystemExit(2)
    with open(path, 'rb') as f: data = f.read()
    h.update(label.encode()+b'\0'+str(len(data)).encode()+b'\0'+data)
for rel in ('go.work', 'go.work.sum'):
    add(os.path.join(root, rel), rel)
for base, dirs, files in os.walk(os.path.join(root, 'scripts/go'), followlinks=False):
    dirs[:] = sorted(d for d in dirs if d not in ('.artifacts', '__pycache__'))
    if any(os.path.islink(os.path.join(base, d)) for d in dirs): raise SystemExit(2)
    for name in sorted(files):
        path = os.path.join(base, name)
        add(path, os.path.relpath(path, root))
for name in sorted(os.listdir(overlay)):
    add(os.path.join(overlay, name), 'overlay/'+name)
print(h.hexdigest())
`

func TestIsolatedLifecycleFingerprintSeparatesInputsAndReports(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	root, overlay := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scripts/go"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"go.work", "go.work.sum", "scripts/go/input.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(overlay, "go-overlay.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	fingerprint := func() string {
		t.Helper()
		b, err := exec.Command(python, "-c", isolatedScriptSourceFingerprint, root, overlay).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	original := fingerprint()
	for _, dir := range []string{".artifacts", "__pycache__"} {
		p := filepath.Join(root, "scripts/go", dir)
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "report"), []byte("generated"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if fingerprint() != original {
		t.Fatal("generated reports changed build-input fingerprint")
	}
	if err := os.WriteFile(filepath.Join(root, "scripts/go/input.go"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if fingerprint() == original {
		t.Fatal("changed source was not detected")
	}
	if err := os.WriteFile(filepath.Join(root, "scripts/go/input.go"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overlay, "go-overlay.json"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if fingerprint() == original {
		t.Fatal("changed overlay was not detected")
	}
}

func isolatedLifecycleCLIPath(t *testing.T) string {
	t.Helper()
	// Executables cannot live in the canonical data store (all files0600).
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal("private isolated CLI cache unavailable", err)
	}
	return filepath.Join(root, "isolated-rtk-cloud")
}

// The actual executable cache layout must remain compatible with the full
// canonical snapshot reader, before any long native create flow starts.
func TestIsolatedLifecycleCLICachePreservesCanonicalSnapshot(t *testing.T) {
	cfg, store, _, _ := maintainedDeploymentSnapshotFixture(t, "dev")
	before, err := readEnvironmentDeploymentSnapshot(cfg, store)
	if err != nil {
		t.Fatal("original maintained snapshot unavailable", err)
	}
	configuration := deploymentplan.Digest(cfg)
	// Build metadata is private data; only the executable belongs outside store.
	if err := store.write("test/source-sha256", []byte(strings.Repeat("a", 64)), false); err != nil {
		t.Fatal(err)
	}
	binary := isolatedLifecycleCLIPath(t)
	if err := os.MkdirAll(filepath.Dir(binary), 0700); err != nil {
		t.Fatal(err)
	}
	// No executable is run or used to claim a CLI result in this layout check.
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 73\n"), 0700); err != nil {
		t.Fatal(err)
	}
	after, err := readEnvironmentDeploymentSnapshot(cfg, store)
	if err != nil {
		t.Fatal("CLI cache violates complete canonical snapshot", err)
	}
	if before.Digest(cfg) != after.Digest(cfg) || deploymentplan.Digest(cfg) != configuration {
		t.Fatal("CLI cache changed original settings or secret snapshot")
	}
	relative, err := filepath.Rel(store.Root, binary)
	parent, statErr := os.Lstat(filepath.Dir(binary))
	if err != nil || relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || statErr != nil || parent.Mode().Perm() != 0700 {
		t.Fatal("executable cache is not outside the canonical store in its own private directory")
	}
}
