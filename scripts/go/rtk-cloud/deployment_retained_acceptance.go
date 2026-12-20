package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

type retainedSource struct {
	*environmentPreflightArtifact
	stage  string
	logSHA string
}

// Older upgrades saved the complete report as the final line of the private
// progress log. Never infer an admission, a successful health check or a
// failure stage from an incomplete journal or from stdout alone.
func originalOwnershipReport(store secretStore, path string) ([]byte, string, error) {
	invalid := errors.New("original private dev upgrade log with final ownership timeout required")
	directory := filepath.Join(store.Root, "deployment", "logs")
	name := filepath.Base(path)
	if filepath.Dir(path) != directory || !strings.HasPrefix(name, "upgrade-") || !strings.HasSuffix(name, ".log") || validateEnvironmentPreflightDirectories(store, directory) != nil {
		return nil, "", invalid
	}
	data, err := readBoundedDerivedArtifact(path)
	if err != nil || !bytes.HasSuffix(data, []byte("\n")) {
		return nil, "", invalid
	}
	lines := bytes.Split(data[:len(data)-1], []byte("\n"))
	if !bytes.HasPrefix(lines[0], []byte("started_at=")) || !bytes.HasSuffix(lines[0], []byte(" environment=dev action=upgrade")) {
		return nil, "", invalid
	}
	stages := []string{
		"[OK] deployment.execution.verification",
		"[OK] deployment.execution.acceptance",
		"[OK] deployment.execution.verification",
		"[FAIL] deployment.execution.ownership",
		"[OK] deployment.execution.cleanup",
		"[FAIL] deployment.execution",
	}
	for _, line := range lines[:len(lines)-1] {
		if bytes.HasPrefix(line, []byte("report=")) {
			return nil, "", invalid
		}
		stage, _, timed := strings.Cut(string(line), " elapsed=")
		if strings.HasPrefix(stage, "[FAIL] ") || stage == "[OK] deployment.execution.verification" || stage == "[OK] deployment.execution.acceptance" || stage == "[OK] deployment.execution.cleanup" || stage == "[OK] deployment.execution.ownership" || stage == "[OK] deployment.execution" {
			if !timed || len(stages) == 0 || stage != stages[0] {
				return nil, "", invalid
			}
			stages = stages[1:]
		}
	}
	report, ok := bytes.CutPrefix(lines[len(lines)-1], []byte("report="))
	if !ok || len(stages) != 0 {
		return nil, "", invalid
	}
	return report, environmentPreflightBytesSHA256(data), nil
}

