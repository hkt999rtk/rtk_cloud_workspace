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

// Recognizing this boundary never authorizes writes. Both qualification and
// execution re-read the frozen child, its Lease, every owner and grant.
type applicationWorkloadRecovery struct {
	Plan                  *deploymentplan.Plan
	Journal               deploymentplan.Journal
	CRLs                  *deploymentplan.Plan
	Previous              *applicationRecordedACK
	Forward               *completedRecordedSuccessorStage
	Registration          *registrationCRLSync
	qualifiedRegistration string
	forwardElapsed        bool // Historical count only. The recorded successor must independently prove expiry.
}

func applicationProductCheckpoint(j environmentCreateJournal) *applicationProducts {
	if h := completedApplicationProducts(j); h != nil {
		return h
	}
	return interruptedApplicationWorkload(j)
}
func (h *applicationProducts) needsGrant() bool { return h.interrupted && h.forwardReview == "" }
func (h *applicationProducts) currentReview() string {
	if h.registrationReview != "" {
		return h.registrationReview
	}
	if h.forwardReview != "" {
		return h.forwardReview
	}
	return h.ackReview
}

func interruptedApplicationWorkload(j environmentCreateJournal) *applicationProducts {
	n := len(j.Entries)
	// A complete handoff after the failed MQTT rollout is reusable. Never
	// infer authorization from a partial grant or a second appended grant.
	if n >= 19 && j.Entries[n-9].Key == "kubernetes/"+applicationWorkloadStage {
		prefix := j
		prefix.Entries = j.Entries[:n-8]
		h := workloadCheckpoint(prefix)
		if h == nil || !h.registrationRetry {
			return nil
		}
		previous := sessionRenewalUUID(j.PlanSHA256, h.ackReview, h.session)
		previous = sessionRenewalUUID(j.PlanSHA256, h.forwardReview, previous)
		review := recordedWorkloadGrant(j, h, previous)
		if review == "" {
			return nil
		}
		h.registrationReview = review
		return h
	}
	return workloadCheckpoint(j)
}

func workloadCheckpoint(j environmentCreateJournal) *applicationProducts {
	n := len(j.Entries)
	retry := n >= 11 && j.Entries[n-1].Key == "kubernetes/"+applicationWorkloadStage
	if retry {
		x := j.Entries[n-1]
		if x.Phase != applicationWorkloadStage || x.State != "pending" || x.StartedAt.IsZero() || x.StartedAt.Before(j.Entries[n-2].CompletedAt) || !x.CompletedAt.IsZero() || len(x.Receipt) != 0 || !environmentPreflightDigest.MatchString(x.IntentSHA256) {
			return nil
		}
		n--
		j.Entries = j.Entries[:n]
		if j.Entries[n-9].Key != "kubernetes/workload" {
			return nil
		}
	}
	if n < 10 || j.Entries[n-9].Key != "kubernetes/workload" {
		return originalInterruptedWorkload(j)
	}
	// Only a complete original-key grant and its Controller handoff may
	// follow a failed rollout. Partial grants never select the signing path.
	prefix := j
	prefix.Entries = j.Entries[:n-8]
	h := originalInterruptedWorkload(prefix)
	if h == nil {
		return nil
	}
	previous := sessionRenewalUUID(j.PlanSHA256, h.ackReview, h.session)
	review := recordedWorkloadGrant(j, h, previous)
	if review == "" {
		return nil
	}
	h.registrationRetry = retry
	h.forwardReview = review
	return h
}

