package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const applicationReviewCommand = "check-create-application-resume"
const applicationResumeProfile = "openbao-application-owners"

// Select by the two complete publication transactions, never by journal length.
// An interrupted child must have its own frozen intent before it can resume.
func applicationRecoveryCheckpoint(j environmentCreateJournal) bool {
	return applicationResumeCheckpoint(j) || applicationRoutingReview(j) != "" || applicationProductCheckpoint(j) != nil
}

func applicationResumeCheckpoint(j environmentCreateJournal) bool {
	if len(j.Entries) < 12 || (j.Environment != "dev" && j.Environment != "staging") {
		return false
	}
	if applicationPendingReview(j) != "" {
		j.Entries = j.Entries[:len(j.Entries)-3]
	}
	seen := map[string]bool{}
	for _, x := range j.Entries {
		if seen[x.Key] || x.State != "completed" || x.StartedAt.IsZero() || x.CompletedAt.Before(x.StartedAt) || len(x.Receipt) == 0 || !environmentPreflightDigest.MatchString(x.IntentSHA256) {
			return false
		}
		seen[x.Key] = true
	}
	if seen["kubernetes/managed-application-owners"] || seen["kubernetes/workload"] || seen["product-identities/fresh"] {
		return false
	}
	if seen["kubernetes/application-initial-crls"] {
		last := j.Entries[len(j.Entries)-1]
		if last.Key != "kubernetes/application-initial-crls" || last.Phase != "application-initial-crls" {
			return false
		}
		j.Entries = j.Entries[:len(j.Entries)-1]
	}
	for _, owner := range []string{"video-cloud-api-app-pki", "video-cloud-api-pki"} {
		n := len(j.Entries)
		if n < 6 {
			return false
		}
		x := j.Entries[n-1]
		if x.Phase != "server-secret-"+owner || x.Key != "kubernetes/"+x.Phase || x.StartedAt.Before(j.Entries[n-2].CompletedAt) {
			return false
		}
		j.Entries = j.Entries[:n-1]
		if _, err := exportRetirementStage(j, true); err != nil || j.Entries[n-4].Key != "server-export-"+owner {
			return false
		}
		j.Entries = j.Entries[:n-6]
	}
	return true
}

type applicationResumeExecutor func(context.Context, string, *deploymentplan.Plan) error

type createApplicationResume struct {
	products             *applicationProducts
	workload             *applicationWorkloadRecovery
	recordedACK          *applicationRecordedACK
	productExpires       time.Time
	ackWindow            time.Duration
	ackDeadline          time.Time
	ackSession           *environmentCreateServiceCeremony // execution only, after verified handoff
	allClients           string
	records              *applicationProductRecords
	routed               bool
	routingSHA           string // Exact routing.json bytes verified against the native owners and original receipt.
	publicCRLReview      string
	productCRLSHA        string
	crls                 *applicationCRLs
	renewal              *applicationSessionRenewal
	execute              applicationResumeExecutor
	roots, intermediates map[string]environmentCreateRegisteredIssuer
	prefixSHA            string
	count                int
	stages               []applicationResumeStage
	proof                string
	clients              string
	materials            map[string]string
}
type applicationResumeStage struct {
	name string
	plan *deploymentplan.Plan
}

func (r *createApplicationResume) check(ctx context.Context, e *environmentCreateExecution) error {
	if e == nil || r.count <= 0 || len(e.Journal.Entries) < r.count || deploymentplan.Digest(e.Journal.Entries[:r.count]) != r.prefixSHA {
		return createProviderRecoveryBlock("original application publication receipts changed")
	}
	return e.Check(ctx)
}

