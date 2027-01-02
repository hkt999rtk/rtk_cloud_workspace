package main

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The application path does not own a legacy second-session program. Preserve
// its own accepted renewal child in the product digest, independently of that
// program. Pre-existing programs keep their original bytes and digest.
type applicationProductBinding struct {
	SessionID, Review, PlanSHA256, ReaderUID string
}

func (b applicationProductBinding) stage() string {
	return "service-custody-reader-renewal-" + b.Review
}

func productHistoryError(why string) error {
	return environmentCreateBootstrapBlocker("application product continuation: " + why)
}

// Read only the signed program's source prefix. No newest-file or live-UID
// fallback. A later session cannot become the birth owner of an older plan.
func applicationProductBirth(j environmentCreateJournal, s environmentCreateServiceCeremony, pin *applicationProductBinding) (*applicationProductBinding, error) {
	var found *applicationProductBinding
	const prefix = "kubernetes/service-custody-reader-renewal-"
	for i, x := range j.Entries {
		if x.Key == "product-identities/fresh" {
			break
		}
		if !strings.HasPrefix(x.Key, prefix) {
			continue
		}
		review := strings.TrimPrefix(x.Key, prefix)
		if !environmentPreflightDigest.MatchString(review) || i == 0 || i+1 >= len(j.Entries) {
			return nil, productHistoryError("invalid custody stage")
		}
		prev, next := j.Entries[i-1], j.Entries[i+1]
		name := applicationRenewalPrefix + review
		if (prev.Key != "kubernetes/"+name && prev.Key != "kubernetes/"+name+"-rwo") || next.Key != "kubernetes/service-credential-secrets-renewal-"+review || x.Phase != "service-custody-reader-renewal-"+review || prev.State != "completed" || x.State != "completed" || next.State != "completed" {
			return nil, productHistoryError("incomplete credential publication")
		}
		receipt := jsonRawObject(x.Receipt)
		id := "Deployment/" + j.Stack + "-video-cloud/" + s.CustodyReader
		uid := deploymentplan.String(deploymentplan.Map(receipt["owners"])[id])
		plan := deploymentplan.String(receipt["plan_sha256"])
		if !environmentBootstrapOwnerUUID.MatchString(uid) || !environmentPreflightDigest.MatchString(plan) || found != nil && uid != found.ReaderUID {
			return nil, productHistoryError("custody owner or plan changed")
		}
		found = &applicationProductBinding{s.BootstrapSessionID, review, plan, uid}
	}
	if pin != nil && (found == nil || *found != *pin) {
		return nil, productHistoryError("saved session or custody receipt changed")
	}
	return found, nil
}

func verifyApplicationReader(b *applicationProductBinding, s environmentCreateServiceCeremony, p *deploymentplan.Plan, j deploymentplan.Journal) error {
	if p == nil || b == nil || p.SHA256() != b.PlanSHA256 || len(p.Resources) != 1 || !j.Accepted || b.SessionID != s.BootstrapSessionID || !environmentBootstrapOwnerUUID.MatchString(b.SessionID) {
		return productHistoryError("reader plan changed")
	}
	x := p.Resources[0]
	c := managedNamedField(environmentPKIPod(x.Desired)["containers"], "custody")
	if s.BootstrapCredentialNamespace != p.Stack+"-video-cloud" || mqttFoundationEnv(c, "PKI_ENVIRONMENT") != p.Environment || x.ID != "Deployment/"+s.BootstrapCredentialNamespace+"/"+s.CustodyReader || x.Action == "retire" || j.Owners[x.ID] != b.ReaderUID || mqttFoundationEnv(c, "PKI_BOOTSTRAP_SESSION_ID") != s.BootstrapSessionID {
		return productHistoryError("reader UID or session changed")
	}
	return nil
}

func bindApplicationProductReader(e *environmentCreateExecution, s environmentCreateServiceCeremony, a *applicationSessionRenewal) (*applicationProductBinding, error) {
	if a == nil {
		return nil, nil
	}
	b, err := applicationProductBirth(e.Journal, s, nil)
	if err != nil || b == nil || b.Review != a.recovery.Review || b.SessionID != a.recovery.RenewedIntent.SessionID || !slices.Equal(a.pending, a.recovery.RenewedIntent.Subjects) {
		return nil, productHistoryError("missing approved application session")
	}
	p, j, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+b.stage())
	if err != nil {
		return nil, err
	}
	return b, verifyApplicationReader(b, s, p, j)
}

