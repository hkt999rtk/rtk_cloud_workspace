package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
	"testing"
)

func TestIsolatedFoundationPodRetainsSelectedTemplateLabels(t *testing.T) {
	for _, name := range []string{"postgresql", "redis"} {
		t.Run(name, func(t *testing.T) {
			labels := deploymentplan.Object{"app.kubernetes.io/name": name, "environment.example": "selected"}
			controller := deploymentplan.Object{"spec": deploymentplan.Object{"template": deploymentplan.Object{"metadata": deploymentplan.Object{"labels": labels}}}}
			meta := isolatedFoundationPodMetadata(controller, name+"-0", "video-cloud-dev-platform", "original-pod", "StatefulSet", name, "original-owner")
			got := deploymentplan.Map(meta["labels"])
			if got["app.kubernetes.io/name"] != name || got["environment.example"] != "selected" {
				t.Fatalf("pod labels do not preserve selected controller template: %v", got)
			}
			got["environment.example"] = "modified"
			if labels["environment.example"] != "selected" {
				t.Fatal("pod metadata changed original template")
			}
		})
	}
}

func TestIsolatedPostgresPodIsDiscoverableByHealthSelector(t *testing.T) {
	_, objects, invoke := isolatedNamespaceCAFixture(t)
	ns := "video-cloud-dev-platform"
	controller := deploymentplan.Object{"spec": deploymentplan.Object{"template": deploymentplan.Object{"metadata": deploymentplan.Object{"labels": deploymentplan.Object{"app.kubernetes.io/name": "postgresql"}}}}}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": isolatedFoundationPodMetadata(controller, "postgresql-0", ns, "original-pod", "StatefulSet", "postgresql", "original-owner")}
	raw, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objects, "Pod_"+ns+"_postgresql-0.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	output, err := invoke(nil, "-n", ns, "get", "pods", "-l", "app.kubernetes.io/name=postgresql", "-o", "json")
	if err != nil {
		t.Fatalf("label query failed: %v", err)
	}
	var got struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal(output, &got); err != nil || len(got.Items) != 1 || got.Items[0].Metadata.Name != "postgresql-0" {
		t.Fatalf("health selector did not find original PostgreSQL Pod: %v", err)
	}
}

func TestIsolatedFoundationPodReconcilesSameOwnerTemplateUpdate(t *testing.T) {
	objects := t.TempDir()
	c := &isolatedOpenBaoFirstController{objects: objects}
	ns := "video-cloud-dev-platform"
	path := filepath.Join(objects, "Pod_"+ns+"_postgresql-0.json")
	controller := deploymentplan.Object{"spec": deploymentplan.Object{"template": deploymentplan.Object{"metadata": deploymentplan.Object{"labels": deploymentplan.Object{"app.kubernetes.io/name": "postgresql"}}}}}
	pod := deploymentplan.Object{"apiVersion": "v1", "kind": "Pod", "metadata": isolatedFoundationPodMetadata(controller, "postgresql-0", ns, "original-pod", "StatefulSet", "postgresql", "original-owner"), "spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": "postgres"}}}, "status": deploymentplan.Object{"containerStatuses": []any{deploymentplan.Object{"name": "postgres", "containerID": "docker://original-process"}}}}
	if err := c.writeIsolatedFoundationObject(path, pod); err != nil {
		t.Fatal(err)
	}
	updated := deploymentplan.Clone(pod)
	deploymentplan.Map(deploymentplan.Map(updated["metadata"])["labels"])["rtk.cloud/pki-consumer"] = "true"
	if err := c.writeIsolatedFoundationObject(path, updated); err != nil {
		t.Fatalf("same original Pod and process must accept new template labels: %v", err)
	}
	var got deploymentplan.Object
	if err := readExecutionJSON(path, &got); err != nil || deploymentplan.Map(deploymentplan.Map(got["metadata"])["labels"])["rtk.cloud/pki-consumer"] != "true" {
		t.Fatalf("updated template labels not saved: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(deploymentplan.Object)
	}{
		{"foreign-pod", func(o deploymentplan.Object) { deploymentplan.Map(o["metadata"])["uid"] = "foreign" }},
		{"foreign-owner", func(o deploymentplan.Object) {
			deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(o["metadata"])["ownerReferences"])[0])["uid"] = "foreign"
		}},
		{"foreign-process", func(o deploymentplan.Object) {
			deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(o["status"])["containerStatuses"])[0])["containerID"] = "docker://foreign"
		}},
		{"changed-spec", func(o deploymentplan.Object) {
			deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(o["spec"])["containers"])[0])["name"] = "foreign"
		}},
		{"deleted-pod", func(o deploymentplan.Object) {
			deploymentplan.Map(o["metadata"])["deletionTimestamp"] = "2026-01-01T00:00:00Z"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			foreign := deploymentplan.Clone(updated)
			tc.change(foreign)
			if err := c.writeIsolatedFoundationObject(path, foreign); err == nil {
				t.Fatal("foreign pod, owner, or process accepted")
			}
		})
	}
}