func (r *createApplicationResume) apply(ctx context.Context, e *environmentCreateExecution, apply applicationResumeExecutor, activate ...func() error) error {
	if err := r.check(ctx, e); err != nil {
		return err
	}
	if r.products != nil {
		return productHistoryError("bootstrap already completed")
	}
	if r.routed {
		a := r.renewal
		if a == nil {
			return renewalBlock("missing routed session")
		}
		review := a.recovery.Review
		if a.prior != nil {
			review = a.prior.Review
		}
		if len(e.Journal.Entries) != r.count || applicationRoutingReview(e.Journal) != review || !environmentPreflightDigest.MatchString(r.publicCRLReview) || r.renewal.authorized == "" || r.renewal.authorized != r.proof {
			return renewalBlock("recorded application owners require their original session and qualified public CRLs")
		}
		if a.prior != nil {
			if len(activate) != 1 || activate[0] == nil || a.recovery.StaleRenewal == nil || len(a.pending) != 5 || a.recovery.Review == review {
				return renewalBlock("missing product-only renewal qualification")
			}
			if err := activate[0](); err != nil {
				return err
			}
			return r.check(ctx, e)
		}
		r.renewal.authorized = ""
		return nil // Already accepted. Neither enrollment nor owner writes may be replayed.
	}
	if apply == nil || len(e.Journal.Entries) != r.count || !applicationResumeCheckpoint(e.Journal) || len(r.stages) != 2 || r.stages[0].name != "application-initial-crls" || r.stages[1].name != "managed-application-owners" {
		return createProviderRecoveryBlock("application continuation requires its exact original entry point and ordered stages")
	}
	for _, stage := range r.stages {
		if stage.plan == nil || stage.plan.Environment != e.Journal.Environment || stage.plan.Stack != e.Journal.Stack {
			return createProviderRecoveryBlock("qualified application child belongs to another environment")
		}
	}
	if r.renewal != nil {
		if len(activate) != 1 || activate[0] == nil {
			return createProviderRecoveryBlock("missing qualified session activation")
		}
		if err := activate[0](); err != nil {
			return err
		}
		if err := r.check(ctx, e); err != nil {
			return err
		}
	}
	for _, stage := range r.stages {
		if err := apply(ctx, stage.name, stage.plan); err != nil {
			return err
		}
		if err := r.check(ctx, e); err != nil {
			return err
		}
		accepted, _, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+stage.name)
		if err != nil || accepted.SHA256() != stage.plan.SHA256() {
			return createProviderRecoveryBlock("application child acceptance differs from its qualified input: " + stage.name)
		}
	}
	return nil
}

// Scoped review holds the original execution lock, never publishes a GO,
// authenticates a new session, starts a Job or invokes a write adapter.
func reviewCreateApplication(ctx context.Context, cfg deploymentConfig, e *environmentCreateExecution, operator map[string]string, out io.Writer) error {
	if e == nil || e.Journal.Environment != cfg.Environment || e.Check(ctx) != nil || !applicationRecoveryCheckpoint(e.Journal) {
		return createProviderRecoveryBlock("expected the original completed API publication checkpoint")
	}
	return reportApplicationReview(ctx, e, out, func() error {
		parent, err := authenticatedCreateOperatorPlan(e.Store, e)
		if err != nil {
			return err
		}
		if err := validateEnvironmentCreatePlan(cfg, parent, operator); err != nil {
			return err
		}
		b, err := applicationResumeBackend(cfg, e)
		if err != nil {
			return err
		}
		if err := verifyOpenBaoFirstOuterGates(ctx, cfg, e.Store, e, b, operator); err != nil {
			return err
		}
		fmt.Fprintf(out, "provider=retained resources=%d\n", len(parent.Provider.Resources))
		runtime := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: e.Journal.PlanSHA256, Backend: b}
		r := &createApplicationResume{}
		if h := interruptedApplicationWorkload(e.Journal); h != nil {
			if err := r.startWorkloadReview(ctx, cfg, parent, &runtime, h, out); err != nil {
				return err
			}
		}
		if err := r.verifyHistory(ctx, cfg, parent, &runtime, out, r.historyReader(ctx, cfg, parent, &runtime)); err != nil {
			return err
		}
		runtime.applicationResume = r
		if r.workload != nil && r.needsACKGrant() && !r.products.registrationRetry {
			if err := r.renewal.prepare(ctx, cfg, parent, runtime, r.renewal.recovery.Ceremony, r.allClients, out); err != nil {
				return err
			}
			if err := r.renewal.recheckPlacement(ctx, cfg, runtime); err != nil {
				return err
			}
			old := r.recordedACK.Ceremony
			next := old
			next.BootstrapSessionID = r.renewal.recovery.RenewedIntent.SessionID
			projected, err := r.workload.project(r.records.lifecycle, old, next, nil)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "original_key=verified expired_ack=verified unissued=true projection=%s\n", projected.SHA256())
		}
		if r.products != nil && r.products.cleanupDone {
			child := r.recordedACK.Cleanup
			if child == nil || child.ReleaseSHA256 != deploymentplan.Digest(parent.Release) || child.ConfigurationSHA256 != parent.ConfigurationSHA256 {
				return productHistoryError("completed Controller cleanup belongs to another Release or configuration")
			}
			trust, err := b.Read(ctx, "ConfigMap/"+parent.Stack+"-video-cloud/"+productMQTTTrust)
			if err != nil {
				return err
			}
			if r.workload != nil {
				if err := r.reviewProductInitializers(ctx, cfg, parent, runtime, trust); err != nil {
					return err
				}
				if r.products.registrationRetry && r.needsACKGrant() {
					if err := r.reviewElapsedRegistration(ctx, cfg, parent, runtime, operator, out); err != nil {
						return err
					}
				} else if r.products.forwardReview != "" {
					if err := r.reviewRetainedWorkload(ctx, cfg, parent, runtime, operator); err != nil {
						return err
					}
					fmt.Fprintln(out, "original_key=verified ack_grant=retained signing=false workload_compile=verified")
				}
				fmt.Fprintln(out, "product_initializers=verified")
			} else if _, err = verifiedProductMQTTTrust(e, r, []deploymentplan.Object{trust}); err != nil {
				return err
			}
			fmt.Fprintln(out, "controller_cleanup=retained product_mqtt_manifest=verified issuers=2")
		}
		return r.check(ctx, e)
	})
}