// An old GO is provenance only. Bind it to the failed attempt's admission
// time and report. Never grant execution admission to the recovery binary.
func retainedAcceptanceSource(cfg deploymentConfig, store secretStore, sha, reportPath string) (*retainedSource, string, error) {
	invalid := errors.New("original dev upgrade report, admission and failed final acceptance must match")
	if cfg.Environment != "dev" || store.Environment != "dev" || filepath.Clean(reportPath) != reportPath {
		return nil, "", invalid
	}
	var r unifiedDeploymentReport
	var raw []byte
	var logSHA string
	var err error
	if filepath.Ext(reportPath) == ".log" {
		raw, logSHA, err = originalOwnershipReport(store, reportPath)
	} else {
		if validateEnvironmentDeploymentReportPath(cfg.Environment, reportPath) != nil {
			return nil, "", invalid
		}
		raw, err = readBoundedEnvironmentFile(reportPath, true)
	}
	if err != nil || decodeEnvironmentJSON(raw, &r) != nil || r.Schema != "rtk-cloud.deployment-report/v2" || r.Environment != "dev" || r.Operation != "upgrade" || r.Scope != "existing-environment-update" {
		return nil, "", invalid
	}
	if r.Decision != "NO-GO" || r.Completed || !r.ReusedPreflight || r.Plan == nil || r.Plan.PlanSHA256 != sha {
		return nil, "", invalid
	}
	if r.ExecutionAdmittedAt == nil || r.ExecutionDeadline == nil || r.QualifiedAt == nil || r.EvidenceValidUntil == nil || !r.ExecutionDeadline.After(*r.ExecutionAdmittedAt) || r.ExecutionAdmittedAt.After(time.Now()) {
		return nil, "", invalid
	}
	a, err := readEnvironmentPreflightArtifact(cfg, store, "upgrade", sha)
	if err != nil {
		return nil, "", err
	}
	q := a.Proof
	if q.SHA256() != r.QualificationSHA256 || !r.QualifiedAt.Equal(q.QualifiedAt) || !r.EvidenceValidUntil.Equal(q.ValidUntil) || deploymentplan.Digest(a.Plan.Summary()) != deploymentplan.Digest(r.Plan) {
		return nil, "", invalid
	}
	if err := validateQualificationAt(q, cfg, a.Plan, *r.ExecutionAdmittedAt, q.CheckerSHA256); err != nil {
		return nil, "", err
	}
	rechecks := []string{"target", "execution", "pki", "compatibility", "network"}
	n := len(q.Qualification.Gates)
	if len(r.Gates) != n+len(rechecks)+1 {
		return nil, "", invalid
	}
	for i, g := range q.Qualification.Gates {
		g.EvidenceSource = "preflight"
		if deploymentplan.Digest(g) != deploymentplan.Digest(r.Gates[i]) {
			return nil, "", invalid
		}
	}
	for i, id := range rechecks {
		g := r.Gates[n+i]
		if g.ID != "deployment.execution.recheck."+id || !g.Required || g.Status != "PASS" || g.EvidenceSource != "execution" || !environmentPreflightDigest.MatchString(g.EvidenceSHA256) {
			return nil, "", invalid
		}
	}
	last := r.Gates[len(r.Gates)-1]
	if !last.Required || last.Status != "FAIL" {
		return nil, "", invalid
	}
	stage := last.ID
	if logSHA != "" {
		canonical, err := json.Marshal(r)
		if err != nil || !bytes.Equal(raw, canonical) || last.ID != "deployment.access.resource" {
			return nil, "", invalid
		}
		matched := false
		for _, resource := range a.Plan.Resources {
			if last.Cause == "cannot read the selected resource [KUBE_TIMEOUT] ("+resource.ID+")" {
				matched = true
				break
			}
		}
		if !matched {
			return nil, "", invalid
		}
		stage = deploymentplan.LegacyOwnershipTimeout
	} else if stage != "deployment.post-deploy" && stage != deploymentplan.OwnershipDeadline && stage != deploymentplan.OwnershipReadTimeout {
		return nil, "", invalid
	}
	return &retainedSource{a, stage, logSHA}, environmentPreflightBytesSHA256(raw), nil
}

type retainedAcceptanceReceipt struct {
	OriginalLog   string    `json:"original_log_sha256,omitempty"`
	Environment   string    `json:"environment"`
	Plan          string    `json:"plan_sha256"`
	Journal       string    `json:"original_journal_sha256"`
	Report        string    `json:"original_report_sha256"`
	Qualification string    `json:"qualification_sha256"`
	Checker       string    `json:"acceptance_checker_sha256"`
	Count         int       `json:"resource_count"`
	Accepted      bool      `json:"accepted"`
	Completed     bool      `json:"completed"`
	VerifiedAt    time.Time `json:"verified_at"`
}

func runRetainedAcceptance(args []string) error {
	return runRetainedAcceptanceWithCheck(args, func(ctx context.Context, c *compiledEnvironmentDeployment, live []deploymentplan.Object) error {
		workloads, finish := acceptanceStage(ctx, "workloads")
		err := c.Backend.checkTargetWorkloads(workloads, c.Plan, live)
		finish()
		if err != nil {
			return err
		}
		ctx, finish = acceptanceStage(ctx, "health")
		defer finish()
		return acceptEnvironmentRollout(ctx, c, defaultDeploymentCheckDependencies(), os.Stdout)
	})
}

