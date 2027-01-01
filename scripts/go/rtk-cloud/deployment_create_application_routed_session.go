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

// The first renewal owns Factory's ACK even after its authorization expires.
type applicationFactorySession struct {
	Review string
	Intent createServiceSessionIntent
	State  managedSessionState
}

func sessionBlock(kind, cause string) error {
	return &deploymentplan.Blocker{ID: "deployment.create.bootstrap.renewal." + kind, Resource: "pki-service-bootstrap", Cause: cause, Next: "retain the journal and key, verify the recorded sessions and qualify the exact remaining subjects"}
}

func routedSessionPair(cfg deploymentConfig, review, parent string, original, next createServiceSessionIntent, first, second, old, current managedSessionState, now time.Time) (*applicationSessionRenewal, error) {
	identity := func() (*applicationSessionRenewal, error) {
		return nil, sessionBlock("identity", "original or Factory session identity, expiry record or active-session count changed")
	}
	active := issuerEnrollmentSessionUsable(next, current, now) && issuerEnrollmentSessionUsable(next, second, now)
	elapsed := issuerEnrollmentSessionExpired(next, current, now) && issuerEnrollmentSessionExpired(next, second, now)
	if !environmentPreflightDigest.MatchString(review) || next.SessionID != sessionRenewalUUID(parent, review, original.SessionID) || old.Status != "expired" || !active && !elapsed || current.Fingerprint == old.Fingerprint || second.Fingerprint != current.Fingerprint || !second.Expires.Equal(current.Expires) {
		return identity()
	}
	if active {
		old.OtherActive--
	}
	if !issuerEnrollmentSessionExpired(original, old, now) || first.Session != old.Session || first.Issuer != old.Issuer || first.Root != old.Root || !slices.Equal(first.Subjects, old.Subjects) || first.Fingerprint != old.Fingerprint || !first.Expires.Equal(old.Expires) {
		return identity()
	}
	pending, err := applicationSessionRemainder(cfg, original, first, old, now)
	if err != nil || !slices.Equal(current.Installed, []string{factoryACKSubject}) || len(second.Installed) > 0 && !slices.Equal(second.Installed, current.Installed) {
		return nil, sessionBlock("acks", "expected the original eight ACKs and only the Factory Enroll successor ACK")
	}
	expected := original
	expected.SessionID, expected.Subjects = next.SessionID, pending
	if deploymentplan.Digest(expected) != deploymentplan.Digest(next) {
		return identity()
	}
	a := &applicationSessionRenewal{source: old, pending: pending, recovery: createServiceSessionRecovery{Review: review, Intent: original, RenewedIntent: next, Renewal: true, PostServiceRenewal: true, RenewedCertPath: "/run/pki-bootstrap/renew-" + review[:12] + "/bootstrap.crt"}}
	if elapsed {
		a.prior = &applicationFactorySession{review, next, current}
		a.pending = a.products()
	}
	return a, nil
}

func (r *createApplicationResume) restoreRoutedSession(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony) (environmentCreateServiceCeremony, error) {
	var empty environmentCreateServiceCeremony
	e, b := runtime.Execution, runtime.Backend
	review := applicationRoutingReview(e.Journal)
	if r.products != nil {
		review = r.products.routing
	}
	bad := func() (environmentCreateServiceCeremony, error) {
		return empty, renewalBlock("original routing, renewal receipt or session custody changed")
	}
	if review == "" {
		return bad()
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
		return empty, sessionBlock("identity", "original and renewed bootstrap credentials differ from recorded custody")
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
	// Account for the one active product session while reconstructing
	// the two historical rows. verifyPair re-reads all three before use.
	productActive := old.OtherActive
	if r.products != nil {
		// Both historical rows must see the same zero or one active session.
		// restoreProductSession independently authenticates it and its expiry.
		if productActive < 0 || productActive > 1 || current.OtherActive != productActive || current.Status != "expired" {
			return bad()
		}
		old.OtherActive -= productActive
		current.OtherActive -= productActive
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
	newKey, newCSR, err := verifyRecordedBootstrapCustody(ctx, e, b, s, next, saved, current, "kubernetes/service-credential-secrets-renewal-"+review, "renew-"+review[:12]+"/bootstrap.crt", a.prior != nil)
	if err != nil || newKey != key || newCSR != csr {
		return bad()
	}
	if a.prior != nil {
		a.recovery.StaleRenewal = &saved
	}
	r.renewal = a
	if r.products != nil {
		return r.restoreProductSession(ctx, cfg, runtime, s, productActive)
	}
	return s, r.check(ctx, e)
}

// Re-read the intermediate row under the write fence and before cleanup.
// Only the independently verified product session may count as active.
func (a *applicationSessionRenewal) verifyFactory(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime, registered, active bool) error {
	f := a.prior
	if f == nil {
		return nil
	}
	current, _, err := readManagedSessionState(ctx, cfg, runtime, f.State.Session)
	if err != nil {
		return err
	}
	if active {
		current.OtherActive--
	}
	if !slices.Equal(current.Installed, []string{factoryACKSubject}) {
		return sessionBlock("acks", "Factory Enroll ACK changed")
	}
	if registered && current.Status != "expired" || !partialSessionOriginalStatePreserved(f.State, current, time.Now().UTC()) {
		return sessionBlock("identity", "Factory session changed after qualification")
	}
	if registered {
		return nil
	}
	r := &a.recovery
	s := r.Ceremony
	s.BootstrapSessionID, s.BootstrapCredentialSecret = f.Intent.SessionID, "service-bootstrap-"+f.Intent.SessionID
	s.CredentialUIDs, s.CleanupBinding = r.StaleRenewal.UIDs, r.StaleRenewal.Cleanup
	key, csr, err := verifyRecordedBootstrapCustody(ctx, runtime.Execution, runtime.Backend, s, f.Intent, *r.StaleRenewal, current, "kubernetes/service-credential-secrets-renewal-"+f.Review, "renew-"+f.Review[:12]+"/bootstrap.crt", true)
	if err != nil || key != r.OriginalKeySHA || csr != r.OriginalCSRSHA {
		return sessionBlock("identity", "Factory credential, original key or CSR changed")
	}
	return nil
}
