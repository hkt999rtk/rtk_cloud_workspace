package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// A failed native adapter must retain its first concrete cause, even before
// application startup. This deliberately incomplete inventory launches nothing.
func TestIsolatedNativeJobWaitPreservesExecutionDiagnostic(t *testing.T) {
	controller, volumes, namespace, name := isolatedNativeJobDiagnosticFixture(t, "11111111-1111-4111-8111-111111111111")
	const uid = "11111111-1111-4111-8111-111111111111"
	for range 2 {
		result := controller.wait(namespace, name)
		if !result.Error || result.Code == 0 {
			t.Fatal("incomplete original inventory was accepted")
		}
		if controller.diagnostic != "isolated native Job original inventory unavailable" {
			t.Fatal("native Job cause was overwritten by its forwarding boundary", controller.diagnostic)
		}
	}
	logPath := filepath.Join(volumes, "job-"+uid+".log")
	data, err := os.ReadFile(logPath)
	info, statErr := os.Lstat(logPath)
	if err != nil || statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || strings.Count(string(data), "isolated native Job original inventory unavailable") != 1 {
		t.Fatal("first native failure was lost or replayed", err, statErr)
	}
	if len(controller.runs) != 1 {
		t.Fatal("failed original Job was reallocated")
	}
}

func isolatedNativeJobDiagnosticFixture(t *testing.T, uid string) (*isolatedMigrationController, string, string, string) {
	t.Helper()
	objects, root, volumes := t.TempDir(), t.TempDir(), t.TempDir()
	for _, path := range []string{objects, root, volumes} {
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const namespace = "video-cloud-dev-video-cloud"
	const name = "pki-enroll-factoryenroll-crl-0-original"
	job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"name": name, "namespace": namespace, "uid": uid}}
	if err := (&isolatedAccountRuntime{objects: objects}).writeObject(filepath.Join(objects, "Job_"+namespace+"_"+name+".json"), job); err != nil {
		t.Fatal(err)
	}
	foundation := &isolatedOpenBaoFirstController{objects: objects, volumeParent: volumes, cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}}
	controller := &isolatedMigrationController{objects: objects, root: root, stack: "video-cloud-dev", foundation: foundation, claims: &isolatedClaimController{}, selected: map[string]string{}, runs: map[string]*isolatedMigrationPending{}}
	return controller, volumes, namespace, name
}

func TestIsolatedNativeJobDiagnosticRejectsUnsafeUID(t *testing.T) {
	controller, _, namespace, name := isolatedNativeJobDiagnosticFixture(t, "x/../../outside")
	// Creating this private intermediate makes an unchecked intent path valid.
	if err := os.Mkdir(filepath.Join(controller.root, "intent-x"), 0700); err != nil {
		t.Fatal(err)
	}
	result := controller.wait(namespace, name)
	if !result.Error || len(controller.runs) != 0 {
		t.Fatal("unsafe original Job UID reached native execution")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(controller.root), "outside")); !os.IsNotExist(err) {
		t.Fatal("unsafe original Job UID escaped its private intent root", err)
	}
}

func TestIsolatedNativeJobDiagnosticPreservesForeignLog(t *testing.T) {
	for _, mode := range []string{"symlink", "wrong-permissions"} {
		t.Run(mode, func(t *testing.T) {
			const uid = "11111111-1111-4111-8111-111111111111"
			controller, volumes, namespace, name := isolatedNativeJobDiagnosticFixture(t, uid)
			logPath := filepath.Join(volumes, "job-"+uid+".log")
			foreign := logPath
			if mode == "symlink" {
				foreign = filepath.Join(t.TempDir(), "foreign.log")
			}
			const original = "preserve-original-private-output\n"
			if err := os.WriteFile(foreign, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "symlink" {
				if err := os.Symlink(foreign, logPath); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Chmod(logPath, 0644); err != nil {
				t.Fatal(err)
			}
			result := controller.wait(namespace, name)
			data, err := os.ReadFile(foreign)
			if !result.Error || err != nil || string(data) != original {
				t.Fatal("failed native Job changed an unowned diagnostic log", err)
			}
			if !strings.Contains(controller.diagnostic, "isolated native Job original inventory unavailable") || !strings.Contains(controller.diagnostic, "private native Job diagnostic log unavailable") {
				t.Fatal("unsafe diagnostic sink hid the original native failure", controller.diagnostic)
			}
		})
	}
}

func TestIsolatedNativeJobDiagnosticRejectsUnsafeParent(t *testing.T) {
	for _, mode := range []string{"symlink", "wrong-permissions"} {
		t.Run(mode, func(t *testing.T) {
			controller, volumes, namespace, name := isolatedNativeJobDiagnosticFixture(t, "11111111-1111-4111-8111-111111111111")
			if mode == "symlink" {
				link := filepath.Join(t.TempDir(), "volume-parent")
				if err := os.Symlink(volumes, link); err != nil {
					t.Fatal(err)
				}
				controller.foundation.volumeParent = link
			} else if err := os.Chmod(volumes, 0755); err != nil {
				t.Fatal(err)
			}
			result := controller.wait(namespace, name)
			entries, err := os.ReadDir(volumes)
			if !result.Error || err != nil || len(entries) != 0 {
				t.Fatal("native diagnostic append bypassed rejected volume parent", err)
			}
			if !strings.Contains(controller.diagnostic, "isolated native Job original inventory unavailable") || !strings.Contains(controller.diagnostic, "private native Job diagnostic log unavailable") {
				t.Fatal("unsafe diagnostic parent hid the original native failure", controller.diagnostic)
			}
		})
	}
}
