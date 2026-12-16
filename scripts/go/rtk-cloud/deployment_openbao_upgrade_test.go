package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

const fakeSealed = `{"initialized":true,"sealed":true,"type":"shamir","t":1,"n":1,"progress":0}`
const fakeReady = `{"initialized":true,"sealed":false,"type":"shamir","t":1,"n":1,"progress":0}`

func TestOpenBaoUpgradeSingleWrite(t *testing.T) {
	for _, tc := range []struct {
		name, status, after string
		drift, failWrite    bool
		writes              int
		wantErr             bool
	}{
		{"recovered", fakeSealed, fakeReady, false, false, 1, false},
		{"already-ready", fakeReady, "", false, false, 0, false},
		{"uninitialized", strings.Replace(fakeSealed, "true", "false", 1), "", false, false, 0, true},
		{"partial", strings.Replace(fakeSealed, `"progress":0`, `"progress":1`, 1), "", false, false, 0, true},
		{"unknown", `{}`, "", false, false, 0, true},
		{"owner-drift", fakeSealed, "", true, false, 0, true},
		{"write-uncertain", fakeSealed, "", false, true, 1, true},
		{"still-sealed", fakeSealed, fakeSealed, false, false, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := makeIsolatedTestSecretStore(t, "dev")
			target := openBaoRestart{PlanSHA: strings.Repeat("c", 64), PodUID: "00000000-0000-4000-8000-000000000000", ControllerUID: "controller", Revision: "rev", InitSHA: strings.Repeat("a", 64)}
			dir := filepath.Join(store.Root, "deployment/rollback", target.PlanSHA)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			key := "isolated-only-share"
			guard := func() ([]byte, error) {
				if tc.drift {
					return nil, errors.New("changed")
				}
				return []byte(key), nil
			}
			status := tc.status
			writes := 0
			exec := func(ctx context.Context, in []byte, script string) ([]byte, error) {
				if in == nil {
					if !strings.Contains(script, "bao status") {
						t.Fatal(script)
					}
					return []byte(status), nil
				}
				writes++
				var body map[string]string
				if json.Unmarshal(in, &body) != nil || body["key"] != key || script != "bao write -format=json sys/unseal -" {
					t.Fatal("unexpected secret transport")
				}
				if tc.failWrite {
					return nil, errors.New(key)
				}
				status = tc.after
				return nil, nil
			}
			run := func() error { return unsealOpenBaoRestart(t.Context(), store, target, exec, guard) }
			err := run()
			if (err != nil) != tc.wantErr || writes != tc.writes || err != nil && strings.Contains(err.Error(), key) {
				t.Fatalf("writes=%d error=%v", writes, err)
			}
			if tc.writes == 1 {
				if err := run(); (err != nil) != tc.wantErr || writes != 1 {
					t.Fatalf("replayed or ignored unresolved intent: %v", err)
				}
			}
			files, _ := os.ReadDir(dir)
			for _, f := range files {
				raw, e := readBoundedEnvironmentFile(filepath.Join(dir, f.Name()), true)
				if e != nil || strings.Contains(string(raw), key) {
					t.Fatal("unsafe journal")
				}
				if strings.HasSuffix(f.Name(), "-complete.json") && tc.wantErr {
					t.Fatal("false completion")
				}
			}
		})
	}
}

