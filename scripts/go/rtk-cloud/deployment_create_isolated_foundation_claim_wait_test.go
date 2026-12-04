package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func TestIsolatedWaitClaimUsesOriginalFoundationPostgresBinding(t *testing.T) {
	for _, scenario := range []string{"bound", "pending", "partial-owner", "foreign-claim", "foreign-pv", "foreign-claim-ref", "foreign-owner"} {
		t.Run(scenario, func(t *testing.T) {
			objects := t.TempDir()
			_ = os.Chmod(objects, 0700)
			stack, ns := "video-cloud-dev", "video-cloud-dev-platform"
			foundation := &isolatedOpenBaoFirstController{objects: objects, cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": stack}}, postgresPVCUID: "original-claim", postgresPVUID: "original-pv", postgresVolumeRoot: t.TempDir()}
			controller := &isolatedMigrationController{stack: stack, foundation: foundation, claims: &isolatedClaimController{allocations: map[string]isolatedClaimAllocation{}}}
			pvc := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"name": "data-postgresql-0", "namespace": ns, "uid": "original-claim", "ownerReferences": []any{deploymentplan.Object{"kind": "StatefulSet", "name": "postgresql", "uid": "original-statefulset", "controller": true}}}, "spec": deploymentplan.Object{"volumeName": "isolated-mock-original-pv"}, "status": deploymentplan.Object{"phase": "Bound"}}
			pv := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolume", "metadata": deploymentplan.Object{"name": "isolated-mock-original-pv", "uid": "original-pv"}, "spec": deploymentplan.Object{"claimRef": deploymentplan.Object{"namespace": ns, "name": "data-postgresql-0", "uid": "original-claim"}, "csi": deploymentplan.Object{"driver": "linodebs.csi.linode.com", "volumeHandle": "390004"}}, "status": deploymentplan.Object{"phase": "Bound"}}
			owner := deploymentplan.Object{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": deploymentplan.Object{"name": "postgresql", "namespace": ns, "uid": "original-statefulset"}}
			switch scenario {
			case "pending":
				deploymentplan.Map(pvc["status"])["phase"] = "Pending"
			case "partial-owner":
				foundation.postgresPVUID = ""
			case "foreign-claim":
				deploymentplan.Map(pvc["metadata"])["uid"] = "foreign"
			case "foreign-pv":
				deploymentplan.Map(pv["metadata"])["uid"] = "foreign"
			case "foreign-claim-ref":
				deploymentplan.Map(deploymentplan.Map(pv["spec"])["claimRef"])["uid"] = "foreign"
			case "foreign-owner":
				deploymentplan.Map(owner["metadata"])["uid"] = "foreign"
			}
			for _, obj := range []deploymentplan.Object{pvc, pv, owner} {
				meta := deploymentplan.Map(obj["metadata"])
				path := filepath.Join(objects, deploymentplan.String(obj["kind"])+"_"+deploymentplan.String(meta["namespace"])+"_"+deploymentplan.String(meta["name"])+".json")
				b, _ := json.Marshal(obj)
				if err := os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			err := controller.waitClaim(ctx, ns, "data-postgresql-0")
			if scenario == "bound" && err != nil {
				t.Fatalf("original bound foundation claim rejected: %v", err)
			}
			if scenario == "pending" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("pending claim accepted or misclassified: %v", err)
			}
			if scenario != "bound" && scenario != "pending" && (err == nil || errors.Is(err, context.DeadlineExceeded)) {
				t.Fatalf("foreign binding was not rejected promptly: %v", err)
			}
		})
	}
}