// Check the fence and journal on every exit, including blocked prerequisites.
func reportApplicationReview(ctx context.Context, e *environmentCreateExecution, out io.Writer, check func() error) error {
	before := deploymentplan.Digest(e.Journal)
	completed, next := len(e.Journal.Entries), "managed-application-owners"
	if applicationRoutingReview(e.Journal) != "" {
		next = openBaoPublicCRLStage
	} else if h := completedApplicationProducts(e.Journal); h != nil {
		next = "workload"
		if h.cleanupDone {
			next = productPublicCRLStage
		} else if h.ackReview != "" {
			next = "application-product-ack-cleanup"
		}
	}
	if h := interruptedApplicationWorkload(e.Journal); h != nil {
		completed--
		next = "workload"
		if h.registrationRetry {
			completed--
			next = registrationForwardStage
		}
	} else if applicationPendingReview(e.Journal) != "" {
		completed--
		next = "service-session-original-key-renewal-rwo"
	}
	fmt.Fprintf(out, "scope=application-resume environment=%s parent=%s completed=%d prefix=%s\n", e.Journal.Environment, e.Journal.PlanSHA256, completed, deploymentplan.Digest(e.Journal.Entries))
	err := check()
	if e.Check(ctx) != nil || deploymentplan.Digest(e.Journal) != before {
		return createProviderRecoveryBlock("original journal changed during application review")
	}
	fmt.Fprintf(out, "journal=unchanged completed=%d deployment_authorized=false pending=%d\n", completed, len(e.Journal.Entries)-completed)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "PASS scope=application-resume next=%s requires=create-preflight\n", next)
	return nil
}

func applicationResumeBackend(cfg deploymentConfig, e *environmentCreateExecution) (environmentKubernetesBackend, error) {
	access, err := originalCreateProviderEntry(e, "provider-kube-access")
	raw, readErr := readBoundedEnvironmentFile(e.Store.KubeconfigPath(), true)
	if err != nil || readErr != nil || jsonRawObject(access.Receipt)["kubeconfig_sha256"] != environmentPreflightBytesSHA256(raw) {
		return environmentKubernetesBackend{}, createProviderRecoveryBlock("original Kubernetes access changed")
	}
	return newEnvironmentKubernetesBackendForConfig(string(raw), cfg)
}

// Read-only dependencies cannot apply a child, renew a session, or publish GO.
type applicationHistoryReader struct {
	routedSession func(environmentCreateServiceCeremony) (environmentCreateServiceCeremony, error)
	registry      func() error
	custody       func() (*environmentCustodyBinding, error)
	publications  func(environmentCreateServiceCeremony) error
	stage         func(string) error
	clients       func(environmentCreateServiceCeremony, []string) (string, error)
	session       func(environmentCreateRegisteredIssuer, bool) (environmentCreateServiceCeremony, error)
}

