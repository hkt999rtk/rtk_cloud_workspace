package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// An already-managed provider may be updated again only through the exact
// admitted successor and the same original Pod owner.
func TestIsolatedOpenBaoManagedSuccessorAdmission(t *testing.T) {
	h, pod, _ := isolatedOnDeleteObservationFixture(t)
	g := h.generation
	g.ID = deploymentplan.ID(g.Object)
	target := deploymentplan.Clone(g.Object)
	deploymentplan.Map(deploymentplan.Map(target["spec"])["template"])["metadata"] = deploymentplan.Object{"annotations": deploymentplan.Object{"revision": "successor"}}
	base := deploymentplan.Projection(g.Object)
	r := deploymentplan.Resource{ID: g.ID, Action: "update", UID: g.UID, Baseline: base, Desired: deploymentplan.Projection(target)}
	a := isolatedDeploymentAdmission{Parent: strings.Repeat("a", 64), Child: strings.Repeat("b", 64), Resource: r}
	if err := isolatedValidateManagedOpenBaoSuccessor(g, target, pod, a); err != nil {
		t.Fatalf("exact successor rejected: %v", err)
	}
	for _, mode := range []string{"foreign-uid", "foreign-pod", "wrong-baseline", "wrong-target", "wrong-pod-spec", "no-update"} {
		t.Run(mode, func(t *testing.T) {
			bad := a
			bad.Resource = r
			current := deploymentplan.Clone(target)
			oldPod := deploymentplan.Clone(pod)
			switch mode {
			case "foreign-uid":
				bad.Resource.UID = "foreign"
			case "foreign-pod":
				deploymentplan.Map(oldPod["metadata"])["uid"] = "foreign"
			case "wrong-baseline":
				bad.Resource.Baseline = deploymentplan.Projection(target)
			case "wrong-target":
				deploymentplan.Map(deploymentplan.Map(current["spec"])["template"])["metadata"] = deploymentplan.Object{"annotations": deploymentplan.Object{"revision": "foreign"}}
			case "wrong-pod-spec":
				deploymentplan.Map(oldPod["spec"])["serviceAccountName"] = "foreign"
			case "no-update":
				bad.Resource.Action = "retain"
			}
			if err := isolatedValidateManagedOpenBaoSuccessor(g, current, oldPod, bad); err == nil {
				t.Fatal("foreign or unadmitted successor accepted")
			}
		})
	}
}

// A pending Kubernetes deletion cannot stop the original native generation.
func TestIsolatedOpenBaoManagedStopRequiresObservedDeletion(t *testing.T) {
	m, g, _, _ := isolatedNativeDeletionLifecycleFixture(t)
	parts := strings.Split(g.ID, "/")
	path := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
	stopped := filepath.Join(m.root, "stopped.log")
	if err := m.stopDeletedGeneration(context.Background(), g); err == nil {
		t.Fatal("source could stop before observed deletion")
	}
	if _, err := os.Stat(stopped); !os.IsNotExist(err) {
		t.Fatal("source process was stopped before the API deletion")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := m.stopDeletedGeneration(context.Background(), g); err != nil {
		t.Fatalf("verified absence rejected: %v", err)
	}
	raw, err := os.ReadFile(stopped)
	if err != nil || !strings.Contains(string(raw), g.Containers["app"].ID) {
		t.Fatalf("original verified process was not stopped: %v", err)
	}
}
