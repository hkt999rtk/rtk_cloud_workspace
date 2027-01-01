package main

import (
	"context"
	"fmt"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"slices"
	"testing"
	"time"
)

func TestApplicationWorkloadOwnerReview(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			var p deploymentplan.Plan
			p.Environment = env
			p.Stack = "video-cloud-" + env
			var live []deploymentplan.Object
			j := deploymentplan.Journal{Owners: map[string]string{}}
			for i := 0; i < 370; i++ {
				kind, name, phase := "Deployment", fmt.Sprintf("worker-%d", i), "workload"
				if i == 348 {
					name = "video-cloud-api"
				}
				if i >= 365 {
					kind, phase = "Ingress", "routing"
				}
				obj := deploymentplan.Object{"kind": kind, "metadata": deploymentplan.Object{"namespace": p.Stack + "-video-cloud", "name": name}, "spec": deploymentplan.Object{"setting": "original"}}
				id := deploymentplan.ID(obj)
				r := deploymentplan.Resource{ID: id, Desired: obj, Phase: phase, Action: "create"}
				if i == 348 {
					j.Failed = id
				}
				if i < 365 || i == 369 {
					uid := fmt.Sprintf("12345678-1234-4000-9000-%012d", i)
					observed := deploymentplan.Clone(obj)
					deploymentplan.Map(observed["metadata"])["uid"] = uid
					live = append(live, observed)
					if i < 365 {
						j.Completed = append(j.Completed, id)
						j.Owners[id] = uid
					} else {
						r.Action = "retain"
						r.Baseline = deploymentplan.Clone(observed)
						r.UID = uid
					}
				}
				p.Resources = append(p.Resources, r)
			}
			j.PlanSHA256 = p.SHA256()
			before := deploymentplan.Digest([]any{p, j, live})
			reads := 0
			check := func(j deploymentplan.Journal, live []deploymentplan.Object) error {
				return checkApplicationWorkloadOwners(t.Context(), &p, j, live, func(context.Context, string) (deploymentplan.Object, error) { reads++; return nil, nil })
			}
			if err := check(j, live); err != nil || reads != 4 {
				t.Fatal(err, reads)
			}
			for _, field := range []string{"uid", "deletionTimestamp", "setting", "pending-create", "routing-drift", "wrong-failure", "in-flight", "accepting", "lost-owner", "duplicate"} {
				t.Run(field, func(t *testing.T) {
					altered := j
					obs := append([]deploymentplan.Object(nil), live...)
					obs[348] = deploymentplan.Clone(obs[348])
					switch field {
					case "uid", "deletionTimestamp":
						deploymentplan.Map(obs[348]["metadata"])[field] = "foreign"
					case "setting":
						deploymentplan.Map(obs[348]["spec"])[field] = "foreign"
					case "pending-create":
						obs = append(obs, p.Resources[365].Desired)
					case "routing-drift":
						obs[365] = deploymentplan.Clone(obs[365])
						deploymentplan.Map(obs[365]["spec"])["setting"] = "foreign"
					case "wrong-failure":
						altered.Failed = j.Completed[0]
					case "in-flight":
						altered.InFlight = j.Completed[348]
					case "accepting":
						altered.AcceptanceStarted = true
					case "lost-owner":
						obs = obs[1:]
					case "duplicate":
						obs = append(obs, obs[0])
					}
					if check(altered, obs) == nil {
						t.Fatal("admitted drift", field)
					}
				})
			}
			if deploymentplan.Digest([]any{p, j, live}) != before {
				t.Fatal("review changed evidence")
			}
		})
	}
}

func checkInterruptedApplicationWorkloadFixture(t *testing.T, j environmentCreateJournal) {
	t.Helper()
	before := deploymentplan.Digest(j)
	at := j.Entries[len(j.Entries)-1].CompletedAt
	stage := environmentCreateJournalEntry{Key: "kubernetes/" + productPublicCRLStage, Phase: productPublicCRLStage, State: "completed", StartedAt: at, CompletedAt: at.Add(time.Second), Receipt: mustProviderRecoveryJSON(deploymentplan.Object{"plan_sha256": deploymentplan.Digest("child")}), IntentSHA256: deploymentplan.Digest("crls")}
	workload := environmentCreateJournalEntry{Key: "kubernetes/workload", Phase: "workload", State: "pending", StartedAt: stage.CompletedAt, IntentSHA256: deploymentplan.Digest("workload")}
	view := j
	view.Entries = append(slices.Clone(j.Entries), stage, workload)
	if h := interruptedApplicationWorkload(view); h == nil || !h.cleanupDone || h.ackReview == "" || !applicationRecoveryCheckpoint(view) || completedApplicationProducts(view) != nil {
		t.Fatal("workload diagnostic boundary must not authorize writes")
	}
	for _, field := range []string{"prefix", "order", "crl-receipt", "workload-receipt", "intent", "completion"} {
		bad := view
		bad.Entries = slices.Clone(view.Entries)
		switch field {
		case "prefix":
			bad.Entries[224].Key = "foreign"
		case "order":
			bad.Entries[226].StartedAt = at
		case "crl-receipt":
			bad.Entries[225].Receipt = nil
		case "workload-receipt":
			bad.Entries[226].Receipt = stage.Receipt
		case "intent":
			bad.Entries[226].IntentSHA256 = ""
		case "completion":
			bad.CompletedAt = at
		}
		if interruptedApplicationWorkload(bad) != nil {
			t.Fatal("accepted", field)
		}
	}
	if before != deploymentplan.Digest(j) {
		t.Fatal("original receipts changed")
	}
}
func TestApplicationWorkloadSingleSignature(t *testing.T) {
	job := deploymentplan.Object{"kind": "Job", "spec": deploymentplan.Object{"backoffLimit": 0, "template": deploymentplan.Object{"spec": deploymentplan.Object{"restartPolicy": "Never"}}}}
	if !singleApplicationSigningJob(job) {
		t.Fatal("rejects single attempt")
	}
	for _, key := range []string{"backoffLimit", "parallelism", "completions"} {
		changed := deploymentplan.Clone(job)
		deploymentplan.Map(changed["spec"])[key] = 2
		if singleApplicationSigningJob(changed) {
			t.Fatal(key)
		}
	}
	environmentPKIPod(job)["restartPolicy"] = "OnFailure"
	if singleApplicationSigningJob(job) {
		t.Fatal("unexpected restart")
	}
}