// Identify a fully committed boundary, never a count alone. The application
// route authenticates the preceding failed Job and its successful RWO child.
type applicationProducts struct {
	routing, review, session, scope              string
	ackReview, forwardReview, registrationReview string
	registrationRetry                            bool
	cleanupDone                                  bool
	interrupted                                  bool
	originCount                                  int
}

func completedApplicationProducts(j environmentCreateJournal) *applicationProducts {
	if !j.CompletedAt.IsZero() || !environmentPreflightDigest.MatchString(j.PlanSHA256) || !supportsPKIMaintenance(j.Environment) || j.Stack != "video-cloud-"+j.Environment {
		return nil
	}
	seen := map[string]bool{}
	start := -1
	for i, x := range j.Entries {
		if x.Key == "" || seen[x.Key] || x.State != "completed" || x.StartedAt.IsZero() || x.CompletedAt.Before(x.StartedAt) || len(x.Receipt) == 0 || !environmentPreflightDigest.MatchString(x.IntentSHA256) {
			return nil
		}
		seen[x.Key] = true
		if x.Key == "native-app-routing-profile-proof" {
			start = i + 1
		}
	}
	if start < 1 || len(j.Entries)-start < 10 {
		return nil
	}
	prefix := j
	prefix.Entries = j.Entries[:start]
	routing := applicationRoutingReview(prefix)
	if routing == "" {
		return nil
	}
	t := j.Entries[start:]
	review := strings.TrimPrefix(t[2].Phase, applicationRenewalPrefix)
	sid := strings.TrimPrefix(t[0].Key, "openbao-policy-rtk-"+j.Environment+"-service-bootstrap-")
	scope := deploymentplan.String(jsonRawObject(t[9].Receipt)["program_sha256"])
	if !environmentBootstrapOwnerUUID.MatchString(sid) || !environmentPreflightDigest.MatchString(review) || review == routing || !environmentPreflightDigest.MatchString(scope) {
		return nil
	}
	short := "kubernetes/product-identities-" + scope[:12] + "-"
	keys := applicationGrantKeys(j, start, sid, review)
	if keys == nil {
		return nil
	}
	keys = append(keys, "kubernetes/"+openBaoPublicCRLStage, "kubernetes/managed-complete-issuer", "product-identities/fresh", short+"enrollment-network")
	for _, role := range []string{"mqtt", "ota", "shadow", "video-storage", "webrtc"} {
		keys = append(keys, short+"enroll-"+role, "product-identities-"+scope+"-observe-"+role, "product-identities-"+scope+"-approve-"+role)
	}
	retire := "retire-pki-export-account-manager-" + j.PlanSHA256[:12]
	keys = append(keys, "kubernetes/fresh-product-enrollment-closed", "kubernetes/server-custody-account-manager", "server-export-account-manager", retire, "kubernetes/"+retire, "kubernetes/account-manager-registration", environmentCreateIngressAdmissionEntry, "kubernetes/ingress-admission-identity", "kubernetes/ingress-controller", "public-tls/certificate", "kubernetes/public-tls")

	h := &applicationProducts{routing: routing, review: review, session: sid, scope: scope, originCount: start}
	if len(t) == len(keys)+7 || len(t) == len(keys)+8 {
		offset := len(keys)
		ack := strings.TrimPrefix(t[offset+2].Phase, applicationRenewalPrefix)
		if !environmentPreflightDigest.MatchString(ack) || ack == review || ack == routing {
			return nil
		}
		id := sessionRenewalUUID(j.PlanSHA256, ack, sid)
		grant := applicationGrantKeys(j, start+offset, id, ack)
		if grant == nil {
			return nil
		}
		keys = append(keys, grant...)
		h.ackReview = ack
		if len(t) == len(keys)+1 {
			receipt := jsonRawObject(t[len(keys)].Receipt)
			if !environmentPreflightDigest.MatchString(deploymentplan.String(receipt["plan_sha256"])) || len(deploymentplan.Map(receipt["owners"])) == 0 {
				return nil
			}
			keys = append(keys, "kubernetes/application-product-ack-cleanup-"+ack)
			h.cleanupDone = true
		}
	}
	if len(keys) != len(t) {
		return nil
	}
	for i, k := range keys {
		if t[i].Key != k || strings.HasPrefix(k, "kubernetes/") && t[i].Phase != strings.TrimPrefix(k, "kubernetes/") {
			return nil
		}
	}
	return h
}

