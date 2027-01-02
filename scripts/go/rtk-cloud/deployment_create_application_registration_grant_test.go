package main

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestRegistrationGrantElapsed(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			now := time.Now().UTC()
			pending := []string{"service:mqtt", "service:ota", "service:shadow", "service:video-storage", "service:webrtc"}
			parent := deploymentplan.Digest(env)
			h := &applicationProducts{interrupted: true, registrationRetry: true, forwardReview: deploymentplan.Digest("MQTT" + env), ackReview: deploymentplan.Digest("original" + env)}
			w := &applicationWorkloadRecovery{forwardElapsed: true}
			intent := createServiceSessionIntent{SessionID: sessionRenewalUUID(parent, h.forwardReview, "prior"), IssuerID: env + "-issuer", RootSHA: deploymentplan.Digest(env + "-root"), Subjects: pending}
			saved := managedSessionState{Session: intent.SessionID, Issuer: intent.IssuerID, Root: intent.RootSHA, Fingerprint: deploymentplan.Digest("grant"), Status: "active", Subjects: pending, Expires: now.Add(-time.Minute)}
			a := &applicationSessionRenewal{pending: pending, prior: &applicationFactorySession{}, expiredACK: &expiredProductSession{}, expiredProduct: &expiredProductSession{}}
			r := createApplicationResume{products: h, workload: w, renewal: a, recordedACK: &applicationRecordedACK{State: saved, Intent: intent}}
			if r.needsACKGrant() || r.checkACKWindow(now) == nil {
				t.Fatal("zero active count alone authorized renewal")
			}
			for _, status := range []string{"active", "expired"} {
				current := saved
				current.Status = status
				if err := a.verifyElapsedACK(h, w, h.forwardReview, intent, saved, &current, now); err != nil {
					t.Fatal(err)
				}
			}
			for _, field := range []string{"session", "issuer", "root", "time", "fingerprint", "live", "ack", "scope", "active", "unknown"} {
				current, record := saved, saved
				switch field {
				case "session":
					current.Session = "unrelated"
				case "issuer":
					current.Issuer = "other"
				case "root":
					current.Root = "other"
				case "time":
					current.Expires = current.Expires.Add(time.Second)
				case "fingerprint":
					current.Fingerprint = deploymentplan.Digest("other")
				case "live":
					current.Expires = now.Add(time.Minute)
					record.Expires = current.Expires
				case "ack":
					current.Installed = pending[:1]
				case "scope":
					current.Subjects = pending[1:]
				case "active":
					current.OtherActive = 1
				case "unknown":
					current.Status = "revoked"
				}
				if a.verifyElapsedACK(h, w, h.forwardReview, intent, record, &current, now) == nil {
					t.Fatal("admitted", field)
				}
			}
			a.expiredForward = &expiredProductSession{Intent: intent, State: saved}
			if !r.needsACKGrant() || r.checkACKWindow(now) != nil {
				t.Fatal("verified elapsed successor refused")
			}
			h.registrationReview = deploymentplan.Digest("already issued")
			if r.needsACKGrant() || r.checkACKWindow(now) == nil {
				t.Fatal("grant replay")
			}
		})
	}
}

func checkRegistrationGrantProjection(t *testing.T, f *productSessionWorkloadFixture, original *applicationWorkloadRecovery, old, forward environmentCreateServiceCeremony) {
	t.Helper()
	for _, published := range []bool{false, true} {
		name := "repair"
		if published {
			name = "already-published"
		}
		t.Run(name, func(t *testing.T) { checkRegistrationGrantMode(t, f, original, old, forward, published) })
	}
}