func recordedWorkloadGrant(j environmentCreateJournal, h *applicationProducts, previous string) string {
	n := len(j.Entries)
	tail := j.Entries[n-8:]
	review := strings.TrimPrefix(tail[2].Phase, applicationRenewalPrefix)
	if !environmentPreflightDigest.MatchString(review) || review == h.ackReview || review == h.review || review == h.routing || review == h.forwardReview {
		return ""
	}
	sid := sessionRenewalUUID(j.PlanSHA256, review, previous)
	keys := applicationGrantKeys(j, n-8, sid, review)
	if len(keys) != 7 {
		return ""
	}
	keys = append(keys, "kubernetes/application-product-ack-cleanup-"+review)
	seen := map[string]bool{}
	for i, x := range j.Entries[:n-8] {
		if x.Key == "kubernetes/"+applicationWorkloadStage && (!h.registrationRetry || i != n-9) {
			return ""
		}
		seen[x.Key] = true
	}
	at := j.Entries[n-9].StartedAt
	for i, x := range tail {
		if x.Key != keys[i] || seen[x.Key] || x.State != "completed" || x.StartedAt.Before(at) || x.CompletedAt.Before(x.StartedAt) || len(x.Receipt) == 0 || !environmentPreflightDigest.MatchString(x.IntentSHA256) || strings.HasPrefix(x.Key, "kubernetes/") && x.Phase != strings.TrimPrefix(x.Key, "kubernetes/") {
			return ""
		}
		seen[x.Key] = true
		at = x.CompletedAt
	}
	return review
}
func originalInterruptedWorkload(j environmentCreateJournal) *applicationProducts {
	n := len(j.Entries)
	if n < 3 || !j.CompletedAt.IsZero() {
		return nil
	}
	crl, w := j.Entries[n-2], j.Entries[n-1]
	if crl.Key != "kubernetes/"+productPublicCRLStage || crl.Phase != productPublicCRLStage || crl.State != "completed" || crl.StartedAt.IsZero() || crl.StartedAt.Before(j.Entries[n-3].CompletedAt) || !environmentPreflightDigest.MatchString(crl.IntentSHA256) || crl.CompletedAt.Before(crl.StartedAt) || len(crl.Receipt) == 0 ||
		w.Key != "kubernetes/workload" || w.Phase != "workload" || w.State != "pending" || w.StartedAt.Before(crl.CompletedAt) || !w.CompletedAt.IsZero() || len(w.Receipt) != 0 || !environmentPreflightDigest.MatchString(w.IntentSHA256) {
		return nil
	}
	j.Entries = j.Entries[:n-2]
	h := completedApplicationProducts(j)
	if h == nil || !h.cleanupDone {
		return nil
	}
	h.interrupted = true
	return h
}

// Resolve the owners recorded at write time, not the latest live UID.
// Pending creates must still be absent, including cluster-scoped resources.
func checkApplicationWorkloadOwners(ctx context.Context, p *deploymentplan.Plan, j deploymentplan.Journal, live []deploymentplan.Object, read func(context.Context, string) (deploymentplan.Object, error), stages ...completedRecordedSuccessorStage) error {
	if p == nil || j.PlanSHA256 != p.SHA256() || j.Failed != "Deployment/"+p.Stack+"-video-cloud/video-cloud-api" || j.InFlight != "" || j.AcceptanceStarted || j.Accepted || len(j.Completed) >= len(p.Resources) || len(j.Owners) != len(j.Completed) || j.Owners[j.Failed] == "" {
		return productHistoryError("expected an interrupted API rollout with all preceding writes recorded")
	}
	var owners []activeTransportRenewalResource
	if len(stages) > 0 {
		var err error
		owners, err = workloadWrittenOwners(p, j, stages)
		if err != nil {
			return err
		}
	}
	byID := map[string]deploymentplan.Object{}
	for _, o := range live {
		id := deploymentplan.ID(o)
		if byID[id] != nil {
			return productHistoryError("duplicate inventory owner: " + id)
		}
		byID[id] = o
	}
	for i, r := range p.Resources {
		if err := ctx.Err(); err != nil {
			return err
		}
		bad := func() error { return productHistoryError("workload owner or intent changed: " + r.ID) }
		if r.ID != deploymentplan.ID(r.Desired) {
			return bad()
		}
		current := byID[r.ID]
		if current == nil {
			var err error
			current, err = read(ctx, r.ID)
			if err != nil {
				return err
			}
		}
		m := deploymentplan.Map(current["metadata"])
		if current != nil && (deploymentplan.ID(current) != r.ID || m["deletionTimestamp"] != nil) {
			return bad()
		}
		if i < len(j.Completed) {
			if owners != nil {
				r.Desired = owners[i].Desired
			}
			uid := j.Owners[r.ID]
			if j.Completed[i] != r.ID || !environmentBootstrapOwnerUUID.MatchString(uid) || r.UID != "" && uid != r.UID || m["uid"] != uid || !deploymentplan.Matches(r.Desired, current) {
				return bad()
			}
		} else if r.Phase != "routing" || r.Action != "create" && r.Action != "retain" {
			return bad()
		} else if r.Action == "create" {
			if current != nil || r.UID != "" || r.Baseline != nil {
				return bad()
			}
		} else if !environmentBootstrapOwnerUUID.MatchString(r.UID) || m["uid"] != r.UID || !deploymentplan.Matches(r.Baseline, current) {
			return bad()
		}
	}
	return nil
}