// Both grants use the same seven ordered receipts. Evaluate Controller
// policies at the grant's own boundary, before later policies were added.
func applicationGrantKeys(j environmentCreateJournal, start int, sid, review string) []string {
	t := j.Entries[start : start+7]
	for _, i := range []int{0, 1, 5, 6} {
		if activeTransportJournalDigest(jsonRawObject(t[i].Receipt)) != t[i].IntentSHA256 {
			return nil
		}
	}
	for _, i := range []int{0, 5} {
		policy, role := jsonRawObject(t[i].Receipt), jsonRawObject(t[i+1].Receipt)
		name := strings.TrimPrefix(t[i].Key, "openbao-policy-")
		account := "pki-service-bootstrap"
		policies := []string{name}
		if i == 5 {
			account = "pki-controller"
			prefix := j
			prefix.Entries = j.Entries[:start+i+1]
			policies = environmentCreateControllerPolicies(environmentCreateBootstrapRuntime{Execution: &environmentCreateExecution{Journal: prefix}})
		}
		want := deploymentplan.Object{"role": account + "-" + j.Environment, "namespace": j.Stack + "-video-cloud", "service_accounts": []string{account}, "policies": policies, "audience": "openbao", "ttl": "15m", "no_default_policy": true}
		if t[i].Phase != "bootstrap" || t[i+1].Phase != "bootstrap" || policy["environment"] != j.Environment || policy["policy"] != name || !environmentPreflightDigest.MatchString(deploymentplan.String(policy["policy_sha256"])) || deploymentplan.Digest(role) != deploymentplan.Digest(want) {
			return nil
		}
	}
	return []string{"openbao-policy-rtk-" + j.Environment + "-service-bootstrap-" + sid, "openbao-role-pki-service-bootstrap-" + j.Environment + "-" + t[1].IntentSHA256[:12],
		"kubernetes/" + applicationRenewalPrefix + review, "kubernetes/service-custody-reader-renewal-" + review, "kubernetes/service-credential-secrets-renewal-" + review,
		"openbao-policy-create-" + sid + "-cleanup-controller", "openbao-role-pki-controller-" + j.Environment + "-" + t[6].IntentSHA256[:12]}
}

// Older application programs did not persist the binding separately. Their
// authenticated source journal already contains the accepted reader child.
func productReaderBinding(e *environmentCreateExecution, l *createNormalTailProductLifecycle, s environmentCreateServiceCeremony) (string, string, error) {
	if f := l.FreshResume; f != nil {
		if l.ApplicationSession != nil || f.CustodyStage != "service-custody-reader-renewal-"+f.SessionReviewSHA256 || !environmentPreflightDigest.MatchString(f.CustodyPlanSHA256) {
			return "", "", productHistoryError("ambiguous or invalid product binding")
		}
		return f.CustodyStage, f.CustodyPlanSHA256, nil
	}
	app := false
	for i, x := range e.Journal.Entries {
		if x.Key == "product-identities/fresh" {
			break
		}
		if x.Key == "native-app-routing-profile-proof" {
			prefix := e.Journal
			prefix.Entries = prefix.Entries[:i+1]
			prefix.CompletedAt = time.Time{}
			app = applicationRoutingReview(prefix) != ""
			break
		}
	}
	if !app && l.ApplicationSession == nil {
		return "service-custody-reader", "", nil
	}
	b, err := applicationProductBirth(e.Journal, s, l.ApplicationSession)
	if err != nil {
		return "", "", err
	}
	if b == nil {
		return "", "", productHistoryError("missing reader receipt")
	}
	p, j, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+b.stage())
	if err != nil {
		return "", "", err
	}
	if err = verifyApplicationReader(b, s, p, j); err != nil {
		return "", "", err
	}
	return b.stage(), b.PlanSHA256, nil
}

func (f *applicationFactorySession) productReview() string {
	return deploymentplan.Digest([]any{"application-product-renewal-v1", f.Review, f.Intent, f.State.Fingerprint, f.State.Expires, f.State.Installed})
}

