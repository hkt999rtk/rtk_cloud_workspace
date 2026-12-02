package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func reconcileNativeForTest(m *isolatedDeploymentRuntime, ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reconcileExitedNativeContainers(ctx)
}

func reconcileNativeWithAdvanceForTest(m *isolatedDeploymentRuntime, ctx context.Context, advance func(context.Context, string, string, string) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reconcileExitedNativeContainersWithAdvance(ctx, advance)
}

func TestIsolatedNativeContainerRestartRequiresOriginalOwnership(t *testing.T) {
	for _, scenario := range []string{"exited", "running", "foreign-owner", "foreign-image", "missing", "uncertain-start"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			id, sandbox := strings.Repeat("a", 64), strings.Repeat("b", 64)
			owner, uid, template := "test-owner", "original-uid", "original-template"
			old := "2026-11-24T10:00:00Z"
			record := []any{id, "sha256:original", "image@sha256:original", scenario == "running", old, 1, owner, uid, template, "container:" + sandbox}
			if scenario == "foreign-owner" {
				record[6] = "foreign"
			}
			if scenario == "foreign-image" {
				record[1] = "sha256:foreign"
			}
			raw, _ := json.Marshal(record)
			if err := os.WriteFile(filepath.Join(root, "state.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			script := `#!/usr/bin/env python3
import json,os,sys
root=os.path.dirname(__file__); path=os.path.join(root,'state.json'); a=sys.argv[1:]
if a[:2]==['inspect','--format']:
 if os.path.exists(os.path.join(root,'missing')):sys.exit(1)
 print(open(path).read())
elif len(a)==2 and a[0]=='start':
 if os.path.exists(os.path.join(root,'fail-start')):
  with open(os.path.join(root,'attempts'),'a') as f:f.write('x')
  sys.exit(2)
 s=json.load(open(path));s[3]=True;s[4]='2026-11-24T10:01:00Z';s[5]=0
 with open(path,'w') as f:json.dump(s,f)
 open(os.path.join(root,'started'),'w').close();print(a[1])
else:sys.exit(19)
`
			docker := filepath.Join(root, "docker")
			if err := os.WriteFile(docker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if scenario == "missing" || scenario == "uncertain-start" {
				marker := "missing"
				if scenario == "uncertain-start" {
					marker = "fail-start"
				}
				if err := os.WriteFile(filepath.Join(root, marker), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			m := &isolatedDeploymentRuntime{root: root, docker: docker, c: &isolatedOpenBaoFirstController{foundationOwner: owner}}
			g := &isolatedDeploymentGeneration{UID: uid, Template: template, Sandbox: sandbox, Containers: map[string]isolatedDeploymentContainer{"pki-controller": {ID: id, Image: "image@sha256:original", ImageID: "sha256:original", StartedAt: old, Name: "pki-controller"}}}
			_, err := m.restartExitedNativeContainer(context.Background(), g, "pki-controller")
			_, statErr := os.Stat(filepath.Join(root, "started"))
			didStart := statErr == nil
			switch scenario {
			case "exited":
				if err != nil || !didStart || g.Containers["pki-controller"].StartedAt != "2026-11-24T10:01:00Z" {
					t.Fatalf("actual original restart not recorded: %v", err)
				}
			case "running":
				if err != nil || didStart {
					t.Fatalf("running original was restarted: %v", err)
				}
			case "uncertain-start":
				_, again := m.restartExitedNativeContainer(context.Background(), g, "pki-controller")
				if err == nil || again == nil {
					t.Fatal("unknown restart outcome was accepted")
				}
				attempts, readErr := os.ReadFile(filepath.Join(root, "attempts"))
				if readErr != nil || string(attempts) != "x" {
					t.Fatal("unknown restart was replayed")
				}
			default:
				if err == nil || didStart {
					t.Fatalf("foreign or missing owner was restarted: %v", err)
				}
			}
		})
	}
}

// Exercise reconciliation across two actual recorded owners: an unhealthy
// dependency is restarted while the consumer's own container stays untouched.
func TestIsolatedNativeReconcileRestartsExitedDependency(t *testing.T) {
	root := t.TempDir()
	objects := filepath.Join(root, "objects")
	if err := os.Mkdir(objects, 0700); err != nil {
		t.Fatal(err)
	}
	owner, network, namespace := "test-owner", strings.Repeat("f", 64), "video-cloud-dev-video-cloud"
	c := &isolatedOpenBaoFirstController{objects: objects, foundationOwner: owner, foundationNetwork: network, cfg: deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": "video-cloud-dev"}}}
	m := &isolatedDeploymentRuntime{root: root, docker: filepath.Join(root, "docker"), c: c, active: map[string]*isolatedDeploymentGeneration{}}
	write := func(kind, ns, name string, x deploymentplan.Object) {
		raw, _ := json.Marshal(x)
		if err := os.WriteFile(filepath.Join(objects, kind+"_"+ns+"_"+name+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("Namespace", "", namespace, deploymentplan.Object{"kind": "Namespace", "metadata": deploymentplan.Object{"name": namespace, "uid": "namespace-uid"}})
	states := map[string][]any{}
	for i, name := range []string{"consumer", "pki-controller"} {
		uid, template := name+"-uid", name+"-template"
		sandbox, id := strings.Repeat(string(rune('a'+i)), 64), strings.Repeat(string(rune('c'+i)), 64)
		object := deploymentplan.Object{"kind": "Deployment", "metadata": deploymentplan.Object{"name": name, "namespace": namespace, "uid": uid, "resourceVersion": "1", "labels": deploymentplan.Object{"rtk.realtek.com/stack": "video-cloud-dev"}}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"containers": []any{deploymentplan.Object{"name": name}}}}}}
		write("Deployment", namespace, name, object)
		_, inputs, snapshot, err := m.load("Deployment", namespace, name)
		if err != nil {
			t.Fatal(err)
		}
		g := &isolatedDeploymentGeneration{ID: deploymentplan.ID(object), UID: uid, Template: template, Snapshot: snapshot, Object: object, Inputs: inputs, Sandbox: sandbox, Attempted: true, Containers: map[string]isolatedDeploymentContainer{name: {ID: id, Image: "image", ImageID: "image-id", StartedAt: "2026-11-24T10:00:00Z", Name: name}}}
		m.active[g.ID] = g
		states[sandbox] = []any{sandbox, isolatedPKINativeConfig, isolatedPKINativeImage, true, owner, uid, template, network}
		states[id] = []any{id, "image-id", "image", name == "consumer", "2026-11-24T10:00:00Z", 1, owner, uid, template, "container:" + sandbox}
	}
	raw, _ := json.Marshal(states)
	if err := os.WriteFile(filepath.Join(root, "states.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/usr/bin/env python3
import json,os,sys
p=os.path.join(os.path.dirname(__file__),'states.json'); s=json.load(open(p));a=sys.argv[1:]
if len(a)==4 and a[:2]==['inspect','--format'] and a[3] in s:print(json.dumps(s[a[3]]))
elif len(a)==2 and a[0]=='start' and a[1] in s:
 r=s[a[1]];r[3]=True;r[4]='2026-11-24T10:01:00Z';r[5]=0
 with open(p,'w') as f:json.dump(s,f)
 print(a[1])
else:sys.exit(19)
`
	if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := reconcileNativeForTest(m, context.Background()); err != nil {
		t.Fatal(err)
	}
	controller := m.active["Deployment/"+namespace+"/pki-controller"].Containers["pki-controller"]
	consumer := m.active["Deployment/"+namespace+"/consumer"].Containers["consumer"]
	if controller.StartedAt != "2026-11-24T10:01:00Z" || consumer.StartedAt != "2026-11-24T10:00:00Z" {
		t.Fatal("dependency did not restart alone")
	}
	// The formal workload stage may have written the next Controller template
	// before waiting for its consumer. Kubernetes reconciles the admitted
	// Controller independently; the isolated model must do the same.
	original := m.active["Deployment/"+namespace+"/pki-controller"]
	desired := deploymentplan.Clone(original.Object)
	deploymentplan.Map(certIssuerObjectList(environmentPKIPod(desired)["containers"])[0])["args"] = []any{"new-admitted-template"}
	plan, err := deploymentplan.Compile(deploymentplan.Inputs{Environment: "dev", Stack: "video-cloud-dev", Operation: "scoped", ConfigurationSHA256: "config", ReleaseSHA256: "release", BindingsSHA256: "bindings"}, []deploymentplan.Definition{{Phase: "workload", Object: desired}}, []deploymentplan.Object{original.Object})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Resources) != 1 || plan.Resources[0].Action != "update" {
		t.Fatal("fixture requires a real frozen update")
	}
	journal := deploymentplan.Journal{PlanSHA256: plan.SHA256(), Owners: map[string]string{original.ID: original.UID}}
	actual, err := plan.Resources[0].Body(original.Object)
	if err != nil {
		t.Fatal("original API update body unavailable", err)
	}
	write("Deployment", namespace, "pki-controller", actual)
	states[controller.ID][3], states[controller.ID][4] = false, controller.StartedAt
	raw, _ = json.Marshal(states)
	if err := os.WriteFile(filepath.Join(root, "states.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	m.lastNativeReconcile = time.Time{}
	advanced := false
	err = reconcileNativeWithAdvanceForTest(m, context.Background(), func(ctx context.Context, kind, ns, name string) error {
		if kind != "Deployment" || ns != namespace || name != "pki-controller" {
			t.Fatal("advanced unrelated workload")
		}
		if _, err := isolatedNativeWrittenDeployment(plan, journal, actual); err != nil {
			r := plan.Resources[0]
			t.Fatalf("advance lacks exact frozen owner: %v id=%s current=%s uid=%s actual=%s action=%s desired-match=%t", err, r.ID, deploymentplan.ID(actual), r.UID, deploymentplan.String(deploymentplan.Map(actual["metadata"])["uid"]), r.Action, deploymentplan.Matches(r.Desired, actual))
		}
		advanced = true
		return nil
	})
	if err != nil || !advanced {
		t.Fatal("admitted pending dependency did not advance", err)
	}
	// A still-running old Pod must not prevent the already-written target
	// from progressing either; native controllers reconcile independently.
	states[controller.ID][3] = true
	raw, _ = json.Marshal(states)
	if err := os.WriteFile(filepath.Join(root, "states.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	m.lastNativeReconcile, advanced = time.Time{}, false
	err = reconcileNativeWithAdvanceForTest(m, context.Background(), func(ctx context.Context, kind, ns, name string) error {
		if kind != "Deployment" || ns != namespace || name != "pki-controller" {
			t.Fatal("advanced unrelated workload")
		}
		if _, err := isolatedNativeWrittenDeployment(plan, journal, actual); err != nil {
			t.Fatal(err)
		}
		advanced = true
		return nil
	})
	if err != nil || !advanced {
		t.Fatal("admitted running dependency did not advance", err)
	}
	states[controller.ID][6] = "foreign-owner"
	raw, _ = json.Marshal(states)
	if err := os.WriteFile(filepath.Join(root, "states.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	m.lastNativeReconcile, advanced = time.Time{}, false
	err = reconcileNativeWithAdvanceForTest(m, context.Background(), func(context.Context, string, string, string) error { advanced = true; return nil })
	if err != nil || advanced {
		t.Fatal("foreign dependency was advanced", err)
	}
}

// A busy scan for other workloads must not starve recovery of the consumer's
// own exited process. Original container ownership is still mandatory.
func TestIsolatedCurrentProcessRecoversDuringDependencyScan(t *testing.T) {
	for _, mode := range []string{"original", "foreign-owner", "foreign-pod", "publication-failed"} {
		t.Run(mode, func(t *testing.T) {
			m, g, states := isolatedNativeCurrentObservationFixture(t, false)
			m.t, m.nativeReconcileActive = t, true
			app := g.Containers["app"]
			states[app.ID][3] = false
			parts := strings.Split(g.ID, "/")
			podPath := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
			originalPod, readErr := os.ReadFile(podPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "foreign-owner" {
				states[app.ID][6] = "foreign-owner"
			}
			if mode == "foreign-pod" {
				var pod deploymentplan.Object
				if readExecutionJSON(podPath, &pod) != nil {
					t.Fatal("original Pod unavailable")
				}
				deploymentplan.Map(pod["metadata"])["uid"] = "foreign-pod"
				if err := (&isolatedAccountRuntime{objects: m.c.objects}).writeObject(podPath, pod); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "publication-failed" {
				if os.WriteFile(filepath.Join(m.root, "replace-pod"), []byte(podPath), 0600) != nil {
					t.Fatal("publication interruption unavailable")
				}
			}
			raw, err := json.Marshal(states)
			if err != nil || os.WriteFile(filepath.Join(m.root, "states.json"), raw, 0600) != nil {
				t.Fatal("states unavailable", err)
			}
			script := `#!/usr/bin/env python3
import json,os,sys
p=os.path.join(os.path.dirname(__file__),'states.json'); s=json.load(open(p));a=sys.argv[1:]
if len(a)==4 and a[:2]==['inspect','--format'] and a[3] in s:print(json.dumps(s[a[3]]))
elif len(a)==2 and a[0]=='start' and a[1] in s:
 r=s[a[1]];r[3]=True;r[4]='2035-01-01T00:00:00Z';r[5]=0
 with open(p,'w') as f:json.dump(s,f)
 root=os.path.dirname(__file__)
 with open(os.path.join(root,'started'),'a') as f:f.write('x')
 marker=os.path.join(root,'replace-pod')
 if os.path.exists(marker):
  path=open(marker).read();pod=json.load(open(path));pod['metadata']['uid']='foreign-after-start'
  with open(path,'w') as f:json.dump(pod,f)
  os.unlink(marker)
 print(a[1])
else:sys.exit(19)
`
			if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			err = m.recoverCurrentNativeProcesses(t.Context(), g)
			m.mu.Unlock()
			_, statErr := os.Stat(filepath.Join(m.root, "started"))
			if mode == "publication-failed" {
				var pod deploymentplan.Object
				if err == nil || g.RestartPublication == nil || g.Containers["app"].StartedAt != app.StartedAt || readExecutionJSON(podPath, &pod) != nil || deploymentplan.Map(pod["metadata"])["uid"] != "foreign-after-start" {
					t.Fatal("failed publication lost its confirmed start or overwrote a foreign Pod", err)
				}
				// Model explicit restoration of the original API object, then retry.
				if os.WriteFile(podPath, originalPod, 0600) != nil {
					t.Fatal("cannot restore original test observation")
				}
				m.mu.Lock()
				err = m.recoverCurrentNativeProcesses(t.Context(), g)
				m.mu.Unlock()
				starts, readErr := os.ReadFile(filepath.Join(m.root, "started"))
				if err != nil || g.RestartPublication != nil || readErr != nil || string(starts) != "x" {
					t.Fatal("publication recovery replayed start or lost its original pending state", err)
				}
			}
			if mode == "foreign-owner" || mode == "foreign-pod" {
				if err == nil || statErr == nil {
					t.Fatal("foreign container was restarted")
				}
			} else if err != nil || statErr != nil {
				t.Fatalf("current exited process was not recovered: %v", err)
			} else if ready, err := m.verifyNativeGenerationRecords(g); err != nil || ready {
				t.Fatalf("confirmed restart left the original Pod process observation stale: %v", err)
			} else {
				probed := false
				m.mu.Lock()
				err := m.observeNativeReadState(t.Context(), g, nil, func() error { probed = true; return nil })
				m.mu.Unlock()
				ready, readErr := m.verifyNativeGenerationRecords(g)
				if err != nil || readErr != nil || !probed || !ready {
					t.Fatalf("original restarted Pod did not pass fresh probes and inventory: %v %v", err, readErr)
				}
			}
		})
	}
}

// A later failed restart must not erase a previous confirmed start or replay
// an uncertain start on the same native generation.
func TestIsolatedRecoveryRetainsConfirmedStartsAfterLaterFailure(t *testing.T) {
	m, g, records := isolatedNativeCurrentObservationFixture(t, false)
	first := g.Containers["app"]
	second := first
	second.Name, second.ID = "z-fails", strings.Repeat("f", 64)
	g.Containers[second.Name] = second
	// Declare both original containers in the fixture before the restart.
	// Its published Pod and ReplicaSet must have the same original process set.
	parts := strings.Split(g.ID, "/")
	container := deploymentplan.Clone(deploymentplan.Map(certIssuerObjectList(environmentPKIPod(g.Object)["containers"])[0]))
	container["name"] = second.Name
	environmentPKIPod(g.Object)["containers"] = append(certIssuerObjectList(environmentPKIPod(g.Object)["containers"]), container)
	writer := &isolatedAccountRuntime{objects: m.c.objects}
	podPath := filepath.Join(m.c.objects, "Pod_"+parts[1]+"_"+g.PodName+".json")
	var pod deploymentplan.Object
	if readExecutionJSON(podPath, &pod) != nil {
		t.Fatal("original Pod unavailable")
	}
	pod["spec"] = deploymentplan.Clone(environmentPKIPod(g.Object))
	status := deploymentplan.Clone(deploymentplan.Map(certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"])[0]))
	status["name"], status["containerID"] = second.Name, "docker://"+second.ID
	deploymentplan.Map(pod["status"])["containerStatuses"] = append(certIssuerObjectList(deploymentplan.Map(pod["status"])["containerStatuses"]), status)
	for path, object := range map[string]deploymentplan.Object{podPath: pod, filepath.Join(m.c.objects, "Deployment_"+parts[1]+"_"+parts[2]+".json"): g.Object, filepath.Join(m.c.objects, "ReplicaSet_"+parts[1]+"_"+g.ReplicaName+".json"): isolatedNativeReplicaObservation(g)} {
		if err := writer.writeObject(path, object); err != nil {
			t.Fatal(err)
		}
	}
	_, inputs, snapshot, loadErr := m.load(parts[0], parts[1], parts[2])
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	g.Inputs, g.Snapshot = inputs, snapshot
	records[first.ID][3] = false
	records[second.ID] = append([]any(nil), records[first.ID]...)
	records[second.ID][0] = second.ID
	raw, err := json.Marshal(records)
	if err != nil || os.WriteFile(filepath.Join(m.root, "states.json"), raw, 0600) != nil {
		t.Fatal("native restart records unavailable", err)
	}
	script := `#!/usr/bin/env python3
import json,os,sys
p=os.path.join(os.path.dirname(__file__),'states.json'); s=json.load(open(p)); a=sys.argv[1:]
if len(a)==4 and a[:2]==['inspect','--format'] and a[3] in s:
 print(json.dumps(s[a[3]]))
elif len(a)==2 and a[0]=='start' and a[1] in s:
 if a[1].startswith('f'):sys.exit(3)
 r=s[a[1]]; r[3]=True; r[4]='2026-11-24T10:01:00Z'; r[5]=0
 with open(p,'w') as f:json.dump(s,f)
 with open(os.path.join(os.path.dirname(p),'starts'),'a') as f:f.write('x')
 print(a[1])
else:sys.exit(19)
`
	if err := os.WriteFile(m.docker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	err = m.recoverCurrentNativeProcesses(t.Context(), g)
	m.mu.Unlock()
	if err == nil || g.Containers["app"].StartedAt != "2026-11-24T10:01:00Z" || g.Containers["z-fails"].StartedAt != second.StartedAt {
		t.Fatalf("confirmed first start lost after later failure: %v", err)
	}
	if ready, readErr := m.verifyNativeGenerationRecords(g); readErr != nil || ready {
		t.Fatalf("partial confirmed restart lost its readable unready Pod: %v", readErr)
	}
	m.mu.Lock()
	err = m.recoverCurrentNativeProcesses(t.Context(), g)
	m.mu.Unlock()
	starts, readErr := os.ReadFile(filepath.Join(m.root, "starts"))
	if err == nil || strings.Contains(err.Error(), "pod process identity") || readErr != nil || string(starts) != "x" {
		t.Fatalf("recovery replayed or lost its confirmed original start: %v", err)
	}
}