func checkRegistrationGrantMode(t *testing.T, f *productSessionWorkloadFixture, original *applicationWorkloadRecovery, old, forward environmentCreateServiceCeremony, published bool) {
	t.Helper()
	type obj = deploymentplan.Object
	p := *original.Plan
	p.Resources = slices.Clone(p.Resources)
	j := original.Journal
	j.Completed = slices.Clone(j.Completed)
	j.Owners = map[string]string{}
	for id, uid := range original.Journal.Owners {
		j.Owners[id] = uid
	}
	x := &p.Resources[214]
	uid := j.Owners[x.ID]
	delete(j.Owners, x.ID)
	fixture, service, crls, stale, fresh := registrationSyncFixture(t)
	secret := obj{"kind": "Secret", "metadata": obj{"name": serviceRegistrationTLSSecretName, "namespace": p.Stack + "-account-manager", "uid": uid}, "data": obj{"client.crl": base64.StdEncoding.EncodeToString(stale), "tls.key": "original"}}
	*x = deploymentplan.Resource{ID: deploymentplan.ID(secret), Action: "retain", Phase: "configuration", UID: uid, Baseline: secret, Desired: deploymentplan.Clone(secret)}
	j.Completed[214], j.Owners[x.ID] = x.ID, uid
	parent := f.e.Journal.PlanSHA256
	h := applicationProducts{interrupted: true, registrationRetry: true, session: "11111111-3333-4333-8333-111111111111", ackReview: deploymentplan.Digest("ACK"), forwardReview: deploymentplan.Digest("MQTT")}
	first := old
	first.BootstrapSessionID = sessionRenewalUUID(parent, h.ackReview, h.session)
	forward.BootstrapSessionID = sessionRenewalUUID(parent, h.forwardReview, first.BootstrapSessionID)
	outputs := map[string]environmentCreateProductIdentity{}
	for _, o := range f.l.Outputs {
		outputs[o.ID] = o
	}
	consumers := map[string]int{}
	for i := range j.Completed {
		x := &p.Resources[i]
		x.Desired = deploymentplan.Clone(x.Desired)
		if err := productSessionForwardACKInPlace(x.Desired, outputs, consumers, old, first); err != nil {
			t.Fatal(err)
		}
	}
	old = first
	j.PlanSHA256 = p.SHA256()
	w := &applicationWorkloadRecovery{Plan: &p, Journal: j, Previous: &applicationRecordedACK{Ceremony: old}, forwardElapsed: true}
	prev, err := w.project(f.l, old, forward, nil)
	if err != nil {
		t.Fatal(err)
	}
	fj := j
	fj.Failed = "Deployment/" + p.Stack + "-video-cloud/video-cloud-mqttfoundation"
	fj.PlanSHA256 = prev.SHA256()
	w.Forward = &completedRecordedSuccessorStage{Plan: prev, Journal: fj, Written: true}
	if published {
		listener := registrationSecretWithCRL(secret, fresh)
		err = w.bindPublishedRegistration(listener, "pod", fresh, crls, service, fixture.now)
	} else {
		err = w.bindRegistration(secret, "pod", stale, fresh)
	}
	if err != nil {
		t.Fatal(err)
	}
	next := forward
	next.CustodyReader = "worker-225"
	a := &applicationSessionRenewal{expiredForward: &expiredProductSession{Intent: createServiceSessionIntent{SessionID: forward.BootstrapSessionID, IssuerID: forward.Intermediate.ID, RootSHA: forward.Root.RootFingerprint}}}
	r := createApplicationResume{workload: w, renewal: a, records: &applicationProductRecords{lifecycle: f.l}}
	h.registrationReview = a.expiredForward.review(r.allClients)
	next.BootstrapSessionID = sessionRenewalUUID(parent, h.registrationReview, forward.BootstrapSessionID)
	before := deploymentplan.Digest([]any{w, f.renewal.Original.Outputs})
	repair, err := r.registrationSuccessor(prev, next)
	if err != nil {
		t.Fatal(err)
	}
	repeat, err := r.registrationSuccessor(prev, next)
	if err != nil || repeat.SHA256() != repair.SHA256() {
		t.Fatal("unstable continuation", err)
	}
	var live []obj
	changed := 0
	for i, resource := range repair.Resources {
		prior := prev.Resources[i]
		if i >= 365 {
			if deploymentplan.Digest(resource) != deploymentplan.Digest(prior) {
				t.Fatal("routing changed")
			}
			continue
		}
		if resource.UID != j.Owners[resource.ID] {
			t.Fatal("UID drift")
		}
		o := deploymentplan.Clone(prior.Desired)
		deploymentplan.Map(o["metadata"])["uid"] = resource.UID
		live = append(live, o)
		switch {
		case i == 214:
			raw, _ := kubernetesSecretBytes(resource.Desired, "client.crl")
			want := "update"
			if published {
				want = "retain"
				live[i] = registrationSecretWithCRL(o, fresh)
				if deploymentplan.Digest(live[i]) != deploymentplan.Digest(resource.Baseline) {
					t.Fatal("stale baseline")
				}
			}
			if resource.Action != want || string(raw) != string(fresh) || deploymentplan.Map(resource.Desired["data"])["tls.key"] != "original" {
				t.Fatal("CRL repair changed")
			}
		case prior.Action == "update" && prior.ID != j.Failed:
			expected := strings.ReplaceAll(string(mustProviderRecoveryJSON(prior.Desired)), forward.BootstrapSessionID, next.BootstrapSessionID)
			if resource.Action != "update" || string(mustProviderRecoveryJSON(resource.Desired)) != expected {
				t.Fatal("consumer drift", resource.ID)
			}
			changed++
		default:
			if resource.Action != "retain" || deploymentplan.Digest(resource.Desired) != deploymentplan.Digest(prior.Desired) {
				t.Fatal("replayed", resource.ID)
			}
		}
	}
	if changed != 5 || deploymentplan.Digest([]any{w, f.renewal.Original.Outputs}) != before {
		t.Fatal("history or consumer count changed", changed)
	}
	if _, err = transitionACKConsumers(repair, f.l, forward, next, live); err != nil {
		t.Fatal("registration transition", err)
	}
	a.expiredACK = &expiredProductSession{}
	a.recovery.RenewedIntent.SessionID = next.BootstrapSessionID
	r.products = &applicationProducts{registrationRetry: true, interrupted: true}
	r.recordedACK = &applicationRecordedACK{Ceremony: forward}
	w.CRLs = &deploymentplan.Plan{}
	for _, id := range []string{"mqtt", "shadow"} {
		job := obj{"kind": "Job", "metadata": obj{"name": id}}
		w.CRLs.Resources = append(w.CRLs.Resources, deploymentplan.Resource{ID: deploymentplan.ID(job), Desired: job, Action: "create", Phase: "bootstrap"})
	}
	r.productCRLSHA = productCRLProof(productInitializerJobs(environmentCreateDefinitions(w.CRLs)))
	if _, err := r.workloadProof(); err != nil || w.qualifiedRegistration != repair.SHA256() {
		t.Fatal("236 qualification differs from execution", err)
	}
	if err := r.verifyRegistrationProjection(); err != nil {
		t.Fatal(err)
	}
	r.ackSession = &next
	a.recovery.Review = h.registrationReview
	initial := deploymentplan.Digest(live)
	projected, err := r.transitionRecordedACK(parent, &h, live)
	if err != nil || deploymentplan.Digest(live) != initial || deploymentplan.Digest(projected) == initial {
		t.Fatal("registration transition changed the source", err)
	}
	for _, bad := range []string{"session", "review", "missing grant", "previous", "issuer", "wrong API", "lost reader", "duplicate product", "foreign session", "missing history", "changed proof"} {
		t.Run(bad, func(t *testing.T) {
			copyH, copyA, copyW, copyR := h, *a, *w, r
			grant := *a.expiredForward
			copyA.expiredForward = &grant
			copyR.renewal, copyR.workload = &copyA, &copyW
			switch bad {
			case "session":
				copyA.recovery.RenewedIntent.SessionID = "foreign"
			case "review":
				copyH.registrationReview = deploymentplan.Digest("unexpected")
			case "missing grant":
				copyA.expiredForward = nil
			case "previous":
				grant.Intent.SessionID = "foreign"
			case "issuer":
				grant.Intent.IssuerID = "other"
				if copyR.verifyRegistrationProjection() == nil {
					t.Fatal(bad)
				}
				return
			case "wrong API":
				copyW.Journal.Failed = fj.Failed
			case "lost reader":
				copyW.Previous = nil
			case "duplicate product":
				records := *r.records
				l := *f.l
				l.Outputs = slices.Clone(l.Outputs)
				l.Outputs[0] = l.Outputs[1]
				records.lifecycle = &l
				copyR.records = &records
			case "foreign session":
				copyH.registrationReview = ""
				copyA.recovery.Review = h.forwardReview
			case "missing history":
				copyW.Forward = nil
				if copyR.verifyRegistrationProjection() == nil {
					t.Fatal(bad)
				}
			case "changed proof":
				copyW.qualifiedRegistration = deploymentplan.Digest("other")
				if copyR.verifyRegistrationProjection() == nil {
					t.Fatal(bad)
				}
				if _, err := copyR.projectAuthorizedWorkload(forward, nil, nil); err == nil {
					t.Fatal(bad)
				}
				return
			}
			if _, err := copyR.transitionRecordedACK(parent, &copyH, live); err == nil {
				t.Fatal(bad)
			}
		})
	}
	current := h
	current.registrationReview = ""
	a.recovery.Review = h.forwardReview
	a.recovery.RenewedIntent.SessionID = forward.BootstrapSessionID
	r.ackSession = &forward
	if unchanged, err := r.transitionRecordedACK(parent, &current, live); err != nil || deploymentplan.Digest(unchanged) != initial {
		t.Fatal("replayed active grant", err)
	}
	r.ackSession = &next
	a.recovery.Review = h.registrationReview
	a.recovery.RenewedIntent.SessionID = next.BootstrapSessionID
	w.Registration.Bundle[0] ^= 1
	if r.verifyRegistrationProjection() == nil {
		t.Fatal("changed CRL before renewal")
	}
	if _, err := r.workloadProof(); err == nil || w.qualifiedRegistration != "" {
		t.Fatal("replaced CRL admitted")
	}
	w.Registration.Bundle[0] ^= 1
	if r.verifyRegistrationProjection() == nil {
		t.Fatal("lost qualification")
	}
	if _, err = r.workloadProof(); err != nil {
		t.Fatal(err)
	}
	stages := make([]completedRecordedSuccessorStage, 3)
	for i := range stages {
		plan := &deploymentplan.Plan{}
		history := deploymentplan.Journal{Accepted: true}
		if i == 2 {
			base := repair.Resources[225]
			updated := deploymentplan.Clone(base.Desired)
			deploymentplan.Map(updated["metadata"])["annotations"] = obj{"grant": "accepted"}
			plan.Resources = []deploymentplan.Resource{{ID: base.ID, Action: "update", UID: base.UID, Baseline: base.Desired, Desired: updated}}
			history.Completed = []string{base.ID}
			history.Owners = map[string]string{base.ID: base.UID}
		}
		history.PlanSHA256 = plan.SHA256()
		stages[i] = completedRecordedSuccessorStage{Plan: plan, Journal: history}
	}
	if _, err := r.projectAuthorizedWorkload(forward, nil, nil); err == nil {
		t.Fatal("missing grant stages")
	}
	applied, err := r.projectAuthorizedWorkload(forward, nil, stages)
	if err != nil {
		t.Fatal("authorized projection", err)
	}
	if err := w.includeRegistrationHandoff(repair, stages, "worker-225"); err != nil || repair.Resources[225].Action != "retain" || deploymentplan.Digest(repair.Resources[225].Desired) != deploymentplan.Digest(stages[2].Plan.Resources[0].Desired) {
		t.Fatal("accepted handoff replayed", err)
	}
	if applied.SHA256() != repair.SHA256() {
		t.Fatal("approved handoff changed projection")
	}
	if w.includeRegistrationHandoff(repeat, stages, "other-reader") == nil {
		t.Fatal("unrelated owner admitted")
	}
	stages[2].Journal.Owners[repair.Resources[225].ID] = "foreign"
	if w.includeRegistrationHandoff(repeat, stages, "worker-225") == nil || w.includeRegistrationHandoff(repeat, stages[:2], "worker-225") == nil {
		t.Fatal("unverified handoff")
	}
	if _, err = r.registrationSuccessor(prev, forward); err == nil {
		t.Fatal("same session accepted")
	}
}