func (w *applicationWorkloadRecovery) inspect(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt environmentCreateBootstrapRuntime, h *applicationProducts, out io.Writer) error {
	e := rt.Execution
	bad := func() error {
		return productHistoryError("interrupted workload differs from the original Release, product CRL receipt or ACK scope")
	}
	crls, _, err := managedTransportPostAcceptedStage(e.Store, e, "kubernetes/"+productPublicCRLStage)
	if err != nil {
		return err
	}
	p, err := readEnvironmentCreateStageInput(e.Store, e, "workload")
	if err != nil || p == nil || p.ConfigurationSHA256 != parent.ConfigurationSHA256 || p.ReleaseSHA256 != deploymentplan.Digest(parent.Release) || crls.ReleaseSHA256 != p.ReleaseSHA256 || crls.ConfigurationSHA256 != p.ConfigurationSHA256 {
		return bad()
	}
	j, exists, err := readEnvironmentCreateStageProgress(e.Store, e, "workload", p)
	if err != nil || !exists {
		return bad()
	}
	program, err := readFreshProductProgram(e.Store, e)
	if err != nil {
		return err
	}
	l := &program.Lifecycle
	if productIdentityScope(l) != h.scope || len(l.Outputs) != 5 {
		return bad()
	}
	installed, err := readProductInstalled(e.Store, l)
	if err != nil {
		return err
	}
	s := installed.Ceremony
	if s.BootstrapSessionID != h.session {
		return bad()
	}
	s.BootstrapSessionID = sessionRenewalUUID(e.Journal.PlanSHA256, h.ackReview, h.session)
	state, _, err := readManagedSessionState(ctx, cfg, rt, s.BootstrapSessionID)
	if err != nil {
		return err
	}
	if err := verifyRecordedWorkloadConsumers(h, p, l, s, state); err != nil {
		return err
	}
	fmt.Fprintf(out, "product_crls=accepted ack_consumers=%d installed=0 expires=%s\n", len(l.Outputs), state.Expires.UTC().Format(time.RFC3339))
	live, err := rt.Backend.Inventory(ctx, p.Stack)
	if err != nil {
		return err
	}
	var stages []completedRecordedSuccessorStage
	if h.forwardReview != "" {
		stages, err = workloadGrantStages(e, h.forwardReview)
		if err != nil {
			return err
		}
	}
	if h.registrationRetry {
		w.Plan, w.Journal = p, j
		w.Forward, err = readInterruptedForward(e)
		if err != nil {
			return err
		}
		next := s
		next.BootstrapSessionID = sessionRenewalUUID(e.Journal.PlanSHA256, h.forwardReview, s.BootstrapSessionID)
		expected, err := w.project(l, s, next, stages)
		if err != nil {
			return err
		}
		if err = w.checkForward(expected); err != nil {
			return err
		}
		w.forwardElapsed = h.registrationReview == "" && state.OtherActive == 0
		stages = append(stages, *w.Forward)
		if h.registrationReview != "" {
			more, err := workloadGrantStages(e, h.registrationReview)
			if err != nil {
				return err
			}
			stages = append(stages, more...)
		}
	}
	if err = checkApplicationWorkloadOwners(ctx, p, j, live, rt.Backend.Read, stages...); err != nil {
		return err
	}
	fmt.Fprintf(out, "workload_writes=%d pending_routing=%d owners=verified failed=%s\n", len(j.Completed), len(p.Resources)-len(j.Completed), j.Failed)
	if state.Expires.After(time.Now()) {
		return sessionBlock("identity", "an existing ACK grant cannot be replaced before expiry")
	}
	fmt.Fprintln(out, "previous_ack_authorization=expired")
	w.Plan, w.Journal, w.CRLs = p, j, crls
	return e.Check(ctx)
}

