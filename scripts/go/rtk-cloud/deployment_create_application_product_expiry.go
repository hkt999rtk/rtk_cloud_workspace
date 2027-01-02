package main

import (
	"context"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// A product's enrollment receipt never moves to the ACK successor.
type expiredProductSession struct {
	Birth    applicationProductBinding
	Intent   createServiceSessionIntent
	State    managedSessionState
	Observed createServiceSessionObserved
}

func (a *applicationSessionRenewal) productExpired(s environmentCreateServiceCeremony, saved, current managedSessionState, active int, now time.Time) (bool, error) {
	i := a.recovery.RenewedIntent
	bad := func() (bool, error) {
		return false, sessionBlock("identity", "product authorization differs from its recorded identity, expiry or active-session count")
	}
	if a.prior == nil || saved.Status != "active" || saved.OtherActive != 0 || saved.Session != i.SessionID || saved.Issuer != i.IssuerID || saved.Root != i.RootSHA || !slices.Equal(saved.Subjects, i.Subjects) ||
		s.BootstrapSessionID != i.SessionID || s.Intermediate.ID != i.IssuerID || s.Root.RootFingerprint != i.RootSHA || !slices.Equal(i.Subjects, a.pending) ||
		current.Fingerprint != saved.Fingerprint || current.Fingerprint == a.prior.State.Fingerprint || current.Fingerprint == a.source.Fingerprint || !current.Expires.Equal(saved.Expires) {
		return bad()
	}
	if len(current.Installed) != 0 || len(saved.Installed) != 0 {
		return false, sessionBlock("acks", "product authorization requires exactly five pending installations")
	}
	if active == 1 && issuerEnrollmentSessionUsable(i, current, now) {
		return false, nil
	}
	if active == 0 && issuerEnrollmentSessionExpired(i, current, now) {
		return true, nil
	}
	if active == 1 && issuerEnrollmentSessionExpired(i, current, now) {
		return false, sessionBlock("expired", "product authorization expired during observation")
	}
	return bad()
}

func (p *expiredProductSession) review(clients string) string {
	return deploymentplan.Digest([]any{"application-product-ack-renewal-v1", p.Birth, p.Intent, p.State.Fingerprint, p.State.Expires, p.Observed, clients})
}

// Recheck the unused third session under the write fence and after registration.
// Registration may change only its elapsed active status to expired.
func (a *applicationSessionRenewal) verifyExpiredProduct(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime, registered, active bool) error {
	if err := a.verifyExpiredGrant(ctx, cfg, runtime, a.expiredForward, registered, active); err != nil {
		return err
	}
	if err := a.verifyExpiredGrant(ctx, cfg, runtime, a.expiredACK, registered, active); err != nil {
		return err
	}
	return a.verifyExpiredGrant(ctx, cfg, runtime, a.expiredProduct, registered, active)
}
func (a *applicationSessionRenewal) verifyExpiredGrant(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime, p *expiredProductSession, registered, active bool) error {
	if p == nil {
		return nil
	}
	current, _, err := readManagedSessionState(ctx, cfg, runtime, p.Intent.SessionID)
	if err != nil {
		return err
	}
	if active {
		current.OtherActive--
	}
	if len(current.Installed) != 0 {
		return sessionBlock("acks", "expired product session acquired an ACK")
	}
	if registered && current.Status != "expired" || !partialSessionOriginalStatePreserved(p.State, current, time.Now().UTC()) {
		return sessionBlock("identity", "expired product authorization changed")
	}
	if registered {
		return nil
	}
	s := a.recovery.Ceremony
	s.BootstrapSessionID, s.BootstrapCredentialSecret = p.Intent.SessionID, "service-bootstrap-"+p.Intent.SessionID
	s.CredentialUIDs, s.CleanupBinding = p.Observed.UIDs, p.Observed.Cleanup
	key, csr, err := verifyRecordedBootstrapCustody(ctx, runtime.Execution, runtime.Backend, s, p.Intent, p.Observed, current, "kubernetes/service-credential-secrets-renewal-"+p.Birth.Review, "renew-"+p.Birth.Review[:12]+"/bootstrap.crt", true)
	if err != nil || key != a.recovery.OriginalKeySHA || csr != a.recovery.OriginalCSRSHA {
		return sessionBlock("identity", "expired product custody, key or CSR changed")
	}
	return nil
}

// The interrupted workload permits one signing attempt. A failed Job must
// remain available for diagnosis, without an automatic retry.
func singleApplicationSigningJob(job deploymentplan.Object) bool {
	spec := deploymentplan.Map(job["spec"])
	if job["kind"] != "Job" || deploymentplan.Digest(spec["backoffLimit"]) != deploymentplan.Digest(0) || environmentPKIPod(job)["restartPolicy"] != "Never" {
		return false
	}
	for _, field := range []string{"parallelism", "completions"} {
		if n, ok := spec[field]; ok && deploymentplan.Digest(n) != deploymentplan.Digest(1) {
			return false
		}
	}
	return true
}

func (r *createApplicationResume) checkProductCandidate(e *environmentCreateExecution, s *environmentCreateServiceCeremony) error {
	a, h := r.renewal, r.products
	p, b := a.expiredProduct, &a.recovery
	bad := func() error {
		return sessionBlock("identity", "product ACK successor differs from the admitted checkpoint")
	}
	if h == nil || s == nil || p == nil || r.ackSession != nil || r.records == nil || r.records.installed == nil || len(r.records.installed.Outputs) != 5 ||
		deploymentplan.Digest(*s) != deploymentplan.Digest(r.records.installed.Ceremony) || s.BootstrapSessionID != h.session ||
		p.Birth.SessionID != h.session || p.Birth.Review != h.review || p.Birth.PlanSHA256 != r.records.readerSHA || a.mount.ReaderUID != p.Birth.ReaderUID {
		return bad()
	}
	if h.interrupted {
		if a.expiredACK == nil || r.workload == nil || r.recordedACK == nil || a.expiredACK.Birth.Review != h.ackReview || h.ackReview != p.review(r.allClients) {
			return bad()
		}
		p = a.expiredACK
		if h.registrationRetry {
			f := a.expiredForward
			if !r.workload.forwardElapsed || h.registrationReview != "" || f == nil || p.review(r.allClients) != h.forwardReview || f.Birth.Review != h.forwardReview || f.Intent.SessionID != sessionRenewalUUID(e.Journal.PlanSHA256, h.forwardReview, p.Intent.SessionID) || !issuerEnrollmentSessionExpired(f.Intent, f.State, time.Now().UTC()) || len(f.State.Installed) != 0 {
				return bad()
			}
			p = f
		}
		if p.Intent.SessionID != r.recordedACK.Intent.SessionID {
			return bad()
		}
	}
	if b.Review != p.review(r.allClients) || b.Candidate == nil || len(b.Candidate.Resources) != 1 ||
		b.Candidate.Environment != e.Journal.Environment || b.Candidate.Stack != e.Journal.Stack || a.failed != nil {
		return bad()
	}
	expected := p.Intent
	expected.SessionID = sessionRenewalUUID(e.Journal.PlanSHA256, b.Review, p.Intent.SessionID)
	job := b.Candidate.Resources[0]
	if h.interrupted && !singleApplicationSigningJob(job.Desired) {
		return bad()
	}
	if deploymentplan.Digest(expected) != deploymentplan.Digest(b.RenewedIntent) || job.Action != "create" || job.ID != "Job/"+e.Journal.Stack+"-video-cloud/pki-bootstrap-renew-"+b.Review[:12] || len(a.pending) != 5 || !slices.Equal(expected.Subjects, a.pending) {
		return bad()
	}
	containers := certIssuerObjectList(environmentPKIPod(job.Desired)["containers"])
	if len(containers) != 1 {
		return bad()
	}
	c := deploymentplan.Map(containers[0])
	if mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") != expected.SessionID || mqttFoundationEnv(c, "PKI_BOOTSTRAP_SUBJECTS") != strings.Join(a.pending, ",") {
		return bad()
	}
	return nil
}

