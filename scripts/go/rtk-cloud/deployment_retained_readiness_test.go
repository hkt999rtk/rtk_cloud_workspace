package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Same 399 owners and 11 namespaces on both sides. Exercise the native
// rollout, Job, OnDelete OpenBao and PVC dispatch with an isolated CLI.
func retainedReadyFixture(t *testing.T) (environmentKubernetesBackend, *deploymentplan.Plan, string) {
	t.Helper()
	dir := t.TempDir()
	b := environmentKubernetesBackend{parallelRetained: true, Store: makeIsolatedTestSecretStore(t, "dev"), KubeconfigContent: []byte("isolated"), RolloutTimeout: 10 * time.Second}
	p := &deploymentplan.Plan{Inputs: deploymentplan.Inputs{Environment: "dev", Stack: "video-cloud-dev", Operation: "upgrade"}}
	script := `#!/usr/bin/env python3
import sys,json,time
from pathlib import Path
root=Path(__file__).parent
a=sys.argv[4:]
mode=(root/'mode').read_text() if (root/'mode').exists() else ''
if not mode:time.sleep(.035)
if a[0]=='--namespace':
 assert a[2] in ('rollout','wait')
 if mode:
  assert 'Deployment/app-0' in a
  (root/'waited').touch()
  if mode=='wait-error':sys.exit(2)
 sys.exit(0)
assert a[0]=='get'
k=a[1]
if mode=='webhooks' and k!='namespace':
 (root/('started-'+k.split(',')[0])).touch()
 for _ in range(400):
  if len(list(root.glob('started-*')))==3:break
  time.sleep(.01)
 else:sys.exit(8)
def obj(i):
 kind='Deployment' if i<44 else 'StatefulSet' if i<49 else 'DaemonSet' if i==49 else 'PersistentVolumeClaim' if i<63 else 'Job' if i==63 else 'ConfigMap'
 name='openbao' if i==44 else 'app-'+str(i)
 ns='video-cloud-dev-n'+str(i%11)
 return dict(kind=kind,metadata=dict(name=name,namespace=ns,uid=name,generation=1),spec=dict(replicas=1,volumeName='vol',updateStrategy=dict(type='OnDelete' if i==44 else 'RollingUpdate')),status=dict(phase='Bound',observedGeneration=1,replicas=1,updatedReplicas=1,readyReplicas=1,availableReplicas=1,currentRevision='v',updateRevision='v',desiredNumberScheduled=1,numberReady=1,numberAvailable=1,updatedNumberScheduled=1))
if k=='StatefulSet':
 print(json.dumps(obj(44)));sys.exit()
if k=='Pod':
 print(json.dumps(dict(kind='Pod',metadata=dict(name='openbao-0',namespace='video-cloud-dev-n0',uid='pod',resourceVersion='1',labels={'controller-revision-hash':'v'},ownerReferences=[dict(controller=True,kind='StatefulSet',name='openbao',uid='openbao')]),spec={},status=dict(phase='Running',conditions=[dict(type='Ready',status='True')]))));sys.exit()
if k=='namespace':
 items=[dict(kind='Namespace',metadata=dict(name='video-cloud-dev-n'+str(i))) for i in range(1 if mode else 11)]
elif k.startswith('deployment,'):
 n=int(a[a.index('--namespace')+1].split('-n')[-1])
 items=[obj(i) for i in range(n,399,11)]
 if mode:
  if mode=='missing':items.pop(0)
  elif mode=='duplicate':items.append(items[0])
  elif mode=='replaced':items[0]['metadata']['uid']='new'
  elif mode=='terminating':items[0]['metadata']['deletionTimestamp']='now'
  elif mode=='webhooks':pass
  elif not (root/'waited').exists() or mode=='still-pending':items[0]['status']['readyReplicas']=0
  elif mode=='late-replacement':items[1]['metadata']['uid']='new'
  elif mode=='regressed':items[1]['status']['readyReplicas']=0
elif k.startswith('clusterrole,'):
 if mode:assert 'validatingwebhookconfiguration' not in k
 items=[]
elif k=='validatingwebhookconfiguration':
 items=[]
 if mode=='webhooks':
  for name in ('label','endpoint','both','foreign'):
   m=dict(name=name,uid=name)
   if name in ('label','both'):m['labels']={'rtk.realtek.com/stack':'video-cloud-dev'}
   svc=dict(namespace='video-cloud-dev-ingress',name='ingress-nginx-controller-admission' if name in ('endpoint','both') else 'foreign')
   items.append(dict(kind='ValidatingWebhookConfiguration',metadata=m,webhooks=[dict(clientConfig=dict(service=svc))]))
else:sys.exit(3)
print(json.dumps(dict(items=items)))
`
	path := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", path)
	for _, g := range []struct {
		kind string
		n    int
	}{{"Deployment", 44}, {"StatefulSet", 5}, {"DaemonSet", 1}, {"PersistentVolumeClaim", 13}, {"Job", 1}, {"ConfigMap", 335}} {
		for range g.n {
			i := len(p.Resources)
			name := fmt.Sprintf("app-%d", i)
			ns := fmt.Sprintf("video-cloud-dev-n%d", i%11)
			spec := deploymentplan.Object{}
			if i == 44 {
				name = "openbao"
				spec = deploymentplan.Object{"replicas": float64(1), "updateStrategy": deploymentplan.Object{"type": "OnDelete"}}
			}
			o := deploymentplan.Object{"kind": g.kind, "metadata": deploymentplan.Object{"name": name, "namespace": ns}, "spec": spec}
			p.Resources = append(p.Resources, deploymentplan.Resource{ID: deploymentplan.ID(o), UID: name, Action: "retain", Desired: o})
		}
	}
	return b, p, dir
}