// Start with the independently verified original-key candidate from the
// native 227 fixture. Append only synthetic history, without executing a Job.
func checkElapsedRegistrationCandidate(t *testing.T, j environmentCreateJournal, r createApplicationResume, birth environmentCreateServiceCeremony) {
	t.Helper()
	a := *r.renewal
	r.renewal = &a
	rec := &a.recovery
	old := a.expiredACK.Intent.SessionID
	j = appendTestACKGrant(t, j, r.products.ackReview, rec.Review, old, rec.RenewedIntent.SessionID)
	j.Entries = append(j.Entries, environmentCreateJournalEntry{Key: "kubernetes/" + applicationWorkloadStage, Phase: applicationWorkloadStage, State: "pending", StartedAt: j.Entries[len(j.Entries)-1].CompletedAt, IntentSHA256: deploymentplan.Digest("interrupted MQTT")})
	h := applicationProductCheckpoint(j)
	if len(j.Entries) != 236 || h == nil || !h.registrationRetry || h.forwardReview != rec.Review {
		t.Fatal("missing MQTT checkpoint")
	}
	r.products = h
	r.workload = &applicationWorkloadRecovery{forwardElapsed: true}
	intent := rec.RenewedIntent
	state := managedSessionState{Session: intent.SessionID, Issuer: intent.IssuerID, Root: intent.RootSHA, Subjects: intent.Subjects, Fingerprint: deploymentplan.Digest("elapsed bootstrap"), Expires: time.Now().Add(-time.Minute), Status: "active"}
	prior := &expiredProductSession{Birth: applicationProductBinding{Review: h.forwardReview, SessionID: intent.SessionID, ReaderUID: a.mount.ReaderUID}, Intent: intent, State: state}
	a.expiredForward = prior
	r.recordedACK = &applicationRecordedACK{Intent: intent, State: state}
	e := &environmentCreateExecution{Journal: j}
	before := deploymentplan.Digest([]any{j, a.source, a.prior, r.records.installed, rec.OriginalKeySHA, rec.OriginalCSRSHA})
	rec.Review = a.prior.Review
	rec.RenewedIntent = rec.Intent
	if !r.needsACKGrant() || r.checkACKWindow(time.Now()) != nil {
		t.Fatal("missing authorization scope")
	}
	badRenewal := a
	if badRenewal.selectSuccessor(e, "different inventory") == nil {
		t.Fatal("foreign inventory authorized")
	}
	if err := a.selectSuccessor(e, r.allClients); err != nil {
		t.Fatal(err)
	}
	if rec.Review != prior.review(r.allClients) || rec.RenewedIntent.SessionID != sessionRenewalUUID(j.PlanSHA256, rec.Review, intent.SessionID) || len(rec.StaleSeeds) != 4 || !slices.Equal(rec.RenewedIntent.Subjects, []string{"service:mqtt", "service:ota", "service:shadow", "service:video-storage", "service:webrtc"}) {
		t.Fatal("wrong successor scope")
	}
	obj, image, _ := applicationOriginalSessionFixture(t, j.Environment, &a)
	deploymentplan.Map(obj["spec"])["backoffLimit"] = 0
	def, err := applicationSessionJob(obj, j.PlanSHA256, j.Stack, image, rec)
	if err != nil {
		t.Fatal(err)
	}
	candidate := *rec.Candidate
	candidate.Resources = []deploymentplan.Resource{{ID: deploymentplan.ID(def.Object), Action: "create", Desired: def.Object}}
	rec.Candidate = &candidate
	if err := r.checkProductCandidate(e, &birth); err != nil {
		t.Fatal("236 candidate", err)
	}
	if before != deploymentplan.Digest([]any{j, a.source, a.prior, r.records.installed, rec.OriginalKeySHA, rec.OriginalCSRSHA}) || len(a.source.Installed) != 8 || len(a.prior.State.Installed) != 1 {
		t.Fatal("original grant, enrollment or ACKs changed")
	}
	for _, field := range []string{"session", "reader", "recorded session", "missing history"} {
		bad := r
		grant := *r.recordedACK
		bad.recordedACK = &grant
		wrong := a
		bad.renewal = &wrong
		switch field {
		case "session":
			wrong.recovery.RenewedIntent.SessionID = old
		case "reader":
			wrong.mount.ReaderUID = "foreign"
		case "recorded session":
			grant.Intent.SessionID = old
		case "missing history":
			wrong.expiredACK = nil
		}
		if bad.checkProductCandidate(e, &birth) == nil {
			t.Fatal("admitted", field)
		}
	}
	candidate.Resources = append(candidate.Resources, candidate.Resources[0])
	if r.checkProductCandidate(e, &birth) == nil {
		t.Fatal("second Job admitted")
	}
	candidate.Resources = candidate.Resources[:1]
	prior.State.Installed = []string{a.pending[0]}
	if r.checkProductCandidate(e, &birth) == nil {
		t.Fatal("partial ACK replay")
	}
	prior.State.Installed = nil
	// A full second handoff selects only the recorded authorization. A
	// missing predecessor, changed grant or credential must block reuse.
	e.Journal = appendTestACKGrant(t, j, h.ackReview, rec.Review, old, rec.RenewedIntent.SessionID)
	r.products = applicationProductCheckpoint(e.Journal)
	if r.products == nil || r.products.registrationReview != rec.Review || r.needsACKGrant() {
		t.Fatal("registration grant was not retained")
	}
	r.workload.Previous = &applicationRecordedACK{Intent: a.expiredACK.Intent}
	r.workload.forwardElapsed = false
	rec.Candidate = nil
	renewal := birth
	renewal.BootstrapSessionID = rec.RenewedIntent.SessionID
	state.Session = renewal.BootstrapSessionID
	state.Expires = time.Now().Add(time.Hour)
	state.Fingerprint = deploymentplan.Digest("verified registration credential")
	grant := &applicationRecordedACK{Intent: rec.RenewedIntent, State: state, Ceremony: renewal, Mount: a.mount}
	r.recordedACK = grant
	rt := environmentCreateBootstrapRuntime{Execution: e, ExecutionSHA256: j.PlanSHA256, applicationResume: &r, Custody: &environmentCustodyBinding{Generation: j.PlanSHA256}}
	plan := &environmentCreatePlan{}
	cfg := deploymentConfig{Environment: j.Environment}
	a.expiredForward = nil
	if r.qualifyRecordedACK(t.Context(), cfg, plan, rt, nil) == nil || r.checkRecordedACK(e, &birth) == nil {
		t.Fatal("missing MQTT grant")
	}
	a.expiredForward = prior
	if err := r.qualifyRecordedACK(t.Context(), cfg, plan, rt, nil); err == nil || len(rec.StaleSeeds) != 4 {
		t.Fatal("missing cleanup accepted", err)
	}
	grant.Cleanup = &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: j.Environment, Stack: j.Stack}}
	if err := r.checkRecordedACK(e, &birth); err != nil {
		t.Fatal("recorded registration grant", err)
	}
	prior.Birth.Review = h.ackReview
	if r.checkRecordedACK(e, &birth) == nil {
		t.Fatal("changed predecessor accepted")
	}
	prior.Birth.Review = h.forwardReview
	grant.State.Fingerprint = prior.State.Fingerprint
	if r.checkRecordedACK(e, &birth) == nil {
		t.Fatal("old credential accepted")
	}
	if err := a.selectSuccessor(e, r.allClients); err == nil {
		t.Fatal("repeated registration grant")
	}
}

