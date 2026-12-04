package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// A pending dependency can require the simulated API while it starts. Starting
// that dependency must not block an unrelated original workload observation.
func TestIsolatedReconcilePendingDependencyAllowsOtherObservation(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("fixture records unavailable", err)
	}
	desired := deploymentplan.Clone(g.Object)
	deploymentplan.Map(certIssuerObjectList(environmentPKIPod(desired)["containers"])[0])["args"] = []any{"pending-successor"}
	parts := strings.Split(g.ID, "/")
	if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json"), desired); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		done <- m.reconcileExitedNativeContainersWithAdvance(ctx, func(context.Context, string, string, string) error {
			_, inputs, snapshot, err := m.load(parts[0], parts[1], parts[2])
			if err != nil {
				return err
			}
			fresh := isolatedNativeGenerationSnapshot(g)
			fresh.Object, fresh.Inputs, fresh.Snapshot = desired, inputs, snapshot
			m.active[g.ID] = &fresh
			return m.prepareIsolatedNativeVolumesWithoutObservationLock(&fresh, func() error {
				close(started)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("pending dependency did not start: %v", err)
	case <-ctx.Done():
		t.Fatal("pending dependency did not start")
	}
	acquired := make(chan struct{})
	go func() { m.mu.Lock(); m.mu.Unlock(); close(acquired) }()
	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Error("pending dependency blocked unrelated observation")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-acquired
}

func TestIsolatedPreparingGenerationCannotBeObservedOrReplaced(t *testing.T) {
	m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		done <- m.prepareIsolatedNativeVolumesWithoutObservationLock(g, func() error { close(started); <-release; return nil })
	}()
	<-started
	parts := strings.Split(g.ID, "/")
	inventoryCtx, inventoryCancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer inventoryCancel()
	if err := m.VerifyInventory(inventoryCtx, parts[0], parts[1], parts[2]); err == nil {
		t.Error("preparing generation was accepted as ready")
	}
	if _, _, err := m.execute(t.Context(), parts[1], "deployment/"+parts[2], "app", []string{"test"}, nil); err == nil {
		t.Error("exec accepted a preparing generation")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := m.observe(ctx, parts[0], parts[1], parts[2]); err == nil {
		t.Error("a duplicate launch was accepted while preparation remained in progress")
	}
	m.mu.Lock()
	original := m.active[g.ID] == g
	m.mu.Unlock()
	if !original {
		t.Error("preparation was replaced")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedVolumePreparationRejectsChangedOriginal(t *testing.T) {
	m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		done <- m.prepareIsolatedNativeVolumesWithoutObservationLock(g, func() error { close(started); <-release; return nil })
	}()
	<-started
	desired := deploymentplan.Clone(g.Object)
	deploymentplan.Map(certIssuerObjectList(environmentPKIPod(desired)["containers"])[0])["args"] = []any{"changed-during-preparation"}
	parts := strings.Split(g.ID, "/")
	if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json"), desired); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("changed original was accepted after preparation")
	}
}

func TestIsolatedCloseWaitsForOriginalVolumePreparation(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("fixture records unavailable", err)
	}
	m.history = []*isolatedDeploymentGeneration{g}
	started, release := make(chan struct{}), make(chan struct{})
	result, closed := make(chan error, 1), make(chan struct{})
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		result <- m.prepareIsolatedNativeVolumesWithoutObservationLock(g, func() error { close(started); <-release; return nil })
	}()
	<-started
	go func() { m.close(); close(closed) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		m.mu.Lock()
		shuttingDown := m.closed
		m.mu.Unlock()
		if shuttingDown {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("close did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-closed:
		t.Fatal("close returned while volume preparation was still active")
	default:
	}
	close(release)
	if err := <-result; err == nil {
		t.Error("preparation reported success while runtime closed")
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("close did not finish")
	}
	parts := strings.Split(g.ID, "/")
	if err := m.observe(t.Context(), parts[0], parts[1], parts[2]); err == nil {
		t.Fatal("closed runtime accepted another rollout")
	}
}

// A consumer must retry its own readiness while another admitted generation
// is undergoing slow native preparation, without duplicating that recovery.
func TestIsolatedReadinessDoesNotWaitForDependencyReconcile(t *testing.T) {
	m := &isolatedDeploymentRuntime{t: t}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.mu.Lock()
	m.scheduleNativeReconcileWith(ctx, func(ctx context.Context) error {
		m.mu.Unlock()
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		m.mu.Lock()
		close(finished)
		return ctx.Err()
	})
	m.mu.Unlock()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("dependency recovery did not start")
	}
	observed := make(chan struct{})
	go func() {
		m.mu.Lock()
		m.scheduleNativeReconcileWith(ctx, func(context.Context) error {
			t.Error("duplicate recovery started while one was active")
			return nil
		})
		m.mu.Unlock()
		close(observed)
	}()
	select {
	case <-observed:
	case <-ctx.Done():
		t.Fatal("consumer observation waited for unrelated dependency recovery")
	}
	close(release)
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("dependency recovery did not finish")
	}
}

