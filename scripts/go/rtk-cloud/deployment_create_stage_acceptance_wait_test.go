package main

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Exercise create-stage acceptance using freshly observed Pod data.
func TestCreateStageAcceptanceWaitsForRealReadiness(t *testing.T) {
	for _, scenario := range []string{"recovers", "persistent", "wrong-image"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				plan, objects, digest := targetWorkloadFixture(t, "dev", "Deployment")
				calls := 0
				inventory := func(context.Context, *deploymentplan.Plan) ([]deploymentplan.Object, error) {
					calls++
					live := make([]deploymentplan.Object, len(objects))
					for i, object := range objects {
						live[i] = deploymentplan.Clone(object)
					}
					app := deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(live[1]["status"])["containerStatuses"])[0])
					if calls == 1 || scenario == "persistent" {
						app["ready"] = false
					}
					if calls > 1 && scenario == "wrong-image" {
						app["imageID"] = "containerd://sha256:" + strings.Repeat("f", 64)
					}
					return live, nil
				}
				resolver := func(context.Context, string) (map[string]bool, error) { return map[string]bool{digest: true}, nil }
				err := acceptEnvironmentCreateStageWorkloads(t.Context(), 2*time.Second, time.Millisecond, plan, nil, nil, inventory, resolver)
				switch scenario {
				case "recovers":
					if err != nil || calls != 2 {
						t.Fatalf("fresh ready observation was not accepted: calls=%d err=%v", calls, err)
					}
				case "persistent":
					if err == nil || calls < 2 || !strings.Contains(err.Error(), "container not running and ready") {
						t.Fatalf("persistent unready accepted: calls=%d err=%v", calls, err)
					}
				case "wrong-image":
					if err == nil || calls != 2 || !strings.Contains(err.Error(), "running digest differs") {
						t.Fatalf("wrong image was accepted or retried: calls=%d err=%v", calls, err)
					}
				}
			})
		})
	}
}
