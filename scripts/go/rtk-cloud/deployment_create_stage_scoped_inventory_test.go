package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestCreateStageInventoryReadsOnlySelectedNamespaces(t *testing.T) {
	f := nativeInventoryProcessFixture(t, "dev", "scoped")
	f.namespaces = f.namespaces[:2]
	names, _ := json.Marshal(f.namespaces)
	t.Setenv("RTK_INVENTORY_PROCESS_NAMESPACES", string(names))
	if err := os.WriteFile(f.release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	p := &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Stack: f.stack, Operation: "scoped"}, Resources: []deploymentplan.Resource{
		{ID: "Deployment/" + f.namespaces[0] + "/selected"},
		{ID: "Deployment/" + f.namespaces[1] + "/selected"},
	}}
	objects, err := f.backend.TargetCreateStageWorkloadInventory(context.Background(), p)
	if err != nil {
		t.Fatal("unrelated namespace blocked selected stage:", err)
	}
	seen := map[string]bool{}
	for _, call := range f.state(t).Calls {
		if call.Kind == "namespaced" {
			seen[call.Namespace] = true
		}
	}
	if len(seen) != 2 || !seen[f.namespaces[0]] || !seen[f.namespaces[1]] {
		t.Fatalf("wrong namespace scans: %v", seen)
	}
	if len(objects) == 0 {
		t.Fatal("selected inventory unexpectedly empty")
	}
}

func TestCreateStageInventoryStillRejectsSelectedNamespaceFailure(t *testing.T) {
	f := nativeInventoryProcessFixture(t, "dev", "failure")
	f.namespaces = f.namespaces[:2]
	names, _ := json.Marshal(f.namespaces)
	t.Setenv("RTK_INVENTORY_PROCESS_NAMESPACES", string(names))
	if err := os.WriteFile(f.release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	p := &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Stack: f.stack, Operation: "scoped"}, Resources: []deploymentplan.Resource{
		{ID: "Deployment/" + f.namespaces[0] + "/selected"},
		{ID: "Deployment/" + f.namespaces[1] + "/selected"},
	}}
	if _, err := f.backend.TargetCreateStageWorkloadInventory(context.Background(), p); err == nil {
		t.Fatal("selected namespace failure was ignored")
	}
}
