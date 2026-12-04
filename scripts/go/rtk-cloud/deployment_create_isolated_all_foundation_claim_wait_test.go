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

func TestIsolatedWaitClaimUsesAllOriginalFoundationBindings(t *testing.T) {
	for _, volume := range []struct{ name, namespace, owner, handle string }{
		{"data-openbao-0", "video-cloud-dev-secrets", "openbao", "390001"},
		{"audit-openbao-0", "video-cloud-dev-secrets", "openbao", "390002"},
		{"redis-data", "video-cloud-dev-platform", "", "390003"},
		{"data-postgresql-0", "video-cloud-dev-platform", "postgresql", "390004"},
	} {
		t.Run(volume.name, func(t *testing.T) {
			for _, scenario := range []string{"bound", "pending", "partial-owner", "foreign-claim", "foreign-pv", "foreign-claim-ref", "foreign-handle", "foreign-owner"} {
				if volume.owner == "" && scenario == "foreign-owner" {
					continue
				}
				t.Run(scenario, func(t *testing.T) {
					objects, root := t.TempDir(), t.TempDir()
					stack := "video-cloud-dev"
					f := &isolatedOpenBaoFirstController{objects: objects, namespace: stack + "-secrets", cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": stack}}, volumeRoot: root, redisVolumeRoot: root, postgresVolumeRoot: root, redisPVCUID: "original-claim", redisPVUID: "original-pv", postgresPVCUID: "original-claim", postgresPVUID: "original-pv", mockVolumes: map[string]isolatedOpenBaoMockVolume{"data": {PVCUID: "original-claim", PVUID: "original-pv", Handle: "390001"}, "audit": {PVCUID: "original-claim", PVUID: "original-pv", Handle: "390002"}}}
					c := &isolatedMigrationController{stack: stack, foundation: f, claims: &isolatedClaimController{allocations: map[string]isolatedClaimAllocation{}}}
					meta := deploymentplan.Object{"name": volume.name, "namespace": volume.namespace, "uid": "original-claim"}
					if volume.owner != "" {
						meta["ownerReferences"] = []any{deploymentplan.Object{"kind": "StatefulSet", "name": volume.owner, "uid": "original-statefulset", "controller": true}}
					}
					pvc := deploymentplan.Object{"kind": "PersistentVolumeClaim", "metadata": meta, "spec": deploymentplan.Object{"volumeName": "isolated-mock-original-pv"}, "status": deploymentplan.Object{"phase": "Bound"}}
					pv := deploymentplan.Object{"kind": "PersistentVolume", "metadata": deploymentplan.Object{"name": "isolated-mock-original-pv", "uid": "original-pv"}, "spec": deploymentplan.Object{"claimRef": deploymentplan.Object{"namespace": volume.namespace, "name": volume.name, "uid": "original-claim"}, "csi": deploymentplan.Object{"driver": "linodebs.csi.linode.com", "volumeHandle": volume.handle}}, "status": deploymentplan.Object{"phase": "Bound"}}
					owner := deploymentplan.Object{"kind": "StatefulSet", "metadata": deploymentplan.Object{"name": volume.owner, "namespace": volume.namespace, "uid": "original-statefulset"}}
					switch scenario {
					case "pending":
						deploymentplan.Map(pvc["status"])["phase"] = "Pending"
					case "partial-owner":
						if volume.name == "data-openbao-0" {
							f.mockVolumes["data"] = isolatedOpenBaoMockVolume{PVCUID: "original-claim", Handle: "390001"}
						} else if volume.name == "audit-openbao-0" {
							f.mockVolumes["audit"] = isolatedOpenBaoMockVolume{PVCUID: "original-claim", Handle: "390002"}
						} else if volume.name == "redis-data" {
							f.redisPVUID = ""
						} else {
							f.postgresPVUID = ""
						}
					case "foreign-claim":
						meta["uid"] = "foreign"
					case "foreign-pv":
						deploymentplan.Map(pv["metadata"])["uid"] = "foreign"
					case "foreign-claim-ref":
						deploymentplan.Map(deploymentplan.Map(pv["spec"])["claimRef"])["uid"] = "foreign"
					case "foreign-handle":
						deploymentplan.Map(deploymentplan.Map(pv["spec"])["csi"])["volumeHandle"] = "foreign"
					case "foreign-owner":
						deploymentplan.Map(owner["metadata"])["uid"] = "foreign"
					}
					objs := []deploymentplan.Object{pvc, pv}
					if volume.owner != "" {
						objs = append(objs, owner)
					}
					for _, o := range objs {
						m := deploymentplan.Map(o["metadata"])
						path := filepath.Join(objects, deploymentplan.String(o["kind"])+"_"+deploymentplan.String(m["namespace"])+"_"+deploymentplan.String(m["name"])+".json")
						b, _ := json.Marshal(o)
						if err := os.WriteFile(path, b, 0600); err != nil {
							t.Fatal(err)
						}
					}
					ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
					defer cancel()
					err := c.waitClaim(ctx, volume.namespace, volume.name)
					if scenario == "bound" && err != nil {
						t.Fatalf("original bound claim rejected: %v", err)
					}
					if scenario == "pending" && !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("pending claim accepted or misclassified: %v", err)
					}
					if scenario != "bound" && scenario != "pending" && (err == nil || errors.Is(err, context.DeadlineExceeded)) {
						t.Fatalf("foreign binding not promptly rejected: %v", err)
					}
				})
			}
		})
	}
}