func (r *createApplicationResume) historyReader(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, original *environmentCreateBootstrapRuntime) applicationHistoryReader {
	e, b := original.Execution, original.Backend
	store := e.Store
	return applicationHistoryReader{
		routedSession: func(s environmentCreateServiceCeremony) (environmentCreateServiceCeremony, error) {
			return r.restoreRoutedSession(ctx, cfg, plan, *original, s)
		},
		registry: func() error {
			p := &createFoundationRecoveryPlan{Plan: *plan, Materials: r.materials}
			if err := verifyPublishedApplicationRegistry(ctx, cfg, store, e, b, p, r.roots, r.intermediates); err != nil {
				return err
			}
			return r.readCRLs(ctx, cfg, *original)
		},
		custody: func() (*environmentCustodyBinding, error) {
			return readInitializedCreateCustodyBinding(cfg, store, e.Journal.PlanSHA256, e)
		},
		publications: func(s environmentCreateServiceCeremony) error {
			review := *original
			review.applicationResume = r
			return verifyApplicationPublications(ctx, cfg, plan.Bootstrap, review, s, false)
		},
		stage: func(name string) error {
			_, err := verifyAcceptedStageAfterRecordedHistory(ctx, store, e, b, "kubernetes/"+name)
			return err
		},
		clients: func(s environmentCreateServiceCeremony, core []string) (string, error) {
			clients, err := readManagedSessionClientRows(ctx, cfg, *original)
			if err != nil {
				return "", err
			}
			expected := core
			if r.products != nil {
				expected, err = environmentCreatePlannedServiceSubjects(cfg, plan.Bootstrap)
				if err != nil {
					return "", err
				}
			}
			if !validateManagedSessionClients(clients, s, expected, time.Now().UTC()) {
				return "", createProviderRecoveryBlock("application requires every original registered client")
			}
			for _, row := range clients {
				leaf, err := parseFirstCertificatePEM([]byte(row.Certificate))
				if err != nil {
					return "", err
				}
				if err = r.crls.checkCertificate(row.Issuer, leaf); err != nil {
					return "", err
				}
			}
			if r.products != nil {
				r.records, err = readApplicationProductRecords(e, r.products, clients)
				if err != nil {
					return "", err
				}
				if err = r.qualifyRegistration(ctx, cfg, b, s, clients); err != nil {
					return "", err
				}
				r.allClients = deploymentplan.Digest(clients)
				clients = slices.DeleteFunc(clients, func(c managedSessionClient) bool { return !slices.Contains(core, c.Subject) })
			}
			return deploymentplan.Digest(clients), nil
		},
		session: func(root environmentCreateRegisteredIssuer, required bool) (environmentCreateServiceCeremony, error) {
			var application *createApplicationResume
			if required && !r.routed {
				application = r
			}
			return restoreRegisteredServiceSession(ctx, cfg, store, e, b, *plan, root, application, true)
		},
	}
}

