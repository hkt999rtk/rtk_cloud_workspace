package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// A recorded grant never authorizes a signing Job. The cleanup child is
// either qualified for its first handoff or verified as already accepted.
type applicationRecordedACK struct {
	Intent       createServiceSessionIntent
	Ceremony     environmentCreateServiceCeremony
	State        managedSessionState
	Mount        applicationMount
	Cleanup      *deploymentplan.Plan
	qualifiedSHA string
}

func (r *createApplicationResume) needsACKGrant() bool {
	h := r.products
	return h != nil && (h.needsGrant() || h.registrationRetry && h.registrationReview == "" && r.renewal != nil && r.renewal.expiredForward != nil)
}

// A GO for an existing product session must cover the whole selected
// execution window. Execution is anchored to qualification, never restarted
// by a later invocation. A prospective grant has no lifetime to borrow.
func (r *createApplicationResume) checkACKWindow(now time.Time) error {
	if r.products == nil {
		return nil
	}
	if r.needsACKGrant() {
		if r.workload == nil || r.renewal == nil || r.renewal.expiredACK == nil || r.recordedACK == nil || r.recordedACK.State.Expires.IsZero() || r.recordedACK.State.Expires.After(now) {
			return sessionBlock("identity", "missing expired workload grant")
		}
		return nil
	}
	expires := r.productExpires
	if r.products.ackReview != "" {
		if r.recordedACK == nil || r.recordedACK.Intent.SessionID == "" || r.recordedACK.Intent.SessionID != r.recordedACK.State.Session {
			return sessionBlock("identity", "recorded ACK authorization is unavailable")
		}
		expires = r.recordedACK.State.Expires
	} else if r.renewal != nil && r.renewal.expiredProduct != nil {
		return nil // Renewal must be separately qualified and executed.
	}
	if expires.IsZero() {
		return sessionBlock("identity", "product ACK expiration is missing")
	}
	if !expires.After(now) {
		return sessionBlock("expired", "product ACK authorization expired before workload installation")
	}
	until := r.ackDeadline
	if until.IsZero() {
		until = now.Add(r.ackWindow)
	}
	if !expires.After(until) {
		return sessionBlock("window", "product ACK authorization expires at "+expires.UTC().Format(time.RFC3339)+" before the deployment window closes at "+until.UTC().Format(time.RFC3339))
	}
	return nil
}

func (g *applicationRecordedACK) executionDigest(custody *environmentCustodyBinding) string {
	return deploymentplan.Digest([]any{g, custody})
}

func (a *applicationSessionRenewal) useRecordedACK(review string, intent createServiceSessionIntent) {
	rec := &a.recovery
	rec.Review, rec.RenewedIntent = review, intent
	rec.RenewedCertPath = "/run/pki-bootstrap/renew-" + review[:12] + "/bootstrap.crt"
	rec.StaleSeeds = []createServiceSessionObserved{*rec.StaleRenewal, a.expiredProduct.Observed}
}

func (r *createApplicationResume) restoreProductACK(ctx context.Context, cfg deploymentConfig, rt environmentCreateBootstrapRuntime, birth environmentCreateServiceCeremony, now time.Time) error {
	h := r.products
	if err := r.restoreACKGrant(ctx, cfg, rt, birth, now, h.ackReview, h.interrupted, false); err != nil {
		return err
	}
	if h.forwardReview == "" {
		return nil
	}
	r.workload.Previous = r.recordedACK
	r.recordedACK = nil
	elapsed := h.registrationRetry && (r.workload.forwardElapsed || h.registrationReview != "")
	if err := r.restoreACKGrant(ctx, cfg, rt, birth, now, h.forwardReview, elapsed, true); err != nil {
		return err
	}
	if h.registrationReview == "" {
		return nil
	}
	r.recordedACK = nil
	return r.restoreACKGrant(ctx, cfg, rt, birth, now, h.registrationReview, false, true)
}

