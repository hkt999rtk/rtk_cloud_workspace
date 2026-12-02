package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Completion and image-continuation readers must resolve the actual admitted
// generation, even after recovery qualification replaces the active pointer.
func TestAuthenticatedCreateOperatorPlanRetainsOriginalAdmission(t *testing.T) {
	for _, environment := range []string{"dev", "staging", "prod"} {
		t.Run(environment, func(t *testing.T) {
			for _, mode := range []string{"original", "new-preflight-pointer", "wrong-original-plan", "changed-artifact", "missing-artifact"} {
				t.Run(mode, func(t *testing.T) {
					cfg, store, operatorSHA, artifact := createStateFixture(t, environment)
					e, err := startEnvironmentCreateExecution(context.Background(), cfg, artifact, operatorSHA, time.Now().UTC())
					if err != nil {
						t.Fatal(err)
					}
					defer e.Close()
					var original environmentCreatePlan
					if err := json.Unmarshal(artifact.Plan, &original); err != nil {
						t.Fatal(err)
					}
					e.originalPlanSHA = deploymentplan.Digest(original)
					good := mode == "original" || mode == "new-preflight-pointer"
					switch mode {
					case "new-preflight-pointer":
						if _, err := invalidateEnvironmentPreflightProofWithToken(cfg); err != nil {
							t.Fatal(err)
						}
					case "wrong-original-plan":
						e.originalPlanSHA = deploymentplan.Digest("another-admitted-plan")
					case "changed-artifact":
						changed := *artifact
						changed.Qualification.Decision = "NO-GO"
						if err := os.WriteFile(filepath.Join(artifact.Directory, "artifact.json"), mustProviderRecoveryJSON(changed), 0600); err != nil {
							t.Fatal(err)
						}
					case "missing-artifact":
						if err := os.Remove(filepath.Join(artifact.Directory, "artifact.json")); err != nil {
							t.Fatal(err)
						}
					}
					before := createBootstrapStateSnapshot(t, store.Root)
					selected, err := authenticatedCreateOperatorPlan(store, e)
					if good {
						if err != nil || selected == nil || deploymentplan.Digest(*selected) != deploymentplan.Digest(original) {
							t.Fatal("original admitted create plan unavailable to completion", err)
						}
					} else if err == nil || selected != nil {
						t.Fatal("unbound original admission accepted", mode)
					}
					if !reflect.DeepEqual(before, createBootstrapStateSnapshot(t, store.Root)) {
						t.Fatal("admission read changed the original store")
					}
				})
			}
		})
	}
}

func TestAuthenticatedCreateOperatorPlanRetainsProviderRecoveryAdmission(t *testing.T) {
	_, store, original, _, plan := providerExecutionContractFixture(t)
	e, _ := providerExecutionContractFork(t, original, plan, "")
	e.originalPlanSHA = deploymentplan.Digest(plan)
	before := createBootstrapStateSnapshot(t, store.Root)
	selected, err := authenticatedCreateOperatorPlan(store, e)
	if err != nil || selected == nil || deploymentplan.Digest(*selected) != deploymentplan.Digest(plan) {
		t.Fatal("original provider recovery admission unavailable", err)
	}
	if !reflect.DeepEqual(before, createBootstrapStateSnapshot(t, store.Root)) {
		t.Fatal("admission read changed provider recovery state")
	}
}