// Verify the original outputs before testing whether the session still
// permits outstanding product enrollment. An expired session cannot be used.
func (r *createApplicationResume) verifyHistory(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, original *environmentCreateBootstrapRuntime, out io.Writer, read applicationHistoryReader) error {
	r.routingSHA, r.proof, r.publicCRLReview = "", "", ""
	e := original.Execution
	if e == nil || !applicationRecoveryCheckpoint(e.Journal) || e.Journal.Environment != cfg.Environment || plan.Environment != cfg.Environment || plan.Stack != e.Journal.Stack || original.ExecutionSHA256 != e.Journal.PlanSHA256 || original.Backend.Store != e.Store || cfg.Values["PKI_STATE_BACKEND"] != "openbao" || !plan.OpenBaoFirst || e.Check(ctx) != nil {
		return createProviderRecoveryBlock("application continuation requires both original completed server publications")
	}
	r.productCRLSHA = ""
	r.productExpires = time.Time{}
	r.renewal, r.recordedACK, r.ackSession = nil, nil, nil
	r.products, r.allClients, r.records = applicationProductCheckpoint(e.Journal), "", nil
	r.routed = r.products != nil || applicationRoutingReview(e.Journal) != ""
	r.count, r.prefixSHA = len(e.Journal.Entries), deploymentplan.Digest(e.Journal.Entries)
	r.roots, r.intermediates = map[string]environmentCreateRegisteredIssuer{}, map[string]environmentCreateRegisteredIssuer{}
	r.materials = map[string]string{}

	if err := read.registry(); err != nil {
		return err
	}
	custody, err := read.custody()
	if err != nil {
		return err
	}
	if custody == nil || custody.Generation != e.Journal.PlanSHA256 || custody.ServiceRootSHA256 != r.roots["service"].RootFingerprint || custody.OpenBaoRootSHA256 != r.roots["openbao_tls"].RootFingerprint {
		return createProviderRecoveryBlock("application custody differs from the published Service or OpenBao authority")
	}
	original.Custody = custody
	s := environmentCreateServiceCeremony{Root: r.roots["service"], Intermediate: r.intermediates["service"]}
	if err := read.publications(s); err != nil {
		return err
	}
	fmt.Fprintln(out, "issuers=verified serving_secrets=2 retired_exporters=2")
	for _, stage := range []string{"application-client-enrollment", "app-intermediate-trust", "transport-managed-hosts"} {
		if err := read.stage(stage); err != nil {
			return err
		}
	}
	core, err := environmentCreateBootstrapSubjects(cfg)
	if err != nil {
		return err
	}
	clients, err := read.clients(s, core)
	if err != nil {
		return err
	}

	r.clients = clients
	fmt.Fprintln(out, "prior_owners=verified clients=verified")
	if r.products != nil && r.records != nil {
		fmt.Fprintln(out, "product_certificates=5 original_receipts=verified")
		if r.workload != nil && r.workload.Registration != nil {
			sync := r.workload.Registration
			fmt.Fprintf(out, "account_registration_crl=verified issuer=%s mounted_sha256=%s target_sha256=%s sync_required=%t signing=false\n", s.Intermediate.ID, sync.MountedSHA, sync.TargetSHA, sync.MountedSHA != sync.TargetSHA)
		}
	}
	service, err := read.session(s.Root, len(plan.Bootstrap.ProductIdentities) > 0)
	if err != nil {
		return err
	}
	if service.Root.ID != s.Root.ID || service.Intermediate.ID != s.Intermediate.ID || deploymentplan.Digest(service.Intermediate.Document) != deploymentplan.Digest(r.intermediates["service"].Document) {
		return createProviderRecoveryBlock("registered Service intermediate changed")
	}

	if r.routed {
		if err := r.verifyRouting(ctx, *original); err != nil {
			return err
		}
		next, err := read.routedSession(service)
		if err != nil {
			return err
		}
		if r.products != nil {
			if r.renewal == nil || r.renewal.prior == nil || next.BootstrapSessionID != r.products.session {
				return productHistoryError("missing product session")
			}
			if r.records == nil || deploymentplan.Digest(r.records.installed.Ceremony) != deploymentplan.Digest(next) {
				return productHistoryError("installed session differs from recorded ceremony")
			}
			if r.workload != nil && r.needsACKGrant() {
				fmt.Fprintln(out, "session=expired product_ack_renewal=required execution_required=true")
			} else if r.recordedACK != nil {
				fmt.Fprintln(out, "session=verified product_ack_renewal=retained execution_required=true")
			} else if r.renewal.expiredProduct != nil {
				fmt.Fprintln(out, "session=expired product_ack_renewal=required execution_required=true")
			}
			fmt.Fprintln(out, "retained_acks=9 pending=5 original_key=verified custody_reader=verified")
		} else if a := r.renewal; a != nil && a.prior != nil {
			if err := a.prepare(ctx, cfg, plan, *original, service, r.clients, out); err != nil {
				return err
			}
		}
		original.AcceptedIssuerEnrollment = &next
		return r.check(ctx, e)
	}
	if r.renewal == nil && applicationPendingReview(e.Journal) != "" {
		return renewalBlock("pending renewal requires the original expired session")
	}
	if r.renewal != nil {
		if err := r.renewal.prepare(ctx, cfg, plan, *original, service, r.clients, out); err != nil {
			return err
		}
	}
	original.AcceptedIssuerEnrollment = &service
	return r.check(ctx, e)
}

func verifyApplicationPublications(ctx context.Context, cfg deploymentConfig, bootstrap environmentCreateBootstrapPlan, runtime environmentCreateBootstrapRuntime, s environmentCreateServiceCeremony, inspectKV bool) error {
	verifiedOwners := 0
	for _, owner := range environmentCreateApplicationOwners() {
		if owner.Name != "video-cloud-api-pki" && owner.Name != "video-cloud-api-app-pki" {
			continue
		}
		verifiedOwners++
		verified, err := verifyCompletedServerPublication(ctx, cfg, bootstrap, runtime, s, owner, inspectKV)
		if err != nil {
			return err
		}
		if !verified {
			return createProviderRecoveryBlock("missing original TLS publication for " + owner.Name)
		}
	}
	if verifiedOwners != 2 {
		return createProviderRecoveryBlock("expected both managed application server identities")
	}

	return nil
}

