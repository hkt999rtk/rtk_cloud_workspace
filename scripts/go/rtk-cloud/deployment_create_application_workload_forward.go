package main

import (
	"context"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const applicationWorkloadSchema = "application-workload-forward-v1"

// Only the missing API scope and the five existing registration sessions
// may change. The remaining routing tail keeps its original action and UID.
func (w *applicationWorkloadRecovery) project(l *createNormalTailProductLifecycle, old, next environmentCreateServiceCeremony, stages []completedRecordedSuccessorStage) (*deploymentplan.Plan, error) {
	bad := func() (*deploymentplan.Plan, error) {
		return nil, productHistoryError("workload continuation scope changed")
	}
	p, j := w.Plan, w.Journal
	if p == nil || l == nil || len(l.Outputs) != 5 || j.PlanSHA256 != p.SHA256() || j.Failed != "Deployment/"+p.Stack+"-video-cloud/video-cloud-api" || j.Owners[j.Failed] == "" || j.Accepted || j.InFlight != "" || j.AcceptanceStarted || len(j.Completed) >= len(p.Resources) || len(j.Completed) != len(j.Owners) || old.BootstrapSessionID == next.BootstrapSessionID || !environmentBootstrapOwnerUUID.MatchString(next.BootstrapSessionID) || deploymentplan.Digest(old.Root) != deploymentplan.Digest(next.Root) || deploymentplan.Digest(old.Intermediate) != deploymentplan.Digest(next.Intermediate) {
		return bad()
	}
	outputs := map[string]environmentCreateProductIdentity{}
	for _, o := range l.Outputs {
		if _, ok := outputs[o.ID]; ok {
			return bad()
		}
		outputs[o.ID] = o
	}
	owners, err := workloadWrittenOwners(p, j, stages)
	if err != nil {
		return nil, err
	}
	result := *p
	result.Resources = append([]deploymentplan.Resource(nil), p.Resources...)
	consumers := map[string]int{}
	changed := 0
	for i, x := range result.Resources {
		if i >= len(owners) {
			if x.Phase != "routing" || x.Action != "create" && x.Action != "retain" {
				return bad()
			}
			continue
		}
		owner := owners[i]
		x.UID, x.Action, x.Baseline = owner.UID, "retain", owner.Desired
		x.Desired = deploymentplan.Clone(owner.Desired)
		if err := productSessionForwardACKInPlace(x.Desired, outputs, consumers, old, next); err != nil {
			return nil, err
		}
		if x.ID == j.Failed {
			containers, err := environmentPKINamedFields(environmentPKIPod(x.Desired)["containers"])
			if err != nil || containers["app"] == nil {
				return bad()
			}
			app := containers["app"]
			fields, err := environmentPKINamedFields(app["env"])
			if err != nil || fields["VIDEO_CLOUD_ENV"] != nil {
				return bad()
			}
			app["env"] = append(certIssuerObjectList(app["env"]), map[string]any{"name": "VIDEO_CLOUD_ENV", "value": p.Environment})
		}
		if deploymentplan.Digest(x.Desired) != deploymentplan.Digest(owner.Desired) {
			if x.Phase != "workload" || deploymentplan.Digest(owner.Desired) != deploymentplan.Digest(p.Resources[i].Desired) {
				return bad()
			}
			x.Action = "update"
			changed++
		}
		result.Resources[i] = x
	}
	for id := range outputs {
		if consumers[id] != 1 {
			return bad()
		}
	}
	if changed != 6 {
		return bad()
	}
	defs := environmentCreateDefinitions(&result)
	if err := validateCoreAPIEnvironment(p.Environment, defs); err != nil {
		return nil, err
	}
	result.BindingsSHA256 = environmentCreateStageBindingsSHA(applicationWorkloadStage, defs)
	return &result, nil
}

func (r *createApplicationResume) workloadProof() (string, error) {
	w, a := r.workload, r.renewal
	if w != nil {
		w.qualifiedRegistration = ""
	}
	if w == nil || w.CRLs == nil || r.records == nil || r.recordedACK == nil || a == nil || a.expiredACK == nil {
		return "", productHistoryError("missing workload continuation evidence")
	}
	if r.products != nil && r.products.registrationRetry && (w.Forward == nil || w.Previous == nil || (a.expiredForward != nil) != (w.forwardElapsed || r.products.registrationReview != "")) {
		return "", productHistoryError("missing authenticated MQTT grant history")
	}
	jobs := productInitializerJobs(environmentCreateDefinitions(w.CRLs))
	if len(jobs) != 2 || productCRLProof(jobs) != r.productCRLSHA {
		return "", productHistoryError("product initializer Pods differ from the completed CRL receipt")
	}
	old := r.originalWorkloadSession()
	next := old
	next.BootstrapSessionID = a.recovery.RenewedIntent.SessionID
	projected, err := w.project(r.records.lifecycle, old, next, nil)
	if err != nil {
		return "", err
	}
	if w.Forward != nil {
		if r.products == nil || !r.products.registrationRetry || w.Registration == nil || w.Registration.Bundle == nil {
			return "", accountRegistrationCRLBlock("missing listener sync proof")
		}
		repair, err := r.registrationSuccessor(w.Forward.Plan, next)
		if err != nil {
			return "", err
		}
		w.qualifiedRegistration = repair.SHA256()
		return deploymentplan.Digest([]any{registrationForwardStage, w.qualifiedRegistration, w.Plan.SHA256(), w.Journal, w.CRLs.SHA256(), w.Forward.Plan.SHA256(), w.Forward.Journal, w.Registration, r.recordedACK, a.expiredACK, a.expiredForward}), nil
	}
	return deploymentplan.Digest([]any{w.Registration, w.Plan.SHA256(), w.Journal, w.CRLs.SHA256(), projected.SHA256(), r.recordedACK, a.expiredACK}), nil
}

func (r *createApplicationResume) forwardWorkload(ctx context.Context, rt environmentCreateBootstrapRuntime) (*deploymentplan.Plan, error) {
	w, a, e := r.workload, r.renewal, rt.Execution
	if r.ackSession == nil || a == nil || !environmentPreflightDigest.MatchString(r.proof) || a.authorized != "" || r.check(ctx, e) != nil || r.ackSession.BootstrapSessionID != a.recovery.RenewedIntent.SessionID {
		return nil, productHistoryError("workload lost its authorized ACK handoff")
	}
	stages, err := workloadGrantStages(e, a.recovery.Review)
	if err != nil {
		return nil, err
	}
	grant := &applicationRecordedACK{Ceremony: *r.ackSession}
	if err = grant.acceptCleanup(e.Journal.Stack, stages[2].Plan); err != nil {
		return nil, err
	}
	source := *r.ackSession
	firstStages := stages
	if prior := a.expiredForward; prior != nil {
		firstStages, err = workloadGrantStages(e, r.products.forwardReview)
		if err != nil {
			return nil, err
		}
		source.BootstrapSessionID = prior.Intent.SessionID
	}
	next, err := r.projectAuthorizedWorkload(source, firstStages, stages)
	if err != nil {
		return nil, err
	}
	live, err := rt.Backend.Inventory(ctx, next.Stack)
	if err != nil {
		return nil, err
	}
	if err = w.bindOwners(ctx, next, live, rt.Backend.Read); err != nil {
		return nil, err
	}
	return next, r.check(ctx, e)
}

// Reconstruct the approved writes before incorporating any newly
// accepted controller and reader handoff. Live objects cannot define intent.
func (r *createApplicationResume) projectAuthorizedWorkload(source environmentCreateServiceCeremony, firstStages, stages []completedRecordedSuccessorStage) (*deploymentplan.Plan, error) {
	w, a := r.workload, r.renewal
	next, err := w.project(r.records.lifecycle, r.originalWorkloadSession(), source, firstStages)
	if err != nil {
		return nil, err
	}
	next, err = r.registrationSuccessor(next, *r.ackSession)
	if err != nil {
		return nil, err
	}
	if w.Forward != nil && next.SHA256() != w.qualifiedRegistration {
		return nil, accountRegistrationCRLBlock("successor differs from reviewed listener update")
	}
	if a.expiredForward != nil {
		if err := w.includeRegistrationHandoff(next, stages, r.ackSession.CustodyReader); err != nil {
			return nil, err
		}
	}
	return next, nil
}

func applicationWorkloadReceipt(p *deploymentplan.Plan, j deploymentplan.Journal, next *deploymentplan.Plan) createWorkloadImageForwardReceipt {
	return workloadReceiptTo(p, j, next, applicationWorkloadStage)
}
func workloadReceiptTo(p *deploymentplan.Plan, j deploymentplan.Journal, next *deploymentplan.Plan, stage string) createWorkloadImageForwardReceipt {
	return createWorkloadImageForwardReceipt{Schema: applicationWorkloadSchema, OriginalPlan: p.SHA256(), OriginalJournal: deploymentplan.Digest(j), ForwardStage: "kubernetes/" + stage, ForwardPlan: next.SHA256(), Qualification: deploymentplan.Digest([]any{applicationWorkloadSchema, p.SHA256(), j, next.SHA256()})}
}

func validateApplicationWorkloadReceipt(store secretStore, e *environmentCreateExecution, p *deploymentplan.Plan, j deploymentplan.Journal, raw []byte) error {
	stage := applicationReceiptStage(raw)
	if stage == registrationForwardStage {
		if p == nil || j.AcceptanceStarted || j.InFlight != "" || j.Owners[j.Failed] == "" || len(j.Completed) != len(j.Owners) {
			return productHistoryError("invalid registration recovery source")
		}
		if j.Failed == "Deployment/"+p.Stack+"-video-cloud/video-cloud-api" {
			prior, err := readEnvironmentCreateStageInput(store, e, applicationWorkloadStage)
			if err != nil || prior == nil {
				return productHistoryError("missing original MQTT successor")
			}
			prev := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/"+applicationWorkloadStage)
			if prev == nil || prev.State != "completed" || applicationReceiptStage(prev.Receipt) != registrationForwardStage || jsonRawObject(prev.Receipt)["schema"] != applicationWorkloadSchema {
				return productHistoryError("missing completed MQTT successor")
			}
			old, ok, err := readEnvironmentCreateStageProgress(store, e, applicationWorkloadStage, prior)
			if err != nil || !ok || old.Failed != "Deployment/"+p.Stack+"-video-cloud/video-cloud-mqttfoundation" || deploymentplan.Digest(old.Owners) != deploymentplan.Digest(j.Owners) {
				return productHistoryError("invalid MQTT successor receipt")
			}
		} else if j.Failed != "Deployment/"+p.Stack+"-video-cloud/video-cloud-mqttfoundation" {
			return productHistoryError("unexpected registration failure")
		}
	}
	next, _, err := managedTransportPostAcceptedStage(store, e, "kubernetes/"+stage)
	if err != nil {
		return err
	}
	if p == nil || p.Environment != next.Environment || p.Stack != next.Stack || p.ReleaseSHA256 != next.ReleaseSHA256 || p.ConfigurationSHA256 != next.ConfigurationSHA256 || j.PlanSHA256 != p.SHA256() || j.Accepted || j.Failed == "" || !samePersistedJSONReceipt(raw, mustProviderRecoveryJSON(workloadReceiptTo(p, j, next, stage))) {
		return productHistoryError("workload successor receipt changed")
	}
	return nil
}

func applicationReceiptStage(raw []byte) string {
	if jsonRawObject(raw)["actual_qualified_forward_stage"] == "kubernetes/"+registrationForwardStage {
		return registrationForwardStage
	}
	return applicationWorkloadStage
}

func (r *createApplicationResume) completeWorkload(ctx context.Context, e *environmentCreateExecution, next *deploymentplan.Plan) error {
	if err := r.check(ctx, e); err != nil {
		return err
	}
	p, j := r.workload.Plan, r.workload.Journal
	source, exists, err := readEnvironmentCreateStageProgress(e.Store, e, "workload", p)
	index := r.count - 1
	if r.workload.Forward != nil {
		index--
	}
	if r.products != nil && r.products.forwardReview != "" {
		index -= 8
		if r.products.registrationReview != "" {
			index -= 8
		}
	}
	if err != nil || !exists || deploymentplan.Digest(source) != deploymentplan.Digest(j) || index < 0 || e.Journal.Entries[index].Key != "kubernetes/workload" || e.Journal.Entries[index].State != "pending" {
		return productHistoryError("failed workload history changed")
	}
	if r.workload.Forward != nil {
		if err := r.workload.closeForward(ctx, e, next); err != nil {
			return err
		}
	} else {
		raw := mustProviderRecoveryJSON(applicationWorkloadReceipt(p, j, next))
		if err := validateApplicationWorkloadReceipt(e.Store, e, p, j, raw); err != nil {
			return err
		}
		if err = e.RecordReceipt("kubernetes/workload", raw); err != nil {
			return err
		}
		if err = e.CompleteEntry("kubernetes/workload", time.Now().UTC()); err != nil {
			return err
		}
	}
	r.prefixSHA = deploymentplan.Digest(e.Journal.Entries[:r.count])
	return r.check(ctx, e)
}

func (w *applicationWorkloadRecovery) bindOwners(ctx context.Context, next *deploymentplan.Plan, live []deploymentplan.Object, read func(context.Context, string) (deploymentplan.Object, error)) error {
	var err error
	index := map[string]deploymentplan.Object{}
	for _, o := range live {
		id := deploymentplan.ID(o)
		if index[id] != nil {
			return productHistoryError("duplicate live owner: " + id)
		}
		index[id] = o
	}
	for i := range w.Journal.Completed {
		x := &next.Resources[i]
		current := index[x.ID]
		if current == nil {
			current, err = read(ctx, x.ID)
			if err != nil {
				return err
			}
		}
		meta := deploymentplan.Map(current["metadata"])
		if meta["uid"] != x.UID || meta["deletionTimestamp"] != nil || !deploymentplan.Matches(x.Baseline, current) {
			return productHistoryError("workload changed after ACK handoff: " + x.ID)
		}
		x.Baseline = deploymentplan.Projection(current)
		if w.Registration != nil && x.ID == createNormalTailAccountRegistrationCRLID(next.Stack) && deploymentplan.Digest(x.Baseline) != w.Registration.SecretSHA {
			return accountRegistrationCRLBlock("listener changed after ACK handoff")
		}
	}
	return nil
}

func workloadWrittenOwners(p *deploymentplan.Plan, j deploymentplan.Journal, stages []completedRecordedSuccessorStage) ([]activeTransportRenewalResource, error) {
	base := make([]activeTransportRenewalResource, len(j.Completed))
	for i, id := range j.Completed {
		x := p.Resources[i]
		if x.ID != id || deploymentplan.ID(x.Desired) != id || !environmentBootstrapOwnerUUID.MatchString(j.Owners[id]) || x.UID != "" && x.UID != j.Owners[id] {
			return nil, productHistoryError("invalid original workload owner")
		}
		base[i] = activeTransportRenewalResource{ID: id, UID: j.Owners[id], Before: x.Desired, Desired: x.Desired}
	}
	return foldCompletedRecordedSuccessors(base, stages)
}
func workloadGrantStages(e *environmentCreateExecution, review string) ([]completedRecordedSuccessorStage, error) {
	var stages []completedRecordedSuccessorStage
	for _, prefix := range []string{"service-custody-reader-renewal-", "service-credential-secrets-renewal-", "application-product-ack-cleanup-"} {
		p, j, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+prefix+review)
		if err != nil {
			return nil, err
		}
		stages = append(stages, completedRecordedSuccessorStage{Plan: p, Journal: j})
	}
	return stages, nil
}
func (r *createApplicationResume) originalWorkloadSession() environmentCreateServiceCeremony {
	if r.workload.Previous != nil {
		return r.workload.Previous.Ceremony
	}
	return r.recordedACK.Ceremony
}

