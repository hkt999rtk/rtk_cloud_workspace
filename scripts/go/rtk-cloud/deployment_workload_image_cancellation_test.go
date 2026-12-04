package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestRuntimeImageAccessPreservesCanceledParent(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, cleanup, err := environmentPrivateImageAccess(ctx, store)
	if cleanup != nil {
		cleanup()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled qualification was reported as Docker installation failure: %v", err)
	}
}

func TestTargetWorkloadImageCancellationPreservesReadinessCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plan, objects, _ := targetWorkloadFixture(t, "dev", "Deployment")
		calls := 0
		err := waitTargetWorkloadReadiness(t.Context(), 30*time.Millisecond, time.Millisecond, func(ctx context.Context) error {
			calls++
			live := make([]deploymentplan.Object, len(objects))
			for i, o := range objects {
				live[i] = deploymentplan.Clone(o)
			}
			if calls == 1 {
				status := deploymentplan.Map(live[1]["status"])
				app := deploymentplan.Map(certIssuerObjectList(status["containerStatuses"])[0])
				app["ready"] = false
			}
			return verifyEnvironmentTargetWorkloads(ctx, plan, live, func(ctx context.Context, _ string) (map[string]bool, error) { <-ctx.Done(); return nil, ctx.Err() })
		})
		if err == nil || calls != 2 || !strings.Contains(err.Error(), "container not running and ready") {
			t.Fatalf("image lookup at the shared deadline hid original readiness failure: calls=%d error=%v", calls, err)
		}
	})
}