// Only deployment can consume the exact one-use proof. A failed handoff
// must never fall through to bootstrap, enrollment or TLS creation.
func resumeApplicationProducts(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, e *environmentCreateExecution, rt *environmentCreateBootstrapRuntime, apply environmentCreateBootstrapApply) (bool, error) {
	if e == nil || rt == nil {
		return false, productHistoryError("missing execution")
	}
	r := rt.applicationResume
	if r == nil || r.renewal == nil || r.renewal.expiredProduct == nil {
		return consumeApplicationProducts(ctx, e, *rt)
	}
	h := applicationProductCheckpoint(e.Journal)
	if h == nil || r.products == nil || *h != *r.products || rt.Execution != e || rt.ExecutionSHA256 != e.Journal.PlanSHA256 || e.Journal.Environment != cfg.Environment || plan == nil || plan.Environment != cfg.Environment || apply == nil || r.check(ctx, e) != nil {
		return false, sessionBlock("identity", "product ACK execution lost its original journal")
	}
	ctx = withEnvironmentCreateBootstrapRuntime(ctx, *rt)
	if h.ackReview != "" && !r.needsACKGrant() {
		return r.resumeRecordedACK(ctx, cfg, plan, rt)
	}
	if err := r.checkProductCandidate(e, rt.ServiceCeremony); err != nil {
		return false, err
	}
	a := r.renewal
	if a.recovery.Candidate.ReleaseSHA256 != deploymentplan.Digest(plan.Release) || a.recovery.Candidate.ConfigurationSHA256 != plan.ConfigurationSHA256 {
		return false, sessionBlock("identity", "product ACK candidate belongs to another Release or configuration")
	}
	if h.interrupted {
		live, err := rt.Backend.Inventory(ctx, plan.Stack)
		if err != nil {
			return false, err
		}
		w := r.workload
		var stages []completedRecordedSuccessorStage
		if h.registrationRetry {
			stages, err = workloadGrantStages(e, h.forwardReview)
			if err != nil {
				return false, err
			}
			if err := r.verifyRegistrationProjection(); err != nil {
				return false, err
			}
			if err := w.Registration.checkListener(ctx, plan.Stack, rt.Backend.Read); err != nil {
				return false, err
			}
			stages = append(stages, *w.Forward)
		}
		if err = checkApplicationWorkloadOwners(ctx, w.Plan, w.Journal, live, rt.Backend.Read, stages...); err != nil {
			return false, err
		}
	}
	next, err := a.activate(ctx, cfg, plan.Bootstrap, *rt, apply)
	if err != nil {
		return false, err
	}
	if err = r.handoffProductACK(ctx, cfg, *rt, next, apply); err != nil {
		return false, err
	}
	r.ackSession = &next
	rt.ServiceCeremony = &next
	return true, r.check(ctx, e)
}