// A successful consumer observation ends its request, but must not cancel a
// separately admitted dependency while that dependency changes generation.
func TestIsolatedDependencyReconcileOutlivesObservation(t *testing.T) {
	m := &isolatedDeploymentRuntime{t: t}
	request, cancel := context.WithCancel(t.Context())
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	m.mu.Lock()
	m.scheduleNativeReconcileWith(request, func(ctx context.Context) error {
		m.mu.Unlock()
		close(started)
		var err error
		select {
		case <-release:
		case <-ctx.Done():
			err = ctx.Err()
		}
		m.mu.Lock()
		finished <- err
		return err
	})
	m.mu.Unlock()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("dependency recovery did not start")
	}
	cancel()
	select {
	case err := <-finished:
		t.Fatalf("request cancellation interrupted admitted recovery: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dependency recovery did not finish")
	}
}

// Ending the isolated controller must cancel its own background recovery.
func TestIsolatedDependencyReconcileStopsOnClose(t *testing.T) {
	m := &isolatedDeploymentRuntime{t: t}
	started, finished := make(chan struct{}), make(chan error, 1)
	m.mu.Lock()
	m.scheduleNativeReconcileWith(t.Context(), func(ctx context.Context) error {
		m.mu.Unlock()
		close(started)
		<-ctx.Done()
		m.mu.Lock()
		finished <- ctx.Err()
		return ctx.Err()
	})
	m.mu.Unlock()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("dependency recovery did not start")
	}
	m.close()
	select {
	case err := <-finished:
		if err != context.Canceled {
			t.Fatalf("unexpected recovery result: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("dependency recovery survived controller close")
	}
}

// A read concurrent with an admitted generation transition must wait for the
// actual owner to settle and verify it; it must neither accept stale readiness
// nor turn the normal preparation interval into a permanent API failure.
func TestIsolatedInventoryWaitsForGenerationPreparation(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("fixture records unavailable", err)
	}
	parts := strings.Split(g.ID, "/")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	prepareDone, readDone := make(chan error, 1), make(chan error, 1)
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		prepareDone <- m.prepareIsolatedNativeVolumesWithoutObservationLock(g, func() error {
			close(started)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	<-started
	go func() { readDone <- m.VerifyInventory(ctx, parts[0], parts[1], parts[2]) }()
	select {
	case err := <-readDone:
		close(release)
		<-prepareDone
		t.Fatalf("inventory returned before preparation settled: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-prepareDone; err != nil {
		t.Fatal(err)
	}
	if err := <-readDone; err != nil {
		t.Fatalf("prepared original inventory rejected: %v", err)
	}
}

// A target must not inherit time already spent waiting to start the shared
// recovery scan. Otherwise an admitted launch can be canceled partway through
// volume preparation and left with an uncertain outcome.
func TestIsolatedDependencyRecoveryDeadlineStartsWithTarget(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	m.t = t
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("fixture records unavailable", err)
	}
	parts := strings.Split(g.ID, "/")
	desired := deploymentplan.Clone(g.Object)
	deploymentplan.Map(certIssuerObjectList(environmentPKIPod(desired)["containers"])[0])["args"] = []any{"pending-successor"}
	if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(filepath.Join(m.c.objects, parts[0]+"_"+parts[1]+"_"+parts[2]+".json"), desired); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	m.mu.Lock()
	m.scheduleNativeReconcileWith(t.Context(), func(ctx context.Context) error {
		started := time.Now()
		called := false
		var observed error
		err := m.reconcileExitedNativeContainersWithAdvance(ctx, func(target context.Context, _, _, _ string) error {
			called = true
			deadline, ok := target.Deadline()
			if !ok || deadline.Before(started.Add(5*time.Minute-time.Second)) {
				observed = errors.New("target inherited elapsed time from the shared recovery scan")
				return observed
			}
			return nil
		})
		if !called {
			result <- errors.New("pending target was not observed")
		} else if observed != nil {
			result <- observed
		} else {
			result <- err
		}
		return err
	})
	// The worker cannot start while another observation owns this lock.
	time.Sleep(2 * time.Second)
	m.mu.Unlock()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("dependency recovery did not finish")
	}
}

// Slow inspection of one original native sandbox must not prevent another
// workload from observing its state while the dependency scan is active.
func TestIsolatedDependencyInspectionAllowsOtherObservation(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "inspected.json"), raw, 0600) != nil {
		t.Fatal("fixture records unavailable", err)
	}
	original := m.docker + "-original"
	if err := os.Rename(m.docker, original); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$4\" = '" + g.Sandbox + "' ]; then\n" +
		"  touch '" + filepath.Join(m.root, "inspection-started") + "'\n" +
		"  while [ ! -f '" + filepath.Join(m.root, "inspection-release") + "' ]; do sleep 0.05; done\nfi\n" +
		"exec '" + original + "' \"$@\"\n"
	if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		done <- m.reconcileExitedNativeContainersWithAdvance(ctx, nil)
	}()
	started := filepath.Join(m.root, "inspection-started")
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("sandbox inspection did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	observed := make(chan struct{})
	go func() { m.mu.Lock(); m.mu.Unlock(); close(observed) }()
	var blocked bool
	select {
	case <-observed:
	case <-time.After(500 * time.Millisecond):
		blocked = true
	}
	if err := os.WriteFile(filepath.Join(m.root, "inspection-release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-observed
	if blocked {
		t.Fatal("dependency sandbox inspection held the shared observation lock")
	}
}