// Reconstruct an already authorized session without a candidate issuance Job.
func (a *applicationSessionRenewal) inheritProductSession(parent string, h *applicationProducts, next createServiceSessionIntent) error {
	if a == nil || a.prior == nil || h == nil || a.recovery.StaleRenewal == nil || a.prior.Review != h.routing || a.prior.productReview() != h.review {
		return sessionBlock("identity", "product authorization lineage changed")
	}
	if len(a.pending) != 5 || len(a.source.Installed) != 8 || !slices.Equal(a.prior.State.Installed, []string{factoryACKSubject}) {
		return sessionBlock("acks", "product authorization requires eight original ACKs and one Factory ACK")
	}
	expected := a.prior.Intent
	expected.SessionID = sessionRenewalUUID(parent, h.review, expected.SessionID)
	expected.Subjects = slices.Clone(a.pending)
	if h.session != expected.SessionID || deploymentplan.Digest(expected) != deploymentplan.Digest(next) {
		return sessionBlock("identity", "product session intent changed")
	}
	a.recovery.RenewedIntent = next
	a.recovery.Review = h.review
	a.recovery.RenewedCertPath = "/run/pki-bootstrap/renew-" + h.review[:12] + "/bootstrap.crt"
	return nil
}

func (r *createApplicationResume) restoreProductSession(ctx context.Context, cfg deploymentConfig, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, productActive int) (environmentCreateServiceCeremony, error) {
	var empty environmentCreateServiceCeremony
	e, a, h := runtime.Execution, r.renewal, r.products
	base := filepath.Join(e.Store.Root, "deployment/create", e.Journal.PlanSHA256, "bootstrap/service/session-renewal", h.review)
	var next createServiceSessionIntent
	var saved createServiceSessionObserved
	if readExecutionJSON(filepath.Join(base, "intent.json"), &next) != nil || readExecutionJSON(filepath.Join(base, "observed.json"), &saved) != nil ||
		saved.Reader != s.CustodyReader || saved.Cleanup.SessionID != next.SessionID || saved.Cleanup.NamespaceUID != s.CleanupBinding.NamespaceUID ||
		saved.Cleanup.KubernetesCA != s.CleanupBinding.KubernetesCA || saved.Cleanup.PolicySHA256 != s.CleanupBinding.PolicySHA256 || saved.Cleanup.ConfigMapName != "pki-bootstrap-cleanup-binding-"+h.session[:12] || saved.Cleanup.SecretUID != saved.UIDs[s.BootstrapCredentialNamespace] ||
		len(saved.UIDs) != len(next.Namespaces) || validateEnvironmentBootstrapCleanupBinding(&saved.Cleanup, cfg.Environment) != nil {
		return empty, sessionBlock("identity", "recorded product credential owners changed")
	}
	if err := a.inheritProductSession(e.Journal.PlanSHA256, h, next); err != nil {
		return empty, err
	}
	s.BootstrapSessionID, s.BootstrapCredentialSecret = next.SessionID, "service-bootstrap-"+next.SessionID
	s.CredentialUIDs, s.CleanupBinding = saved.UIDs, saved.Cleanup
	current, _, err := readManagedSessionState(ctx, cfg, runtime, next.SessionID)
	if err != nil {
		return empty, err
	}
	var recorded managedSessionState
	if decodeEnvironmentJSON(saved.Session, &recorded) != nil {
		return empty, sessionBlock("identity", "product session observation is unreadable")
	}
	// The fourth session, if present, must account for every other active
	// session seen by the three historical rows. Authenticate it below.
	if h.ackReview != "" {
		if current.Status != "expired" || current.OtherActive != productActive || h.registrationRetry && (r.workload == nil || r.workload.forwardElapsed != (productActive == 0)) {
			return empty, sessionBlock("identity", "product session was not superseded by its recorded ACK grant")
		}
		current.OtherActive = 0
		productActive = 0
	}
	expired, err := a.productExpired(s, recorded, current, productActive, time.Now().UTC())
	if err != nil {
		return empty, err
	}
	if !expired {
		r.productExpires = current.Expires
		if err = a.verifyPair(ctx, cfg, runtime, s, false); err != nil {
			return empty, err
		}
	}
	key, csr, err := verifyRecordedBootstrapCustody(ctx, e, runtime.Backend, s, next, saved, current, "kubernetes/service-credential-secrets-renewal-"+h.review, "renew-"+h.review[:12]+"/bootstrap.crt", expired)
	if err != nil || key != a.recovery.OriginalKeySHA || csr != a.recovery.OriginalCSRSHA {
		return empty, sessionBlock("identity", "product credential, key or CSR changed")
	}
	birth, err := bindApplicationProductReader(e, s, a)
	if err != nil {
		return empty, err
	}
	if expired {
		a.expiredProduct = &expiredProductSession{*birth, next, current, saved}
	}
	if h.ackReview != "" {
		if err := r.restoreProductACK(ctx, cfg, runtime, s, time.Now().UTC()); err != nil {
			return empty, err
		}
	}
	return s, r.check(ctx, e)
}

