package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedFailureRetainsOnlyOriginalContainerExitState(t *testing.T) {
	for _, owner := range []string{"original", "foreign"} {
		t.Run(owner, func(t *testing.T) {
			root, destination := t.TempDir(), t.TempDir()
			for _, path := range []string{root, destination} {
				if err := os.Chmod(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			id := strings.Repeat("a", 64)
			state := map[string]any{"id": id, "owner": owner, "deployment_uid": "deployment", "template_sha256": "template", "running": false, "status": "exited", "exit_code": 137, "oom_killed": true, "started_at": "2026-12-01T00:00:00Z", "finished_at": "2026-12-01T00:01:00Z", "restart_count": 0, "unexpected_private": "PRIVATE_ENV_SENTINEL"}
			raw, _ := json.Marshal(state)
			docker := filepath.Join(root, "docker")
			shim := "#!/bin/sh\ncase \"$*\" in\n *State.Running*) cat <<'STATE'\n" + string(raw) + "\nSTATE\n ;;\n *inspect*) printf '%s\\n' '" + owner + "|deployment' ;;\n *logs*) printf '%s\\n' 'original process log' ;;\n *) exit 1 ;;\nesac\n"
			if err := os.WriteFile(docker, []byte(shim), 0700); err != nil {
				t.Fatal(err)
			}
			generation := &isolatedDeploymentGeneration{UID: "deployment", Template: "template", Object: deploymentplan.Object{}, Containers: map[string]isolatedDeploymentContainer{"mqtt": {ID: id}}}
			controller := &isolatedMigrationController{root: root, owner: "original", docker: docker, deployments: &isolatedDeploymentRuntime{history: []*isolatedDeploymentGeneration{generation}}}
			controller.retainNativeDiagnostics(t, destination)
			path := filepath.Join(destination, "native-"+id+"-state.json")
			retained, err := os.ReadFile(path)
			if owner == "foreign" {
				if !os.IsNotExist(err) {
					t.Fatal("foreign process state retained", err)
				}
				return
			}
			if err != nil {
				t.Fatal("original exit/OOM evidence missing", err)
			}
			var got map[string]any
			if json.Unmarshal(retained, &got) != nil || got["exit_code"] != float64(137) || got["oom_killed"] != true || got["running"] != false || strings.Contains(string(retained), "PRIVATE_ENV_SENTINEL") {
				t.Fatal("exit state lost or unrelated data retained")
			}
			info, err := os.Lstat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("exit evidence not private", err)
			}
		})
	}
}