const applicationWorkloadStage = "application-workload-forward"

func (r *createApplicationResume) startWorkloadReview(ctx context.Context, cfg deploymentConfig, parent *environmentCreatePlan, rt *environmentCreateBootstrapRuntime, h *applicationProducts, out io.Writer) error {
	w := &applicationWorkloadRecovery{}
	if err := w.inspect(ctx, cfg, parent, *rt, h, out); err != nil {
		return err
	}
	r.workload = w
	return nil
}

// Only the recorded prefix may advance older owners. ReadExecution and the
// original parent intent/Lease authenticate each write. This is not acceptance.
func includeApplicationWorkloadWrites(e *environmentCreateExecution, out map[string]completedRecordedSuccessorStage) error {
	const key = "kubernetes/workload"
	entry := createOpenBaoACKCompletionEntry(e.Journal, key)
	if entry == nil || entry.State != "pending" {
		return nil
	}
	history := e.Journal
	for i, x := range history.Entries {
		if x.Key == key {
			history.Entries = history.Entries[:i+1]
			break
		}
	}
	if interruptedApplicationWorkload(history) == nil {
		return nil
	}
	p, err := readEnvironmentCreateStageInput(e.Store, e, "workload")
	if err != nil || p == nil {
		return productHistoryError("missing original workload input")
	}
	j, exists, err := readEnvironmentCreateStageProgress(e.Store, e, "workload", p)
	if err != nil || !exists || j.Failed != "Deployment/"+p.Stack+"-video-cloud/video-cloud-api" || j.AcceptanceStarted || j.Accepted || len(j.Completed) >= len(p.Resources) || len(j.Owners) != len(j.Completed) || j.Owners[j.Failed] == "" {
		return productHistoryError("original workload write history changed")
	}
	out[key] = completedRecordedSuccessorStage{Plan: p, Journal: j, Written: true}
	if h := interruptedApplicationWorkload(e.Journal); h != nil && h.registrationRetry {
		stage, err := readInterruptedForward(e)
		if err != nil {
			return err
		}
		out["kubernetes/"+applicationWorkloadStage] = *stage
	}
	return nil
}

func verifyWorkloadConsumers(p *deploymentplan.Plan, l *createNormalTailProductLifecycle, s environmentCreateServiceCeremony, state managedSessionState) error {
	bad := func() error { return productHistoryError("interrupted workload consumer or ACK grant changed") }
	outputs := map[string]environmentCreateProductIdentity{}
	consumers := map[string]int{}
	var subjects []string
	for _, o := range l.Outputs {
		if _, duplicate := outputs[o.ID]; duplicate {
			return bad()
		}
		outputs[o.ID] = o
		subjects = append(subjects, o.Subject)
	}
	slices.Sort(subjects)
	for _, r := range p.Resources {
		if err := productSessionForwardACKInPlace(deploymentplan.Clone(r.Desired), outputs, consumers, s, s); err != nil {
			return err
		}
	}
	for id := range outputs {
		if consumers[id] != 1 {
			return bad()
		}
	}
	if len(outputs) != 5 || state.Session != s.BootstrapSessionID || state.Issuer != s.Intermediate.ID || state.Root != s.Root.RootFingerprint || !slices.Equal(state.Subjects, subjects) || state.OtherActive != 0 || state.Expires.IsZero() || len(state.Installed) != 0 || state.Status != "active" && state.Status != "expired" {
		return bad()
	}
	return nil
}

func verifyRecordedWorkloadConsumers(h *applicationProducts, p *deploymentplan.Plan, l *createNormalTailProductLifecycle, s environmentCreateServiceCeremony, state managedSessionState) error {
	if h.forwardReview != "" {
		if state.OtherActive != 1 && !(h.registrationRetry && h.registrationReview == "" && state.OtherActive == 0) || state.Status != "expired" {
			return sessionBlock("identity", "expected one recorded successor to the expired workload grant")
		}
		state.OtherActive = 0 // The successor and its exact expiration are authenticated before use.
	}
	return verifyWorkloadConsumers(p, l, s, state)
}