// Reconstruct consumers from the published authorities. This path has no
// provider, issuer ceremony, enrollment, export or retirement executor.
func (r *createApplicationResume) prepare(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, operator map[string]string, original *environmentCreateBootstrapRuntime, expectedProof string) error {
	if original.Execution == nil {
		return createProviderRecoveryBlock("missing application execution")
	}
	if original.Execution.Journal.Environment == cfg.Environment {
		if err := requireDeviceContinuity(ctx, original.Execution, createWatchLoaded); err != nil {
			r.routingSHA, r.proof, r.publicCRLReview = "", "", ""
			r.renewal = nil
			return err
		}
	}
	if h := interruptedApplicationWorkload(original.Execution.Journal); h != nil {
		if err := r.startWorkloadReview(ctx, cfg, plan, original, h, io.Discard); err != nil {
			return err
		}
	}
	return r.prepareWithReaders(ctx, cfg, plan, operator, original, expectedProof, applicationBootstrapReaders{
		history: r.historyReader(ctx, cfg, plan, original),
		registered: func(s environmentCreateServiceCeremony) (environmentCreateBootstrapRuntime, error) {
			e := original.Execution
			return prepareRegisteredIssuerRuntime(ctx, cfg, e.Store, e, original.Backend, operator, *plan, nil, func(*environmentCreatePKIClient) (environmentCreateServiceCeremony, error) { return s, nil })
		},
		inspect: verifyApplicationPublications,
	})
}

type applicationBootstrapReaders struct {
	history    applicationHistoryReader
	registered func(environmentCreateServiceCeremony) (environmentCreateBootstrapRuntime, error)
	inspect    applicationPublicationCheck
	crl        []openBaoPublicCRLObservations
}
type applicationPublicationCheck func(context.Context, deploymentConfig, environmentCreateBootstrapPlan, environmentCreateBootstrapRuntime, environmentCreateServiceCeremony, bool) error

func (r *createApplicationResume) prepareWithReaders(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, operator map[string]string, original *environmentCreateBootstrapRuntime, expectedProof string, read applicationBootstrapReaders) error {
	if err := r.verifyHistory(ctx, cfg, plan, original, io.Discard, read.history); err != nil {
		return err
	}
	if err := r.checkACKWindow(time.Now().UTC()); err != nil {
		return err
	}
	e, b := original.Execution, original.Backend
	store := e.Store
	if expectedProof == "" {
		publications := map[string]string{}
		for _, domain := range managedPKIDomains {
			publications["pki/"+domain+"/issuer.json"] = r.materials["accepted-service-core-managed-published-"+domain]
		}
		if err := qualifyEnvironmentCreateBootstrapCapabilitiesWithMode(ctx, cfg, plan.Bootstrap, store, operator, publications, r.routingSHA, true, r.roots["service"].ID, r.roots["mqtt"].ID, r.roots["openbao_tls"].ID, r.roots["app"].ID); err != nil {
			return err
		}
	}

	s := *original.AcceptedIssuerEnrollment
	runtime, err := read.registered(s)
	if err != nil {
		return err
	}
	runtime.ServiceCeremony, runtime.Custody, runtime.applicationResume = &s, original.Custody, r
	runtime.InitialListeners, err = configureCreateBrokerServiceConsumer(plan.Bootstrap, runtime.InitialListeners)
	if err != nil {
		return err
	}
	ctx = withEnvironmentCreateBootstrapRuntime(ctx, runtime)
	if r.products != nil {
		if err := r.prepareProducts(ctx, cfg, plan, operator, runtime, expectedProof); err != nil {
			return err
		}
		*original = runtime
		return r.check(ctx, e)
	}
	if err := r.qualifyPublicCRLs(ctx, cfg, plan, runtime, s, expectedProof, read.crl...); err != nil {
		return err
	}
	var apps []deploymentplan.Definition
	if !r.routed {
		apps, err = renderEnvironmentCreateApplicationOwners(ctx, cfg, plan.Bootstrap, plan.Release, store, operator, s)
		if err != nil {
			return err
		}
	}
	if err := r.admitOwners(ctx, cfg, plan, runtime, apps, b.Inventory, expectedProof, read.inspect); err != nil {
		return err
	}
	*original = runtime
	return r.check(ctx, e)
}