func TestRegistrationGrantRejectsIncompleteReview(t *testing.T) {
	r := createApplicationResume{products: &applicationProducts{registrationRetry: true, interrupted: true, ackReview: deploymentplan.Digest("ack"), forwardReview: deploymentplan.Digest("mqtt")}}
	rt := environmentCreateBootstrapRuntime{}
	review := func() error {
		return r.reviewElapsedRegistration(t.Context(), deploymentConfig{}, &environmentCreatePlan{}, rt, nil, nil)
	}
	if err := review(); err == nil || !strings.Contains(err.Error(), "recorded ACK authorization") {
		t.Fatal(err)
	}
	r.renewal = &applicationSessionRenewal{expiredACK: &expiredProductSession{}, expiredForward: &expiredProductSession{}}
	r.workload = &applicationWorkloadRecovery{forwardElapsed: true}
	r.recordedACK = &applicationRecordedACK{State: managedSessionState{Expires: time.Now().Add(-time.Hour)}}
	if err := review(); err == nil || !strings.Contains(err.Error(), "original custody") {
		t.Fatal(err)
	}
	if err := checkRegistrationJobAbsent(t.Context(), "unknown", "", nil); err == nil {
		t.Fatal("missing review accepted")
	}
}
func TestRegistrationGrantCannotReplayJob(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		stack := "video-cloud-" + env
		review := deploymentplan.Digest(stack)
		for _, name := range []string{"absent", "pending", "failed", "complete", "timeout"} {
			calls := 0
			err := checkRegistrationJobAbsent(t.Context(), stack, review, func(_ context.Context, id string) (deploymentplan.Object, error) {
				calls++
				if id != "Job/"+stack+"-video-cloud/pki-bootstrap-renew-"+review[:12] {
					t.Fatal("wrong Job or environment", id)
				}
				switch name {
				case "absent":
					return nil, nil
				case "timeout":
					return nil, context.DeadlineExceeded
				default:
					return deploymentplan.Object{"kind": "Job", "status": name}, nil
				}
			})
			if calls != 1 || (name == "absent") != (err == nil) || name == "timeout" && err != context.DeadlineExceeded {
				t.Fatal(env, name, err, calls)
			}
		}
	}
}
