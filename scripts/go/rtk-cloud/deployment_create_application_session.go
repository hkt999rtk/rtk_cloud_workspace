package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// This checkpoint is before product enrollment. Factory already has a native
// client, but has not yet acknowledged installation. The other eight clients
// keep their original session and never receive the successor credential.
const factoryACKSubject = "service:factory-enroll"

type applicationSessionRenewal struct {
	expiredProduct *expiredProductSession
	expiredACK     *expiredProductSession
	expiredForward *expiredProductSession
	prior          *applicationFactorySession
	pending        []string
	source         managedSessionState
	recovery       createServiceSessionRecovery
	original       deploymentplan.Definition
	mount          applicationMount
	failed         *applicationFailedJob
	definition     deploymentplan.Definition
	authorized     string
}

func applicationSessionRemainder(cfg deploymentConfig, intent createServiceSessionIntent, observed, state managedSessionState, now time.Time) ([]string, error) {
	bad := func() ([]string, error) {
		return nil, createProviderRecoveryBlock("original product enrollment session expired or changed outside the supported eight-ACK checkpoint")
	}
	core, err := environmentCreateBootstrapSubjects(cfg)
	if err != nil || !issuerEnrollmentSessionExpired(intent, state, now) || observed.Session != intent.SessionID || observed.Issuer != intent.IssuerID || observed.Root != intent.RootSHA || !slices.Equal(observed.Subjects, intent.Subjects) || state.Fingerprint != observed.Fingerprint || !state.Expires.Equal(observed.Expires) || len(intent.Subjects) != len(core)+5 || len(state.Installed) != len(core)-1 || !slices.IsSorted(intent.Subjects) {
		return bad()
	}
	for _, subject := range core {
		if !slices.Contains(intent.Subjects, subject) || slices.Contains(state.Installed, subject) != (subject != factoryACKSubject) {
			return bad()
		}
	}
	var pending []string
	for i, subject := range intent.Subjects {
		if i > 0 && intent.Subjects[i-1] == subject || subject == "service:deployment-bootstrap" {
			return bad()
		}
		if !slices.Contains(state.Installed, subject) {
			pending = append(pending, subject)
		}
	}
	if len(pending) != 6 {
		return bad()
	}
	return pending, nil
}

func (a *applicationSessionRenewal) prepare(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, service environmentCreateServiceCeremony, clients string, out io.Writer) error {
	e, b := runtime.Execution, runtime.Backend
	r := &a.recovery
	r.Ceremony = service
	r.ManagedTransportRecovery = &createManagedTransportRecovery{}
	if err := preparePartialSessionCustody(ctx, cfg, e.Store, e, b, r, a.verifyInventory(clients)); err != nil {
		return err
	}
	// The RWO renewal already pinned the reader. Check its accepted body
	// and keep verifying the original Deployment UID in observeMount.
	reader := "service-custody-reader"
	if a.prior != nil {
		reader += "-renewal-" + a.prior.Review
	}
	for _, stage := range []string{"service-session", reader, "service-credential-secrets"} {
		if _, err := verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, b, "kubernetes/"+stage); err != nil {
			return err
		}
	}
	source, journal, err := acceptedCreateStage(e.Store, e, r.SourceRenewalStage)
	if err != nil {
		return err
	}
	job, ok := managedSessionSourceJob(source, journal)
	if !ok {
		return createProviderRecoveryBlock("original bootstrap Job is missing")
	}
	image, _, err := selectedPartialSeedImage(*plan)
	if err != nil {
		return err
	}
	routingClients := clients
	if a.expiredProduct != nil {
		if runtime.applicationResume == nil || runtime.applicationResume.allClients != clients || !environmentPreflightDigest.MatchString(runtime.applicationResume.clients) {
			return sessionBlock("identity", "product enrollment has no original client inventory")
		}
		routingClients = runtime.applicationResume.clients
	}
	r.Review = a.reviewDigest(e, source, routingClients)
	if err := a.selectSuccessor(e, clients); err != nil {
		return err
	}
	retained := len(a.source.Installed)
	if a.prior != nil {
		retained++
	}
	a.original, err = applicationSessionJob(job.Desired, e.Journal.PlanSHA256, plan.Stack, image, r)
	if err != nil {
		return err
	}
	if err := a.preparePlacement(ctx, cfg, runtime); err != nil {
		return err
	}
	fmt.Fprintf(out, "session=expired retained_acks=%d pending=%d renewal=original-key execution_required=true\n", retained, len(a.pending))
	return e.Check(ctx)
}

