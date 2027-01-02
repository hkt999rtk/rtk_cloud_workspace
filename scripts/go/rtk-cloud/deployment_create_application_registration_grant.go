package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func checkRegistrationJobAbsent(ctx context.Context, stack, review string, read registrationRead) error {
	if !environmentPreflightDigest.MatchString(review) {
		return renewalBlock("invalid registration review")
	}
	job, err := read(ctx, "Job/"+stack+"-video-cloud/pki-bootstrap-renew-"+review[:12])
	if err != nil {
		return err
	}
	if job != nil {
		return renewalBlock("registration grant Job already exists; retain its original outcome")
	}
	return nil
}

// Rebuild the registration repair from the authenticated MQTT writes. A
// later grant changes only the five existing ACK session fields. The API
// fix, original enrollment and unfinished routing definitions stay intact.
func (r *createApplicationResume) registrationSuccessor(source *deploymentplan.Plan, next environmentCreateServiceCeremony) (*deploymentplan.Plan, error) {
	w := r.workload
	p, err := w.registrationPlan(source)
	if err != nil || r.renewal.expiredForward == nil {
		return p, err
	}
	prior := r.renewal.expiredForward
	if w.Forward == nil || w.Registration == nil || r.records == nil || r.records.lifecycle == nil || len(r.records.lifecycle.Outputs) != 5 || prior.Intent.SessionID == next.BootstrapSessionID || !environmentBootstrapOwnerUUID.MatchString(next.BootstrapSessionID) || prior.Intent.IssuerID != next.Intermediate.ID || prior.Intent.RootSHA != next.Root.RootFingerprint {
		return nil, productHistoryError("invalid registration grant transition")
	}
	old := next
	old.BootstrapSessionID = prior.Intent.SessionID
	outputs := map[string]environmentCreateProductIdentity{}
	for _, out := range r.records.lifecycle.Outputs {
		outputs[out.ID] = out
	}
	consumers := map[string]int{}
	changed := 0
	for i := range w.Journal.Completed {
		x := &p.Resources[i]
		if x.Phase != "workload" || x.Action != "retain" {
			continue
		}
		desired := deploymentplan.Clone(x.Desired)
		if err := productSessionForwardACKInPlace(desired, outputs, consumers, old, next); err != nil {
			return nil, err
		}
		if deploymentplan.Digest(desired) != deploymentplan.Digest(x.Desired) {
			if x.ID == w.Journal.Failed {
				return nil, productHistoryError("unexpected API replay")
			}
			x.Action, x.Desired = "update", desired
			changed++
		}
	}
	if len(outputs) != 5 || len(consumers) != 5 || changed != 5 {
		return nil, productHistoryError("incomplete registration ACK handoff")
	}
	for id := range outputs {
		if consumers[id] != 1 {
			return nil, productHistoryError("ambiguous registration consumer")
		}
	}
	p.BindingsSHA256 = environmentCreateStageBindingsSHA(w.stage(), environmentCreateDefinitions(p))
	return p, nil
}

// Refuse to start a renewal unless the five updates and public CRL
// still match the exact registration projection admitted by preflight.
func (r *createApplicationResume) verifyRegistrationProjection() error {
	w := r.workload
	if w.Forward == nil || !environmentPreflightDigest.MatchString(w.qualifiedRegistration) {
		return productHistoryError("missing qualified MQTT history")
	}
	next := r.recordedACK.Ceremony
	next.BootstrapSessionID = r.renewal.recovery.RenewedIntent.SessionID
	repair, err := r.registrationSuccessor(w.Forward.Plan, next)
	if err != nil {
		return err
	}
	if repair.SHA256() != w.qualifiedRegistration {
		return productHistoryError("registration projection changed before ACK renewal")
	}
	return nil
}

// The new cleanup binding and reader exist only after the authorized
// handoff. Fold their accepted same-UID history, never copy live intent.
func (w *applicationWorkloadRecovery) includeRegistrationHandoff(p *deploymentplan.Plan, stages []completedRecordedSuccessorStage, reader string) error {
	if w.Forward == nil || len(stages) != 3 {
		return productHistoryError("missing registration handoff")
	}
	owners, err := workloadWrittenOwners(w.Forward.Plan, w.Forward.Journal, stages)
	if err != nil {
		return err
	}
	for i, o := range owners {
		x := &p.Resources[i]
		if deploymentplan.Digest(o.Desired) == deploymentplan.Digest(o.Before) {
			continue
		}
		ns := p.Stack + "-video-cloud/"
		switch x.ID {
		case "Deployment/" + ns + reader, "Deployment/" + ns + "pki-controller", "Role/" + ns + "bootstrap-cleanup":
		default:
			return productHistoryError("registration handoff changed an unrelated owner: " + x.ID)
		}
		if x.Action != "retain" || x.UID != o.UID || x.ID != o.ID {
			return productHistoryError("registration handoff overlaps a qualified update")
		}
		x.Baseline, x.Desired = o.Desired, o.Desired
	}
	p.BindingsSHA256 = environmentCreateStageBindingsSHA(w.stage(), environmentCreateDefinitions(p))
	return nil
}

// Read-only eligibility uses the recorded session for the live workload
// check and the unissued next session only for the proposed successor.
func (r *createApplicationResume) reviewElapsedRegistration(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, operator map[string]string, out io.Writer) error {
	if err := r.checkACKWindow(time.Now().UTC()); err != nil {
		return err
	}
	rt.ServiceCeremony = rt.AcceptedIssuerEnrollment
	if err := r.qualifyRecordedACK(ctx, cfg, parent, rt, nil); err != nil {
		return err
	}
	if err := r.compileRecordedWorkload(ctx, cfg, parent, rt, operator); err != nil {
		return err
	}
	a := r.renewal
	if err := a.prepare(ctx, cfg, parent, rt, a.recovery.Ceremony, r.allClients, out); err != nil {
		return err
	}
	if !singleApplicationSigningJob(a.definition.Object) {
		return sessionBlock("identity", "registration requires a single-attempt original-key Job")
	}
	if err := a.recheckPlacement(ctx, cfg, rt); err != nil {
		return err
	}
	if _, err := r.workloadProof(); err != nil {
		return err
	}
	fmt.Fprintf(out, "original_key=verified expired_ack=verified pending=5 unissued=true signing=false workload_compile=verified projection=%s\n", r.workload.qualifiedRegistration)
	return r.check(ctx, rt.Execution)
}