func productACKStage(a *applicationSessionRenewal) string {
	return "application-product-ack-cleanup-" + a.recovery.Review
}

func (r *createApplicationResume) handoffProductACK(ctx context.Context, cfg deploymentConfig, rt environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, apply environmentCreateBootstrapApply) error {
	defs, err := r.productACKDefinitions(ctx, cfg, rt, s)
	if err != nil {
		return err
	}
	e, a := rt.Execution, r.renewal
	stage := productACKStage(a)
	if err = apply(ctx, stage, defs); err != nil {
		return err
	}
	if _, err = verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, rt.Backend, "kubernetes/"+stage); err != nil {
		return err
	}
	return a.verifyPair(ctx, cfg, rt, s, false)
}

func (a *applicationSessionRenewal) ackReader(e *environmentCreateExecution, s environmentCreateServiceCeremony) (*applicationProductBinding, error) {
	b := &applicationProductBinding{SessionID: a.recovery.RenewedIntent.SessionID, Review: a.recovery.Review, ReaderUID: a.expiredProduct.Birth.ReaderUID}
	plan, j, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+b.stage())
	if err != nil {
		return nil, err
	}
	b.PlanSHA256 = plan.SHA256()
	return b, verifyApplicationReader(b, s, plan, j)
}

// Workload ACKs and finalization use the new session only after the controller
// has accepted its cleanup binding. Never rewrite installed.json or its outputs.
func workloadProductSession(ctx context.Context, store secretStore, e *environmentCreateExecution, l *createNormalTailProductLifecycle) (*environmentProductIdentitySession, error) {
	installed, err := readEffectiveFreshProductInstalled(store, e, l)
	if err != nil {
		return nil, err
	}
	rt, _ := ctx.Value(environmentCreateBootstrapRuntimeKey{}).(environmentCreateBootstrapRuntime)
	r := rt.applicationResume
	if r == nil || r.ackSession == nil {
		return installed, nil
	}
	if rt.Execution != e || r.check(ctx, e) != nil || r.products == nil || r.renewal == nil || r.renewal.expiredProduct == nil || l.FreshResume != nil || r.products.scope != productIdentityScope(l) || r.records == nil || deploymentplan.Digest(installed) != deploymentplan.Digest(r.records.installed) || installed.Ceremony.BootstrapSessionID != r.products.session || r.ackSession.BootstrapSessionID != r.renewal.recovery.RenewedIntent.SessionID {
		return nil, sessionBlock("identity", "product ACK session lost its original enrollment")
	}
	if _, err := r.renewal.ackReader(e, *r.ackSession); err != nil {
		return nil, err
	}
	effective := *installed
	effective.Ceremony = *r.ackSession
	if effective.EnrollmentSessionID == "" {
		effective.EnrollmentSessionID = installed.Ceremony.BootstrapSessionID
	}
	return &effective, nil
}