// Use the native create journal encoding, without reading any operator data.
func openBaoUpgradeFixture(t *testing.T) (*compiledEnvironmentDeployment, string) {
	t.Helper()
	store := makeIsolatedTestSecretStore(t, "dev")
	stack := "video-cloud-dev"
	ns := stack + "-secrets"
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	init, _ := json.Marshal(map[string][]string{"unseal_keys_b64": {key}})
	save := func(name string, b []byte) {
		t.Helper()
		if err := store.write(name, b, false); err != nil {
			t.Fatal(err)
		}
	}
	save("openbao/init.json", init)
	save("openbao/unseal-key", []byte(key))
	proof, _ := json.Marshal(deploymentplan.Object{"statefulset_uid": "original", "init_sha256": environmentPreflightBytesSHA256(init), "unseal_ref": "openbao/unseal-key"})
	now := time.Now().UTC()
	j := environmentCreateJournal{Schema: environmentCreateJournalSchema, PlanSHA256: strings.Repeat("b", 64), Stack: stack, Environment: "dev", CompletedAt: now, Entries: []environmentCreateJournalEntry{{Key: "openbao-initialize", State: "completed", Receipt: proof, CompletedAt: now}}}
	raw, _ := json.Marshal(j)
	save("deployment/create/executions/"+j.PlanSHA256+"/execution-1/journal.json", raw)
	var obj deploymentplan.Object
	if err := json.Unmarshal([]byte(`{"kind":"StatefulSet","apiVersion":"apps/v1","metadata":{"name":"openbao","namespace":"video-cloud-dev-secrets"},"spec":{"replicas":1,"updateStrategy":{"type":"OnDelete"},"template":{"spec":{"containers":[{"name":"openbao","image":"checked","volumeMounts":[{"name":"data","mountPath":"/openbao/data"},{"name":"audit","mountPath":"/openbao/audit"}]}]}},"volumeClaimTemplates":[{"metadata":{"name":"data"}},{"metadata":{"name":"audit"}}]}}`), &obj); err != nil {
		t.Fatal(err)
	}
	plan := &deploymentplan.Plan{Version: 2, Inputs: deploymentplan.Inputs{Environment: "dev", Stack: stack, Operation: "upgrade"}}
	for _, v := range []string{"data", "audit"} {
		name := v + "-openbao-0"
		claim := deploymentplan.Object{"kind": "PersistentVolumeClaim", "apiVersion": "v1", "metadata": deploymentplan.Object{"name": name, "namespace": ns, "uid": v}, "spec": deploymentplan.Object{"volumeName": "disk-" + v}, "status": deploymentplan.Object{"phase": "Bound"}}
		plan.Resources = append(plan.Resources, deploymentplan.Resource{ID: deploymentplan.ID(claim), Action: "retain", UID: v, Baseline: claim})
	}
	plan.Resources = append(plan.Resources, deploymentplan.Resource{ID: deploymentplan.ID(obj), UID: "original", Action: "update", Desired: obj})
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{"CLOUD_STACK_NAME": stack}}
	return &compiledEnvironmentDeployment{Plan: plan, Store: store, Configuration: cfg}, key
}

func TestOpenBaoUpgradeCustody(t *testing.T) {
	for _, mode := range []string{"ok", "wrong-key", "wrong-controller", "missing-init", "ambiguous", "missing-journal", "symlink", "cross-environment"} {
		t.Run(mode, func(t *testing.T) {
			c, key := openBaoUpgradeFixture(t)
			s := c.Store
			j := "deployment/create/executions/" + strings.Repeat("b", 64) + "/execution-1/journal.json"
			path := filepath.Join(s.Root, j)
			owner := "original"
			var err error
			switch mode {
			case "wrong-key":
				err = s.write("openbao/unseal-key", []byte("other"), true)
			case "wrong-controller":
				owner = "other"
			case "missing-init":
				err = os.Remove(filepath.Join(s.Root, "openbao/init.json"))
			case "missing-journal":
				err = os.Remove(path)
			case "ambiguous":
				var raw []byte
				raw, err = os.ReadFile(path)
				if err == nil {
					err = s.write(strings.Replace(j, "execution-1", "execution-2", 1), raw, false)
				}
			case "symlink":
				if err = os.Rename(path, path+".old"); err == nil {
					err = os.Symlink(path+".old", path)
				}
			case "cross-environment":
				s.Environment = "staging"
			}
			if err != nil {
				t.Fatal(err)
			}
			got, sha, err := readUpgradeOpenBaoShare(s, owner)
			if mode == "ok" {
				if err != nil || string(got) != key || len(sha) != 64 {
					t.Fatal("expected original share", err)
				}
			} else if err == nil || len(got) != 0 || strings.Contains(err.Error(), key) {
				t.Fatal("unexpected recovery material")
			}
		})
	}
}

