package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestUpgradeRepeatedStageClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		p := &environmentProgress{log: &log, out: &bytes.Buffer{}, resources: -1}
		ctx := context.WithValue(t.Context(), environmentProgressKey{}, p)
		const stage = "deployment.execution.verification"
		for i, d := range []time.Duration{26, 27} {
			environmentDeploymentProgress(ctx, stage)
			time.Sleep(d * time.Second)
			environmentDeploymentProgress(ctx, stage)
			finishRead := environmentDeploymentOperation(ctx, "read", "")
			beginDeploymentQuery(ctx, "kubectl")(nil)
			environmentDeploymentOperation(ctx, "read", "")()
			finishRead()
			environmentDeploymentProgressDone(ctx, stage, nil)
			if i == 0 {
				time.Sleep(119 * time.Second)
			}
		}
		if !strings.Contains(log.String(), "[OK] "+stage+" elapsed=27s") || !strings.Contains(log.String(), "calls=2 total_ms=53000 queries=1 total_queries=2") {
			t.Fatal(log.String())
		}
	})
}

func TestUpgradeDeploymentReady(t *testing.T) {
	type object = deploymentplan.Object
	b := environmentKubernetesBackend{RolloutTimeout: time.Minute}
	ready := object{"kind": "Deployment", "metadata": object{"generation": float64(2)}, "spec": object{"replicas": float64(1)},
		"status": object{"observedGeneration": float64(2), "replicas": float64(1), "readyReplicas": float64(1), "updatedReplicas": float64(1), "availableReplicas": float64(1)}}
	if b.DeploymentReady(ready) {
		t.Fatal("unscoped shortcut")
	}
	b.parallelRetained = true
	if !b.DeploymentReady(ready) {
		t.Fatal("complete rollout requires redundant wait")
	}
	for _, mutate := range []func(object){
		func(o object) { o["kind"] = "StatefulSet" },
		func(o object) { deploymentplan.Map(o["metadata"])["deletionTimestamp"] = "pending" },
		func(o object) { deploymentplan.Map(o["spec"])["paused"] = true },
		func(o object) { deploymentplan.Map(o["status"])["observedGeneration"] = float64(1) },
		func(o object) { deploymentplan.Map(o["status"])["unavailableReplicas"] = float64(1) },
		func(o object) { delete(deploymentplan.Map(o["status"]), "availableReplicas") },
		func(o object) {
			deploymentplan.Map(o["status"])["conditions"] = []any{object{"type": "Progressing", "reason": "ProgressDeadlineExceeded"}}
		},
	} {
		o := deploymentplan.Clone(ready)
		mutate(o)
		if b.DeploymentReady(o) {
			t.Fatal("unsafe snapshot", o)
		}
	}
	b.RolloutTimeout = 0
	if b.DeploymentReady(ready) {
		t.Fatal("missing timeout bypassed")
	}
}

func TestUpgradeReadersIsolateWindow(t *testing.T) {
	f := newRegistrationFixture(t)
	r := f.runtime(t, true)
	s, err := newSecretStore(t.TempDir(), "dev")
	if err != nil {
		t.Fatal(err)
	}
	s.checkRuntime = r
	until := f.now.Add(45 * time.Minute)
	if err := f.admit(r, until); err != nil {
		t.Fatal(err)
	}
	var previous *environmentCustodyJobPool
	for _, at := range []time.Time{f.now, f.now.Add(30 * time.Minute), until} {
		err := r.withUpgradeReaders(t.Context(), func() error {
			h := r.devHealth
			if h == nil || h.jobs == nil || !h.jobs.readOnly || h.jobs == previous || h.jobs != r.custodyReader.backend.custodyJobs || len(r.registrations.clients) != 5 {
				t.Fatal("unbound or reused readers")
			}
			previous = h.jobs
			return verifyAccountRegistrationPublicCRLRuntime(s, at, liveDeploymentList{})
		})
		if at == until {
			if err == nil || !strings.Contains(err.Error(), "validity period") {
				t.Fatal("expired chain accepted", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if r.devHealth != nil || r.custodyReader.backend.custodyJobs != nil {
			t.Fatal("readers escaped cutoff")
		}
	}
	r.custodyReader.backend.custodyJobs = previous
	if err := r.withUpgradeReaders(t.Context(), func() error { return nil }); err == nil || r.custodyReader.backend.custodyJobs != previous {
		t.Fatal("accepted overlapping reader pool")
	}
}