// Full preflight and deployment run the same read-only native inspections.
// The scoped journal review stops in history and never creates a Job.
func (r *createApplicationResume) admitOwners(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, initial []deploymentplan.Definition, inventory func(context.Context, string) ([]deploymentplan.Object, error), expectedProof string, inspect applicationPublicationCheck) error {
	if r.renewal != nil {
		r.renewal.authorized = ""
	}
	if err := r.planOwners(ctx, cfg, plan, runtime, initial, inventory, expectedProof); err != nil {
		return err
	}
	if err := inspect(ctx, cfg, plan.Bootstrap, runtime, *runtime.AcceptedIssuerEnrollment, true); err != nil {
		return err
	}
	if err := r.check(ctx, runtime.Execution); err != nil {
		return err
	}
	if r.routed {
		// Native inspection can outlast the initial lineage check. Pin the same
		// file through admission, including the read-only deployment check.
		if err := verifyCreateBootstrapPublishedFile(runtime.Execution.Store, "pki/app/routing.json", r.routingSHA); err != nil {
			return err
		}
	}
	if r.renewal != nil && expectedProof != "" {
		r.renewal.authorized = expectedProof
	}
	return nil
}

func (r *createApplicationResume) planOwners(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, initial []deploymentplan.Definition, inventory func(context.Context, string) ([]deploymentplan.Object, error), expectedProof string) error {
	if r.routed {
		if r.renewal == nil || r.crls == nil || !environmentPreflightDigest.MatchString(r.routingSHA) || !environmentPreflightDigest.MatchString(r.publicCRLReview) {
			return renewalBlock("missing routed session, App routing digest or OpenBao public CRL qualification")
		}
		session := &r.renewal.recovery
		r.proof = deploymentplan.Digest([]any{
			applicationResumeProfile, r.clients, r.routingSHA, r.publicCRLReview, r.crls.digests,
			runtime.Execution.owner, runtime.Execution.Journal, plan, runtime.Custody,
			session.RenewedIntent, session.OriginalKeySHA, session.OriginalCSRSHA,
		})
		if a := r.renewal; a.prior != nil {
			live, err := inventory(ctx, plan.Stack)
			if err != nil {
				return err
			}
			if err := a.qualify(ctx, cfg, plan, runtime, live); err != nil {
				return err
			}
			r.proof = deploymentplan.Digest([]any{r.proof, a.prior, session.StaleRenewal, session.Review, a.mount, session.Candidate.SHA256()})
		}
		if expectedProof != "" && r.proof != expectedProof {
			return renewalBlock("recorded session, App routing or public CRL proof changed")
		}
		return r.check(ctx, runtime.Execution)
	}
	s := *runtime.AcceptedIssuerEnrollment
	apps, err := configureEnvironmentCreateDeviceConsumers(cfg, plan.Bootstrap, r.roots["device"], initial)
	if err != nil {
		return err
	}
	apps, err = configureEnvironmentCreateAppConsumers(plan.Bootstrap, r.roots["app"], []environmentCreateRegisteredIssuer{r.intermediates["app"]}, apps)
	if err != nil {
		return err
	}
	apps, err = finalizeEnvironmentCreateApplicationDefinitions(ctx, cfg, plan.Bootstrap, plan.Release, runtime, s, r.roots, r.intermediates, apps)
	if err != nil {
		return err
	}

	if r.renewal != nil {
		if err := r.renewal.routeFactory(apps); err != nil {
			return err
		}
	}
	live, err := inventory(ctx, plan.Stack)
	if err != nil {
		return err
	}
	if r.renewal != nil {
		if err := r.renewal.qualify(ctx, cfg, plan, runtime, live); err != nil {
			return err
		}
	}
	if err := r.compile(ctx, cfg, plan, runtime, apps, live, expectedProof); err != nil {
		return err
	}
	return r.check(ctx, runtime.Execution)
}

