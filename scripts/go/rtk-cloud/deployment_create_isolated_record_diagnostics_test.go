package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The retained log must identify the actual failed boundary without disclosing
// secret contents. Every case remains a hard failure of the identity guard.
func TestIsolatedNativeChildRecordDiagnostics(t *testing.T) {
	for _, tc := range []struct{ name, file, want string }{
		{"parent", "parent", "parent identity"},
		{"input", "input", "captured input identity"},
		{"pod", "pod", "pod observation"},
		{"process", "process", "pod process identity"},
		{"replica", "replica", "replica observation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, g, _ := isolatedNativeCurrentObservationFixture(t, false)
			parts := strings.Split(g.ID, "/")
			objectPath := func(kind, name string) string { return filepath.Join(m.c.objects, kind+"_"+parts[1]+"_"+name+".json") }
			switch tc.file {
			case "parent":
				if err := os.Remove(objectPath(parts[0], parts[2])); err != nil {
					t.Fatal(err)
				}
			case "input":
				if err := os.Remove(filepath.Join(m.c.objects, "Namespace__"+parts[1]+".json")); err != nil {
					t.Fatal(err)
				}
			case "pod":
				if err := os.Remove(objectPath("Pod", g.PodName)); err != nil {
					t.Fatal(err)
				}
			case "process":
				path := objectPath("Pod", g.PodName)
				var pod deploymentplan.Object
				if err := readExecutionJSON(path, &pod); err != nil {
					t.Fatal(err)
				}
				status := deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])[0])
				status["containerID"] = "docker://foreign"
				if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(path, pod); err != nil {
					t.Fatal(err)
				}
			case "replica":
				if err := os.Remove(objectPath("ReplicaSet", g.ReplicaName)); err != nil {
					t.Fatal(err)
				}
			}
			_, err := m.verifyNativeGenerationRecords(g)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q diagnostic, got %v", tc.want, err)
			}
		})
	}
}