// Compare only the five verified ACK consumers with the authorized new
// session. The actual inventory, compiler baselines and write fences stay
// untouched. All other PKI fields still pass the ordinary transition check.
func applicationACKTransition(ctx context.Context, cfg deploymentConfig, operation string, live []deploymentplan.Object) ([]deploymentplan.Object, error) {
	rt, ok := ctx.Value(environmentCreateBootstrapRuntimeKey{}).(environmentCreateBootstrapRuntime)
	r := rt.applicationResume
	if operation != "create" || !ok || r == nil || r.workload == nil || r.ackSession == nil {
		return live, nil
	}
	e := rt.Execution
	if e == nil || r.check(ctx, e) != nil || e.Journal.Environment != cfg.Environment || rt.ExecutionSHA256 != e.Journal.PlanSHA256 || r.renewal == nil || r.records == nil || r.recordedACK == nil {
		return nil, productHistoryError("unverified workload handoff")
	}
	if entry := createOpenBaoACKCompletionEntry(e.Journal, "kubernetes/workload"); entry != nil && entry.State == "completed" {
		// Final steady-state compilation uses ordinary validation, with no ACK substitution.
		return live, nil
	}
	return r.transitionRecordedACK(e.Journal.PlanSHA256, interruptedApplicationWorkload(e.Journal), live)
}

