package main

import "testing"

// A known native owner failure must not be replaced by a later foundation
// fallback error. No process or registry success is modeled by this test.
func TestIsolatedNativeExecRetainsMatchedOwnerFailure(t *testing.T) {
	const namespace = "video-cloud-dev-video-cloud"
	const name = "original-custody"
	foundation := &isolatedOpenBaoFirstController{}
	generation := &isolatedDeploymentGeneration{
		ID:         "Deployment/" + namespace + "/" + name,
		PodName:    name + "-original-pod",
		Containers: map[string]isolatedDeploymentContainer{},
	}
	runtime := &isolatedDeploymentRuntime{
		c:      foundation,
		active: map[string]*isolatedDeploymentGeneration{generation.ID: generation},
	}
	controller := &isolatedMigrationController{foundation: foundation, deployments: runtime}
	_, code, err := controller.nativeExec(t.Context(), namespace, "deployment/"+name, "custody", []string{"cat", "/run/pki-bootstrap/bootstrap.finalized.json"}, "")
	if err == nil || err.Error() != "native exec original process changed" || code != -1 {
		t.Fatal("matched native owner failure was masked by a different fallback", code, err)
	}
	if runtime.active[generation.ID] != generation || len(generation.Containers) != 0 {
		t.Fatal("failed exec changed original actor")
	}
}
