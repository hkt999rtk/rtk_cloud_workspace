package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// No access to a cluster, execution Lease, journal or receipt. Exercise the
// real input checks and both fresh inventories against the same 399 owners.
func TestRetainedCIInventory399(t *testing.T) {
	c := fenceDiagnosticFixture(t)
	cfg := c.Configuration
	const ns = "video-cloud-dev-video-cloud"
	policy := ciBranchSelection{}
	var items []deploymentplan.Object
	var defs []deploymentplan.Definition
	for i := range 399 {
		repo := fmt.Sprintf("fixture/service-%d", i)
		name := fmt.Sprintf("config-%d", i)
		data := deploymentplan.Object{}
		if i < 6 {
			policy[repo] = "main"
			name, _ = ciRolloutStateName(repo)
			raw, _ := json.Marshal(ciRolloutState{Repository: repo, Environment: "dev", Branch: "main"})
			data["state.json"] = string(raw)
		}
		obj := deploymentplan.Object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": deploymentplan.Object{"name": name, "namespace": ns, "uid": name, "resourceVersion": "1", "labels": deploymentplan.Object{"rtk.realtek.com/stack": cfg.Values["CLOUD_STACK_NAME"]}}, "data": data}
		items = append(items, obj)
		c.Bindings.Owners[deploymentplan.ID(obj)] = name
		defs = append(defs, deploymentplan.Definition{Object: deploymentplan.Projection(obj), Phase: "configuration", Retain: true})
	}
	branches, _ := json.Marshal(policy)
	writeTestFile(t, filepath.Join(cfg.EnvironmentRoot, "ci-rollout.env"), "CI_ROLLOUT_BRANCHES="+string(branches)+"\n")
	c.Release = environmentRelease{Environment: "dev", WorkspaceRevision: strings.Repeat("a", 40)}
	c.SourceCommand = func(context.Context, string, ...string) ([]byte, error) {
		return []byte(c.Release.WorkspaceRevision), nil
	}
	in := c.Plan.Inputs
	var err error
	in.ConfigurationSHA256, err = environmentDeploymentInputDigestContext(t.Context(), cfg, c.Store)
	if err != nil {
		t.Fatal(err)
	}
	in.BindingsSHA256 = deploymentplan.Digest(c.Bindings)
	in.ReleaseSHA256 = deploymentplan.Digest(c.Release)
	c.Plan, err = deploymentplan.Compile(in, defs, items)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeSyntheticPreflightJSON(t, filepath.Join(dir, "objects"), items)
	script := `#!/usr/bin/env python3
import json,sys,time
from pathlib import Path
root=Path(__file__).parent
a=sys.argv[4:]
assert a[0]=='get'
k=a[1]
if k=='ConfigMap':
 time.sleep(.05)
 print(json.dumps(next(i for i in json.loads((root/'objects').read_text()) if i['metadata']['name']==a[2])))
elif k=='namespace':
 print(json.dumps(dict(items=[dict(kind='Namespace',metadata=dict(name='video-cloud-dev-video-cloud',uid='ns'))])))
elif k.startswith('deployment,'):
 items=json.loads((root/'objects').read_text())
 mode=(root/'mode').read_text() if (root/'mode').exists() else ''
 if mode=='missing':items.pop(0)
 if mode=='replaced':items[0]['metadata']['uid']='other'
 if mode=='malformed':items[0]['data']['state.json']='{'
 if mode=='invalid-type':items[0]['data']['state.json']=123
 if mode=='foreign':items[0]['data']['state.json']=json.dumps(dict(environment='dev',repository='fixture/foreign',branch='main'))
 if mode=='deleting':items[0]['metadata']['deletionTimestamp']='2026-12-01T00:00:02Z'
 if mode=='duplicate':items.append(items[0])
 print(json.dumps(dict(items=items)))
elif k.startswith('clusterrole,') or k=='validatingwebhookconfiguration':print('{"items":[]}')
else:sys.exit(2)
`
	path := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", path)
	counter := &acceptanceCounters{out: io.Discard}
	ctx := context.WithValue(t.Context(), acceptanceCounterKey{}, counter)
	start := time.Now()
	if _, err := c.fenceInputs(ctx, c.Plan); err != nil {
		t.Fatal(err)
	}
	pre := time.Since(start)
	before := counter.kube.Load()
	for range 2 {
		var live []deploymentplan.Object
		if _, err := c.fenceInventory(ctx, c.Plan, &live); err != nil || len(live) != 400 {
			t.Fatal("fresh inventory", err, len(live))
		}
	}
	t.Logf("owners=399 pre=%v total=%v pre-reads=%d kubectl=%d", pre, time.Since(start), before, counter.kube.Load())
	if before != 6 || counter.kube.Load() != 14 {
		t.Fatalf("expected 6 original reads and two 4-call inventories, got %d/%d", before, counter.kube.Load())
	}
	for _, mode := range []string{"missing", "replaced", "malformed", "duplicate", "invalid-type", "foreign", "deleting"} {
		writeTestFile(t, filepath.Join(dir, "mode"), mode)
		var live []deploymentplan.Object
		n := counter.kube.Load()
		_, err := c.fenceInventory(ctx, c.Plan, &live)
		hits := counter.kube.Load() - n
		if mode == "missing" {
			if err != nil || hits != 5 {
				t.Fatalf("missing entry requires exactly one fallback: %v (%d)", err, hits)
			}
		} else if err == nil || hits != 4 || live != nil {
			t.Fatalf("%s: conflict was masked or re-read: %v (%d)", mode, err, hits)
		}
	}

}
