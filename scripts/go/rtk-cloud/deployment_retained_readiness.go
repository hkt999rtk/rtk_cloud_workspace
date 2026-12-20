package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The dev resume fence checks ordinary readiness in readyRetainedInventory.
// Keep the native wait for schema Jobs, standalone Pods and OnDelete OpenBao.
type retainedDevBackend struct{ environmentKubernetesBackend }

func (b *retainedDevBackend) VerificationBackend() deploymentplan.Backend { return b }
func (b *retainedDevBackend) Wait(ctx context.Context, r deploymentplan.Resource) error {
	if retainedSnapshotCandidate(r) {
		return ctx.Err()
	}
	return b.environmentKubernetesBackend.Wait(ctx, r)
}

func retainedSnapshotCandidate(r deploymentplan.Resource) bool {
	switch strings.SplitN(r.ID, "/", 2)[0] {
	case "PersistentVolumeClaim", "Deployment":
		return r.Action == "retain"
	case "DaemonSet", "StatefulSet":
		// Kubernetes defaults can be present only in the recorded baseline.
		// Partitioned rollouts intentionally retain older revisions.
		for _, object := range []deploymentplan.Object{r.Desired, r.Baseline} {
			strategy := deploymentplan.Map(deploymentplan.Map(object["spec"])["updateStrategy"])
			if typ := strategy["type"]; typ != nil && typ != "RollingUpdate" {
				return false
			}
			if partition := deploymentplan.Map(strategy["rollingUpdate"])["partition"]; partition != nil && partition != float64(0) {
				return false
			}
		}
		return r.Action == "retain"
	}
	return false
}

// Only skip kubectl when the snapshot proves a complete rollout. Other
// strategies and incomplete status still require the native waiter.
func retainedSnapshotReady(o deploymentplan.Object) bool {
	spec, status := deploymentplan.Map(o["spec"]), deploymentplan.Map(o["status"])
	kind := deploymentplan.String(o["kind"])
	if kind == "PersistentVolumeClaim" {
		return status["phase"] == "Bound" && deploymentplan.String(spec["volumeName"]) != ""
	}
	desired, ok := spec["replicas"].(float64)
	if kind == "DaemonSet" {
		desired, ok = status["desiredNumberScheduled"].(float64)
	}
	generation, valid := deploymentplan.Map(o["metadata"])["generation"].(float64)
	if !valid || generation <= 0 || status["observedGeneration"] != generation {
		return false
	}
	if !ok || desired < 0 || desired != float64(int(desired)) || verifyScopedControllerStatus(o, desired) != nil {
		return false
	}
	if kind == "Deployment" {
		if status["replicas"] != desired && !(desired == 0 && status["replicas"] == nil) {
			return false
		}
		for _, v := range certIssuerObjectList(status["conditions"]) {
			c := deploymentplan.Map(v)
			if c["type"] == "Progressing" && c["reason"] == "ProgressDeadlineExceeded" {
				return false
			}
		}
		return true
	}
	if deploymentplan.Map(spec["updateStrategy"])["type"] != "RollingUpdate" {
		return false
	}
	if kind == "DaemonSet" {
		return status["numberAvailable"] == desired
	}
	return kind == "StatefulSet"
}

// Re-read the entire phase after any wait. Even an owner that was initially
// ready could have changed while another resource was progressing.
func (b environmentKubernetesBackend) readyRetainedInventory(ctx context.Context, p *deploymentplan.Plan) ([]deploymentplan.Object, map[string]deploymentplan.Object, error) {
	b.parallelRetained = true
	for attempt := 0; ; attempt++ {
		listCtx, done := acceptanceStage(ctx, "inventory-list")
		live, err := b.retainedInventory(listCtx, p.Stack)
		done()
		if err != nil {
			return nil, nil, err
		}
		seen := make(map[string]deploymentplan.Object, len(live))
		for _, o := range live {
			id := deploymentplan.ID(o)
			if _, exists := seen[id]; exists {
				return nil, nil, errors.New("duplicate retained inventory identity")
			}
			seen[id] = o
		}
		waited, err := b.waitUnready(ctx, p, seen, attempt > 0)
		if err != nil {
			return nil, nil, err
		}
		if !waited {
			return live, seen, nil
		}
	}
}

func (b environmentKubernetesBackend) waitUnready(ctx context.Context, p *deploymentplan.Plan, seen map[string]deploymentplan.Object, refreshed bool) (bool, error) {
	waitCtx, finished := acceptanceStage(ctx, "inventory-readiness")
	defer finished()
	var pending []deploymentplan.Resource
	checked := 0
	for _, r := range p.Resources {
		if !retainedSnapshotCandidate(r) {
			continue
		}
		checked++
		o := seen[r.ID]
		m := deploymentplan.Map(o["metadata"])
		if o == nil || r.UID == "" || m["uid"] != r.UID || m["deletionTimestamp"] != nil {
			return false, &deploymentplan.Blocker{ID: "deployment.ownership.drift", Resource: r.ID, Cause: "retained readiness owner missing, terminating or replaced", Next: "verify the original retained owner"}
		}
		if !retainedSnapshotReady(o) {
			pending = append(pending, r)
		}
	}

	if a, ok := waitCtx.Value(acceptanceCounterKey{}).(*acceptanceCounters); ok {
		a.detail = fmt.Sprintf(" checked=%d pending=%d", checked, len(pending))
	}
	if len(pending) == 0 {
		return false, ctx.Err()
	}
	if refreshed {
		return false, &deploymentplan.Blocker{ID: "deployment.recovery", Resource: pending[0].ID, Cause: "resource not ready in refreshed inventory", Next: "restore readiness of the original owner"}
	}
	err := runLimitedInspections(waitCtx, len(pending), environmentDeploymentCheckConcurrency, func(ctx context.Context, i int) error {
		return b.Wait(ctx, pending[i])
	})
	return true, err
}
