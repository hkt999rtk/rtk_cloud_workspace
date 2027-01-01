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
	base := make([]activeTransportRenewalResource, len(j.Completed))
	for i, id := range j.Completed {
		x := p.Resources[i]
		if x.ID != id || deploymentplan.ID(x.Desired) != id || !environmentBootstrapOwnerUUID.MatchString(j.Owners[id]) || x.UID != "" && x.UID != j.Owners[id] {
			return bad()
		}
		base[i] = activeTransportRenewalResource{ID: id, UID: j.Owners[id], Before: x.Desired, Desired: x.Desired}
	}
	owners, err := foldCompletedRecordedSuccessors(base, stages)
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
	if w == nil || w.CRLs == nil || r.records == nil || r.recordedACK == nil || a == nil || a.expiredACK == nil {
		return "", productHistoryError("missing workload continuation evidence")
	}
	var jobs []deploymentplan.Definition
	for _, x := range environmentCreateDefinitions(w.CRLs) {
		if x.Object["kind"] == "Job" {
			jobs = append(jobs, x)
		}
	}
	if len(jobs) != 2 || productCRLProof(jobs) != r.productCRLSHA {
		return "", productHistoryError("product initializer Pods differ from the completed CRL receipt")
	}
	old := r.recordedACK.Ceremony
	next := old
	next.BootstrapSessionID = a.recovery.RenewedIntent.SessionID
	projected, err := w.project(r.records.lifecycle, old, next, nil)
	if err != nil {
		return "", err
	}
	return deploymentplan.Digest([]any{w.Plan.SHA256(), w.Journal, w.CRLs.SHA256(), projected.SHA256(), r.recordedACK, a.expiredACK}), nil
}

func (r *createApplicationResume) forwardWorkload(ctx context.Context, rt environmentCreateBootstrapRuntime) (*deploymentplan.Plan, error) {
	w, a, e := r.workload, r.renewal, rt.Execution
	if r.ackSession == nil || a == nil || !environmentPreflightDigest.MatchString(r.proof) || a.authorized != "" || r.check(ctx, e) != nil || r.ackSession.BootstrapSessionID != a.recovery.RenewedIntent.SessionID {
		return nil, productHistoryError("workload lost its authorized ACK handoff")
	}
	var stages []completedRecordedSuccessorStage
	for _, name := range []string{"service-custody-reader-renewal-" + a.recovery.Review, "service-credential-secrets-renewal-" + a.recovery.Review, productACKStage(a)} {
		p, j, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+name)
		if err != nil {
			return nil, err
		}
		if name == productACKStage(a) {
			grant := &applicationRecordedACK{Ceremony: *r.ackSession}
			if err = grant.acceptCleanup(e.Journal.Stack, p); err != nil {
				return nil, err
			}
		}
		stages = append(stages, completedRecordedSuccessorStage{Plan: p, Journal: j})
	}
	next, err := w.project(r.records.lifecycle, r.recordedACK.Ceremony, *r.ackSession, stages)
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

func applicationWorkloadReceipt(p *deploymentplan.Plan, j deploymentplan.Journal, next *deploymentplan.Plan) createWorkloadImageForwardReceipt {
	return createWorkloadImageForwardReceipt{Schema: applicationWorkloadSchema, OriginalPlan: p.SHA256(), OriginalJournal: deploymentplan.Digest(j), ForwardStage: "kubernetes/" + applicationWorkloadStage, ForwardPlan: next.SHA256(), Qualification: deploymentplan.Digest([]any{applicationWorkloadSchema, p.SHA256(), j, next.SHA256()})}
}

func validateApplicationWorkloadReceipt(store secretStore, e *environmentCreateExecution, p *deploymentplan.Plan, j deploymentplan.Journal, raw []byte) error {
	next, _, err := managedTransportPostAcceptedStage(store, e, "kubernetes/"+applicationWorkloadStage)
	if err != nil {
		return err
	}
	if p == nil || p.Environment != next.Environment || p.Stack != next.Stack || p.ReleaseSHA256 != next.ReleaseSHA256 || p.ConfigurationSHA256 != next.ConfigurationSHA256 || j.PlanSHA256 != p.SHA256() || j.Accepted || j.Failed == "" || !samePersistedJSONReceipt(raw, mustProviderRecoveryJSON(applicationWorkloadReceipt(p, j, next))) {
		return productHistoryError("workload successor receipt changed")
	}
	return nil
}

func (r *createApplicationResume) completeWorkload(ctx context.Context, e *environmentCreateExecution, next *deploymentplan.Plan) error {
	if err := r.check(ctx, e); err != nil {
		return err
	}
	p, j := r.workload.Plan, r.workload.Journal
	raw := mustProviderRecoveryJSON(applicationWorkloadReceipt(p, j, next))
	if err := validateApplicationWorkloadReceipt(e.Store, e, p, j, raw); err != nil {
		return err
	}
	source, exists, err := readEnvironmentCreateStageProgress(e.Store, e, "workload", p)
	if err != nil || !exists || deploymentplan.Digest(source) != deploymentplan.Digest(j) || e.Journal.Entries[r.count-1].Key != "kubernetes/workload" {
		return productHistoryError("failed workload history changed")
	}
	if err = e.RecordReceipt("kubernetes/workload", raw); err != nil {
		return err
	}
	if err = e.CompleteEntry("kubernetes/workload", time.Now().UTC()); err != nil {
		return err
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
	}
	return nil
}