func (r *createApplicationResume) restoreACKGrant(ctx context.Context, cfg deploymentConfig, rt environmentCreateBootstrapRuntime, birth environmentCreateServiceCeremony, now time.Time, review string, expired, successor bool) error {
	// Preserve the birth session for enrollment and cleanup observation.
	// Switch only after the current workload bindings have been validated.
	e, a, h := rt.Execution, *r.renewal, r.products
	p := a.expiredProduct
	if successor {
		p = a.expiredACK
		if review == h.registrationReview {
			p = a.expiredForward
		}
	}
	bad := func() error {
		return sessionBlock("identity", "recorded product ACK grant differs from its original authorization")
	}
	if p == nil || a.recovery.StaleRenewal == nil || p.review(r.allClients) != review || r.records == nil || r.records.readerSHA != a.expiredProduct.Birth.PlanSHA256 {
		return bad()
	}
	dir := filepath.Join(e.Store.Root, "deployment/create", e.Journal.PlanSHA256, "bootstrap/service/session-renewal", review)
	var intent createServiceSessionIntent
	var saved createServiceSessionObserved
	var state managedSessionState
	if readExecutionJSON(filepath.Join(dir, "intent.json"), &intent) != nil || readExecutionJSON(filepath.Join(dir, "observed.json"), &saved) != nil || decodeEnvironmentJSON(saved.Session, &state) != nil {
		return bad()
	}
	expected := p.Intent
	expected.SessionID = sessionRenewalUUID(e.Journal.PlanSHA256, review, p.Intent.SessionID)
	if deploymentplan.Digest(expected) != deploymentplan.Digest(intent) || !slices.Equal(intent.Subjects, a.pending) || len(a.pending) != 5 || saved.Reader != birth.CustodyReader || len(saved.UIDs) != len(intent.Namespaces) || validateEnvironmentBootstrapCleanupBinding(&saved.Cleanup, cfg.Environment) != nil {
		return bad()
	}
	next := birth
	next.BootstrapSessionID, next.BootstrapCredentialSecret = intent.SessionID, "service-bootstrap-"+intent.SessionID
	next.CredentialUIDs, next.CleanupBinding = saved.UIDs, saved.Cleanup
	old := birth.CleanupBinding
	if saved.Cleanup.SessionID != intent.SessionID || saved.Cleanup.NamespaceUID != old.NamespaceUID ||
		saved.Cleanup.KubernetesCA != old.KubernetesCA || saved.Cleanup.PolicySHA256 != old.PolicySHA256 ||
		saved.Cleanup.ConfigMapName != "pki-bootstrap-cleanup-binding-"+intent.SessionID[:12] || saved.Cleanup.SecretUID != saved.UIDs[birth.BootstrapCredentialNamespace] {
		return bad()
	}
	rec := &a.recovery
	a.useRecordedACK(review, intent)
	if successor {
		a.recovery.StaleSeeds = append(a.recovery.StaleSeeds, a.expiredACK.Observed)
		if p == a.expiredForward {
			a.recovery.StaleSeeds = append(a.recovery.StaleSeeds, p.Observed)
		}
	}
	if state.Status != "active" || len(state.Installed) != 0 {
		return bad()
	}
	if expired {
		current, _, err := readManagedSessionState(ctx, cfg, rt, intent.SessionID)
		if err != nil {
			return err
		}
		if err := a.verifyElapsedACK(h, r.workload, review, intent, state, &current, now); err != nil {
			return err
		}
		state = current
	} else {
		if err := a.checkSuccessor(next, state, now, false); err != nil {
			return err
		}
		if err := a.verifyPair(ctx, cfg, rt, next, false); err != nil {
			return err
		}
	}
	for _, name := range []string{a.stage(), "service-custody-reader-renewal-" + review, "service-credential-secrets-renewal-" + review} {
		child, err := verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, rt.Backend, "kubernetes/"+name)
		if err != nil {
			return err
		}
		if name == a.stage() {
			if len(child.Resources) != 1 {
				return bad()
			}
			job := child.Resources[0]
			if job.Action != "create" || job.ID != "Job/"+e.Journal.Stack+"-video-cloud/pki-bootstrap-renew-"+review[:12] {
				return bad()
			}
			cs := certIssuerObjectList(environmentPKIPod(job.Desired)["containers"])
			if len(cs) != 1 {
				return bad()
			}
			c := deploymentplan.Map(cs[0])
			if mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") != intent.SessionID || mqttFoundationEnv(c, "PKI_BOOTSTRAP_SUBJECTS") != strings.Join(a.pending, ",") || mqttFoundationEnv(c, "PKI_BOOTSTRAP_CERT_PATH") != rec.RenewedCertPath {
				return bad()
			}
			entry := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/"+name)
			if entry == nil {
				return bad()
			}
			receipt := jsonRawObject(entry.Receipt)
			uid := deploymentplan.String(deploymentplan.Map(receipt["owners"])[job.ID])
			live, err := rt.Backend.Read(ctx, job.ID)
			if err != nil {
				return err
			}
			if !environmentBootstrapOwnerUUID.MatchString(uid) || deploymentplan.Map(live["metadata"])["uid"] != uid || !serviceSessionJobComplete(live) {
				return bad()
			}
		}
	}
	reader, err := a.ackReader(e, next)
	if err != nil {
		return err
	}
	key, csr, err := verifyRecordedBootstrapCustodyAt(ctx, e, rt.Backend, next, intent, saved, state, "kubernetes/service-credential-secrets-renewal-"+review, "renew-"+review[:12]+"/bootstrap.crt", expired, now)
	if err != nil || key != rec.OriginalKeySHA || csr != rec.OriginalCSRSHA {
		return bad()
	}
	mount, err := a.observeMount(ctx, rt)
	if err != nil {
		return err
	}
	if mount.ReaderUID != p.Birth.ReaderUID {
		return bad()
	}
	g := &applicationRecordedACK{Intent: intent, Ceremony: next, State: state, Mount: mount}
	if h.cleanupDone {
		stage := "kubernetes/" + productACKStage(&a)
		child, _, err := managedTransportPostAcceptedStage(e.Store, e, stage)
		if err != nil {
			return err
		}
		if err = g.acceptCleanup(e.Journal.Stack, child); err != nil {
			return err
		}
		if err = g.verifyCleanup(ctx, e, rt.Backend, stage); err != nil {
			return err
		}
	}
	if expired {
		prior := &expiredProductSession{*reader, intent, state, saved}
		if successor {
			r.renewal.expiredForward = prior
		} else {
			r.renewal.expiredACK = prior
		}
	}
	r.recordedACK = g
	return r.check(ctx, e)
}

