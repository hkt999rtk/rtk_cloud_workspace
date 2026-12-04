package main

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestWorkloadWaitPreservesLastReadinessAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := targetWorkloadBlocker("Deployment/test/api", "owned Pod startup and approved immutable runtime image evidence could not be verified: container not running and ready")
		calls := 0
		err := waitTargetWorkloadReadiness(context.Background(), 250*time.Millisecond, time.Millisecond, func(ctx context.Context) error {
			calls++
			if calls == 1 {
				return previous
			}
			<-ctx.Done()
			return targetWorkloadBlocker("", "selected native stage inventory is unavailable")
		})
		var got *deploymentplan.Blocker
		if calls != 2 || !errors.As(err, &got) || got.Resource != "Deployment/test/api" || got.Cause != previous.(*deploymentplan.Blocker).Cause {
			t.Fatalf("deadline obscured prior actionable readiness failure: calls=%d err=%v", calls, err)
		}
	})
}

func TestWorkloadWaitPreservesConcreteFailureAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := targetWorkloadBlocker("Deployment/test/api", "owned Pod startup and approved immutable runtime image evidence could not be verified: container not running and ready")
		concrete := targetWorkloadBlocker("Deployment/test/api", "running digest differs")
		calls := 0
		err := waitTargetWorkloadReadiness(context.Background(), 250*time.Millisecond, time.Millisecond, func(ctx context.Context) error {
			calls++
			if calls == 1 {
				return previous
			}
			<-ctx.Done()
			return concrete
		})
		if err != concrete {
			t.Fatalf("concrete failure was masked at deadline: %v", err)
		}
	})
}

func TestWorkloadWaitPreservesParentCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		err := waitTargetWorkloadReadiness(ctx, time.Second, time.Millisecond, func(ctx context.Context) error {
			calls++
			if calls == 1 {
				return targetWorkloadBlocker("Deployment/test/api", "owned Pod startup and approved immutable runtime image evidence could not be verified: container not running and ready")
			}
			cancel()
			<-ctx.Done()
			return targetWorkloadBlocker("", "selected native stage inventory is unavailable")
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("parent cancellation was masked: %v", err)
		}
	})
}