func (a *applicationSessionRenewal) selectSuccessor(e *environmentCreateExecution, clients string) error {
	r := &a.recovery
	previous := r.Intent.SessionID
	if f := a.prior; f != nil {
		routing := applicationRoutingReview(e.Journal)
		if a.expiredProduct != nil {
			h := applicationProductCheckpoint(e.Journal)
			if h == nil || h.registrationReview != "" || (h.forwardReview != "") != (a.expiredForward != nil) {
				return sessionBlock("identity", "unexpected recorded ACK grant")
			}
			if h.forwardReview != "" && (!h.registrationRetry || a.expiredACK == nil || h.forwardReview != a.expiredACK.review(clients) || h.forwardReview != a.expiredForward.Birth.Review) {
				return sessionBlock("identity", "interrupted MQTT grant changed")
			}
			if h.interrupted != (a.expiredACK != nil) || h.ackReview != "" && (!h.interrupted || h.ackReview != a.expiredACK.Birth.Review || h.ackReview != a.expiredProduct.review(clients)) || h.review != f.productReview() || h.session != a.expiredProduct.Intent.SessionID {
				return sessionBlock("identity", "original product checkpoint changed")
			}
			routing = h.routing
		}
		if r.Review != f.Review || r.StaleRenewal == nil || f.Review != routing {
			return sessionBlock("identity", "Factory renewal no longer matches the original key, clients or journal")
		}
		previous = f.Intent.SessionID
		r.Review = f.productReview()
		if p := a.expiredProduct; p != nil {
			previous = p.Intent.SessionID
			r.Review = p.review(clients)
			r.StaleSeeds = []createServiceSessionObserved{*r.StaleRenewal, p.Observed}
			for _, ack := range []*expiredProductSession{a.expiredACK, a.expiredForward} {
				if ack == nil {
					continue
				}
				previous = ack.Intent.SessionID
				r.Review = ack.review(clients)
				r.StaleSeeds = append(r.StaleSeeds, ack.Observed)
			}
		}
	}
	r.RenewedIntent.SessionID = sessionRenewalUUID(e.Journal.PlanSHA256, r.Review, previous)
	r.RenewedIntent.Subjects = slices.Clone(a.pending)
	r.RenewedCertPath = "/run/pki-bootstrap/renew-" + r.Review[:12] + "/bootstrap.crt"
	return nil
}

