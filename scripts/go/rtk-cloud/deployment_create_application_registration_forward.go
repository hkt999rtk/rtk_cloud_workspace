package main

import (
	"context"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const registrationForwardStage = "application-registration-forward"

func readInterruptedForward(e *environmentCreateExecution) (*completedRecordedSuccessorStage, error) {
	p, err := readEnvironmentCreateStageInput(e.Store, e, applicationWorkloadStage)
	if err != nil || p == nil {
		return nil, productHistoryError("missing original ACK workload plan")
	}
	j, exists, err := readEnvironmentCreateStageProgress(e.Store, e, applicationWorkloadStage, p)
	if err != nil || !exists || j.Failed != "Deployment/"+p.Stack+"-video-cloud/video-cloud-mqttfoundation" || j.PlanSHA256 != p.SHA256() || j.InFlight != "" || j.Accepted || j.AcceptanceStarted || j.Owners[j.Failed] == "" || len(j.Completed) != len(j.Owners) || len(j.Completed) >= len(p.Resources) {
		return nil, productHistoryError("expected a recorded MQTT readiness failure after the ACK workload writes")
	}
	return &completedRecordedSuccessorStage{Plan: p, Journal: j, Written: true}, nil
}

// The first forward used observed baselines (including API defaults). Rebuild
// every desired object from the authenticated grant, never from live state.
func (w *applicationWorkloadRecovery) checkForward(expected *deploymentplan.Plan) error {
	f := w.Forward
	bad := func() error {
		return productHistoryError("recorded ACK workload writes or original routing scope changed")
	}
	if f == nil || f.Plan == nil || expected == nil || len(w.Journal.Completed) >= len(expected.Resources) || len(expected.Resources) != len(f.Plan.Resources) || len(f.Journal.Completed) != len(w.Journal.Completed) || deploymentplan.Digest(f.Journal.Owners) != deploymentplan.Digest(w.Journal.Owners) || f.Journal.PlanSHA256 != f.Plan.SHA256() {
		return bad()
	}
	rebuilt := *expected
	rebuilt.Resources = append([]deploymentplan.Resource(nil), expected.Resources...)
	for i, id := range w.Journal.Completed {
		x := &rebuilt.Resources[i]
		saved := f.Plan.Resources[i]
		if id != x.ID || id != f.Journal.Completed[i] || x.UID != f.Journal.Owners[id] || deploymentplan.ID(saved.Baseline) != id || !deploymentplan.Matches(x.Baseline, saved.Baseline) {
			return bad()
		}
		x.Baseline = saved.Baseline
	}
	if rebuilt.SHA256() != f.Plan.SHA256() {
		return bad()
	}
	return nil
}

func (w *applicationWorkloadRecovery) stage() string {
	if w.Forward != nil {
		return registrationForwardStage
	}
	return applicationWorkloadStage
}

// Advance only the listener's public CRLs. The six updates already recorded
// under the previous grant become retains; the routing tail is untouched.
func (w *applicationWorkloadRecovery) registrationPlan(p *deploymentplan.Plan) (*deploymentplan.Plan, error) {
	if w.Forward != nil {
		if err := w.checkForward(p); err != nil {
			return nil, err
		}
		if w.Registration == nil || w.Registration.Bundle == nil {
			return nil, accountRegistrationCRLBlock("missing qualified listener repair")
		}
		// Qualification also runs this projection against the immutable
		// recorded plan. Never replace its six original updates in memory.
		copyPlan := *p
		copyPlan.Resources = append([]deploymentplan.Resource(nil), p.Resources...)
		p = &copyPlan
		for i := range w.Journal.Completed {
			x := &p.Resources[i]
			x.Action = "retain"
			x.Baseline = x.Desired
		}
	}
	if w.Registration == nil {
		return p, nil
	}
	sync := w.Registration
	old, err := accountRegistrationCRLResource(w.Plan)
	if err != nil {
		return nil, err
	}
	for i := range w.Journal.Completed {
		x := &p.Resources[i]
		if x.ID != old.ID {
			continue
		}
		if x.UID != old.UID || x.Action != "retain" || x.Phase != "configuration" {
			return nil, accountRegistrationCRLBlock("listener scope changed")
		}
		x.Baseline = old.Baseline
		if sync.Bundle != nil {
			if environmentPreflightBytesSHA256(sync.Bundle) != sync.TargetSHA {
				return nil, accountRegistrationCRLBlock("qualified public bundle changed")
			}
			x.Desired = registrationSecretWithCRL(old.Baseline, sync.Bundle)
			if sync.MountedSHA == sync.TargetSHA {
				// The signed successor is already mounted. Fence the new
				// baseline without scheduling a second Secret write.
				x.Baseline = deploymentplan.Clone(x.Desired)
			} else {
				x.Action = "update"
			}
			delete(deploymentplan.Map(x.Desired["metadata"]), "uid")
		}
		if sync.SecretSHA != deploymentplan.Digest(x.Baseline) {
			return nil, accountRegistrationCRLBlock("qualified listener baseline changed")
		}
		p.BindingsSHA256 = environmentCreateStageBindingsSHA(w.stage(), environmentCreateDefinitions(p))
		return p, nil
	}
	return nil, accountRegistrationCRLBlock("listener outside recorded writes")
}

// Both pending parents refer to the same accepted child. Verify both
// receipts against a private view, then persist them in one journal write.
// Neither failed child journal is modified or treated as accepted.
func (w *applicationWorkloadRecovery) closeForward(ctx context.Context, e *environmentCreateExecution, next *deploymentplan.Plan) error {
	f, err := readInterruptedForward(e)
	if err != nil || f.Plan.SHA256() != w.Forward.Plan.SHA256() || deploymentplan.Digest(f.Journal) != deploymentplan.Digest(w.Forward.Journal) {
		return productHistoryError("MQTT failure history changed")
	}
	view := *e
	view.Journal.Entries = append([]environmentCreateJournalEntry(nil), e.Journal.Entries...)
	now := time.Now().UTC()
	for _, source := range []struct {
		stage string
		p     *deploymentplan.Plan
		j     deploymentplan.Journal
	}{
		{applicationWorkloadStage, f.Plan, f.Journal}, {"workload", w.Plan, w.Journal},
	} {
		entry := createOpenBaoACKCompletionEntry(view.Journal, "kubernetes/"+source.stage)
		if entry == nil || entry.State != "pending" || len(entry.Receipt) != 0 || now.Before(entry.StartedAt) {
			return productHistoryError("missing pending workload stage")
		}
		raw, err := canonicalEnvironmentCreateJSON(mustProviderRecoveryJSON(workloadReceiptTo(source.p, source.j, next, registrationForwardStage)))
		if err != nil {
			return err
		}
		entry.Receipt, entry.State, entry.CompletedAt = raw, "completed", now
		j, exists, err := readEnvironmentCreateStageProgress(e.Store, &view, source.stage, source.p)
		if err != nil || !exists || deploymentplan.Digest(j) != deploymentplan.Digest(source.j) {
			return productHistoryError("registration receipt did not authenticate both original failures")
		}
	}
	if err = e.Check(ctx); err != nil {
		return err
	}
	e.Journal.Entries = view.Journal.Entries
	return e.save()
}