func (r *createApplicationResume) productACKDefinitions(ctx context.Context, cfg deploymentConfig, rt environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony) ([]deploymentplan.Definition, error) {
	e, a := rt.Execution, r.renewal
	p := a.expiredProduct
	old := p.Observed.Cleanup
	if s.CleanupBinding.NamespaceUID != old.NamespaceUID || s.CleanupBinding.KubernetesCA != old.KubernetesCA || s.CleanupBinding.PolicySHA256 != old.PolicySHA256 || s.CleanupBinding.SessionID != s.BootstrapSessionID || s.CleanupBinding.SecretUID != s.CredentialUIDs[s.BootstrapCredentialNamespace] || s.CleanupBinding.ConfigMapName != "pki-bootstrap-cleanup-binding-"+s.BootstrapSessionID[:12] {
		return nil, sessionBlock("identity", "product ACK cleanup trust changed")
	}
	if _, err := a.ackReader(e, s); err != nil {
		return nil, err
	}
	core, err := currentEnvironmentCreateAccountRegistrationCore(ctx, cfg, rt, nil)
	if err != nil {
		return nil, err
	}
	owners := map[string]string{}
	var controller deploymentplan.Object
	for _, d := range core {
		id := deploymentplan.ID(d.Object)
		owners[id] = deploymentplan.String(deploymentplan.Map(d.Object["metadata"])["uid"])
		if id == "Deployment/"+e.Journal.Stack+"-video-cloud/pki-controller" {
			controller = deploymentplan.Clone(d.Object)
		}
	}
	if controller == nil {
		return nil, productHistoryError("missing original Controller")
	}
	defs, err := applyEnvironmentBootstrapCleanup(map[string]string{"CLOUD_ENV_NAME": cfg.Environment, "CLOUD_STACK_NAME": e.Journal.Stack}, controller, s.CleanupBinding)
	if err != nil {
		return nil, err
	}
	var deps []string
	for i := range defs {
		// RBAC Role and RoleBinding templates can share metadata. Bind each UID
		// on its own copy so one owner cannot overwrite another.
		d := &defs[i]
		d.Object = deploymentplan.Clone(d.Object)
		id := deploymentplan.ID(d.Object)
		if d.Object["kind"] != "ConfigMap" {
			if !environmentBootstrapOwnerUUID.MatchString(owners[id]) {
				return nil, productHistoryError("cleanup authority owner changed")
			}
			deploymentplan.Map(d.Object["metadata"])["uid"] = owners[id]
		} else if existing, err := rt.Backend.Read(ctx, id); err != nil || existing != nil {
			return nil, productHistoryError("ACK cleanup binding already exists or is unreadable")
		}
		deps = append(deps, id)
	}
	defs = append(defs, deploymentplan.Definition{Object: controller, Phase: "workload", Dependencies: deps})
	return defs, nil
}