func applicationSessionJob(source deploymentplan.Object, parent, stack string, image environmentReleaseImage, r *createServiceSessionRecovery) (deploymentplan.Definition, error) {
	d, err := managedSessionRenewalDefinition(source, parent, r.Review, r.RenewedIntent.SessionID, image, stack)
	if err != nil {
		return d, err
	}
	c := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(d.Object)["containers"])[0])
	old := deploymentplan.Map(certIssuerObjectList(environmentPKIPod(source)["containers"])[0])
	pod := environmentPKIPod(d.Object)
	volumes, err := environmentPKINamedFields(pod["volumes"])
	if err != nil || pod["serviceAccountName"] != "pki-service-bootstrap" || deploymentplan.Map(volumes["bootstrap-state"]["persistentVolumeClaim"])["claimName"] != r.Intent.Claim || r.Intent.Claim != "pki-service-bootstrap-state" || old["image"] != image.Reference ||
		mqttFoundationEnv(old, "PKI_BOOTSTRAP_ROOT_SHA256") != r.Intent.RootSHA || mqttFoundationEnv(old, "PKI_BOOTSTRAP_ISSUER_ID") != r.Intent.IssuerID || mqttFoundationEnv(old, "PKI_BOOTSTRAP_SUBJECT") != "service:deployment-bootstrap" || mqttFoundationEnv(old, "PKI_BOOTSTRAP_CERT_PATH") != "/run/pki-bootstrap/bootstrap.crt" {
		return deploymentplan.Definition{}, createProviderRecoveryBlock("original bootstrap claim, issuer or image changed")
	}
	original := strings.Split(mqttFoundationEnv(old, "PKI_BOOTSTRAP_SUBJECTS"), ",")
	slices.Sort(original)
	validSubjects := len(r.RenewedIntent.Subjects) == 6 && slices.Contains(r.RenewedIntent.Subjects, factoryACKSubject)
	if r.StaleRenewal != nil {
		validSubjects = slices.Equal(r.RenewedIntent.Subjects, []string{"service:mqtt", "service:ota", "service:shadow", "service:video-storage", "service:webrtc"})
	}
	if mqttFoundationEnv(old, "PKI_BOOTSTRAP_SESSION_ID") != r.Intent.SessionID || !slices.Equal(original, r.Intent.Subjects) || mqttFoundationEnv(c, "PKI_BOOTSTRAP_CERT_PATH") != r.RenewedCertPath || !validSubjects {
		return deploymentplan.Definition{}, createProviderRecoveryBlock("original bootstrap Job does not match the recorded session")
	}
	c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"PKI_BOOTSTRAP_SUBJECTS": strings.Join(r.RenewedIntent.Subjects, ",")}))
	return d, nil
}

func (a *applicationSessionRenewal) qualify(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, live []deploymentplan.Object) error {
	r := &a.recovery
	if a.mount.Node == "" || a.mount.ClaimUID == "" || a.mount.NodeUID == "" || environmentPKIPod(a.definition.Object)["affinity"] == nil {
		return mountBlock("renewal admission requires the verified custody placement")
	}
	child, err := qualifyApplicationResumeStage(ctx, cfg, plan, runtime, a.stage(), []deploymentplan.Definition{a.definition}, live)
	if err != nil {
		return err
	}
	if len(child.Resources) != 1 || child.Resources[0].Action != "create" || child.Resources[0].ID != deploymentplan.ID(a.definition.Object) {
		return createProviderRecoveryBlock("session successor must be one unstarted original-key Job")
	}
	r.Candidate = child
	return nil
}

func (a *applicationSessionRenewal) stage() string {
	name := applicationRenewalPrefix + a.recovery.Review
	if a.failed != nil {
		return name + "-rwo"
	}
	return name
}

// Application enrollment already completed. Only the pending owner should send
// an installation ACK to the new session. Other owners retain the original ID.
func (a *applicationSessionRenewal) routeFactory(defs []deploymentplan.Definition) error {
	count := 0
	for _, d := range defs {
		if d.Object["kind"] != "Deployment" || deploymentplan.Map(d.Object["metadata"])["name"] != "factoryenroll" {
			continue
		}
		for _, raw := range certIssuerObjectList(environmentPKIPod(d.Object)["containers"]) {
			c := deploymentplan.Map(raw)
			if c["name"] != "factoryenroll" {
				continue
			}
			if mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") != a.source.Session {
				return createProviderRecoveryBlock("Factory Enroll original ACK binding changed")
			}
			c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"PKI_BOOTSTRAP_SESSION_ID": a.recovery.RenewedIntent.SessionID}))
			count++
		}
	}
	if count != 1 {
		return createProviderRecoveryBlock("expected one Factory Enroll ACK owner")
	}
	return nil
}