func (r *createApplicationResume) transitionRecordedACK(parent string, h *applicationProducts, live []deploymentplan.Object) ([]deploymentplan.Object, error) {
	if h == nil || h.forwardReview == "" || h.currentReview() != r.renewal.recovery.Review || r.ackSession.BootstrapSessionID != r.renewal.recovery.RenewedIntent.SessionID || r.originalWorkloadSession().BootstrapSessionID != sessionRenewalUUID(parent, h.ackReview, h.session) {
		return nil, productHistoryError("workload grant has no recorded handoff")
	}
	previous := sessionRenewalUUID(parent, h.forwardReview, r.originalWorkloadSession().BootstrapSessionID)
	if h.registrationReview != "" {
		prior := r.renewal.expiredForward
		if r.workload.Forward == nil || prior == nil || prior.Intent.SessionID != previous || prior.review(r.allClients) != h.registrationReview || r.ackSession.BootstrapSessionID != sessionRenewalUUID(parent, h.registrationReview, previous) {
			return nil, productHistoryError("unverified registration handoff")
		}
		projected, err := r.registrationSuccessor(r.workload.Forward.Plan, *r.ackSession)
		if err != nil {
			return nil, err
		}
		old := *r.ackSession
		old.BootstrapSessionID = previous
		return transitionACKConsumers(projected, r.records.lifecycle, old, *r.ackSession, live)
	}
	if r.ackSession.BootstrapSessionID != previous {
		return nil, productHistoryError("unexpected ACK grant")
	}
	if h.registrationRetry {
		if r.workload.Forward == nil {
			return nil, productHistoryError("missing recorded registration workload")
		}
		// The five session fields are already installed. Validate the unmodified inventory.
		return live, nil
	}
	return r.workload.ackTransitionSources(r.records.lifecycle, r.originalWorkloadSession(), *r.ackSession, live)
}
func (w *applicationWorkloadRecovery) ackTransitionSources(l *createNormalTailProductLifecycle, old, next environmentCreateServiceCeremony, live []deploymentplan.Object) ([]deploymentplan.Object, error) {
	projected, err := w.project(l, old, next, nil)
	if err != nil {
		return nil, err
	}
	return transitionACKConsumers(projected, l, old, next, live)
}

