package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestApplicationSession171Checkpoint(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			e, _, _, _ := applicationResumeFixture(t, env)
			_, a, _, _, _ := applicationRenewalFixture(t, env)
			name := "rtk-" + env + "-service-bootstrap-" + a.recovery.RenewedIntent.SessionID
			policy := deploymentplan.Object{"environment": env, "policy": name, "policy_sha256": deploymentplan.Digest("policy")}
			role := deploymentplan.Object{"role": "pki-service-bootstrap-" + env, "namespace": e.Journal.Stack + "-video-cloud", "service_accounts": []string{"pki-service-bootstrap"}, "policies": []string{name}, "audience": "openbao", "ttl": "15m", "no_default_policy": true}
			for _, x := range []struct {
				key    string
				intent deploymentplan.Object
			}{{"openbao-policy-" + name, policy}, {"openbao-role-pki-service-bootstrap-" + env + "-" + deploymentplan.Digest(role)[:12], role}} {
				body := mustProviderRecoveryJSON(x.intent)
				if e.BeginEntry(x.key, "bootstrap", body, time.Now()) != nil || e.RecordReceipt(x.key, body) != nil || e.CompleteEntry(x.key, time.Now()) != nil {
					t.Fatal("policy fixture")
				}
			}
			if err := e.BeginEntry("kubernetes/"+a.stage(), a.stage(), mustProviderRecoveryJSON(policy), time.Now()); err != nil {
				t.Fatal(err)
			}
			j := e.Journal
			if !applicationResumeCheckpoint(j) {
				t.Fatal("171 pending renewal not selected for native checks")
			}
			var output strings.Builder
			if err := reportApplicationReview(t.Context(), e, &output, func() error { return e.Check(t.Context()) }); err != nil || !strings.Contains(output.String(), "completed=170 deployment_authorized=false pending=1") || !strings.Contains(output.String(), "next=service-session-original-key-renewal-rwo") {
				t.Fatal("wrong pending progress", err, output.String())
			}
			for _, mutate := range []func(*environmentCreateJournal){
				func(j *environmentCreateJournal) { j.Entries[170].State = "completed" },
				func(j *environmentCreateJournal) { j.Entries[170].Receipt = mustProviderRecoveryJSON(role) },
				func(j *environmentCreateJournal) { j.Entries[168].Key += "foreign" },
				func(j *environmentCreateJournal) { j.Entries[169].IntentSHA256 = deploymentplan.Digest("changed") },
				func(j *environmentCreateJournal) { j.Entries[166].State = "pending" },
				func(j *environmentCreateJournal) { j.Entries = append(j.Entries, j.Entries[170]) },
			} {
				bad := j
				bad.Entries = append([]environmentCreateJournalEntry{}, j.Entries...)
				mutate(&bad)
				if applicationResumeCheckpoint(bad) {
					t.Fatal("unsafe tail selected")
				}
			}
		})
	}
}
func applicationDeadlineStatus() deploymentplan.Object {
	return deploymentplan.Object{"failed": float64(1), "conditions": []any{deploymentplan.Object{"type": "FailureTarget", "reason": "DeadlineExceeded", "status": "True"}, deploymentplan.Object{"type": "Failed", "reason": "DeadlineExceeded", "status": "True"}}}
}
func TestApplicationSessionDeadlineEvidence(t *testing.T) {
	for _, test := range []string{"deadline", "running", "complete", "missing", "deleting", "duplicate", "terminating", "unknown", "failed-other", "uncounted"} {
		t.Run(test, func(t *testing.T) {
			status := applicationDeadlineStatus()
			meta := deploymentplan.Object{}
			job := deploymentplan.Object{"kind": "Job", "status": status, "metadata": meta}
			switch test {
			case "running":
				status["active"] = float64(1)
			case "complete":
				status["succeeded"] = float64(1)
			case "missing":
				delete(status, "conditions")
			case "deleting":
				meta["deletionTimestamp"] = "now"
			case "duplicate":
				status["failed"] = float64(2)
			case "terminating":
				status["terminating"] = float64(1)
			case "unknown":
				status["ready"] = float64(1)
			case "failed-other":
				deploymentplan.Map(certIssuerObjectList(status["conditions"])[1])["reason"] = "BackoffLimitExceeded"
			case "uncounted":
				status["uncountedTerminatedPods"] = deploymentplan.Object{"failed": []any{"unknown"}}
			}
			if applicationDeadlineFailed(job) != (test == "deadline") {
				t.Fatal("wrong terminal evidence")
			}
		})
	}
}