func TestOpenBaoFailedUpgradeEvidence(t *testing.T) {
	c, _ := openBaoUpgradeFixture(t)
	p := c.Plan
	r, err := openBaoUpdate(p)
	if err != nil {
		t.Fatal(err)
	}
	// Readiness checks run after writes to other controllers in the same phase.
	p.Resources[2].Phase = "workload"
	p.Resources = append(p.Resources, deploymentplan.Resource{ID: "StatefulSet/video-cloud-dev-secrets/other", Phase: "workload", UID: "other"}, deploymentplan.Resource{ID: "Ingress/video-cloud-dev-ingress/public", Phase: "routing", UID: "ingress"})
	digest := p.SHA256()
	dir := "deployment/rollback/" + digest + "/"
	save := func(name string, v any) {
		t.Helper()
		b, e := json.Marshal(v)
		if e != nil || c.Store.write(dir+name, b, true) != nil {
			t.Fatal("fixture write failed", e)
		}
	}
	save("plan.json", p)
	for _, mode := range []string{"ok", "batch", "out-of-order", "later-phase", "missing", "accepted", "other-resource", "uncertain", "wrong-owner", "empty", "wrong-plan"} {
		j := deploymentplan.Journal{Completed: []string{p.Resources[0].ID, p.Resources[1].ID, r.ID}, Failed: r.ID, PlanSHA256: digest, Owners: map[string]string{r.ID: r.UID}}
		switch mode {
		case "batch":
			j.Completed = append(j.Completed, p.Resources[3].ID)
		case "out-of-order":
			j.Completed[0], j.Completed[1] = j.Completed[1], j.Completed[0]
		case "later-phase":
			j.Completed = append(j.Completed, p.Resources[3].ID, p.Resources[4].ID)
		case "missing":
			j.Completed = j.Completed[:2]
		case "accepted":
			j.Accepted = true
		case "other-resource":
			j.Failed = "another"
		case "uncertain":
			j.InFlight = r.ID
		case "wrong-owner":
			j.Owners[r.ID] = "other"
		case "empty":
			j.Completed = nil
		case "wrong-plan":
			j.PlanSHA256 = strings.Repeat("1", 64)
		}
		save("journal.json", j)
		if _, err := readFailedOpenBaoPlan(c.Store, digest); (err == nil) != (mode == "ok" || mode == "batch") {
			t.Fatal(mode, err)
		}
	}
}

