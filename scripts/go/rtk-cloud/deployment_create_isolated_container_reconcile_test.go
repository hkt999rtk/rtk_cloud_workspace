package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Model a kubelet restarting an exited container, using the same isolated
// Docker container as the recorded process boundary. A restart is never proof
// of readiness: the original probes must still pass.
func (m *isolatedDeploymentRuntime) restartExitedNativeContainer(ctx context.Context, g *isolatedDeploymentGeneration, name string) (isolatedNativeReadProcess, error) {
	bad := errors.New("original native container restart could not be confirmed")
	var unknown isolatedNativeReadProcess
	container, found := g.Containers[name]
	if !found || container.Init || m.c == nil || g.Sandbox == "" {
		return unknown, bad
	}
	running, exit, err := m.inspectContainerState(ctx, g, container)
	if err != nil {
		return unknown, err
	}
	if running {
		return isolatedNativeReadProcess{running: true, exit: int64(exit), started: container.StartedAt}, nil
	}
	// An uncertain start is never silently replayed for the same process start.
	intent := filepath.Join(m.root, "restart-"+deploymentplan.Digest(container.ID+"/"+container.StartedAt))
	file, err := os.OpenFile(intent, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return unknown, bad
	}
	if err := file.Close(); err != nil {
		return unknown, bad
	}
	raw, err := exec.CommandContext(ctx, m.docker, "start", container.ID).Output()
	if err != nil || strings.TrimSpace(string(raw)) != container.ID {
		return unknown, bad
	}
	format := `[{{json .Id}},{{json .Image}},{{json .Config.Image}},{{json .State.Running}},{{json .State.StartedAt}},{{json .State.ExitCode}},{{json (index .Config.Labels "rtk.test.owner")}},{{json (index .Config.Labels "rtk.test.deployment")}},{{json (index .Config.Labels "rtk.test.template")}},{{json .HostConfig.NetworkMode}}]`
	raw, err = exec.CommandContext(ctx, m.docker, "inspect", "--format", format, container.ID).Output()
	var actual []any
	if err != nil || json.Unmarshal(raw, &actual) != nil || len(actual) != 10 || actual[0] != container.ID || actual[1] != container.ImageID || actual[2] != container.Image || actual[3] != true || actual[6] != m.c.foundationOwner || actual[7] != g.UID || actual[8] != g.Template || actual[9] != "container:"+g.Sandbox {
		return unknown, bad
	}
	started, ok := actual[4].(string)
	newTime, e1 := time.Parse(time.RFC3339Nano, started)
	oldTime, e2 := time.Parse(time.RFC3339Nano, container.StartedAt)
	if !ok || e1 != nil || e2 != nil || !newTime.After(oldTime) {
		return unknown, bad
	}
	container.StartedAt = started
	if running, exit, err = m.inspectContainerState(ctx, g, container); err != nil {
		return unknown, err
	}
	g.Containers[name] = container
	return isolatedNativeReadProcess{running: running, exit: int64(exit), started: started}, nil
}

// Keep confirmed starts pending until their original API observation is saved.
// Retrying publication never replays Docker start or accepts a replacement Pod.
type isolatedNativeRestartPublication struct {
	containers map[string]isolatedDeploymentContainer
	states     map[string]isolatedNativeReadProcess
}

func (m *isolatedDeploymentRuntime) publishConfirmedNativeRestarts(g *isolatedDeploymentGeneration) error {
	pending := g.RestartPublication
	if pending == nil {
		return nil
	}
	if err := m.publishNativeReadState(g, pending.states, false); err != nil {
		return err
	}
	g.Containers, g.RestartPublication = pending.containers, nil
	return nil
}

// Read the detached original outside the shared lock, then reject results if
// its owner, generation or in-flight fence changed during inspection.
func (m *isolatedDeploymentRuntime) inspectNativeSandboxWithoutObservationLock(ctx context.Context, g *isolatedDeploymentGeneration) error {
	original := isolatedNativeGenerationSnapshot(g)
	m.mu.Unlock()
	err := m.inspectSandbox(ctx, &original)
	m.mu.Lock()
	if m.closed || g.Preparing != nil || !m.sameNativeGeneration(g, &original) {
		return errIsolatedNativeGenerationChanged
	}
	return err
}

func (m *isolatedDeploymentRuntime) inspectNativeContainerWithoutObservationLock(ctx context.Context, g *isolatedDeploymentGeneration, container isolatedDeploymentContainer) error {
	original := isolatedNativeGenerationSnapshot(g)
	m.mu.Unlock()
	_, _, err := m.inspectContainerState(ctx, &original, container)
	m.mu.Lock()
	if m.closed || g.Preparing != nil || !m.sameNativeGeneration(g, &original) {
		return errIsolatedNativeGenerationChanged
	}
	return err
}