func (r *createApplicationResume) prepareProducts(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, operator map[string]string, runtime environmentCreateBootstrapRuntime, expected string) error {
	e, b, a := runtime.Execution, runtime.Backend, r.renewal
	s := *runtime.ServiceCeremony
	if a == nil || r.products == nil || r.records == nil || plan.PublicTLS == nil || r.crls == nil || !environmentPreflightDigest.MatchString(r.allClients) || runtime.ServiceSessionRecovery != nil {
		return productHistoryError("incomplete application evidence")
	}
	if runtime.PKIClient == nil || runtime.PKIClient.Execution != nil && runtime.PKIClient.Execution != e {
		return productHistoryError("wrong PKI client owner")
	}
	runtime.PKIClient.Execution = e
	if err := verifyApplicationProductEnrollment(ctx, cfg, e, plan.Bootstrap, runtime, r.intermediates["app"].Reference); err != nil {
		return err
	}
	if err := verifyApplicationPublications(ctx, cfg, plan.Bootstrap, runtime, s, true); err != nil {
		return err
	}
	q, review, err := readSelectedOpenBaoPublicCRL(e.Store, e)
	if err != nil {
		return err
	}
	if q == nil || q.Tool.Image.Reference != plan.Release.Images["LKE_VIDEO_CLOUD_IMAGE"].Reference {
		return openBaoPublicCRLBlock("missing-completed-application-proof")
	}
	// The producer has already completed. Verify the accepted child, live
	// registry and published CRLs. Never submit the old qualification again.
	if err = verifyOpenBaoPublicCRLQualification(ctx, cfg, e.Store, plan, runtime, q, review); err != nil {
		return err
	}
	r.publicCRLReview = review
	if err = verifyCreateAppMTLS(ctx, cfg, runtime); err != nil {
		return err
	}
	l, installed := r.records.lifecycle, r.records.installed
	if err = verifyFreshProductOriginalOutputs(ctx, cfg, runtime, l, installed); err != nil {
		return err
	}
	if _, err = readCompletedEnvironmentAccountServer(ctx, cfg, plan.Bootstrap, runtime, s); err != nil {
		return err
	}
	if err = verifyEnvironmentCreateCompletedIngressAdmission(ctx, cfg, plan.Bootstrap, plan.Release, e.Store, e, b); err != nil {
		return err
	}
	if err = verifyApplicationTLS(ctx, e, plan.PublicTLS); err != nil {
		return err
	}
	live, err := b.Inventory(ctx, plan.Stack)
	if err != nil {
		return err
	}
	// Enrollment belongs to the birth session. Once the Controller has
	// accepted cleanup, only the workload view uses the recorded successor.
	if r.products.cleanupDone {
		if err = r.qualifyRecordedACK(ctx, cfg, plan, runtime, live); err != nil {
			return err
		}
		ctx = r.productWorkloadContext(ctx, runtime)
	}
	bindings, err := observeEnvironmentCreateTargetBindings(ctx, cfg, plan.Release, operator, live)
	if err != nil {
		return err
	}
	if err = r.qualifyProductCRLs(ctx, cfg, plan, runtime, bindings, live); err != nil {
		return err
	}
	if r.products.forwardReview != "" {
		if _, err := compileCreatedEnvironmentTarget(ctx, cfg, plan, e.Store, bindings, e.Journal.PlanSHA256); err != nil {
			return err
		}
	}
	if r.products.cleanupDone && !r.needsACKGrant() {
		return r.authorizeProductWorkload(ctx, runtime, plan, bindings, expected)
	}
	if r.products.ackReview != "" && !r.needsACKGrant() {
		if err = r.qualifyRecordedACK(ctx, cfg, plan, runtime, live); err != nil {
			return err
		}
	} else if a.expiredProduct != nil {
		if err = a.prepare(ctx, cfg, plan, runtime, a.recovery.Ceremony, r.allClients, io.Discard); err != nil {
			return err
		}
		if err = a.recheckPlacement(ctx, cfg, runtime); err != nil {
			return err
		}
		if err = a.qualify(ctx, cfg, plan, runtime, live); err != nil {
			return err
		}
	} else if err = a.verifyPair(ctx, cfg, runtime, s, false); err != nil {
		return err
	}
	return r.authorizeProductWorkload(ctx, runtime, plan, bindings, expected)
}

