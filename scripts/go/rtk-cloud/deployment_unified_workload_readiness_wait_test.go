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

func TestTargetWorkloadAcceptanceWaitsForActualReadiness(t *testing.T) {
	cause := "owned Pod startup and approved immutable runtime image evidence could not be verified: container not running and ready"
	for _, scenario := range []string{"recovers", "persistent", "identity-mismatch", "unbounded-disabled", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				if scenario == "cancelled" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				timeout := 25 * time.Millisecond
				if scenario == "unbounded-disabled" {
					timeout = 0
				}
				calls := 0
				err := waitTargetWorkloadReadiness(ctx, timeout, time.Millisecond, func(context.Context) error {
					calls++
					if scenario == "identity-mismatch" {
						return targetWorkloadBlocker("Deployment/ns/service", "actual workload does not match its planned owner and target")
					}
					if scenario == "recovers" && calls == 3 {
						return nil
					}
					return targetWorkloadBlocker("Deployment/ns/service", cause)
				})
				switch scenario {
				case "recovers":
					if err != nil || calls != 3 {
						t.Fatal("actual ready observation did not recover", calls, err)
					}
				case "persistent":
					if err == nil || calls < 2 || !strings.Contains(err.Error(), "container not running and ready") {
						t.Fatal("persistent unready state did not remain blocked", calls, err)
					}
				case "identity-mismatch":
					if err == nil || calls != 1 {
						t.Fatal("owner mismatch was retried or accepted", calls, err)
					}
				case "unbounded-disabled":
					if err == nil || calls != 1 {
						t.Fatal("missing rollout deadline led to retry or acceptance", calls, err)
					}
				case "cancelled":
					if !errors.Is(err, context.Canceled) || calls != 0 {
						t.Fatal("cancelled request observed or accepted", calls, err)
					}
				}
			})
		})
	}
}

// A real acceptance verifier sees fresh Pod observations on each retry.
func TestTargetWorkloadAcceptanceRechecksRealInventory(t *testing.T) {
	for _, wrongImage := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			plan, objects, digest := targetWorkloadFixture(t, "dev", "Deployment")
			calls := 0
			err := waitTargetWorkloadReadiness(context.Background(), time.Second, time.Millisecond, func(ctx context.Context) error {
				calls++
				live := make([]deploymentplan.Object, len(objects))
				for i, object := range objects {
					live[i] = deploymentplan.Clone(object)
				}
				app := deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(live[1]["status"])["containerStatuses"])[0])
				if calls == 1 {
					app["ready"] = false
				}
				if calls > 1 && wrongImage {
					app["imageID"] = "containerd://sha256:" + strings.Repeat("f", 64)
				}
				return verifyEnvironmentTargetWorkloads(ctx, plan, live, func(context.Context, string) (map[string]bool, error) { return map[string]bool{digest: true}, nil })
			})
			if wrongImage {
				if err == nil || calls != 2 || !strings.Contains(err.Error(), "running digest differs") {
					t.Fatal("changed image was accepted or retried", calls, err)
				}
			} else if err != nil || calls != 2 {
				t.Fatal("fresh actual ready inventory did not pass", calls, err)
			}
		})
	}
}
