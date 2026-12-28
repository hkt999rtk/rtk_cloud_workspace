package main

import (
	"context"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Validate the ordered suffix, including the original failed Job and the
// separate accepted RWO child. Never infer an ACK from a completed stage.
func applicationRoutingReview(j environmentCreateJournal) string {
	n := len(j.Entries)
	if n < 24 {
		return ""
	}
	tail := j.Entries[n-12:]
	review := strings.TrimPrefix(tail[2].Phase, applicationRenewalPrefix)
	if !environmentPreflightDigest.MatchString(review) || tail[2].Phase != applicationRenewalPrefix+review {
		return ""
	}
	prefix := j
	prefix.Entries = j.Entries[:n-12]
	if !applicationResumeCheckpoint(prefix) || applicationPendingReview(prefix) != "" || prefix.Entries[len(prefix.Entries)-1].Key == "kubernetes/application-initial-crls" {
		return ""
	}
	throughJob := j
	throughJob.Entries = j.Entries[:n-9]
	if applicationRenewalReview(throughJob, tail[0], tail[1], review) != review {
		return ""
	}
	sid := strings.TrimPrefix(tail[0].Key, "openbao-policy-rtk-"+j.Environment+"-service-bootstrap-")
	if len(tail[7].IntentSHA256) != 64 {
		return ""
	}
	keys := []string{
		tail[0].Key, tail[1].Key,
		"kubernetes/" + tail[2].Phase, "kubernetes/" + tail[2].Phase + "-rwo",
		"kubernetes/service-custody-reader-renewal-" + review,
		"kubernetes/service-credential-secrets-renewal-" + review,
		"openbao-policy-create-" + sid + "-cleanup-controller",
		"openbao-role-pki-controller-" + j.Environment + "-" + tail[7].IntentSHA256[:12],
		"kubernetes/application-initial-crls", "kubernetes/managed-application-owners",
		"kubernetes/native-app-routing-profile", "native-app-routing-profile-proof",
	}
	if !j.CompletedAt.IsZero() {
		return ""
	}
	seen := map[string]bool{}
	for _, entry := range j.Entries {
		if entry.Key == "" || seen[entry.Key] {
			return ""
		}
		seen[entry.Key] = true
	}
	for i, x := range tail {
		phase := "bootstrap"
		if strings.HasPrefix(keys[i], "kubernetes/") {
			phase = strings.TrimPrefix(keys[i], "kubernetes/")
		}
		if x.Key != keys[i] || x.Phase != phase || x.State != "completed" || x.StartedAt.IsZero() || x.CompletedAt.Before(x.StartedAt) || len(x.Receipt) == 0 || !environmentPreflightDigest.MatchString(x.IntentSHA256) {
			return ""
		}
		if (i == 6 || i == 7) && activeTransportJournalDigest(jsonRawObject(x.Receipt)) != x.IntentSHA256 {
			return ""
		}
	}
	receipt := jsonRawObject(tail[2].Receipt)
	if receipt["schema"] != applicationForwardSchema || receipt["renewed_session_id"] != sid || receipt["actual_qualified_forward_stage"] != keys[3] {
		return ""
	}
	return review
}

func (r *createApplicationResume) verifyRouting(ctx context.Context, runtime environmentCreateBootstrapRuntime) error {
	e := runtime.Execution
	if err := r.check(ctx, e); err != nil {
		return err
	}
	sha, err := readCompletedOriginalAppRouting(ctx, e.Store, e, runtime.Backend)
	if err != nil || !environmentPreflightDigest.MatchString(sha) {
		return renewalBlock("original application routing proof or owners changed")
	}
	r.routingSHA = sha
	return nil
}

func (r *createApplicationResume) qualifyPublicCRLs(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, expectedProof string, reads ...openBaoPublicCRLObservations) error {
	// Only the public issuer purposes and the deterministic Job name are
	// needed before enrollment. Never mint a credential to render them.
	if a := r.renewal; a != nil {
		s.BootstrapSessionID = a.recovery.RenewedIntent.SessionID
		s.BootstrapCredentialSecret = "service-bootstrap-" + s.BootstrapSessionID
	}
	core, err := remainingFreshProductIssuerDefinitions(ctx, cfg, plan.Bootstrap, runtime, s, r.roots, r.intermediates)
	if err != nil {
		return err
	}
	return r.bindPublicCRLs(ctx, cfg, plan, runtime, s, core, expectedProof == "", reads...)
}

func (r *createApplicationResume) bindPublicCRLs(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, core []deploymentplan.Definition, preflight bool, reads ...openBaoPublicCRLObservations) error {
	e := runtime.Execution
	r.publicCRLReview = ""
	if err := r.check(ctx, e); err != nil {
		return err
	}
	var written string
	if preflight {
		observations, err := openBaoPublicCRLReadAdapters(cfg, reads)
		if err != nil {
			return err
		}
		// Provider recovery hashes the wrapper. Authenticate its inner plan
		// and use the exact publication already verified by this release gate.
		observations.tool = func(ctx context.Context, cfg deploymentConfig, store secretStore, e *environmentCreateExecution, parent *environmentCreatePlan) (failedForwardTool, error) {
			admitted, err := authenticatedCreateOperatorPlan(store, e)
			if err != nil || deploymentplan.Digest(admitted) != deploymentplan.Digest(parent) || !applicationRecoveryCheckpoint(e.Journal) {
				return failedForwardTool{}, openBaoPublicCRLBlock("application-admitted-parent")
			}
			image := parent.Release.Images["LKE_VIDEO_CLOUD_IMAGE"]
			proofs := snapshotVerifiedReleaseProofs(ctx, environmentRelease{Images: map[string]environmentReleaseImage{"LKE_VIDEO_CLOUD_IMAGE": image}})
			if len(proofs) != 1 {
				return failedForwardTool{}, openBaoPublicCRLBlock("application-release-publication")
			}
			return admittedOpenBaoPublicCRLTool(ctx, observations.command, e, image, proofs[0])
		}
		_, review, err := prepareOpenBaoPublicCRLQualification(ctx, cfg, e.Store, plan, runtime, s, core, observations)
		if err != nil {
			return err
		}
		written = review
	}
	q, review, err := readSelectedOpenBaoPublicCRL(e.Store, e)
	if err != nil {
		return err
	}
	if q == nil || preflight && written != review || q.Plan == nil || q.Plan.Environment != cfg.Environment || q.Plan.Stack != plan.Stack || q.Tool.Image.Reference != plan.Release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference || !q.ValidUntil.After(time.Now().UTC()) {
		return openBaoPublicCRLBlock("application-qualification-readback")
	}
	purposes, err := originalOpenBaoPublicCRLPurposes(cfg.Environment, plan.Stack, core)
	if err != nil || deploymentplan.Digest(purposes) != deploymentplan.Digest(q.Purposes) {
		return openBaoPublicCRLBlock("application-public-purposes")
	}
	if r.crls == nil || len(q.CRLs) != len(purposes) {
		return openBaoPublicCRLBlock("application-signed-inventory")
	}
	for i, record := range q.CRLs {
		if record.IssuerID != purposes[i].Issuer.ID || !environmentPreflightDigest.MatchString(record.Digest) || r.crls.digests[record.IssuerID] != record.Digest {
			return openBaoPublicCRLBlock("application-signed-inventory")
		}
	}
	expected, err := renderEnvironmentCreateOpenBaoPublicCRLDefinitions(ctx, cfg, plan.Bootstrap, s, core, q.Tool.Image)
	if err != nil {
		return err
	}
	expected, err = projectEnvironmentCustodyResources(cfg.Values, cfg.Environment, runtime.Custody, "", expected)
	if err != nil || q.Plan.BindingsSHA256 != environmentCreateStageBindingsSHA(openBaoPublicCRLStage, expected) || q.Plan.ConfigurationSHA256 != plan.ConfigurationSHA256 || q.Plan.ReleaseSHA256 != deploymentplan.Digest(plan.Release) {
		return openBaoPublicCRLBlock("application-producer-plan")
	}
	if err := verifyOpenBaoPublicCRLQualification(ctx, cfg, e.Store, plan, runtime, q, review, reads...); err != nil {
		return err
	}
	r.publicCRLReview = review
	return r.check(ctx, e)
}