func (r *createApplicationResume) authorizeProductWorkload(ctx context.Context, runtime environmentCreateBootstrapRuntime, plan *environmentCreatePlan, bindings environmentIdentityBindings, expected string) error {
	e, a := runtime.Execution, r.renewal
	r.proof, a.authorized = "", ""
	if err := r.check(ctx, e); err != nil {
		return err
	}
	session := r.products.session
	if r.products.cleanupDone {
		if r.recordedACK == nil || bindings.ProductIdentities == nil || bindings.ProductIdentities.EnrollmentSessionID != session {
			return productHistoryError("completed cleanup lost the original enrollment")
		}
		session = r.recordedACK.Intent.SessionID
	}
	if !environmentPreflightDigest.MatchString(r.productCRLSHA) || !environmentPreflightDigest.MatchString(r.publicCRLReview) || !environmentPreflightDigest.MatchString(r.routingSHA) || bindings.ProductIdentities == nil || bindings.ProductIdentities.SessionID != session || bindings.ProductIdentities.ScopeSHA256 != r.products.scope || bindings.ProductIdentities.ParentSHA256 != e.Journal.PlanSHA256 || bindings.ProductIdentities.IssuerID != a.recovery.RenewedIntent.IssuerID {
		return productHistoryError("incomplete product identity bindings")
	}
	proof := deploymentplan.Digest([]any{applicationResumeProfile, "workload", e.Journal.PlanSHA256, e.owner, r.prefixSHA, plan, runtime.Custody, r.routingSHA, r.publicCRLReview, r.productCRLSHA, r.crls.digests, r.allClients, a.recovery.RenewedIntent, a.recovery.OriginalKeySHA, a.recovery.OriginalCSRSHA, r.records.readerSHA, r.records.installed, bindings})
	if r.products.ackReview != "" && !r.needsACKGrant() {
		if err := r.checkRecordedACK(e, runtime.ServiceCeremony); err != nil {
			return err
		}
		proof = deploymentplan.Digest([]any{proof, a.expiredProduct, a.recovery.Review, r.recordedACK})
	} else if a.expiredProduct != nil {
		if err := r.checkProductCandidate(e, runtime.ServiceCeremony); err != nil {
			return err
		}
		proof = deploymentplan.Digest([]any{proof, a.expiredProduct, a.recovery.Review, a.mount, a.recovery.Candidate.SHA256()})
	}
	if r.products.interrupted {
		extra, err := r.workloadProof()
		if err != nil {
			return err
		}
		proof = deploymentplan.Digest([]any{proof, extra})
	}
	if expected != "" && proof != expected {
		return productHistoryError("product authorization changed after preflight")
	}
	if r.recordedACK != nil && expected != "" {
		r.recordedACK.qualifiedSHA = r.recordedACK.executionDigest(runtime.Custody)
	}
	r.proof = proof
	a.authorized = expected
	return nil
}

