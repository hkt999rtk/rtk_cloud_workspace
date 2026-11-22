package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Checkpoint source evidence alone is never GO. Both qualification and execution
// use the complete original create plan, ordinary active artifact and six gates.
func tryUnifiedOpenBaoFirstCreate(ctx context.Context, cfg deploymentConfig, o unifiedDeploymentOptions, report *unifiedDeploymentReport, out, diagnostics io.Writer) (bool, error) {
	if o.Operation != "create" || (o.Action != "preflight" && o.Action != "create") || !openBaoFirstRecoverySupportedEnvironment(cfg.Environment) {
		return false, nil
	}
	store, err := newSecretStore("", cfg.Environment)
	if err != nil {
		return true, err
	}
	if _, err := os.Lstat(filepath.Join(store.Root, "deployment/.execution-active")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return true, err
	}
	checkpoint, err := inspectCreateRecoveryCheckpoint(cfg, store)
	if err != nil || checkpoint.Profile != "openbao-first-foundation" {
		return false, nil
	}
	report.Scope = "original-generation-recovery"
	fail := func(err error) (bool, error) {
		return true, emitEnvironmentCreateFailure(out, diagnostics, o, report, err)
	}
	if err := validateOpenBaoFirstCreateOptions(o, checkpoint.Journal.PlanSHA256); err != nil {
		return fail(err)
	}
	e, err := openCreateExecutionForPublication(ctx, store, checkpoint)
	if err != nil {
		return fail(err)
	}
	defer e.Close()
	generation := ""
	if o.Action == "preflight" {
		generation, err = invalidateEnvironmentPreflightProofWithToken(cfg)
		if err != nil {
			return fail(err)
		}
	}

	plan, _, err := loadEnvironmentCreateAdmittedGeneration(store, e.Journal.PlanSHA256, e.Journal.ArtifactSHA256)
	if err != nil || !plan.OpenBaoFirst {
		return fail(environmentCreateBlocker("deployment.create.recovery", "original OpenBao-first plan unavailable"))
	}
	selected, operator, err := readEnvironmentCreateOperator(cfg)
	if err != nil || selected != store || validateEnvironmentCreatePlan(cfg, &plan, operator) != nil {
		return fail(environmentCreateBlocker("deployment.create.inputs", "original selected environment or operator changed"))
	}
	raw, err := readBoundedEnvironmentFile(store.KubeconfigPath(), true)
	if err != nil {
		return fail(err)
	}
	native, err := newEnvironmentKubernetesBackendForConfig(string(raw), cfg)
	if err != nil {
		return fail(err)
	}
	runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, Backend: native}
	report.Plan = environmentCreateSummary(&plan, e.Journal.PlanSHA256)
	if o.Action == "preflight" {
		proofCtx := newEnvironmentReleaseProofCapture(ctx)
		q, err := qualifyEnvironmentCreatePlanForCheckpoint(proofCtx, cfg, &plan, store, operator, out, &runtime)
		report.Gates = q.Gates
		if err != nil || q.Decision != "GO" {
			return fail(environmentCreateBlocker("deployment.create.recovery", "complete original create qualification failed"))
		}
		_, proofSHA, err := publishOpenBaoFirstCheckpointProof(ctx, cfg, store, e, native, operator)
		if err != nil {
			return fail(err)
		}
		for i := range q.Gates {
			if q.Gates[i].ID == "deployment.create.bootstrap" {
				q.Gates[i].EvidenceSHA256 = proofSHA
			}
		}
		encoded, err := json.Marshal(plan)
		if err != nil {
			return fail(err)
		}
		a, err := publishEnvironmentCreateArtifact(ctx, cfg, generation, encoded, deploymentplan.Digest(operator), q, snapshotVerifiedReleaseProofs(proofCtx, plan.Release), time.Now().UTC())
		if err != nil {
			return fail(err)
		}
		report.Decision, report.Gates, report.QualificationSHA256 = "GO", q.Gates, deploymentplan.Digest(a)
		report.QualifiedAt, report.EvidenceValidUntil = &a.QualifiedAt, &a.ValidUntil
		return true, emitUnifiedDeploymentReport(out, diagnostics, o.Report, *report, nil)
	}
	if o.Confirm != plan.Stack || o.PlanSHA256 != e.Journal.PlanSHA256 {
		return fail(environmentCreateBlocker("deployment.preflight.proof", "execute the exact original plan from complete preflight"))
	}
	artifact, err := loadEnvironmentCreateArtifact(cfg, deploymentplan.Digest(operator), o.PlanSHA256, time.Now().UTC())
	if err != nil {
		return fail(err)
	}
	report.Gates, report.QualificationSHA256 = artifact.Qualification.Gates, deploymentplan.Digest(artifact)
	report.QualifiedAt, report.EvidenceValidUntil = &artifact.QualifiedAt, &artifact.ValidUntil
	proofSHA := ""
	for _, gate := range artifact.Qualification.Gates {
		if gate.ID == "deployment.create.bootstrap" {
			proofSHA = gate.EvidenceSHA256
		}
	}
	if !environmentPreflightDigest.MatchString(proofSHA) {
		return fail(environmentCreateBlocker("deployment.preflight.proof", "complete qualification lacks its original checkpoint binding"))
	}
	// Retries keep the original admission time, not a fresh timeout start.
	deadline := e.Journal.AdmittedAt.Add(o.Timeout)
	if !time.Now().Before(deadline) {
		return fail(environmentCreateBlocker("deployment.execution.deadline", "original create execution window expired"))
	}
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	report.ExecutionAdmittedAt, report.ExecutionDeadline = &e.Journal.AdmittedAt, &deadline
	runtime, cleanup, err := resumeOpenBaoFirstInitialized(bounded, cfg, store, e, native, operator, proofSHA, out)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return fail(err)
	}
	receipts := map[string]environmentCreateProviderReceipt{}
	for _, resource := range plan.Provider.Resources {
		entry, err := openBaoFirstCompletedEntry(e.Journal, resource.Key, "provider")
		var receipt environmentCreateProviderReceipt
		if err != nil || decodeEnvironmentJSON(entry.Receipt, &receipt) != nil {
			return fail(environmentCreateBlocker("deployment.create.provider", "original provider receipt unavailable"))
		}
		receipts[resource.Key] = receipt
	}
	apply := func(ctx context.Context, stage string, definitions []deploymentplan.Definition) error {
		return applyEnvironmentCreateStage(ctx, cfg, store, &plan, e, stage, definitions, out)
	}
	if err := executeEnvironmentCreateWithRuntime(bounded, cfg, &plan, receipts, store, operator, e, out, runtime, apply); err != nil {
		return fail(err)
	}
	if err := e.CompleteAndReleaseContext(bounded, time.Now().UTC()); err != nil {
		return fail(err)
	}
	report.Decision, report.Completed, report.ReusedPreflight = "GO", true, true
	return true, emitUnifiedDeploymentReport(out, diagnostics, o.Report, *report, nil)
}

func validateOpenBaoFirstCreateOptions(o unifiedDeploymentOptions, parent string) error {
	if o.ParentPlanSHA256 != "" && o.ParentPlanSHA256 != parent {
		return environmentCreateBlocker("deployment.create.recovery", "explicit parent differs from the original checkpoint")
	}
	if o.TotalTimeout != 0 || o.EmailKeyRepairProof != "" || o.PostCleanupHelperImage != "" || o.PostCleanupControllerImage != "" || o.Action == "preflight" && (o.Confirm != "" || o.PlanSHA256 != "") {
		return environmentCreateBlocker("deployment.create.recovery", "selected options do not apply to the original initialized OpenBao checkpoint")
	}
	return nil
}