// Keep the existing ACK channel for core owners, separate from CertIssuer's
// temporary enrollment allowlist. Factory already has a client certificate.
func (a *applicationSessionRenewal) routeCore(core []deploymentplan.Definition) error {
	issuers := 0
	for _, d := range core {
		if d.Object["kind"] != "Deployment" {
			continue
		}
		for _, raw := range certIssuerObjectList(environmentPKIPod(d.Object)["containers"]) {
			c := deploymentplan.Map(raw)
			if mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") == a.recovery.RenewedIntent.SessionID {
				c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"PKI_BOOTSTRAP_SESSION_ID": a.source.Session}))
			}
			if c["name"] != "certissuer" {
				continue
			}
			if mqttFoundationEnv(c, "CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SESSION_ID") != a.recovery.RenewedIntent.SessionID || mqttFoundationEnv(c, "CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SUBJECTS") != strings.Join(a.source.Subjects, ",") {
				return createProviderRecoveryBlock("CertIssuer enrollment source changed")
			}
			c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"CERT_ISSUER_SERVICE_CLIENT_BOOTSTRAP_SUBJECTS": strings.Join(a.products(), ",")}))
			issuers++
		}
	}
	if issuers != 1 {
		return createProviderRecoveryBlock("expected one CertIssuer enrollment owner")
	}
	return nil
}

func (a *applicationSessionRenewal) products() []string {
	return slices.DeleteFunc(slices.Clone(a.pending), func(v string) bool { return v == factoryACKSubject })
}

func (a *applicationSessionRenewal) checkOriginal(state managedSessionState, now time.Time, after bool) error {
	// PostgreSQL expires the old row when the successor is registered.
	if after && state.Status != "expired" || !partialSessionOriginalStatePreserved(a.source, state, now) {
		return createProviderRecoveryBlock("original session or its installed subjects changed")
	}
	return nil
}

func (a *applicationSessionRenewal) activate(ctx context.Context, cfg deploymentConfig, p environmentCreateBootstrapPlan, runtime environmentCreateBootstrapRuntime, apply environmentCreateBootstrapApply) (environmentCreateServiceCeremony, error) {
	var empty environmentCreateServiceCeremony
	r, e, app := &a.recovery, runtime.Execution, runtime.applicationResume
	if app == nil || app.renewal != a || app.execute == nil || !environmentPreflightDigest.MatchString(a.authorized) || a.authorized != app.proof || r.Candidate == nil || !slices.Equal(a.pending, r.RenewedIntent.Subjects) || app.check(ctx, e) != nil || len(e.Journal.Entries) != app.count {
		return empty, createProviderRecoveryBlock("session successor requires the exact qualified application checkpoint")
	}
	a.authorized = "" // one execution only, including an uncertain result
	recheck := createServiceSessionRecovery{Ceremony: r.Ceremony, ManagedTransportRecovery: &createManagedTransportRecovery{}}
	clients := app.clients
	if a.expiredProduct != nil {
		clients = app.allClients
	}
	if err := preparePartialSessionCustody(ctx, cfg, e.Store, e, runtime.Backend, &recheck, a.verifyInventory(clients)); err != nil {
		return empty, err
	}
	if recheck.OriginalKeySHA != r.OriginalKeySHA || recheck.OriginalCSRSHA != r.OriginalCSRSHA || deploymentplan.Digest(recheck.Intent) != deploymentplan.Digest(r.Intent) {
		return empty, createProviderRecoveryBlock("original key, CSR or intent changed before session renewal")
	}
	if err := a.recheckPlacement(ctx, cfg, runtime); err != nil {
		return empty, err
	}
	runtime.ServiceSessionRecovery = r
	// Recheck under the Kubernetes child Lease immediately before the one Job write.
	scoped := a.sessionStages(runtime, apply)
	guarded := func(ctx context.Context, name string, defs []deploymentplan.Definition) error {
		if name == a.stage() {
			guard := publicationWriteGuard(func(ctx context.Context, action string, body deploymentplan.Object) error {
				if action != "create" || len(r.Candidate.Resources) != 1 || deploymentplan.Digest(body) != deploymentplan.Digest(r.Candidate.Resources[0].Desired) {
					return renewalBlock("unexpected signing Job mutation")
				}
				if err := app.check(ctx, e); err != nil {
					return err
				}
				return a.recheckPlacement(ctx, cfg, runtime)
			})
			ctx = context.WithValue(ctx, publicationWriteGuardKey{}, guard)
		}
		return scoped(ctx, name, defs)
	}
	next, err := createEnvironmentServiceSession(ctx, cfg, p, e.Store, runtime, r.Ceremony, a.pending, guarded)
	if err != nil {
		return empty, err
	}
	if err := a.verifyPair(ctx, cfg, runtime, next, false); err != nil {
		return empty, err
	}
	return next, app.check(ctx, e)
}

