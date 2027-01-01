package main

import (
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestDeviceControllerRecordedWorkload(t *testing.T) {
	for _, env := range []string{"dev", "staging"} {
		t.Run(env, func(t *testing.T) {
			stack := "video-cloud-" + env
			uid := "12345678-1234-4000-9000-123456789012"
			d := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": "pki-controller", "namespace": stack + "-video-cloud"}, "spec": deploymentplan.Object{"replicas": 1, "template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "pki-controller", "env": environmentCreateEnv(map[string]string{"PKI_ENVIRONMENT": env})}}}}}}
			id := deploymentplan.ID(d)
			old := deploymentplan.Resource{ID: id, Desired: d}
			parent := &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: env, Stack: stack, ReleaseSHA256: deploymentplan.Digest("release"), ConfigurationSHA256: deploymentplan.Digest("cfg")}}
			if got, err := recordedWorkloadIntent(parent, old, uid, completedRecordedSuccessorStage{}); err != nil || !deploymentplan.Matches(d, got) {
				t.Fatal("normal controller", err)
			}
			current := deploymentplan.Clone(d)
			c := managedNamedField(environmentPKIPod(current)["containers"], "pki-controller")
			c["env"] = mergeEnvironmentNamedFields(c["env"], environmentCreateEnv(map[string]string{"PKI_REQUIRED_CONSUMERS": "mqtt,shadow"}))
			for _, fault := range []string{"", "environment", "stack", "release", "config", "uid", "baseline", "unrecorded", "uncertain", "intent", "retirement"} {
				child := &deploymentplan.Plan{Inputs: parent.Inputs, Resources: []deploymentplan.Resource{{ID: id, UID: uid, Desired: current, Baseline: deploymentplan.Clone(d), Action: "update", Phase: "workload"}}}
				j := deploymentplan.Journal{Owners: map[string]string{id: uid}, Completed: []string{id}, Failed: "Deployment/" + stack + "-video-cloud/video-cloud-api"}
				switch fault {
				case "environment":
					child.Environment = "other"
				case "stack":
					child.Stack = "other"
				case "release":
					child.ReleaseSHA256 = deploymentplan.Digest("changed")
				case "config":
					child.ConfigurationSHA256 = deploymentplan.Digest("changed")
				case "uid":
					j.Owners[id] = "other"
				case "baseline":
					deploymentplan.Map(child.Resources[0].Baseline["spec"])["replicas"] = 2
				case "unrecorded":
					delete(j.Owners, id)
					j.Completed = nil
				case "uncertain":
					j.InFlight = id
				case "retirement":
					child.Resources[0].Action = "retire"
				}
				j.PlanSHA256 = child.SHA256()
				if fault == "intent" {
					j.PlanSHA256 = parent.SHA256()
				}
				got, err := recordedWorkloadIntent(parent, old, uid, completedRecordedSuccessorStage{Plan: child, Journal: j, Written: true})
				if fault != "" {
					if err == nil {
						t.Fatal("accepted drift", fault)
					}
					continue
				}
				if err != nil || deploymentplan.Digest(got) != deploymentplan.Digest(current) || deploymentplan.Matches(d, current) || j.Accepted {
					t.Fatal("lost recorded controller", err)
				}
			}
		})
	}
}