func (r *createApplicationResume) compile(ctx context.Context, cfg deploymentConfig, plan *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, apps []deploymentplan.Definition, live []deploymentplan.Object, expectedProof string) error {
	e, s := runtime.Execution, *runtime.AcceptedIssuerEnrollment
	r.stages = nil
	inputs := []string{applicationResumeProfile, r.clients, r.publicCRLReview, deploymentplan.Digest(e.owner), deploymentplan.Digest(e.Journal), deploymentplan.Digest(plan), deploymentplan.Digest(runtime.Custody)}
	if r.crls == nil || len(r.crls.digests) == 0 {
		return createProviderRecoveryBlock("missing signed CRL inventory for application qualification")
	}
	inputs = append(inputs, deploymentplan.Digest(r.crls.digests))
	if a := r.renewal; a != nil {
		inputs = append(inputs, a.recovery.Review, deploymentplan.Digest(a.mount), deploymentplan.Digest(a.failed), a.recovery.Candidate.SHA256(), deploymentplan.Digest(a.recovery.RenewedIntent))
	}
	err := applyCreateApplicationOwners(ctx, cfg, plan.Bootstrap, plan.Release, runtime, s, r.roots, r.intermediates, apps, func(ctx context.Context, name string, defs []deploymentplan.Definition) error {
		child, err := qualifyApplicationResumeStage(ctx, cfg, plan, runtime, name, defs, live)
		if err != nil {
			return err
		}
		inputs = append(inputs, name, child.SHA256())
		r.stages = append(r.stages, applicationResumeStage{name, child})
		return nil
	})
	if err != nil {
		return err
	}
	r.proof = deploymentplan.Digest(inputs)
	// Never start even a temporary custody inspection for a stale GO.
	if expectedProof != "" && r.proof != expectedProof {
		return createProviderRecoveryBlock("application checkpoint, owner or qualified child inputs changed")
	}

	return r.check(ctx, e)
}

func qualifyApplicationResumeStage(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, runtime environmentCreateBootstrapRuntime, name string, defs []deploymentplan.Definition, live []deploymentplan.Object) (*deploymentplan.Plan, error) {
	e := runtime.Execution
	if x := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/"+name); x != nil {
		plan, _, err := managedTransportPostAcceptedStage(e.Store, e, x.Key)
		if err != nil {
			return nil, err
		}
		if _, ok, err := readEnvironmentCreateStageProgress(e.Store, e, name, plan); err != nil || !ok {
			return nil, createProviderRecoveryBlock("missing accepted application child lease")
		}
		if _, err := verifyAcceptedStageAfterRecordedHistory(ctx, e.Store, e, runtime.Backend, x.Key); err != nil {
			return nil, err
		}
		return plan, nil
	}
	frozen, err := readEnvironmentCreateStageInput(e.Store, e, name)
	if err != nil || frozen != nil {
		return nil, createProviderRecoveryBlock("unexpected frozen application stage without a parent receipt")
	}
	projected, err := projectEnvironmentCreateCustodyStage(ctx, cfg, e.Store, parent, e, defs, nil)
	if err != nil {
		return nil, err
	}
	if err := bindOpenBaoAllocations(projected, live); err != nil {
		return nil, err
	}
	inputs := deploymentplan.Inputs{Environment: cfg.Environment, Stack: parent.Stack, Operation: "scoped", ConfigurationSHA256: parent.ConfigurationSHA256, ReleaseSHA256: deploymentplan.Digest(parent.Release), BindingsSHA256: environmentCreateStageBindingsSHA(name, projected)}
	child, err := deploymentplan.Compile(inputs, projected, live)
	if err != nil {
		return nil, err
	}

	for _, resource := range child.Resources {
		if resource.Action == "retire" || strings.HasPrefix(resource.ID, "Job/") && resource.UID != "" {
			return nil, createProviderRecoveryBlock("unrecorded application Job or retirement is not resumable")
		}
	}
	if _, _, err := readEnvironmentCreateStageProgress(e.Store, e, name, child); err != nil {
		return nil, err
	}
	if err := child.Admit(ctx, runtime.Backend); err != nil {
		return nil, err
	}
	return child, nil
}

func (r *createApplicationResume) reviewRetainedWorkload(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, operator map[string]string) error {
	rt.ServiceCeremony = rt.AcceptedIssuerEnrollment
	if err := r.qualifyRecordedACK(ctx, cfg, parent, rt, nil); err != nil {
		return err
	}
	if err := r.checkRecordedACK(rt.Execution, rt.ServiceCeremony); err != nil {
		return err
	}
	if err := r.checkACKWindow(time.Now().UTC()); err != nil {
		return err
	}
	if _, err := r.workloadProof(); err != nil {
		return err
	}
	return r.compileRecordedWorkload(ctx, cfg, parent, rt, operator)
}

func (r *createApplicationResume) compileRecordedWorkload(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, operator map[string]string) error {
	live, err := rt.Backend.Inventory(ctx, parent.Stack)
	if err != nil {
		return err
	}
	view := r.productWorkloadContext(ctx, rt)
	bindings, err := observeEnvironmentCreateTargetBindings(view, cfg, parent.Release, operator, live)
	if err != nil {
		return err
	}
	_, err = compileCreatedEnvironmentTarget(view, cfg, parent, rt.Execution.Store, bindings, rt.Execution.Journal.PlanSHA256)
	return err
}