// The registry may still label an elapsed grant active until its successor
// registers. Require both observations to agree, including the exact deadline.
func (a *applicationSessionRenewal) verifyElapsedACK(h *applicationProducts, w *applicationWorkloadRecovery, review string, intent createServiceSessionIntent, saved managedSessionState, current *managedSessionState, now time.Time) error {
	bad := func() error {
		return sessionBlock("identity", "recorded ACK history, pending subjects or successor count changed")
	}
	if w == nil || a.prior == nil || a.expiredProduct == nil || saved.Status != "active" || len(saved.Installed) != 0 || len(current.Installed) != 0 || len(intent.Subjects) != 5 || !slices.Equal(intent.Subjects, a.pending) {
		return bad()
	}
	if h.forwardReview != "" {
		expected := 1
		if h.registrationRetry && h.registrationReview == "" && w.forwardElapsed {
			expected = 0
		}
		if current.OtherActive != expected || (review != h.forwardReview || expected != 0) && current.Status != "expired" {
			return bad()
		}
		current.OtherActive = 0
	}
	if !issuerEnrollmentSessionExpired(intent, saved, now) || !issuerEnrollmentSessionExpired(intent, *current, now) || !partialSessionOriginalStatePreserved(saved, *current, now) || current.Fingerprint == a.expiredProduct.State.Fingerprint || current.Fingerprint == a.source.Fingerprint || current.Fingerprint == a.prior.State.Fingerprint || review == h.forwardReview && a.expiredACK != nil && current.Fingerprint == a.expiredACK.State.Fingerprint {
		return bad()
	}
	return nil
}

func (g *applicationRecordedACK) verifyCleanup(ctx context.Context, e *environmentCreateExecution, b deploymentplan.Backend, stage string) error {
	accepted, err := verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, b, stage)
	if err != nil {
		return err
	}
	if g.Cleanup == nil || accepted.SHA256() != g.Cleanup.SHA256() {
		return productHistoryError("Controller cleanup child changed")
	}
	return nil
}

// Validation must observe the completed handoff without consuming GO.
func (r *createApplicationResume) productWorkloadContext(ctx context.Context, rt environmentCreateBootstrapRuntime) context.Context {
	view := *r
	view.ackSession = &r.recordedACK.Ceremony
	rt.applicationResume = &view
	rt.ServiceCeremony = view.ackSession
	return withEnvironmentCreateBootstrapRuntime(ctx, rt)
}

