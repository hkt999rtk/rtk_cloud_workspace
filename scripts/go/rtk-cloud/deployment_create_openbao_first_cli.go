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
	app := checkpoint.Profile == applicationResumeProfile
	if err != nil || (!app && checkpoint.Profile != "openbao-first-foundation") {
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
	var native environmentKubernetesBackend
	if app {
		native, err = applicationResumeBackend(cfg, e)
	} else {
		raw, readErr := readBoundedEnvironmentFile(store.KubeconfigPath(), true)
		if readErr != nil {
			return fail(readErr)
		}
		native, err = newEnvironmentKubernetesBackendForConfig(string(raw), cfg)
	}
	if err != nil {
		return fail(err)
	}
	runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, Backend: native}
	encoded, err := json.Marshal(plan)
	if err != nil {
		return fail(err)
	}
	planSHA, err := environmentCreatePlanSHA256(encoded)
	if err != nil {
		return fail(err)
	}
	report.Plan = environmentCreateSummary(&plan, planSHA)
	if app {
		native.RolloutTimeout, err = environmentRolloutTimeout(cfg.Values)
		if err != nil {
			return fail(err)
		}
		runtime.Backend = native
		runtime.applicationResume = &createApplicationResume{ackWindow: o.Timeout}
		report.Plan.Resources = nil
		phases := []string{openBaoPublicCRLStage, "managed-complete-issuer", "workload", "routing", "acceptance"}
		if h := applicationProductCheckpoint(e.Journal); h != nil {
			phases = []string{productPublicCRLStage, "workload", "routing", "acceptance"}
			if h.registrationRetry {
				phases = []string{registrationForwardStage, "routing", "acceptance"}
			} else if h.forwardReview != "" {
				phases = []string{applicationWorkloadStage, "routing", "acceptance"}
			} else if h.interrupted {
				phases = []string{"application-ack-renewal", applicationWorkloadStage, "routing", "acceptance"}
			} else if h.ackReview != "" && !h.cleanupDone {
				phases = append([]string{"application-product-ack-cleanup-" + h.ackReview}, phases...)
			}
		} else if applicationRoutingReview(e.Journal) == "" {
			phases = []string{"application-initial-crls", "managed-application-owners", "workload", "routing", "acceptance"}
		}
		for _, phase := range phases {
			report.Plan.Resources = append(report.Plan.Resources, deploymentplan.SummaryResource{ID: "Stage/" + phase, Phase: phase, Action: "resume"})
		}
	}
	if o.Action == "preflight" {
		proofCtx := newEnvironmentReleaseProofCapture(ctx)
		q, err := qualifyEnvironmentCreatePlanForCheckpoint(proofCtx, cfg, &plan, store, operator, out, &runtime)
		report.Gates = q.Gates
		if err != nil || q.Decision != "GO" {
			return fail(environmentCreateBlocker("deployment.create.recovery", "complete original create qualification failed"))
		}
		var proofSHA string
		if app {
			proofSHA = runtime.applicationResume.proof
			err = runtime.applicationResume.check(ctx, e)
			if err == nil {
				err = runtime.applicationResume.checkACKWindow(time.Now().UTC())
			}
		} else {
			_, proofSHA, err = publishOpenBaoFirstCheckpointProof(ctx, cfg, store, e, native, operator)
		}
		if err != nil {
			return fail(err)
		}
		a, err := publishOpenBaoFirstQualification(ctx, cfg, generation, encoded, deploymentplan.Digest(operator), q, snapshotVerifiedReleaseProofs(proofCtx, plan.Release), proofSHA)
		if err != nil {
			return fail(err)
		}
		report.Decision, report.Gates, report.QualificationSHA256 = "GO", q.Gates, deploymentplan.Digest(a)
		report.QualifiedAt, report.EvidenceValidUntil = &a.QualifiedAt, &a.ValidUntil
		return true, emitUnifiedDeploymentReport(out, diagnostics, o.Report, *report, nil)
	}
	if o.Confirm != plan.Stack || o.PlanSHA256 != planSHA {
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
	// The application checkpoint has its own bounded qualification. Replays
	// of the same proof cannot reset the clock or change the parent admission.
	admitted := e.Journal.AdmittedAt
	if app {
		admitted = artifact.QualifiedAt
	}
	deadline := admitted.Add(o.Timeout)
	if !time.Now().Before(deadline) {
		return fail(environmentCreateBlocker("deployment.execution.deadline", "original create execution window expired"))
	}
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	report.ExecutionAdmittedAt, report.ExecutionDeadline = &admitted, &deadline
	if app {
		runtime.applicationResume.ackDeadline = deadline
		if err := verifyOpenBaoFirstOuterGates(bounded, cfg, store, e, native, operator); err != nil {
			return fail(err)
		}
		if err := runtime.applicationResume.prepare(bounded, cfg, &plan, operator, &runtime, proofSHA); err != nil {
			return fail(err)
		}
	} else {
		var cleanup func()
		runtime, cleanup, err = resumeOpenBaoFirstInitialized(bounded, cfg, store, e, native, operator, proofSHA, out)
		if cleanup != nil {
			defer cleanup()
		}
		if err != nil {
			return fail(err)
		}
	}
	receipts := map[string]environmentCreateProviderReceipt{}
	for _, resource := range plan.Provider.Resources {
		entry, err := originalCreateProviderEntry(e, resource.Key)
		var receipt environmentCreateProviderReceipt
		if err != nil || decodeEnvironmentJSON(entry.Receipt, &receipt) != nil {
			return fail(environmentCreateBlocker("deployment.create.provider", "original provider receipt unavailable"))
		}
		receipts[resource.Key] = receipt
	}
	if app {
		runtime.applicationResume.execute = func(ctx context.Context, stage string, child *deploymentplan.Plan) error {
			return executeCompiledEnvironmentCreateStage(ctx, cfg, store, &plan, e, stage, child, native, out)
		}
	}
	apply := func(ctx context.Context, stage string, definitions []deploymentplan.Definition) error {
		return applyEnvironmentCreateStage(ctx, cfg, store, &plan, e, stage, definitions, out)
	}
	if err := executeEnvironmentCreateWithRuntime(bounded, cfg, &plan, receipts, store, operator, e, out, runtime, apply); err != nil {
		return fail(err)
	}
	if app {
		if err := runtime.applicationResume.check(bounded, e); err != nil {
			return fail(err)
		}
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

// Bind the checkpoint to the ordinary six-gate artifact. A readback failure
// can revoke only this generation, never a newer concurrent qualification.
func publishOpenBaoFirstQualification(ctx context.Context, cfg deploymentConfig, generation string, encoded json.RawMessage, operatorSHA string, q deploymentplan.Qualification, proofs []environmentReleasePublicationProof, proofSHA string) (*environmentCreateArtifact, error) {
	if !environmentPreflightDigest.MatchString(proofSHA) || proofSHA == q.PlanSHA256 {
		return nil, createProviderRecoveryBlock("missing independent original checkpoint binding")
	}
	for i := range q.Gates {
		if q.Gates[i].ID == "deployment.create.bootstrap" {
			q.Gates[i].EvidenceSHA256 = proofSHA
		}
	}
	a, err := publishEnvironmentCreateArtifact(ctx, cfg, generation, encoded, operatorSHA, q, proofs, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	read, err := loadEnvironmentCreateArtifact(cfg, operatorSHA, q.PlanSHA256, time.Now().UTC())
	if err != nil || ctx.Err() != nil || deploymentplan.Digest(read) != deploymentplan.Digest(a) {
		return nil, errors.Join(createProviderRecoveryBlock("checkpoint qualification readback failed"), revokeEnvironmentPreflightProof(cfg, generation))
	}
	return read, nil
}