func TestApplicationSessionRWOReader(t *testing.T) {
	claim, reader := "pki-service-bootstrap-state", "reader"
	for _, test := range []string{"valid", "pending", "other", "extra", "terminating", "missing", "replaced", "moved", "no-node", "subpath", "wrong-path"} {
		t.Run(test, func(t *testing.T) {
			meta := deploymentplan.Object{"labels": deploymentplan.Object{"app.kubernetes.io/name": reader}}
			spec := deploymentplan.Object{"nodeName": "broker", "volumes": []any{deploymentplan.Object{"name": "state", "persistentVolumeClaim": deploymentplan.Object{"claimName": claim}}}}
			mount := deploymentplan.Object{"name": "state", "mountPath": "/run/pki-bootstrap"}
			spec["containers"] = []any{deploymentplan.Object{"name": "custody", "volumeMounts": []any{mount}}}
			status := deploymentplan.Object{"phase": "Running", "conditions": []any{deploymentplan.Object{"type": "Ready", "status": "True"}}}
			p := deploymentplan.Object{"metadata": meta, "spec": spec, "status": status}
			old := deploymentplan.Clone(p)
			deploymentplan.Map(old["status"])["phase"] = "Succeeded"
			pods := []deploymentplan.Object{p, old}
			switch test {
			case "pending":
				status["phase"] = "Pending"
			case "other":
				meta["labels"] = deploymentplan.Object{}
			case "extra":
				pods = append(pods, deploymentplan.Clone(p))
			case "terminating":
				meta["deletionTimestamp"] = "now"
			case "missing":
				pods = nil
			case "replaced":
				spec["volumes"] = nil
			case "moved":
				status["conditions"] = nil
			case "subpath":
				mount["subPath"] = "elsewhere"
			case "wrong-path":
				mount["mountPath"] = "/different"
			case "no-node":
				delete(spec, "nodeName")
			}
			_, err := applicationClaimReader(pods, claim, reader)
			if (err == nil) != (test == "valid") {
				t.Fatal("wrong holder selection", err)
			}
		})
	}
}

func TestApplicationSessionRWOPin(t *testing.T) {
	_, a, _, _, _ := applicationRenewalFixture(t, "dev")
	d := applicationSessionDefinitionFixture(t, "dev", a)
	m := applicationMount{Node: "broker-a"}
	body := deploymentplan.Clone(d.Object)
	if err := m.pin(body); err != nil {
		t.Fatal(err)
	}
	pod := environmentPKIPod(body)
	affinity := deploymentplan.Map(deploymentplan.Map(pod["affinity"])["nodeAffinity"])
	if pod["nodeName"] != nil || !strings.Contains(string(mustProviderRecoveryJSON(affinity)), `"matchFields":[{"key":"metadata.name","operator":"In","values":["broker-a"]}]`) {
		t.Fatal("missing mandatory scheduler constraint")
	}
	for _, x := range []string{"affinity", "nodeName"} {
		original := deploymentplan.Clone(d.Object)
		environmentPKIPod(original)[x] = "other"
		if m.pin(original) == nil {
			t.Fatal("overwrote constraint", x)
		}
	}
}

func TestApplicationSessionDirectoryInspection(t *testing.T) {
	const name = "renew-0123456789ab"
	root := t.TempDir()
	run := func(dir string, pass bool) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-ec", renewalDirectoryAbsent, "inspect-renewal", dir, name)
		got, err := cmd.Output()
		if pass && (err != nil || string(got) != "absent") || !pass && (err == nil || len(got) != 0) {
			t.Fatal("unexpected directory observation", err)
		}
	}
	run(root, true)
	run(filepath.Join(root, "missing"), false)
	if err := os.Symlink("missing", filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	run(root, false)
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, name), 0700); err != nil {
		t.Fatal(err)
	}
	run(other, false)
	t.Setenv("PATH", t.TempDir())
	run(t.TempDir(), false)
}
