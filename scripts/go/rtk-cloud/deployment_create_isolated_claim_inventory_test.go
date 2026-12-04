package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func isolatedClaimInventoryFixture(t *testing.T, consumed bool) *isolatedClaimController {
	t.Helper()
	root, objects := t.TempDir(), t.TempDir()
	if os.Chmod(root, 0700) != nil || os.Chmod(objects, 0700) != nil {
		t.Fatal("private inventory fixture unavailable")
	}
	c := newIsolatedClaimController(t, objects, root, "video-cloud-dev", "selected-retain")
	claim := deploymentplan.Object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": deploymentplan.Object{"name": "state", "namespace": "video-cloud-dev-app", "uid": "original-claim"}, "spec": deploymentplan.Object{"storageClassName": "selected-retain"}}
	for _, object := range []deploymentplan.Object{isolatedClaimStorageClassFixture("selected-retain", "WaitForFirstConsumer"), claim} {
		if err := c.write(object); err != nil {
			t.Fatal(err)
		}
	}
	if consumed {
		pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "reader", "namespace": "video-cloud-dev-app", "uid": "original-reader"}, "spec": deploymentplan.Object{"volumes": []any{deploymentplan.Object{"name": "state", "persistentVolumeClaim": deploymentplan.Object{"claimName": "state"}}}}}
		if err := c.write(pod); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.reconcile(); err != nil {
		t.Fatal(err)
	}
	return c
}

// CSI does not consume Secrets, ConfigMaps, Leases or fixture control messages.
// Their lifecycle must not poison an unrelated workload's volume observation.
func TestIsolatedClaimInventoryIgnoresUnrelatedFiles(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		mode       os.FileMode
	}{
		{"Secret_video-cloud-dev-app_bootstrap.json", "PRIVATE_SENTINEL", 0600},
		{"Secret_video-cloud-dev-app_public-mode.json", "{}", 0644},
		{"ConfigMap_video-cloud-dev-app_settings.json", "PRIVATE_SENTINEL", 0600},
		{"Lease_video-cloud-dev-app_actor.json", "PRIVATE_SENTINEL", 0600},
		{"exec-responses.json", "[]", 0600},
		{"control.json", "PRIVATE_SENTINEL", 0644},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := isolatedClaimInventoryFixture(t, true)
			allocation := c.allocations["video-cloud-dev-app/state"]
			claimPath := filepath.Join(c.objects, "PersistentVolumeClaim_video-cloud-dev-app_state.json")
			pvPath := filepath.Join(c.objects, "PersistentVolume__"+allocation.PVName+".json")
			claimBefore, _ := os.ReadFile(claimPath)
			pvBefore, _ := os.ReadFile(pvPath)
			path := filepath.Join(c.objects, tc.name)
			if os.WriteFile(path, []byte(tc.body), tc.mode) != nil || os.Chmod(path, tc.mode) != nil {
				t.Fatal("unrelated input unavailable")
			}
			if err := c.reconcile(); err != nil {
				t.Fatal("unrelated file blocked original CSI allocation", err)
			}
			claimAfter, _ := os.ReadFile(claimPath)
			pvAfter, _ := os.ReadFile(pvPath)
			if c.allocations["video-cloud-dev-app/state"] != allocation || !bytes.Equal(claimBefore, claimAfter) || !bytes.Equal(pvBefore, pvAfter) {
				t.Fatal("unrelated input replaced bound storage")
			}
		})
	}
}

func TestIsolatedClaimInventoryRejectsUnsafeRelevantFiles(t *testing.T) {
	for _, kind := range []string{"StorageClass", "PersistentVolume", "PersistentVolumeClaim", "Deployment", "StatefulSet", "Job", "Pod"} {
		for _, mode := range []string{"malformed", "nonprivate", "symlink"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				c := isolatedClaimInventoryFixture(t, true)
				name := kind + "_video-cloud-dev-app_invalid.json"
				if kind == "StorageClass" || kind == "PersistentVolume" {
					name = kind + "__invalid.json"
				}
				path := filepath.Join(c.objects, name)
				body := []byte("PRIVATE_SENTINEL")
				switch mode {
				case "malformed":
					if os.WriteFile(path, body, 0600) != nil {
						t.Fatal("malformed fixture unavailable")
					}
				case "nonprivate":
					if os.WriteFile(path, []byte("{}"), 0644) != nil || os.Chmod(path, 0644) != nil {
						t.Fatal("nonprivate fixture unavailable")
					}
				case "symlink":
					target := filepath.Join(t.TempDir(), "private-target")
					if os.WriteFile(target, body, 0600) != nil || os.Symlink(target, path) != nil {
						t.Fatal("symlink fixture unavailable")
					}
				}
				err := c.reconcile()
				if err == nil {
					t.Fatal("unsafe relevant inventory accepted")
				}
				if !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "PRIVATE_SENTINEL") || strings.Contains(err.Error(), c.objects) {
					t.Fatal("inventory diagnostic does not identify only the failed basename and safe cause", err)
				}
			})
		}
	}
}

func TestIsolatedClaimInventoryPreservesMissingAllocatedOwners(t *testing.T) {
	for _, kind := range []string{"PersistentVolume", "PersistentVolumeClaim"} {
		t.Run(kind, func(t *testing.T) {
			c := isolatedClaimInventoryFixture(t, true)
			allocation := c.allocations["video-cloud-dev-app/state"]
			pvPath := filepath.Join(c.objects, "PersistentVolume__"+allocation.PVName+".json")
			claimPath := filepath.Join(c.objects, "PersistentVolumeClaim_video-cloud-dev-app_state.json")
			missing, retained := pvPath, claimPath
			if kind == "PersistentVolumeClaim" {
				missing, retained = claimPath, pvPath
			}
			before, _ := os.ReadFile(retained)
			if err := os.Remove(missing); err != nil {
				t.Fatal(err)
			}
			if err := c.reconcile(); err == nil {
				t.Fatal("lost original bound owner accepted")
			}
			after, _ := os.ReadFile(retained)
			if _, err := os.Lstat(missing); !os.IsNotExist(err) {
				t.Fatal("lost bound owner recreated", err)
			}
			if !bytes.Equal(before, after) || c.allocations["video-cloud-dev-app/state"] != allocation {
				t.Fatal("lost owner rewrote retained binding")
			}
		})
	}
}

func TestIsolatedClaimInventoryDeletedUnallocatedConsumerStaysPending(t *testing.T) {
	c := isolatedClaimInventoryFixture(t, false)
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": deploymentplan.Object{"name": "reader", "namespace": "video-cloud-dev-app", "uid": "original-reader"}, "spec": deploymentplan.Object{"volumes": []any{deploymentplan.Object{"name": "state", "persistentVolumeClaim": deploymentplan.Object{"claimName": "state"}}}}}
	if err := c.write(pod); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(c.objects, "Pod_video-cloud-dev-app_reader.json")); err != nil {
		t.Fatal(err)
	}
	if object, err := readIsolatedClaimInventoryObject(filepath.Join(c.objects, "Pod_video-cloud-dev-app_reader.json")); err != nil || object != nil {
		t.Fatal("vanished unallocated consumer remained in the snapshot", err)
	}
	if err := c.reconcile(); err != nil {
		t.Fatal("removed unallocated consumer poisoned CSI", err)
	}
	if len(c.allocations) != 0 {
		t.Fatal("absent consumer authorized a volume allocation")
	}
}