// Exercise native kubectl argument handling and the real OnDelete wait loop.
// The fake API makes readiness depend on the stdin-only write to the new Pod.
func TestOpenBaoUpgradeNativeRollout(t *testing.T) {
	for _, mode := range []string{"restart", "credential-drift", "lease-drift", "pvc-drift", "denied", "unauthorized", "pod-drift", "second-pod", "recover"} {
		t.Run(mode, func(t *testing.T) {
			var kube map[string]any
			if mode == "recover" {
				kube = frozenKubernetesFixture(t)
			}
			c, key := openBaoUpgradeFixture(t)
			r := &c.Plan.Resources[2]
			r.Phase = "workload"
			controller := deploymentplan.Clone(r.Desired)
			m := deploymentplan.Map(controller["metadata"])
			m["uid"], m["resourceVersion"], m["generation"] = r.UID, "1", float64(2)
			controller["status"] = deploymentplan.Object{"observedGeneration": 2, "updateRevision": "new"}
			r.Baseline = deploymentplan.Projection(controller)
			root := t.TempDir()
			save := func(name string, obj any) {
				t.Helper()
				b, e := json.Marshal(obj)
				if e != nil || os.WriteFile(filepath.Join(root, name), b, 0600) != nil {
					t.Fatal("fixture setup")
				}
			}
			save("controller", controller)
			for _, v := range c.Plan.Resources[:2] {
				save(v.UID, v.Baseline)
			}
			sha := c.Plan.SHA256()
			owner := deploymentplan.ExecutionOwner{PlanSHA256: sha, Stack: c.Plan.Stack, Environment: "dev", Lease: deploymentplan.LeaseOwner{ResourceID: "Lease/video-cloud-dev-video-cloud/rtk-deployment-execution", UID: "lease", Holder: sha + ":owner"}}
			raw, _ := json.Marshal(owner)
			if mode == "recover" {
				put := func(rel string, obj any) {
					t.Helper()
					data, err := json.Marshal(obj)
					if err != nil || c.Store.write(rel, data, false) != nil {
						t.Fatal("failed recovery fixture setup")
					}
				}
				put("kube/kubeconfig.yaml", kube)
				prefix := "deployment/rollback/" + sha + "/"
				put(prefix+"plan.json", c.Plan)
				put(prefix+"journal.json", deploymentplan.Journal{PlanSHA256: sha, Failed: r.ID, Owners: map[string]string{r.ID: r.UID}, Completed: []string{c.Plan.Resources[0].ID, c.Plan.Resources[1].ID, r.ID}})
			} else if err := c.Store.write("deployment/.execution-active/owner.json", raw, false); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(c.Store.Root, "deployment/rollback", sha), 0700); err != nil {
				t.Fatal(err)
			}
			save("lease", deploymentplan.Object{"kind": "Lease", "apiVersion": "coordination.k8s.io/v1", "metadata": deploymentplan.Object{"uid": "lease", "namespace": "video-cloud-dev-video-cloud", "name": "rtk-deployment-execution"}, "spec": deploymentplan.Object{"holderIdentity": owner.Lease.Holder}})
			python, err := exec.LookPath("python3")
			if err != nil {
				t.Fatal(err)
			}
			stub := "#!" + python + "\n" + `import json,os,sys
from pathlib import Path
root=Path(__file__).parent
def read(name):return json.loads((root/name).read_text())
mode=os.environ["RTK_BAO_MODE"]
a=sys.argv[4:]
deleted=mode=="recover" or (root/"deleted").exists()
unsealed=(root/"unsealed").exists()
if a[0]=="get":
 k=a[1]
 if k=="StatefulSet": obj=read("controller")
 elif k=="Pod":
  meta={"name":"openbao-0","namespace":"video-cloud-dev-secrets","resourceVersion":"10","uid":"00000000-0000-4000-8000-000000000001" if deleted else "old","labels":{"controller-revision-hash":"new" if deleted else "old"},"ownerReferences":[{"controller":True,"kind":"StatefulSet","name":"openbao","uid":"original"}]}
  spec=read("controller")["spec"]["template"]["spec"]
  spec["volumes"]=[{"name":v,"persistentVolumeClaim":{"claimName":v+"-openbao-0"}} for v in ["data","audit"]]
  if deleted and mode=="pod-drift":spec["containers"][0]["image"]="unexpected"
  obj={"kind":"Pod","apiVersion":"v1","metadata":meta,"spec":spec,"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True" if unsealed or not deleted else "False"}]}}
  if deleted and mode=="second-pod":
   if (root/"pending").exists():meta["uid"]="00000000-0000-4000-8000-000000000002"
   else:
    (root/"pending").touch()
    obj["status"]["phase"]="Pending"
 elif k=="PersistentVolumeClaim":
  obj=read(a[2].split("-")[0])
  if mode=="pvc-drift":obj["metadata"]["uid"]="other"
 elif k=="Lease":
  if mode=="recover":sys.exit(0)
  obj=read("lease")
  if mode=="lease-drift":obj["spec"]["holderIdentity"]="other"
 else:sys.exit(3)
 print(json.dumps(obj))
elif a[0]=="create":
 r=json.load(sys.stdin)["spec"]["resourceAttributes"]
 assert r["name"]=="openbao-0" and r["subresource"]=="exec" and r["verb"]=="create"
 print(json.dumps({"status":{"allowed":mode!="denied"}}))
elif a[0]=="delete":
 assert json.load(sys.stdin)["preconditions"]=={"uid":"old","resourceVersion":"10"}
 (root/"deleted").touch(exist_ok=False)
 print("{}")
elif "exec" in a:
 assert a[a.index("exec")+2]=="openbao-0" and a[a.index("--container")+1]=="openbao"
 if "bao status" in a[-1]:
  print(json.dumps({"initialized":True,"sealed":deleted and not unsealed,"type":"shamir","n":1,"t":1,"progress":0}))
 else:
  import base64
  assert deleted and not unsealed and "sys/unseal -" in a[-1]
  assert base64.b64decode(json.load(sys.stdin)["key"])==bytes([7])*32
  (root/"unsealed").touch(exist_ok=False)
  print("{}")
else:sys.exit(4)
`
			if strings.Contains(stub, key) {
				t.Fatal("unexpected key in stub")
			}
			if err := os.WriteFile(filepath.Join(root, "kubectl"), []byte(stub), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("RTK_BAO_MODE", mode)
			if mode == "recover" {
				args := []string{"--environment", "dev", "--failed-plan-sha256", sha}
				if err := runOpenBaoRootRecovery(args); err != nil {
					t.Fatal(err)
				}
				err := runOpenBaoRootRecovery(append(args, "--execute", "--review-sha256", strings.Repeat("e", 64), "--confirm", c.Plan.Stack))
				if err == nil || !strings.Contains(err.Error(), "reviewed OpenBao Pod or original custody changed") {
					t.Fatalf("stale review: %v", err)
				}
				for _, file := range []string{"deleted", "unsealed"} {
					if _, err := os.Stat(filepath.Join(root, file)); !os.IsNotExist(err) {
						t.Fatalf("unexpected %s", file)
					}
				}
				return
			}
			c.Backend = environmentKubernetesBackend{Store: c.Store, KubeconfigContent: []byte("isolated"), RolloutTimeout: 30 * time.Second}
			now := time.Now().UTC()
			c.Proof = &environmentPreflightProof{QualifiedAt: now, ValidUntil: now.Add(time.Hour), Qualification: deploymentplan.Qualification{Decision: "GO", PlanSHA256: sha}}
			parent, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			ctx, admission, err := admitQualifiedEnvironmentExecution(parent, c, now)
			if err != nil {
				t.Fatal(err)
			}
			admission.claimed.Store(true)
			if mode == "unauthorized" {
				ctx = parent
			}
			if mode == "credential-drift" {
				if err := c.Store.write("openbao/unseal-key", []byte("different"), true); err != nil {
					t.Fatal(err)
				}
			}
			wantAdmission := mode != "credential-drift" && mode != "pvc-drift" && mode != "denied"
			if err := checkUpgradeOpenBaoRecovery(ctx, c); (err == nil) != wantAdmission {
				t.Fatalf("unexpected restart admission: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "deleted")); !os.IsNotExist(err) {
				t.Fatal("qualification changed Pod")
			}
			b := upgradeOpenBaoBackend(c)
			err = b.Wait(ctx, *r)
			if mode == "second-pod" && (err == nil || !strings.Contains(err.Error(), "replacement Pod UID changed")) {
				t.Fatalf("did not reject a second replacement: %v", err)
			}
			if (err == nil) != (mode == "restart") {
				t.Fatalf("unexpected rollout result: %v", err)
			}
			for file, want := range map[string]bool{"deleted": mode == "restart" || mode == "pod-drift" || mode == "second-pod", "unsealed": mode == "restart"} {
				if _, e := os.Stat(filepath.Join(root, file)); (e == nil) != want {
					t.Fatalf("%s want %v; rollout error %v", file, want, err)
				}
			}
			if mode == "restart" {
				if _, err := os.Stat(filepath.Join(c.Store.Root, "deployment/rollback", sha, "openbao-unseal-00000000-0000-4000-8000-000000000001-complete.json")); err != nil {
					t.Fatal(err)
				}
				if err := b.Wait(ctx, *r); err != nil {
					t.Fatal("repeat verification", err)
				}
			}
		})
	}
}

func TestOpenBaoUpgradeNoRestartAuthority(t *testing.T) {
	for _, mode := range []string{"retain", "create", "scoped", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := openBaoUpgradeFixture(t)
			switch mode {
			case "retain":
				c.Plan.Resources[2].Action = "retain"
			case "unsupported":
				deploymentplan.Map(c.Plan.Resources[2].Desired["spec"])["replicas"] = float64(2)
			default:
				c.Plan.Operation = mode
			}
			if err := checkUpgradeOpenBaoRecovery(t.Context(), c); mode == "unsupported" {
				if err == nil {
					t.Fatal("multi-replica restart permitted")
				}
				return
			} else if err != nil {
				t.Fatal(err)
			}
			b := upgradeOpenBaoBackend(c)
			if b.openBaoBeforeRestart != nil || b.OpenBaoReplacementReady != nil {
				t.Fatal("unexpected unseal hooks")
			}
		})
	}
}

func TestOpenBaoUpgradeTransportCancellation(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	called := 0
	exec := func(_ context.Context, in []byte, _ string) ([]byte, error) {
		called++
		if len(in) != 0 || called > 1 {
			t.Fatal("unexpected replay")
		}
		cancel()
		return nil, environmentCreateBlocker("deployment.create.openbao", "TLS starting")
	}
	target := openBaoRestart{PlanSHA: strings.Repeat("c", 64), PodUID: "test"}
	err := unsealOpenBaoRestart(ctx, store, target, exec, func() ([]byte, error) { t.Fatal("unexpected key release"); return nil, nil })
	if err == nil || called != 1 {
		t.Fatalf("deadline not respected: calls=%d err=%v", called, err)
	}
}