func transitionACKConsumers(projected *deploymentplan.Plan, l *createNormalTailProductLifecycle, old, next environmentCreateServiceCeremony, live []deploymentplan.Object) ([]deploymentplan.Object, error) {
	changes := map[string]deploymentplan.Resource{}
	for _, x := range projected.Resources {
		if x.Action == "update" && x.Phase == "workload" && x.ID != "Deployment/"+projected.Stack+"-video-cloud/video-cloud-api" {
			changes[x.ID] = x
		}
	}
	out := append([]deploymentplan.Object(nil), live...)
	outputs := map[string]environmentCreateProductIdentity{}
	for _, o := range l.Outputs {
		outputs[o.ID] = o
	}
	consumers := map[string]int{}
	for i, obj := range live {
		id := deploymentplan.ID(obj)
		x, ok := changes[id]
		if !ok {
			continue
		}
		m := deploymentplan.Map(obj["metadata"])
		if m["uid"] != x.UID || m["deletionTimestamp"] != nil || !deploymentplan.Matches(x.Baseline, obj) {
			return nil, productHistoryError("ACK consumer owner or baseline changed: " + id)
		}
		out[i] = deploymentplan.Clone(obj)
		if err := productSessionForwardACKInPlace(out[i], outputs, consumers, old, next); err != nil {
			return nil, err
		}
		if !deploymentplan.Matches(x.Desired, out[i]) {
			return nil, productHistoryError("ACK projection changed: " + id)
		}
		delete(changes, id)
	}
	if len(changes) != 0 || len(consumers) != 5 {
		return nil, productHistoryError("incomplete ACK consumers")
	}
	return out, nil
}