func (r *createApplicationResume) qualifyRecordedACK(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, rt environmentCreateBootstrapRuntime, live []deploymentplan.Object) error {
	if r.recordedACK == nil || r.products == nil || r.renewal == nil || r.renewal.expiredProduct == nil || r.renewal.recovery.StaleRenewal == nil ||
		r.renewal.recovery.Candidate != nil || rt.Execution == nil || rt.Custody == nil || rt.ExecutionSHA256 != rt.Execution.Journal.PlanSHA256 ||
		rt.Custody.Generation != rt.ExecutionSHA256 || rt.applicationResume != r {
		return productHistoryError("missing recorded authorization or original custody generation")
	}
	r.renewal.useRecordedACK(r.products.currentReview(), r.recordedACK.Intent)
	if r.products.forwardReview != "" {
		if r.renewal.expiredACK == nil {
			return productHistoryError("missing previous grant")
		}
		r.renewal.recovery.StaleSeeds = append(r.renewal.recovery.StaleSeeds, r.renewal.expiredACK.Observed)
		if r.products.registrationReview != "" {
			if r.renewal.expiredForward == nil {
				return productHistoryError("missing recorded MQTT grant")
			}
			r.renewal.recovery.StaleSeeds = append(r.renewal.recovery.StaleSeeds, r.renewal.expiredForward.Observed)
		}
	}
	if r.products.cleanupDone {
		child := r.recordedACK.Cleanup
		if child == nil || child.ReleaseSHA256 != deploymentplan.Digest(plan.Release) || child.ConfigurationSHA256 != plan.ConfigurationSHA256 {
			return productHistoryError("completed Controller cleanup belongs to another Release or configuration")
		}
		return r.check(ctx, rt.Execution)
	}
	defs, err := r.productACKDefinitions(ctx, cfg, rt, r.recordedACK.Ceremony)
	if err != nil {
		return err
	}
	child, err := qualifyApplicationResumeStage(ctx, cfg, plan, rt, productACKStage(r.renewal), defs, live)
	if err != nil {
		return err
	}
	return r.recordedACK.acceptCleanup(plan.Stack, child)
}

func (g *applicationRecordedACK) acceptCleanup(stack string, child *deploymentplan.Plan) error {
	// Projection may add existing custody and access dependencies. The only
	// new object is the session-specific binding. Never recreate a missing owner.
	ns := stack + "-video-cloud/"
	allowed := map[string]string{
		"ConfigMap/" + ns + g.Ceremony.CleanupBinding.ConfigMapName: "create",
		"Deployment/" + ns + "pki-controller":                       "update",
		"Role/" + ns + "bootstrap-cleanup":                          "update",
	}
	for _, x := range child.Resources {
		if x.Action == "retain" {
			continue
		}
		if allowed[x.ID] != x.Action {
			return productHistoryError("unexpected ACK handoff action on " + x.ID)
		}
		delete(allowed, x.ID)
	}
	if len(allowed) != 0 {
		return productHistoryError("incomplete Controller cleanup change")
	}
	// Validate the actual session-scoped record, RBAC and Controller mount
	// against the grant, including when the cleanup receipt already exists.
	objects := map[string]deploymentplan.Object{}
	for _, x := range child.Resources {
		objects[x.ID] = x.Desired
	}
	controller := objects["Deployment/"+ns+"pki-controller"]
	if len(certIssuerObjectList(environmentPKIPod(controller)["containers"])) == 0 {
		return productHistoryError("missing cleanup Controller")
	}
	expected := deploymentplan.Clone(controller)
	defs, err := applyEnvironmentBootstrapCleanup(map[string]string{"CLOUD_STACK_NAME": stack, "CLOUD_ENV_NAME": child.Environment}, expected, g.Ceremony.CleanupBinding)
	if err != nil {
		return err
	}
	if !deploymentplan.Matches(expected, controller) {
		return productHistoryError("unexpected Controller cleanup mount")
	}
	for _, d := range defs {
		id := deploymentplan.ID(d.Object)
		if !deploymentplan.Matches(d.Object, objects[id]) {
			return productHistoryError("unexpected cleanup binding on " + id)
		}
	}
	g.Cleanup = child
	return nil
}

