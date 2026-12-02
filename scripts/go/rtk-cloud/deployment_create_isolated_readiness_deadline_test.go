package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestIsolatedNativeReadinessUsesRolloutDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start, calls := time.Now(), 0
	err := waitIsolatedNativeReadiness(ctx, 5*time.Millisecond, func(context.Context) error {
		calls++
		if time.Since(start) < 70*time.Millisecond {
			return errors.New("native probe not ready")
		}
		return nil
	})
	if err != nil || calls < 2 {
		t.Fatal("readiness must retry actual probes within the original rollout deadline", calls, err)
	}
	stopped, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	err = waitIsolatedNativeReadiness(stopped, 5*time.Millisecond, func(context.Context) error { return errors.New("native probe not ready") })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("unready native processes must stop at original deadline", err)
	}
	calls = 0
	err = waitIsolatedNativeReadiness(context.Background(), time.Millisecond, func(context.Context) error {
		calls++
		return errIsolatedNativeGenerationChanged
	})
	if !errors.Is(err, errIsolatedNativeGenerationChanged) || calls != 1 {
		t.Fatal("replacement generation must not be retried or accepted as the original", calls, err)
	}
}

func TestIsolatedNativeRecordReadinessClassification(t *testing.T) {
	if !errors.Is(isolatedNativeRecordReadinessError(errIsolatedNativeProbeNotReady), errIsolatedNativeRecordReadiness) {
		t.Fatal("native probe failure was not classified for bounded re-observation")
	}
	if !errors.Is(isolatedNativeRecordReadinessError(errIsolatedNativeProcessNotReady), errIsolatedNativeRecordReadiness) {
		t.Fatal("original process readiness loss was not classified for re-observation")
	}
	original := errors.New("native original resource snapshot changed")
	if got := isolatedNativeRecordReadinessError(original); !errors.Is(got, original) || errors.Is(got, errIsolatedNativeRecordReadiness) {
		t.Fatal("original resource mismatch was treated as transient", got)
	}
}

func TestIsolatedNativeRecordRetriesOnlyTransientReadiness(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	checks, observations := 0, 0
	err := waitIsolatedNativeRecordedReadiness(ctx, time.Millisecond, func(context.Context) error {
		checks++
		return nil
	}, func(context.Context) error {
		observations++
		if observations == 1 {
			return fmt.Errorf("%w: transient probe", errIsolatedNativeRecordReadiness)
		}
		return nil
	})
	if err != nil || checks != 2 || observations != 2 {
		t.Fatal("transient readiness recheck must repeat under the original deadline", checks, observations, err)
	}
	checks, observations = 0, 0
	err = waitIsolatedNativeRecordedReadiness(ctx, time.Millisecond, func(context.Context) error {
		checks++
		return nil
	}, func(context.Context) error {
		observations++
		if observations == 1 {
			return isolatedNativeRecordReadinessError(errIsolatedNativeProcessNotReady)
		}
		return nil
	})
	if err != nil || checks != 2 || observations != 2 {
		t.Fatal("process readiness lost after probe was treated as terminal", checks, observations, err)
	}
	foreign := errors.New("original owner changed")
	checks, observations = 0, 0
	err = waitIsolatedNativeRecordedReadiness(ctx, time.Millisecond, func(context.Context) error {
		checks++
		return nil
	}, func(context.Context) error {
		observations++
		return foreign
	})
	if !errors.Is(err, foreign) || checks != 1 || observations != 1 {
		t.Fatal("owner or resource changes must fail immediately", checks, observations, err)
	}
	short, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer stop()
	err = waitIsolatedNativeRecordedReadiness(short, time.Millisecond, func(context.Context) error { return nil }, func(context.Context) error { return errIsolatedNativeRecordReadiness })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("persistent transient readiness failure must stop at the original deadline", err)
	}
}

func TestIsolatedNativeReadinessTimeoutReportsSafeLastFailure(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		cause error
		want  string
	}{
		{"declared-probe", errIsolatedNativeProbeNotReady, "declared probe failed"},
		{"unknown-error", errors.New("private-token-value"), "unclassified readiness failure"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			err := waitIsolatedNativeReadiness(ctx, time.Millisecond, func(context.Context) error { return scenario.cause })
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), scenario.want) || strings.Contains(err.Error(), "private-token-value") {
				t.Fatalf("deadline must retain a safe last failure: %v", err)
			}
		})
	}
}