func TestRetainedReady399(t *testing.T) {
	b, p, _ := retainedReadyFixture(t)
	for _, optimized := range []bool{false, true} {
		var out strings.Builder
		count := &acceptanceCounters{out: &out}
		ctx := context.WithValue(t.Context(), acceptanceCounterKey{}, count)
		before := time.Now()
		var waits, lists int64
		var waitDur, listDur time.Duration
		var waiter deploymentplan.Backend = b
		if optimized {
			waiter = (&retainedDevBackend{b}).VerificationBackend()
		}
		for range 2 {
			started := time.Now()
			base := count.kube.Load()
			err := runLimitedInspections(ctx, len(p.Resources), 12, func(ctx context.Context, i int) error { return waiter.Wait(ctx, p.Resources[i]) })
			if err != nil {
				t.Fatal(err)
			}
			waitDur += time.Since(started)
			started = time.Now()
			waits += count.kube.Load() - base
			base = count.kube.Load()
			var live []deploymentplan.Object
			if optimized {
				live, _, err = b.readyRetainedInventory(ctx, p)
			} else {
				live, err = b.Inventory(ctx, p.Stack)
			}
			if err != nil || len(live) != 410 {
				t.Fatal(err, len(live))
			}
			listDur += time.Since(started)
			lists += count.kube.Load() - base
		}
		t.Logf("optimized=%v owners=399 duration=%v waits=%d lists=%d kubectl=%d wait=%v list=%v", optimized, time.Since(before), waits, lists, count.kube.Load(), waitDur, listDur)
		if lists != 28 || (!optimized && waits != 130) || (optimized && waits != 6) {
			t.Fatal("unexpected query count")
		}
		if optimized {
			for _, sample := range []string{"stage=inventory-namespace-video-cloud-dev-n", "stage=inventory-cluster ", "stage=inventory-webhooks ", "response_bytes=", "checked=62 pending=0"} {
				if !strings.Contains(out.String(), sample) {
					t.Fatal("missing metrics", sample)
				}
			}
		}
	}
}