// Fence only this original workload while Docker inspection and restart run.
// Other workloads remain observable, and no uncertain start is replayed.
func (m *isolatedDeploymentRuntime) recoverCurrentNativeProcesses(ctx context.Context, g *isolatedDeploymentGeneration) error {
	if m.closed || g == nil || m.active[g.ID] != g || g.Preparing != nil || !g.Attempted || g.Sandbox == "" || !m.unchanged(g) {
		return errors.New("original native workload recovery unavailable")
	}
	if err := m.publishConfirmedNativeRestarts(g); err != nil {
		return err
	}
	states := map[string]isolatedNativeReadProcess{}
	if g.PodPublished {
		pod, err := m.nativeGenerationRecords(g)
		if err != nil {
			return err
		}
		for _, raw := range certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]) {
			status := deploymentplan.Map(raw)
			name := deploymentplan.String(status["name"])
			state := deploymentplan.Map(status["state"])
			running := len(deploymentplan.Map(state["running"])) != 0
			exit := float64(0)
			if !running {
				var valid bool
				exit, valid = deploymentplan.Map(state["terminated"])["exitCode"].(float64)
				if !valid || exit < 0 || exit > 2147483647 || exit != float64(int64(exit)) {
					return errors.New("original native exit observation unavailable")
				}
			}
			states[name] = isolatedNativeReadProcess{running: running, exit: int64(exit), started: g.Containers[name].StartedAt}
		}
		for name, initializer := range g.Initializers {
			states[name] = isolatedNativeReadProcess{exit: int64(initializer.ExitCode), started: initializer.StartedAt}
		}
	}
	original := isolatedNativeGenerationSnapshot(g)
	working := isolatedNativeGenerationSnapshot(g)
	err := m.prepareIsolatedNativeVolumesWithoutObservationLock(g, func() error {
		if err := m.inspectSandbox(ctx, &working); err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(working.Containers)) {
			state, err := m.restartExitedNativeContainer(ctx, &working, name)
			if err != nil {
				return err
			}
			states[name] = state
		}
		return nil
	})
	// Retain confirmed starts even if a later container fails; an unknown
	// start is still fenced by its own intent and is never replayed.
	if !m.closed && m.sameNativeGeneration(g, &original) && m.unchanged(g) {
		if g.PodPublished && !maps.Equal(original.Containers, working.Containers) {
			g.RestartPublication = &isolatedNativeRestartPublication{containers: working.Containers, states: states}
			err = errors.Join(err, m.publishConfirmedNativeRestarts(g))
		} else {
			g.Containers = working.Containers
		}
	} else if err == nil {
		return errIsolatedNativeGenerationChanged
	}
	return err
}

// Called with m.mu held. Reconcile admitted dependencies without making the
// current workload's readiness retry wait for their slow preparation or stop.
// Only one recovery scan may run. Its lifetime belongs to the test controller,
// not the individual observation request that happened to wake it; each target
// has a separate bounded context and controller close cancels the whole scan.
func (m *isolatedDeploymentRuntime) scheduleNativeReconcileWith(ctx context.Context, reconcile func(context.Context) error) {
	if m.closed || m.t == nil || m.nativeReconcileActive || ctx.Err() != nil || time.Since(m.lastNativeReconcile) < 10*time.Second || reconcile == nil {
		return
	}
	workCtx, cancel := context.WithCancel(m.t.Context())
	m.nativeReconcileActive = true
	m.nativeReconcileCancel = cancel
	go func() {
		defer cancel()
		m.mu.Lock()
		defer m.mu.Unlock()
		defer func() { m.nativeReconcileActive = false; m.nativeReconcileCancel = nil }()
		if !m.closed && workCtx.Err() == nil {
			_ = reconcile(workCtx)
		}
	}()
}

// The caller holds m.mu. Observe all already-admitted, unchanged native Pods,
// not just the workload currently being rolled out, so a dependency can recover
// while its consumer is waiting. Terminating/replaced generations are excluded.
func (m *isolatedDeploymentRuntime) reconcileExitedNativeContainers(ctx context.Context) error {
	return m.reconcileExitedNativeContainersWithAdvance(ctx, func(ctx context.Context, kind, namespace, name string) error {
		return m.observeLocked(ctx, kind, namespace, name)
	})
}

func (m *isolatedDeploymentRuntime) reconcileExitedNativeContainersWithAdvance(ctx context.Context, advance func(context.Context, string, string, string) error) error {
	if m.closed || time.Since(m.lastNativeReconcile) < 10*time.Second {
		return nil
	}
	defer func() { m.lastNativeReconcile = time.Now() }()
	for _, id := range slices.Sorted(maps.Keys(m.active)) {
		if m.closed || ctx.Err() != nil {
			return ctx.Err()
		}
		g := m.active[id]
		if g == nil || g.Preparing != nil || !g.Attempted || g.Sandbox == "" {
			continue
		}
		// Time spent on other workloads or waiting for the shared lock must not
		// consume this target's own bounded launch and verification interval.
		targetCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		func() {
			defer cancel()
			if err := m.inspectNativeSandboxWithoutObservationLock(targetCtx, g); err != nil {
				return
			}
			if !m.unchanged(g) {
				// Admit only the original verified Deployment and its frozen child.
				parts := strings.Split(id, "/")
				if len(parts) != 3 || parts[0] != "Deployment" || advance == nil {
					return
				}
				verified := len(g.Containers) > 0
				for _, container := range g.Containers {
					if err := m.inspectNativeContainerWithoutObservationLock(targetCtx, g, container); err != nil {
						verified = false
						break
					}
				}
				if verified {
					if err := advance(targetCtx, parts[0], parts[1], parts[2]); err != nil && m.t != nil {
						m.t.Logf("isolated native pending dependency: %s: %v", id, err)
					}
				}
				return
			}
			if err := m.recoverCurrentNativeProcesses(targetCtx, g); err != nil && m.t != nil {
				m.t.Logf("isolated native restart: %s: %v", id, err)
			}
		}()
	}
	return nil
}