func TestApplicationWorkloadForward(t *testing.T) {
	f := newProductSessionWorkloadFixture(t)
	p := *f.previous
	p.Resources = append([]deploymentplan.Resource(nil), p.Resources...)
	old, next := f.renewal.Original.Ceremony, f.renewal.Installed.Ceremony
	j := deploymentplan.Journal{Owners: map[string]string{}}
	for i := len(p.Resources); i < 365; i++ {
		name := fmt.Sprintf("worker-%d", i)
		if i == 364 {
			name = "video-cloud-api"
		}
		o := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"namespace": p.Stack + "-video-cloud", "name": name}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "app", "env": []any{deploymentplan.Object{"name": "PKI_ENVIRONMENT", "value": p.Environment}}}}}}}}
		p.Resources = append(p.Resources, deploymentplan.Resource{ID: deploymentplan.ID(o), Phase: "workload", Action: "create", Desired: o})
	}
	for i, x := range p.Resources {
		uid := x.UID
		if uid == "" {
			uid = fmt.Sprintf("12345678-1234-4000-9000-%012d", i)
		}
		j.Completed = append(j.Completed, x.ID)
		j.Owners[x.ID] = uid
	}
	j.Failed = p.Resources[364].ID
	for i := 0; i < 5; i++ {
		o := deploymentplan.Object{"kind": "Ingress", "metadata": deploymentplan.Object{"namespace": p.Stack + "-ingress", "name": fmt.Sprintf("ingress-%d", i)}}
		p.Resources = append(p.Resources, deploymentplan.Resource{ID: deploymentplan.ID(o), Phase: "routing", Action: "create", Desired: o})
	}
	j.PlanSHA256 = p.SHA256()
	w := &applicationWorkloadRecovery{Plan: &p, Journal: j}
	before := deploymentplan.Digest(w)
	got, err := w.project(f.l, old, next, nil)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for i, x := range got.Resources {
		counts[x.Action]++
		if i < 365 && x.UID != j.Owners[x.ID] {
			t.Fatal(x.ID)
		}
		if i >= 365 && deploymentplan.Digest(x) != deploymentplan.Digest(p.Resources[i]) {
			t.Fatal("routing changed")
		}
		if x.Action == "update" && x.ID != j.Failed {
			back := deploymentplan.Clone(x.Desired)
			outputs := map[string]environmentCreateProductIdentity{}
			for _, o := range f.l.Outputs {
				outputs[o.ID] = o
			}
			if err := productSessionForwardACKInPlace(back, outputs, map[string]int{}, next, old); err != nil || deploymentplan.Digest(back) != deploymentplan.Digest(p.Resources[i].Desired) {
				t.Fatal("non-ACK mutation", x.ID, err)
			}
		}
	}
	if counts["retain"] != 359 || counts["update"] != 6 || counts["create"] != 5 || before != deploymentplan.Digest(w) || got.ReleaseSHA256 != p.ReleaseSHA256 {
		t.Fatal(counts)
	}
	if _, err = w.project(f.l, old, old, nil); err == nil {
		t.Fatal("expired grant reused")
	}
	bad := next
	bad.Intermediate.ID = "other"
	if _, err = w.project(f.l, old, bad, nil); err == nil {
		t.Fatal("issuer changed")
	}
	w.Journal.Accepted = true
	if _, err = w.project(f.l, old, next, nil); err == nil {
		t.Fatal("already accepted")
	}
	w.Journal.Accepted = false
	w.Journal.InFlight = j.Failed
	if _, err = w.project(f.l, old, next, nil); err == nil {
		t.Fatal("uncertain write")
	}
	w.Journal.InFlight = ""
	w.Plan = got
	w.Journal.PlanSHA256 = got.SHA256()
	if _, err = w.project(f.l, next, old, nil); err == nil {
		t.Fatal("unexpected existing API scope")
	}
}