func runRetainedAcceptanceWithCheck(args []string, check func(context.Context, *compiledEnvironmentDeployment, []deploymentplan.Object) error) (outcome error) {
	fs := flag.NewFlagSet("resume-acceptance", flag.ContinueOnError)
	env := fs.String("environment", "", "selected environment")
	confirm := fs.String("confirm", "", "exact dev stack")
	sha := fs.String("plan-sha256", "", "reviewed original upgrade plan")
	journal := fs.String("journal-sha256", "", "reviewed original failed journal")
	report := fs.String("failed-report", "", "absolute path to original failed deployment report")
	workspace := fs.String("workspace", "", "original qualified source checkout")
	checkOnly := fs.Bool("check-only", false, "verify local recovery evidence only; do not contact the cluster or publish a receipt")
	logSHA := fs.String("failed-log-sha256", "", "reviewed original log digest when --failed-report is a private upgrade log")
	timeout := fs.Duration("timeout", defaultCompleteDeploymentTimeout, "entire acceptance and resource verification window")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *env != "dev" || *confirm != "video-cloud-dev" || *timeout <= 0 || *report == "" || !environmentPreflightDigest.MatchString(*sha) || !environmentPreflightDigest.MatchString(*journal) {
		return errors.New("resume-acceptance requires dev, exact confirmation, failed report, reviewed plan and journal digests and a positive timeout")
	}
	defer func() {
		if outcome != nil {
			fmt.Fprintln(os.Stderr, "NO-GO environment=dev operation=resume-acceptance completed=false")
		}
	}()
	if err := recoveryMutationGuard(append([]string{"deployment", "resume-acceptance"}, args...)); err != nil {
		return err
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, *timeout)
	defer cancel()
	if !*checkOnly {
		ctx = context.WithValue(ctx, acceptanceCounterKey{}, &acceptanceCounters{out: os.Stdout})
		var finishAll func()
		ctx, finishAll = acceptanceStage(ctx, "resume")
		defer finishAll()
	}
	cfg, err := resolveDeploymentConfig(*workspace, *env, "")
	if err != nil || cfg.Values["CLOUD_STACK_NAME"] != *confirm {
		return errors.New("original deployment configuration required")
	}
	store, err := newSecretStore("", *env)
	if err != nil || verifySecretStorePermissionsOnly(store) != nil {
		return errors.New("original private dev store required")
	}
	journalPath, err := privateDeploymentStatePath(*env, filepath.Join("deployment/rollback", *sha, "journal.json"))
	if err != nil {
		return err
	}
	a, reportSHA, err := retainedAcceptanceSource(cfg, store, *sha, *report)
	if err != nil {
		return err
	}
	if a.logSHA != *logSHA {
		return errors.New("reviewed original upgrade log SHA-256 required for embedded report")
	}
	failure := deploymentplan.RetainedFailure{JournalSHA: *journal, Stage: a.stage}
	if err := a.Plan.CheckRetainedAcceptance(*sha, store.Root, failure); err != nil {
		return err
	}
	preparation, finish := acceptanceStage(ctx, "prepare")
	c, err := prepareEnvironmentTarget(preparation, cfg, store, a.environmentPreflightArtifact)
	finish()
	if err != nil {
		return err
	}
	if *checkOnly {
		if err := checkLocalExecutionFence(store.Root); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		fmt.Printf("local-evidence=PASS environment=dev stage=%s resources=%d plan-sha256=%s live-checks=not-run completed=false\n", a.stage, len(a.Plan.Resources), *sha)
		return nil
	}
	occupancy, finish := acceptanceStage(ctx, "occupancy")
	err = checkEnvironmentExecutionOccupancy(occupancy, c.Backend, c.Plan, store.Root)
	finish()
	if err != nil {
		return err
	}
	checker, err := environmentPreflightCheckerSHA256()
	if err != nil {
		return err
	}
	receipt := retainedAcceptanceReceipt{Environment: *env, Plan: *sha, Journal: *journal, Report: reportSHA, OriginalLog: a.logSHA, Qualification: a.Proof.SHA256(), Checker: checker, Count: len(c.Plan.Resources)}
	source := func(ctx context.Context) error {
		_, done := acceptanceStage(ctx, "original-evidence")
		defer done()
		raw, err := readBoundedEnvironmentFile(journalPath, true)
		if err != nil || environmentPreflightBytesSHA256(raw) != *journal {
			return errors.New("original failed journal is missing or changed")
		}
		fresh, digest, err := retainedAcceptanceSource(cfg, store, *sha, *report)
		if err != nil || digest != reportSHA || fresh.logSHA != a.logSHA || fresh.stage != a.stage || fresh.Proof.SHA256() != receipt.Qualification {
			return errors.New("original admission or failed report changed during acceptance")
		}
		return nil
	}
	qualify := func(ctx context.Context, p *deploymentplan.Plan) error {
		ctx, done := acceptanceStage(ctx, "pre-lease")
		defer done()
		if err := source(ctx); err != nil {
			return err
		}
		if _, err := c.fenceInputs(ctx, p); err != nil {
			return err
		}
		// The only write before the first drift check is the execution Lease.
		// Protect its original namespace even before that write.
		id := "Namespace//" + p.Stack + "-video-cloud"
		if uid, bound := c.Bindings.Owners[id]; bound {
			ns, err := c.Backend.Read(ctx, id)
			if err != nil {
				return err
			}
			meta := deploymentplan.Map(ns["metadata"])
			if uid == "" || meta["uid"] != uid || meta["deletionTimestamp"] != nil {
				return &deploymentplan.Blocker{ID: "deployment.ownership.drift", Resource: id, Cause: "execution Lease namespace owner changed or is terminating", Next: "verify the original namespace before recovery"}
			}
		}
		return ctx.Err()
	}
	// Replace the complete snapshot at each side of acceptance.
	var live []deploymentplan.Object
	backend := &retainedDevBackend{environmentKubernetesBackend: c.Backend}
	backend.parallelRetained = true
	fenceNumber := 0
	fence := func(ctx context.Context, p *deploymentplan.Plan) (map[string]deploymentplan.Object, error) {
		live = nil
		fenceNumber++
		ctx, finish := acceptanceStage(ctx, fmt.Sprintf("inventory-%d", fenceNumber))
		defer finish()
		if err := source(ctx); err != nil {
			return nil, err
		}
		return c.fenceInventory(ctx, p, &live)
	}
	accept := func(ctx context.Context, p *deploymentplan.Plan) error {
		if check == nil || p != c.Plan {
			return errors.New("complete original target acceptance is unavailable")
		}
		return check(ctx, c, live)
	}
	err = runEnvironmentProgress(ctx, os.Stdout, "deployment.execution", func(ctx context.Context) error {
		return c.Plan.ResumeRetainedAcceptance(ctx, backend, *sha, failure, store.Root, qualify, fence, accept)
	})
	if err != nil {
		return err
	}
	if err := source(ctx); err != nil {
		return err
	}
	publish, finish := acceptanceStage(ctx, "receipt")
	path, err := publishRetainedAcceptance(publish, store, receipt)
	finish()
	if err != nil {
		return err
	}
	fmt.Printf("GO environment=dev operation=resume-acceptance accepted=true completed=true receipt=%s\n", path)
	return nil
}

