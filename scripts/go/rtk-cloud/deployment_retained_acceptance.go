package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// An old GO is provenance only. Bind it to the failed attempt's admission
// time and report. Never grant execution admission to the recovery binary.
func retainedAcceptanceSource(cfg deploymentConfig, store secretStore, sha, reportPath string) (*environmentPreflightArtifact, string, error) {
	invalid := errors.New("original dev upgrade report, admission and failed final acceptance must match")
	if cfg.Environment != "dev" || store.Environment != "dev" || filepath.Clean(reportPath) != reportPath || validateEnvironmentDeploymentReportPath(cfg.Environment, reportPath) != nil {
		return nil, "", invalid
	}
	var r unifiedDeploymentReport
	raw, err := readBoundedEnvironmentFile(reportPath, true)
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
	if last.ID != "deployment.post-deploy" || !last.Required || last.Status != "FAIL" {
		return nil, "", invalid
	}
	return a, environmentPreflightBytesSHA256(raw), nil
}

type retainedAcceptanceReceipt struct {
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
		if err := c.Backend.checkTargetWorkloads(ctx, c.Plan, live); err != nil {
			return err
		}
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
	c, err := prepareEnvironmentTarget(ctx, cfg, store, a)
	if err != nil {
		return err
	}
	if err := checkEnvironmentExecutionOccupancy(ctx, c.Backend, c.Plan, store.Root); err != nil {
		return err
	}
	checker, err := environmentPreflightCheckerSHA256()
	if err != nil {
		return err
	}
	receipt := retainedAcceptanceReceipt{Environment: *env, Plan: *sha, Journal: *journal, Report: reportSHA, Qualification: a.Proof.SHA256(), Checker: checker, Count: len(c.Plan.Resources)}
	source := func() error {
		raw, err := readBoundedEnvironmentFile(journalPath, true)
		if err != nil || environmentPreflightBytesSHA256(raw) != *journal {
			return errors.New("original failed journal is missing or changed")
		}
		fresh, digest, err := retainedAcceptanceSource(cfg, store, *sha, *report)
		if err != nil || digest != reportSHA || fresh.Proof.SHA256() != receipt.Qualification {
			return errors.New("original admission or failed report changed during acceptance")
		}
		return nil
	}
	// Each fence replaces the complete snapshot. In particular the pre-lock
	// qualification cannot supply the first workload probe.
	var live []deploymentplan.Object
	fence := func(ctx context.Context, p *deploymentplan.Plan) (map[string]deploymentplan.Object, error) {
		live = nil
		if err := source(); err != nil {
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
		backend := c.Backend
		backend.parallelRetained = true
		return c.Plan.ResumeRetainedAcceptance(ctx, backend, *sha, *journal, store.Root, fence, accept)
	})
	if err != nil {
		return err
	}
	if err := source(); err != nil {
		return err
	}
	path, err := publishRetainedAcceptance(ctx, store, receipt)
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
