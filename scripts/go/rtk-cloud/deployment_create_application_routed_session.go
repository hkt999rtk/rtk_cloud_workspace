package main

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func (a *applicationSessionRenewal) reviewDigest(e *environmentCreateExecution, source *deploymentplan.Plan, clients string) string {
	return deploymentplan.Digest([]any{applicationResumeProfile, e.Journal.PlanSHA256, deploymentplan.Digest(e.owner), source.SHA256(), a.source, a.recovery.OriginalKeySHA, a.recovery.OriginalCSRSHA, clients})
}

// At this boundary only Factory Enroll could have acknowledged the successor.
// Count it as the sole other active session of the expired original only after
// checking the successor identity, fingerprint, subjects and native expiry.
func routedSessionPair(cfg deploymentConfig, review, parent string, original, next createServiceSessionIntent, first, second, old, current managedSessionState, now time.Time) (*applicationSessionRenewal, error) {
	bad := func() (*applicationSessionRenewal, error) {
		return nil, renewalBlock("expected the original eight ACKs and only the Factory Enroll successor ACK")
	}
	if !environmentPreflightDigest.MatchString(review) || next.SessionID != sessionRenewalUUID(parent, review, original.SessionID) || old.Status != "expired" || old.OtherActive != 1 || !issuerEnrollmentSessionUsable(next, current, now) || !slices.Equal(current.Installed, []string{factoryACKSubject}) || current.Fingerprint == old.Fingerprint || !issuerEnrollmentSessionUsable(next, second, now) || second.Fingerprint != current.Fingerprint || !second.Expires.Equal(current.Expires) {
		return bad()
	}
	old.OtherActive--
	pending, err := applicationSessionRemainder(cfg, original, first, old, now)
	expected := original
	expected.SessionID, expected.Subjects = next.SessionID, pending
	if err != nil || deploymentplan.Digest(expected) != deploymentplan.Digest(next) {
		return bad()
	}
	return &applicationSessionRenewal{source: old, pending: pending, recovery: createServiceSessionRecovery{Review: review, Intent: original, RenewedIntent: next, Renewal: true, PostServiceRenewal: true, RenewedCertPath: "/run/pki-bootstrap/renew-" + review[:12] + "/bootstrap.crt"}}, nil
}

func (r *createApplicationResume) restoreRoutedSession(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony) (environmentCreateServiceCeremony, error) {
	var empty environmentCreateServiceCeremony
	e, b := runtime.Execution, runtime.Backend
	review := applicationRoutingReview(e.Journal)
	bad := func() (environmentCreateServiceCeremony, error) {
		return empty, renewalBlock("original routing, renewal receipt or session custody changed")
	}
	if review == "" {
		return bad()
	}
	if err := r.verifyRouting(ctx, runtime); err != nil {
		return empty, err
	}
	stage := applicationRenewalPrefix + review
	source, err := readEnvironmentCreateStageInput(e.Store, e, stage)
	if err != nil || source == nil {
		return bad()
	}
	_, exists, err := readEnvironmentCreateStageProgress(e.Store, e, stage, source)
	receipt := jsonRawObject(createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/"+stage).Receipt)
	if err != nil || !exists {
		return bad()
	}
	for _, name := range []string{stage + "-rwo", "service-custody-reader-renewal-" + review, "service-credential-secrets-renewal-" + review, "application-initial-crls", "managed-application-owners"} {
		if _, err := verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, b, "kubernetes/"+name); err != nil {
			return empty, err
		}
	}
	subjects, err := environmentCreatePlannedServiceSubjects(cfg, plan.Bootstrap)
	if err != nil {
		return empty, err
	}
	return r.restoreApplicationCredentials(ctx, cfg, runtime, s, review, subjects, receipt)
}

func (r *createApplicationResume) restoreApplicationCredentials(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, review string, subjects []string, receipt deploymentplan.Object) (environmentCreateServiceCeremony, error) {
	var empty environmentCreateServiceCeremony
	e, b := runtime.Execution, runtime.Backend
	bad := func() (environmentCreateServiceCeremony, error) {
		return empty, renewalBlock("original and renewed bootstrap credentials differ from recorded custody")
	}
	base := filepath.Join(e.Store.Root, "deployment/create", e.Journal.PlanSHA256, "bootstrap/service")
	renewed := filepath.Join(base, "session-renewal", review)
	var intent, next createServiceSessionIntent
	var observed, saved createServiceSessionObserved
	var first, second managedSessionState
	if !environmentPreflightDigest.MatchString(review) ||
		readExecutionJSON(filepath.Join(base, "session-intent.json"), &intent) != nil ||
		readExecutionJSON(filepath.Join(base, "session-observed.json"), &observed) != nil ||
		readExecutionJSON(filepath.Join(renewed, "intent.json"), &next) != nil ||
		readExecutionJSON(filepath.Join(renewed, "observed.json"), &saved) != nil ||
		decodeEnvironmentJSON(observed.Session, &first) != nil || decodeEnvironmentJSON(saved.Session, &second) != nil {
		return bad()
	}
	if !slices.Equal(subjects, intent.Subjects) || intent.SessionID != s.BootstrapSessionID ||
		next.SessionID != receipt["renewed_session_id"] || saved.Reader != s.CustodyReader ||
		saved.Cleanup.SessionID != next.SessionID || saved.Cleanup.NamespaceUID != s.CleanupBinding.NamespaceUID ||
		saved.Cleanup.KubernetesCA != s.CleanupBinding.KubernetesCA || saved.Cleanup.SecretUID != saved.UIDs[s.BootstrapCredentialNamespace] ||
		len(saved.UIDs) != len(next.Namespaces) || validateEnvironmentBootstrapCleanupBinding(&saved.Cleanup, cfg.Environment) != nil {
		return bad()
	}
	old, _, err := readManagedSessionState(ctx, cfg, runtime, intent.SessionID)
	if err != nil {
		return empty, err
	}
	current, _, err := readManagedSessionState(ctx, cfg, runtime, next.SessionID)
	if err != nil {
		return empty, err
	}
	a, err := routedSessionPair(cfg, review, e.Journal.PlanSHA256, intent, next, first, second, old, current, time.Now().UTC())
	if err != nil {
		return empty, err
	}
	prior, _, err := acceptedCreateStage(e.Store, e, "kubernetes/service-session")
	if err != nil {
		return empty, err
	}
	key, csr, err := verifyRecordedBootstrapCustody(ctx, e, b, s, intent, observed, old, "kubernetes/service-credential-secrets", "bootstrap.crt", true)
	if err != nil {
		return empty, err
	}
	a.recovery.OriginalKeySHA, a.recovery.OriginalCSRSHA, a.recovery.Ceremony = key, csr, s
	// Registration can only have changed an elapsed active row to expired.
	if a.reviewDigest(e, prior, r.clients) != review {
		a.source.Status = "active"
		if a.reviewDigest(e, prior, r.clients) != review {
			return bad()
		}
	}
	s.BootstrapSessionID, s.BootstrapCredentialSecret = next.SessionID, "service-bootstrap-"+next.SessionID
	s.CredentialUIDs, s.CleanupBinding = saved.UIDs, saved.Cleanup
	newKey, newCSR, err := verifyRecordedBootstrapCustody(ctx, e, b, s, next, saved, current, "kubernetes/service-credential-secrets-renewal-"+review, "renew-"+review[:12]+"/bootstrap.crt", false)
	if err != nil || newKey != key || newCSR != csr {
		return bad()
	}
	r.renewal = a
	return s, r.check(ctx, e)
}