// Publish only after successful cluster Lease release and local owner archival.
func publishRetainedAcceptance(ctx context.Context, store secretStore, r retainedAcceptanceReceipt) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root := filepath.Join(store.Root, "deployment", "recovery")
	if err := ensurePrivateDirectory(root); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(root, "acceptance-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "verification.json")
	staged := filepath.Join(dir, ".pending.json")
	defer os.Remove(staged)
	r.Accepted, r.Completed, r.VerifiedAt = true, true, time.Now().UTC()
	if err := writeEnvironmentPreflightImmutableJSON(staged, r); err != nil {
		return "", errors.New("private acceptance receipt could not be staged")
	}
	var saved retainedAcceptanceReceipt
	if readEnvironmentPreflightJSON(staged, &saved) != nil || saved != r || syncEnvironmentPreflightDirectory(root) != nil {
		return "", errors.New("private acceptance receipt could not be verified")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Rename(staged, path); err != nil {
		return "", errors.New("private acceptance receipt could not be published")
	}
	if err := errors.Join(syncEnvironmentPreflightDirectory(dir), readEnvironmentPreflightJSON(path, &saved), ctx.Err()); err != nil || saved != r {
		return "", errors.Join(errors.New("acceptance verification could not be confirmed"), os.Remove(path))
	}
	return path, nil
}