// Only one signed Job is admissible. The production stage writer checks its
// parent Lease and native Job Complete before returning an accepted receipt.
func (a *applicationSessionRenewal) sessionStages(runtime environmentCreateBootstrapRuntime, apply environmentCreateBootstrapApply) environmentCreateBootstrapApply {
	r, e, app := &a.recovery, runtime.Execution, runtime.applicationResume
	expected := []string{a.stage(), renewalStage(runtime, "service-custody-reader"), renewalStage(runtime, "service-credential-secrets")}
	return func(ctx context.Context, name string, defs []deploymentplan.Definition) error {
		if len(expected) == 0 || expected[0] != name || app == nil || app.renewal != a || runtime.ServiceSessionRecovery != r || app.check(ctx, e) != nil {
			return createProviderRecoveryBlock("unexpected or repeated application session mutation")
		}
		expected = expected[1:]
		if name == a.stage() {
			if r.Candidate == nil || len(r.Candidate.Resources) != 1 || len(defs) != 1 || deploymentplan.Digest(defs[0].Object) != deploymentplan.Digest(r.Candidate.Resources[0].Desired) || createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/"+name) != nil {
				return createProviderRecoveryBlock("original-key Job was already started or its input changed")
			}
			if err := app.execute(ctx, name, r.Candidate); err != nil {
				return err
			}
		} else {
			if name == renewalStage(runtime, "service-custody-reader") {
				if len(defs) != 1 || deploymentplan.ID(defs[0].Object) != "Deployment/"+r.Ceremony.BootstrapCredentialNamespace+"/"+r.Ceremony.CustodyReader {
					return createProviderRecoveryBlock("original custody reader changed")
				}
				if err := a.mount.pin(defs[0].Object); err != nil {
					return err
				}
			} else {
				target := r.Ceremony
				target.BootstrapSessionID = r.RenewedIntent.SessionID
				target.BootstrapCredentialSecret = "service-bootstrap-" + target.BootstrapSessionID
				selected, err := partialSessionCredentialDefinitions(defs, target)
				if err != nil || len(selected) != len(defs) {
					return createProviderRecoveryBlock("only the exact successor credentials may be published")
				}
			}
			if err := apply(ctx, name, defs); err != nil {
				return err
			}
		}
		accepted, _, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+name)
		if err != nil || name == a.stage() && accepted.SHA256() != r.Candidate.SHA256() {
			return createProviderRecoveryBlock("application session stage lacks its qualified receipt: " + name)
		}
		if name == a.stage() && a.failed != nil {
			return a.completeForward(ctx, e, app, accepted)
		}
		return app.check(ctx, e)
	}
}

// The full client inventory was authenticated in history. Bind the exact
// native reads used for custody to that proof again before any mutation.
func (a *applicationSessionRenewal) verifyInventory(want string) func(managedSessionState, string) error {
	return func(state managedSessionState, got string) error {
		if !environmentPreflightDigest.MatchString(want) || got != want {
			return createProviderRecoveryBlock("original application client inventory changed before session renewal")
		}
		return a.checkOriginal(state, time.Now().UTC(), false)
	}
}