func verifyApplicationTLS(ctx context.Context, e *environmentCreateExecution, p *environmentPublicTLSPlan) error {
	if p == nil || p.Environment != e.Journal.Environment || p.Stack != e.Journal.Stack {
		return productHistoryError("missing or foreign public TLS plan")
	}
	if _, err := environmentPublicTLSOutputContract(p); err != nil {
		return err
	}
	var m environmentPublicTLSMaterial
	var receipt environmentPublicTLSReceipt
	base := publicTLSBase(p)
	if publicTLSReadJSON(e.Store, filepath.Join(base, "material.json"), &m) != nil || publicTLSReadJSON(e.Store, filepath.Join(base, "completed.json"), &receipt) != nil || receipt.PlanSHA256 != deploymentplan.Digest(p) || receipt.MaterialSHA256 != deploymentplan.Digest(m) || p.OwnerUID != "" && p.OwnerUID != receipt.SecretUID {
		return productHistoryError("public TLS receipt changed")
	}
	if err := validateEnvironmentPublicTLSMaterial(p, m, time.Now()); err != nil {
		return err
	}
	uid, err := environmentCreatePublicTLSAcceptedUID(ctx, e.Store, e, publicTLSDefinition(p, m, p.OwnerUID))
	if err != nil {
		return err
	}
	if uid != receipt.SecretUID {
		return productHistoryError("public TLS owner changed")
	}
	return nil
}

// Consume deployment authorization once. Qualification alone cannot skip
// bootstrap. A changed journal must not fall through to fresh creation.
func consumeApplicationProducts(ctx context.Context, e *environmentCreateExecution, runtime environmentCreateBootstrapRuntime) (bool, error) {
	r := runtime.applicationResume
	if e == nil {
		return false, productHistoryError("missing execution")
	}
	h := completedApplicationProducts(e.Journal)
	if h == nil && (r == nil || r.products == nil) {
		return false, nil
	}
	if h == nil || h.ackReview != "" || r == nil || r.products == nil || *r.products != *h || e != runtime.Execution || len(e.Journal.Entries) != r.count ||
		r.renewal == nil || r.renewal.expiredProduct != nil || r.renewal.recovery.Candidate != nil || runtime.ServiceCeremony == nil || runtime.ServiceCeremony.BootstrapSessionID != h.session ||
		r.renewal.recovery.RenewedIntent.SessionID != h.session || r.renewal.recovery.Review != h.review || !environmentPreflightDigest.MatchString(r.proof) || r.renewal.authorized != r.proof {
		return false, productHistoryError("missing workload continuation authority")
	}
	if err := r.check(ctx, e); err != nil {
		return false, err
	}
	r.renewal.authorized = ""
	return true, nil
}

// The later CertIssuer deployment must be the closed form of the accepted
// product enrollment, with the approved App signer and client policy intact.
func verifyApplicationProductEnrollment(ctx context.Context, cfg deploymentConfig, e *environmentCreateExecution, p environmentCreateBootstrapPlan, runtime environmentCreateBootstrapRuntime, reference string) error {
	if err := qualifyCreateAppPKI(cfg, p); err != nil {
		return err
	}
	a := runtime.applicationResume.renewal
	review := a.recovery.Review
	for _, name := range []string{applicationRenewalPrefix + review, "service-custody-reader-renewal-" + review, "service-credential-secrets-renewal-" + review, "managed-complete-issuer", "account-manager-registration", "public-tls"} {
		if _, err := verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, runtime.Backend, "kubernetes/"+name); err != nil {
			return err
		}
	}
	child, err := verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, runtime.Backend, "kubernetes/fresh-product-enrollment-closed")
	if err != nil {
		return err
	}
	expected, err := freshProductEnrollmentClosedDefinitions(e.Store, e, p, *runtime.ServiceCeremony, a)
	if err != nil {
		return err
	}
	expected, err = projectEnvironmentCustodyFrozenRecipe(cfg, p, e.Journal.PlanSHA256, runtime.ServiceCeremony.Root.RootFingerprint, expected, child)
	if err != nil {
		return err
	}
	if child.BindingsSHA256 != environmentCreateStageBindingsSHA("fresh-product-enrollment-closed", expected) {
		return productHistoryError("enrollment closure changed")
	}
	var defs []deploymentplan.Definition
	for _, x := range child.Resources {
		defs = append(defs, deploymentplan.Definition{Object: x.Desired, Phase: x.Phase})
	}
	return validateCreateAppIssuer(p, reference, defs)
}