func (r *createApplicationResume) checkRecordedACK(e *environmentCreateExecution, birth *environmentCreateServiceCeremony) error {
	a, h, g := r.renewal, r.products, r.recordedACK
	bad := func() error {
		return sessionBlock("identity", "recorded ACK handoff lost its product or cleanup binding")
	}
	if g == nil || h == nil || a == nil || a.expiredProduct == nil || birth == nil || r.ackSession != nil || r.records == nil ||
		r.records.installed == nil || len(r.records.installed.Outputs) != 5 || a.recovery.Candidate != nil || a.failed != nil || g.Cleanup == nil {
		return bad()
	}
	p := a.expiredProduct
	previous := h.session
	if h.forwardReview != "" {
		prior := a.expiredACK
		if prior == nil || r.workload == nil || r.workload.Previous == nil || prior.review(r.allClients) != h.forwardReview || prior.Birth.Review != h.ackReview || prior.Intent.SessionID != sessionRenewalUUID(e.Journal.PlanSHA256, h.ackReview, h.session) || deploymentplan.Digest(r.workload.Previous.Intent) != deploymentplan.Digest(prior.Intent) {
			return bad()
		}
		previous = prior.Intent.SessionID
		if h.registrationReview != "" {
			f := a.expiredForward
			if f == nil || f.review(r.allClients) != h.registrationReview || f.Birth.Review != h.forwardReview || f.Intent.SessionID != sessionRenewalUUID(e.Journal.PlanSHA256, h.forwardReview, previous) {
				return bad()
			}
			previous = f.Intent.SessionID
		}
	}
	if p.review(r.allClients) != h.ackReview || a.recovery.Review != h.currentReview() || p.Birth.Review != h.review || p.Birth.SessionID != h.session || p.Birth.PlanSHA256 != r.records.readerSHA ||
		birth.BootstrapSessionID != h.session || deploymentplan.Digest(*birth) != deploymentplan.Digest(r.records.installed.Ceremony) ||
		g.Ceremony.BootstrapSessionID != sessionRenewalUUID(e.Journal.PlanSHA256, h.currentReview(), previous) ||
		g.Cleanup.Environment != e.Journal.Environment || g.Cleanup.Stack != e.Journal.Stack {
		return bad()
	}
	if deploymentplan.Digest(a.recovery.RenewedIntent) != deploymentplan.Digest(g.Intent) || g.Mount.ReaderUID != p.Birth.ReaderUID {
		return bad()
	}
	return a.checkSuccessor(g.Ceremony, g.State, time.Now().UTC(), false)
}

func (r *createApplicationResume) resumeRecordedACK(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, rt *environmentCreateBootstrapRuntime) (bool, error) {
	a, e := r.renewal, rt.Execution
	if err := r.checkRecordedACK(e, rt.ServiceCeremony); err != nil {
		return false, err
	}
	child := r.recordedACK.Cleanup
	if (!r.products.cleanupDone && r.execute == nil) || rt.Backend.Store != e.Store || rt.Custody == nil || rt.Custody.Generation != rt.ExecutionSHA256 ||
		r.recordedACK.qualifiedSHA != r.recordedACK.executionDigest(rt.Custody) || len(e.Journal.Entries) != r.count ||
		!environmentPreflightDigest.MatchString(r.proof) || a.authorized != r.proof ||
		child.ReleaseSHA256 != deploymentplan.Digest(plan.Release) || child.ConfigurationSHA256 != plan.ConfigurationSHA256 {
		return false, sessionBlock("identity", "recorded ACK handoff requires its exact qualified execution")
	}
	a.authorized = ""
	next := r.recordedACK.Ceremony
	if err := a.verifyPair(ctx, cfg, *rt, next, false); err != nil {
		return false, err
	}
	mount, err := a.observeMount(ctx, *rt)
	if err != nil {
		return false, err
	}
	if mount != r.recordedACK.Mount {
		return false, mountBlock("original ACK custody placement changed")
	}
	stage := productACKStage(a)
	if !r.products.cleanupDone {
		if err := r.execute(ctx, stage, child); err != nil {
			return false, err
		}
	}
	if err := r.recordedACK.verifyCleanup(ctx, e, rt.Backend, "kubernetes/"+stage); err != nil {
		return false, err
	}
	if err := a.verifyPair(ctx, cfg, *rt, next, false); err != nil {
		return false, err
	}
	r.ackSession = &next
	rt.ServiceCeremony = &next
	return true, r.check(ctx, e)
}