func (a *applicationSessionRenewal) verifyPair(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, done bool) error {
	old, _, err := readManagedSessionState(ctx, cfg, runtime, a.source.Session)
	if err != nil {
		return err
	}
	current, _, err := readManagedSessionState(ctx, cfg, runtime, a.recovery.RenewedIntent.SessionID)
	if err != nil {
		return err
	}
	var saved createServiceSessionObserved
	var native managedSessionState
	path := filepath.Join(runtime.Execution.Store.Root, "deployment/create", runtime.ExecutionSHA256, "bootstrap/service/session-renewal", a.recovery.Review, "observed.json")
	if readExecutionJSON(path, &saved) != nil || decodeEnvironmentJSON(saved.Session, &native) != nil || saved.Cleanup.SessionID != s.BootstrapSessionID || deploymentplan.Digest(saved.Cleanup) != deploymentplan.Digest(s.CleanupBinding) || deploymentplan.Digest(saved.UIDs) != deploymentplan.Digest(s.CredentialUIDs) || native.Session != current.Session || native.Fingerprint != current.Fingerprint || !native.Expires.Equal(current.Expires) {
		return createProviderRecoveryBlock("successor does not match its observed credential")
	}
	now := time.Now().UTC()
	if err := a.checkPair(s, old, current, now, done); err != nil {
		return err
	}
	active := current.Status == "active" && current.Expires.After(now)
	if err := a.verifyFactory(ctx, cfg, runtime, true, active); err != nil {
		return err
	}
	return a.verifyExpiredProduct(ctx, cfg, runtime, true, active)
}

func (a *applicationSessionRenewal) checkPair(s environmentCreateServiceCeremony, old, current managedSessionState, now time.Time, done bool) error {
	// The original row counts the verified successor as another active session.
	// The successor itself must always report zero competitors.
	if err := a.checkSuccessor(s, current, now, done); err != nil {
		return err
	}
	if current.Status == "active" && current.Expires.After(now) {
		old.OtherActive--
	}
	return a.checkOriginal(old, now, true)
}

func (a *applicationSessionRenewal) checkSuccessor(s environmentCreateServiceCeremony, current managedSessionState, now time.Time, done bool) error {
	bad := func() error {
		return sessionBlock("identity", "successor differs from its exact pending subjects or credential")
	}
	intent := a.recovery.RenewedIntent
	if s.BootstrapSessionID != intent.SessionID || s.Root.RootFingerprint != intent.RootSHA || s.Intermediate.ID != intent.IssuerID || current.OtherActive != 0 || current.Fingerprint == a.source.Fingerprint || a.expiredForward != nil && current.Fingerprint == a.expiredForward.State.Fingerprint || a.expiredACK != nil && current.Fingerprint == a.expiredACK.State.Fingerprint || a.expiredProduct != nil && current.Fingerprint == a.expiredProduct.State.Fingerprint || a.prior != nil && current.Fingerprint == a.prior.State.Fingerprint || !environmentPreflightDigest.MatchString(current.Fingerprint) || !slices.Equal(intent.Subjects, a.pending) || current.Expires.IsZero() {
		return bad()
	}
	if !done && len(current.Installed) == 0 && issuerEnrollmentSessionExpired(intent, current, now) {
		return sessionBlock("expired", "successor authorization expired before installation")
	}
	ack := productSessionInstallations{Session: current.Session, Issuer: current.Issuer, Root: current.Root, Subjects: current.Subjects, Installed: current.Installed, Status: current.Status, Expires: current.Expires}
	complete, err := productInstallationsComplete(ack, s, a.pending, now)
	if err != nil {
		return err
	}
	if done && !complete || !done && (!issuerEnrollmentSessionUsable(intent, current, now) || len(current.Installed) != 0) {
		return bad()
	}
	return nil
}