// A renewed session has a versioned cleanup record. The unversioned record
// is still present and establishes the original namespace and API trust.
func bindApplicationProductCleanup(b *environmentIdentityBindings, live []deploymentplan.Object, s environmentCreateServiceCeremony, owners map[string]string) error {
	namespace := b.Stack + "-video-cloud"
	want := s.CleanupBinding
	bad := func() error {
		return productHistoryError("Controller cleanup differs from the accepted product session")
	}
	if !environmentBootstrapOwnerUUID.MatchString(s.BootstrapSessionID) || s.BootstrapSessionID != want.SessionID || want.ConfigMapName != "pki-bootstrap-cleanup-binding-"+s.BootstrapSessionID[:12] || want.SecretUID != s.CredentialUIDs[namespace] {
		return bad()
	}
	for _, id := range []string{"ConfigMap/" + namespace + "/" + want.ConfigMapName, "Deployment/" + namespace + "/pki-controller"} {
		if b.Owners[id] != owners[id] || !environmentBootstrapOwnerUUID.MatchString(owners[id]) {
			return bad()
		}
	}
	current := *b
	if err := observeEnvironmentCurrentCleanupBinding(&current, live); err != nil {
		return err
	}
	if deploymentplan.Digest(current.BootstrapCleanup) != deploymentplan.Digest(want) {
		return bad()
	}
	b.BootstrapCleanup = current.BootstrapCleanup
	return nil
}

// Keep the scoped review and the full Bootstrap gate on the same evidence.
// No allocated-entry reconciliation, enrollment or inspection Jobs here.
type applicationProductRecords struct {
	lifecycle *createNormalTailProductLifecycle
	installed *environmentProductIdentitySession
	readerSHA string
}

func readApplicationProductRecords(e *environmentCreateExecution, h *applicationProducts, clients []managedSessionClient) (*applicationProductRecords, error) {
	program, err := readFreshProductProgram(e.Store, e)
	if err != nil {
		return nil, err
	}
	l := &program.Lifecycle
	if l.FreshResume != nil || productIdentityScope(l) != h.scope || len(l.Outputs) != 5 {
		return nil, productHistoryError("unexpected product program")
	}
	installed, err := readProductInstalled(e.Store, l)
	if err != nil {
		return nil, err
	}
	s := installed.Ceremony
	reader, sha, err := productReaderBinding(e, l, s)
	if err != nil {
		return nil, err
	}
	if s.BootstrapSessionID != h.session || reader != "service-custody-reader-renewal-"+h.review || sha == "" {
		return nil, productHistoryError("wrong product custody reader")
	}
	for i, product := range l.Outputs {
		role := strings.TrimPrefix(product.Subject, "service:")
		proof, err := readProductIdentityProof(e.Store, l, role)
		if err != nil {
			return nil, err
		}
		key := "product-identities-" + h.scope + "-observe-" + role
		entry := createOpenBaoACKCompletionEntry(e.Journal, key)
		if err = verifyApplicationProductReceipt(l, product, installed.Outputs[i], proof, entry, clients); err != nil {
			return nil, err
		}
	}
	return &applicationProductRecords{l, installed, sha}, nil
}

func verifyApplicationProductReceipt(l *createNormalTailProductLifecycle, p environmentCreateProductIdentity, receipt environmentProductIdentityReceipt, proof environmentProductIdentityProof, entry *environmentCreateJournalEntry, clients []managedSessionClient) error {
	bad := func() error { return productHistoryError("original issuance differs for " + p.Subject) }
	if !l.custodyOnly(p) || !l.validProductOwner(p, receipt) || receipt.Subject != p.Subject || receipt.ResourceID != p.ID || proof.Subject != p.Subject || proof.OwnerUID != receipt.EnrollmentUID || proof.Row.Fingerprint != receipt.CertificateSHA256 || proof.Row.Issuer != p.IssuerID {
		return bad()
	}
	intent := deploymentplan.Object{"product_sha256": deploymentplan.Digest(p), "owner_uid": proof.OwnerUID, "state_sha256": proof.StateSHA256}
	var original environmentProductIdentityProof
	if entry == nil || entry.Phase != "bootstrap" || entry.State != "completed" || entry.IntentSHA256 != activeTransportJournalDigest(intent) || decodeEnvironmentJSON(entry.Receipt, &original) != nil || deploymentplan.Digest(original) != deploymentplan.Digest(proof) {
		return bad()
	}
	found := false
	for _, c := range clients {
		if c.Subject != p.Subject {
			continue
		}
		if found || deploymentplan.Digest(c) != deploymentplan.Digest(proof.Row) {
			return bad()
		}
		found = true
	}
	if !found {
		return bad()
	}
	return nil
}