func TestRetainedReadyFences(t *testing.T) {
	for _, mode := range []string{"ready-after-wait", "still-pending", "regressed", "late-replacement", "missing", "duplicate", "replaced", "terminating", "wait-error", "webhooks"} {
		t.Run(mode, func(t *testing.T) {
			b, p, dir := retainedReadyFixture(t)
			p.Resources = []deploymentplan.Resource{p.Resources[0], p.Resources[11]}
			writeTestFile(t, filepath.Join(dir, "mode"), mode)
			var out strings.Builder
			count := &acceptanceCounters{out: &out}
			ctx := context.WithValue(t.Context(), acceptanceCounterKey{}, count)
			live, _, err := b.readyRetainedInventory(ctx, p)
			success := mode == "ready-after-wait" || mode == "webhooks"
			if (err == nil) != success || (!success && live != nil) {
				t.Fatalf("incorrect fence: %v", err)
			}
			want := int64(4)
			switch mode {
			case "ready-after-wait", "still-pending", "regressed", "late-replacement":
				want = 9
			case "wait-error":
				want = 5
			case "webhooks":
				var names []string
				for _, o := range live {
					if o["kind"] == "ValidatingWebhookConfiguration" {
						names = append(names, deploymentplan.String(deploymentplan.Map(o["metadata"])["name"]))
					}
				}
				if strings.Join(names, ",") != "label,endpoint,both" {
					t.Fatal(names)
				}
			}
			if count.kube.Load() != want {
				t.Fatalf("queries=%d want=%d, err=%v", count.kube.Load(), want, err)
			}
		})
	}
}

func TestRetainedReadyRecordedStrategy(t *testing.T) {
	for _, tc := range []struct {
		strategy  string
		partition float64
		candidate bool
	}{{"OnDelete", 0, false}, {"RollingUpdate", 1, false}, {"RollingUpdate", 0, true}} {
		strategy := deploymentplan.Object{"type": tc.strategy, "rollingUpdate": deploymentplan.Object{"partition": tc.partition}}
		r := deploymentplan.Resource{
			ID: "StatefulSet/ns/service", Action: "retain",
			Desired:  deploymentplan.Object{"kind": "StatefulSet"},
			Baseline: deploymentplan.Object{"spec": deploymentplan.Object{"updateStrategy": strategy}},
		}
		if retainedSnapshotCandidate(r) != tc.candidate {
			t.Fatalf("incorrect dispatch for recorded strategy %v", tc)
		}
	}
}

func TestRetainedReadyStatus(t *testing.T) {
	// A completed revision requires both the observed generation and actual availability.
	obj := deploymentplan.Object{"metadata": deploymentplan.Object{"generation": float64(3)}, "kind": "Deployment", "spec": deploymentplan.Object{"replicas": float64(1)}}
	for _, bad := range []string{"", "replicas", "updatedReplicas", "availableReplicas", "readyReplicas", "observedGeneration", "deadline"} {
		status := deploymentplan.Object{"observedGeneration": float64(3), "replicas": float64(1), "readyReplicas": float64(1), "updatedReplicas": float64(1), "availableReplicas": float64(1)}
		if bad == "deadline" {
			status["conditions"] = []any{deploymentplan.Object{"type": "Progressing", "reason": "ProgressDeadlineExceeded"}}
		} else if bad != "" {
			status[bad] = float64(0)
		}
		obj["status"] = status
		if retainedSnapshotReady(obj) != (bad == "") {
			t.Fatalf("incorrect readiness for %s", bad)
		}
	}
	strategy := deploymentplan.Object{"type": "RollingUpdate"}
	obj["spec"] = deploymentplan.Object{"updateStrategy": strategy, "replicas": float64(1)}
	obj["kind"] = "StatefulSet"
	obj["status"] = deploymentplan.Object{"observedGeneration": float64(3), "readyReplicas": float64(1), "updatedReplicas": float64(1), "currentRevision": "old", "updateRevision": "new"}
	if retainedSnapshotReady(obj) {
		t.Fatal("stale revision accepted")
	}
	r := deploymentplan.Resource{ID: "StatefulSet/ns/app", Desired: obj, Action: "retain"}
	strategy["rollingUpdate"] = deploymentplan.Object{"partition": float64(1)}
	if retainedSnapshotCandidate(r) {
		t.Fatal("partitioned StatefulSet needs native status")
	}
	strategy["type"] = "OnDelete"
	if retainedSnapshotCandidate(r) {
		t.Fatal("OnDelete requires native waiter")
	}
	obj["kind"] = "DaemonSet"
	obj["status"] = deploymentplan.Object{"observedGeneration": float64(3), "numberReady": float64(1), "desiredNumberScheduled": float64(1), "updatedNumberScheduled": float64(1)}
	strategy["type"] = "RollingUpdate"
	if retainedSnapshotReady(obj) {
		t.Fatal("unavailable DaemonSet accepted")
	}
	obj["kind"] = "PersistentVolumeClaim"
	if retainedSnapshotReady(obj) {
		t.Fatal("unbound PVC accepted")
	}
}
