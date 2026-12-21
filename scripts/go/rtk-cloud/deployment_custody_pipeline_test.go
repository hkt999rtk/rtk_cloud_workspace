package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// One isolated Job per account. Each process can return only its own proof.
// Simulate a 2.2s Job and a 300ms foreground deletion.
func custodyWorkerFixture(t *testing.T) (environmentKubernetesBackend, string) {
	t.Helper()
	store := makeIsolatedTestSecretStore(t, "dev")
	dir := t.TempDir()
	script := `#!/usr/bin/env python3
import sys,json,time,urllib.parse,subprocess
from pathlib import Path
a=sys.argv[4:]
root=Path(__file__).parent
ns='video-cloud-dev-video-cloud'
mode=(root/'mode').read_text() if (root/'mode').exists() else ''
mixed=mode.startswith('mixed-')
if mixed:mode=''
if mode=='legacy-14':
 if 'logs' in a or ('get' in a and '--raw' not in a):time.sleep(.08)
 mode=''
def reached(side):
 (root/side).touch()
 if not mode:return
 partner={'job-before':'pod-before','pod-before':'job-before','job-after':'pod-after','pod-after':'job-after'}[side]
 for _ in range(300):
  if (root/partner).exists():return
  time.sleep(.01)
 sys.exit(7)
def load(name): return json.loads((root/name).read_text())
def pod(name):
 j=load(name)
 status=dict(phase='Succeeded',conditions=[dict(type='PodScheduled',status='True',lastTransitionTime='2026-12-01T00:00:02Z')],containerStatuses=[dict(name='inspect',state=dict(terminated=dict(startedAt='2026-12-01T00:00:03Z',finishedAt='2026-12-01T00:00:05.125Z')))])
 if mixed and j['spec']['template']['spec']['serviceAccountName'].startswith('reader-'):status=dict(phase='Running')
 return dict(kind='Pod',metadata=dict(name=name,namespace=j['metadata']['namespace'],creationTimestamp='2026-12-01T00:00:01Z',uid='pod-'+name,ownerReferences=[dict(kind='Job',name=name,uid=name,controller=True)]),spec=j['spec']['template']['spec'],status=status)
def sample(j):
 return load("replay.json")[int(j["spec"]["template"]["spec"]["serviceAccountName"].split("-")[1])]
if mixed and 'app.kubernetes.io/name=postgresql' in sys.argv:
 print(json.dumps(dict(items=[dict(metadata=dict(name='postgresql-0'))])))
elif mixed and 'psql' in sys.argv:
 time.sleep(1.8)
 print((root/'acks.json').read_text())
elif mixed and 'exec' in a and 'pod/projection' in a:
 time.sleep(.6)
 # Only synthetic files under this fixture may be read.
 args=a[a.index('--')+1:]
 assert all(Path(v).parent==root for v in args if v.endswith('.json'))
 sys.exit(subprocess.call(args))
elif 'create' in a:
 j=json.load(sys.stdin)
 n=j['metadata']['name']
 if mixed:
  account=j['spec']['template']['spec']['serviceAccountName']
  time.sleep(1 if account.startswith("reader-") else sample(j)["Create"]/1000)
 j['metadata'].update(uid=n,resourceVersion='1',creationTimestamp='2026-12-01T00:00:00Z')
 (root/n).write_text(json.dumps(j))
 print(json.dumps(j))
elif 'delete' in a:
 n=a[a.index('--raw')+1].split('/')[-1]
 assert json.load(sys.stdin)['preconditions']['uid']==n
 (root/n).unlink()
 for suffix in ('.logs','.terminal'):(root/(n+suffix)).unlink(missing_ok=True)
elif 'wait' in a:
 if mixed:
  if '--for=delete' in a:time.sleep(1)
  else:
   account=pod(a[a.index('--for=condition=Ready')+1].split('/')[-1])['spec']['serviceAccountName']
   time.sleep([6.093,3.546,3.131,3.872,5.161][int(account[-1])])
 else:time.sleep(.3 if '--for=delete' in a else 2.2)
elif mixed and 'exec' in a:
 n=a[a.index('exec')+1].split('/')[-1]
 print(pod(n)['spec']['serviceAccountName'])
elif 'logs' in a:
 if mode:
  assert (root/'job-before').exists() and (root/'pod-before').exists()
  (root/'logs').touch()
 n=a[a.index('logs')+1].split('/')[-1]
 print(pod(n)['spec']['serviceAccountName'])
elif 'get' in a:
 i=a.index('get')
 kind,n=a[i+1:i+3]
 if kind=='--raw':
   u=urllib.parse.urlsplit(n)
   q=urllib.parse.parse_qs(u.query)
   assert u.path=='/apis/batch/v1/namespaces/'+ns+'/jobs' and q['resourceVersion']==['1'] and q['watch']==['true']
   key,n=q['fieldSelector'][0].split('=')
   assert key=='metadata.name'
   j=load(n)
   print(json.dumps(dict(type='ADDED',object=j)),flush=True)
   if not mixed and (not mode or mode=='late-14'):time.sleep(2.2)
   if mixed or mode.startswith('early-'):
    criteria='2026-12-01T00:00:06.125Z'
    if mixed:
     r=sample(j)
     if r['Ready']:
      time.sleep(r['Ready']/1000)
      j['status']=dict(active=1,ready=1)
      print(json.dumps(dict(type='MODIFIED',object=j)),flush=True)
     time.sleep((r['Startup']+r['Sync']+r['Controller']-r['Ready'])/1000)
     criteria='2026-12-01T00:00:%02dZ'%(5+(r['Sync']+r['Controller'])//1000)
    if mode=='early-14':time.sleep(1.2)
    j['status']=dict(uncountedTerminatedPods={'succeeded':['pod-'+n]},conditions=[dict(type='SuccessCriteriaMet',status='True',lastTransitionTime=criteria)])
    print(json.dumps(dict(type='MODIFIED',object=j)),flush=True)
    if mixed:time.sleep(r['Complete']/1000)
    elif mode=='early-14':time.sleep(1)
    else:
     for _ in range(500):
      if (root/(n+'.logs')).exists():break
      time.sleep(.01)
     else:sys.exit(8)
    if mode=='early-disconnected':sys.exit(0)
    if mode=='early-replaced':j['metadata']['uid']='replacement'
    if mode=='early-failed':
     j['status']=dict(conditions=[dict(type='Failed',status='True',reason='BackoffLimitExceeded')])
     print(json.dumps(dict(type='MODIFIED',object=j)),flush=True)
     sys.exit(0)
   if mixed or mode.startswith(('early-','late-')):(root/(n+'.terminal')).touch()
   j['status']=dict(conditions=[dict(type='Complete',status='True',lastTransitionTime=criteria if mixed else '2026-12-01T00:00:07.125Z')])
   print(json.dumps(dict(type='MODIFIED',object=j)),flush=True)
   time.sleep(30)
 elif kind.lower()=='job':
  j=load(n)
  if mode:
   side='job-after' if (root/'logs').exists() else 'job-before'
   reached(side)
   if mode==side:j['metadata']['uid']='replacement'
  print(json.dumps(j))
 elif kind=='pods':
  item=pod(a[a.index('--selector')+1].split('=')[1])
  if mode:reached('pod-before')
  if mode=='pod-before':item['metadata']['ownerReferences'][0]['uid']='replacement'
  print(json.dumps(dict(items=[item])))
 elif kind.lower()=='pod':
  item=pod(n)
  if mode:reached('pod-after')
  if mode=='pod-after':item['metadata']['uid']='replacement'
  print(json.dumps(item))
 else:sys.exit(2)
else:sys.exit(3)
`
	path := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", path)
	b := environmentKubernetesBackend{Store: store, KubeconfigContent: []byte("isolated"), RolloutTimeout: 15 * time.Second}
	return b, dir
}

func TestCustodyPipeline14(t *testing.T) {
	b, dir := custodyWorkerFixture(t)
	writeTestFile(t, filepath.Join(dir, "mode"), "legacy-14")
	const ns = "video-cloud-dev-video-cloud"
	h := &devHealthChecks{}
	ctx, end := h.stage(t.Context(), "custody")
	at := time.Now()
	err := runHealthCustodyInspections(ctx, h, 14, func(ctx context.Context, i int) error {
		account := fmt.Sprintf("account-%02d", i)
		job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"namespace": ns}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"serviceAccountName": account}}}}
		raw, err := runEnvironmentCustodyJob(ctx, b, job, ns, nil, nil)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(raw)) != account {
			return fmt.Errorf("wrong proof for %s", account)
		}
		return nil
	})
	end()
	s := h.stages["custody"]
	t.Logf("duration=%s jobs=%d kubectl=%d", time.Since(at), s.jobs.Load(), s.queries.Load())
	if err != nil {
		t.Fatal(err)
	}
	var report strings.Builder
	h.report(newDeploymentCheckReporter(&report))
	if strings.Count(report.String(), "job_to_pod_ms=1000 pod_schedule_ms=1000 pod_startup_ms=2000 inspect_run_ms=2125") != 14 {
		t.Fatal("missing per-owner timing")
	}
	for _, field := range []string{"watch_events=2 watch_connect_ms=", " watch_stream_ms=", " job_complete_to_observed_ms=", " inspect_finished_to_job_complete_ms=2000"} {
		if strings.Count(report.String(), field) != 14 {
			t.Fatalf("missing per-owner %s", field)
		}
	}
	if s.queries.Load() != 14*9 {
		t.Fatalf("unexpected command count %d", s.queries.Load())
	}
	for i := 1; i <= 14; i++ {
		for step, want := range map[string]int64{"create": 1, "watch": 1, "proof": 5, "cleanup": 2} {
			child := h.stages[fmt.Sprintf("custody-%02d-%s", i, step)]
			if child == nil || child.calls != 1 || child.queries.Load() != want || !child.end.After(child.start) {
				t.Fatalf("owner %d stage %s: %+v", i, step, child)
			}
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "pki-custody-inspect-*")); len(left) != 0 || s.jobs.Load() != 14 {
		t.Fatal("incorrect job lifecycle", left)
	}
}

func TestCustodyWatchRequiresTerminalProof(t *testing.T) {
	const ready = `{"type":"Complete","status":"True"}`
	const failed = `{"type":"FailureTarget","status":"True","reason":"BackoffLimitExceeded","message":"private-marker"}`
	event := func(kind, uid, conditions string) string {
		return fmt.Sprintf(`{"type":%q,"object":{"metadata":{"uid":%q},"status":{"conditions":[%s]}}}`, kind, uid, conditions)
	}
	pending := event("MODIFIED", "original", "")
	success := event("MODIFIED", "original", ready)
	for _, tc := range []struct{ label, stream, want string }{
		{"complete", pending + success, ""},
		{"replace", event("MODIFIED", "replacement", ready), "uid changed"},
		{"deleted", event("DELETED", "original", ready), "WATCH_INVALID"},
		{"failed", event("MODIFIED", "original", failed), "BackoffLimitExceeded"},
		{"conflict", event("MODIFIED", "original", ready+","+failed), "BackoffLimitExceeded"},
		{"error", `{"type":"ERROR","object":{"message":"private-marker"}}`, "WATCH_INVALID"},
		{"truncated", pending + "{", "WATCH_INVALID"},
		{"early-eof", pending, "WATCH_INVALID"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			err := readCustodyJobWatch(strings.NewReader(tc.stream), func(job deploymentplan.Object) error {
				if deploymentplan.Map(job["metadata"])["uid"] != "original" {
					return errors.New("uid changed")
				}
				return nil
			})
			if (err == nil) != (tc.want == "") || err != nil && (!strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private-marker")) {
				t.Fatalf("unexpected watch result %v", err)
			}
		})
	}
}

func TestCustodyCleanupPipeline(t *testing.T) {
	for _, mode := range []string{"success", "cleanup-failed", "cancel", "proof-failed"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			h := &devHealthChecks{}
			release := make(chan struct{})
			entered := make(chan int, 14)
			done := make(chan error, 1)
			var cleaned, active, peak atomic.Int32
			failure := errors.New("isolated failure")
			go func() {
				done <- runHealthCustodyInspections(ctx, h, 14, func(ctx context.Context, i int) error {
					entered <- i
					task := ctx.Value(custodyPipelineKey{}).(*custodyTask)
					task.submit(ctx, func(cleanup context.Context) error {
						n := active.Add(1)
						for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
						}
						defer active.Add(-1)
						select {
						case <-release:
						case <-cleanup.Done():
							return cleanup.Err()
						}
						cleaned.Add(1)
						if cleanup.Err() != nil {
							return cleanup.Err()
						}
						if mode == "cleanup-failed" {
							return failure
						}
						return nil
					})
					if mode == "proof-failed" && i == 4 {
						<-release // Dispatch order does not guarantee start order.
						return failure
					}
					return nil
				})
			}()
			// The fifth proof starts before any of the four cleanups completes.
			for range 5 {
				select {
				case <-entered:
				case <-ctx.Done():
					close(release)
					<-done
					t.Fatal("cleanup stalled inspection workers")
				}
			}
			if mode == "cancel" {
				cancel()
			}
			close(release)
			err := <-done
			var want error
			if mode == "cancel" {
				want = context.Canceled
			} else if mode != "success" {
				want = failure
			}
			if !errors.Is(err, want) || active.Load() != 0 || peak.Load() > 4 || int(cleaned.Load()) != 5+len(entered) || mode == "success" && cleaned.Load() != 14 {
				t.Fatalf("result=%v active=%d peak=%d cleaned=%d started=%d", err, active.Load(), peak.Load(), cleaned.Load(), 5+len(entered))
			}
		})
	}
}

func TestCustodyWatchCancelAndDeadline(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	dir := t.TempDir()
	path := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", path)
	b := environmentKubernetesBackend{Store: store, KubeconfigContent: []byte("isolated"), RolloutTimeout: time.Minute}
	initial := deploymentplan.Object{"metadata": deploymentplan.Object{"name": "owner", "namespace": "video-cloud-dev-video-cloud", "resourceVersion": "123"}}
	for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		if want == context.Canceled {
			time.AfterFunc(50*time.Millisecond, cancel)
		}
		at := time.Now()
		err := b.watchCustodyJob(ctx, initial, func(deploymentplan.Object) error { return nil })
		cancel()
		if !errors.Is(err, want) || time.Since(at) > 3*time.Second {
			t.Fatalf("unexpected watch result %v for %v", err, want)
		}
	}
}

func TestCustodyAdmission14ReaderIdentities(t *testing.T) {
	const ns = "video-cloud-dev-video-cloud"
	cfg := deploymentConfig{Environment: "dev", Values: map[string]string{
		"CLOUD_STACK_NAME": "video-cloud-dev", "PKI_STATE_BACKEND": "openbao", "PKI_STATE_KV_MOUNT": "identities", "PKI_STATE_LEASE_DURATION": "30s",
		"DEPLOYMENT_ROLLOUT_TIMEOUT_SECONDS": "120", "DEPLOYMENT_UPGRADE_WINDOW_SECONDS": "300",
	}}
	binding := &environmentCustodyBinding{Generation: strings.Repeat("a", 64), OpenBaoRootSHA256: strings.Repeat("b", 64), ServiceRootSHA256: strings.Repeat("c", 64)}
	for i := range 14 {
		id := fmt.Sprintf("owner-%02d", i)
		binding.Owners = append(binding.Owners, environmentCustodyOwnerBinding{ID: id, Namespace: ns, ServiceAccount: id, StorageAliases: []string{id + "-state"}, Clients: []environmentCustodyClientBinding{{Subject: "service:" + id, StatePath: "/state/client.json"}}})
	}
	readers := map[string]bool{}
	for _, owner := range binding.Owners {
		source := deploymentplan.Object{"serviceAccountName": owner.ServiceAccount, "securityContext": environmentCreateServicePodSecurity(), "containers": []any{deploymentplan.Object{"securityContext": environmentCreateServiceContainerSecurity()}}}
		records, err := environmentCustodyAdmissionRecords(binding, owner, "")
		if err != nil {
			t.Fatal(err)
		}
		batch := environmentCustodyAdmissionBatch{ValidUntil: time.Now().UTC().Add(time.Minute), Records: records}
		job, err := environmentCustodyAdmissionJob(cfg, binding, owner, source, "ghcr.io/fixture/native@sha256:"+strings.Repeat("d", 64), "", batch)
		if err != nil {
			t.Fatal(err)
		}
		pod := environmentPKIPod(job)
		container := managedNamedField(pod["containers"], "inspect")
		prefix := "dev/" + binding.Generation + "/" + owner.ID
		reader := environmentCustodyReaderName(prefix)
		if readers[reader] || reader == owner.ServiceAccount || pod["serviceAccountName"] != reader || mqttFoundationEnv(container, "PKI_STATE_OPENBAO_ROLE") != reader || mqttFoundationEnv(container, "PKI_STATE_RECORD_PREFIX") != prefix {
			t.Fatal("lost owner isolation", owner.ID)
		}
		readers[reader] = true
	}
}

func TestCustodyParallelProofFences(t *testing.T) {
	for _, mode := range []string{"pass", "job-before", "job-after", "pod-before", "pod-after"} {
		t.Run(mode, func(t *testing.T) {
			b, dir := custodyWorkerFixture(t)
			writeTestFile(t, filepath.Join(dir, "mode"), mode)
			const ns = "video-cloud-dev-video-cloud"
			job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"namespace": ns}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"serviceAccountName": "owner"}}}}
			h := &devHealthChecks{}
			ctx, end := h.stage(t.Context(), "custody")
			defer end()
			err := runHealthCustodyInspections(ctx, h, 1, func(ctx context.Context, _ int) error {
				raw, err := runEnvironmentCustodyJob(ctx, b, job, ns, nil, nil)
				if err != nil && len(raw) > 0 {
					t.Error("published unverified proof")
				}
				return err
			})
			if (err == nil) != (mode == "pass") {
				t.Fatalf("unexpected proof result: %v", err)
			}
			_, e := os.Stat(filepath.Join(dir, "logs"))
			if (e == nil) == strings.HasSuffix(mode, "before") {
				t.Fatal("wrong side of logs barrier", e)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "pki-custody-inspect-*")); len(left) > 0 {
				t.Fatal("missed cleanup")
			}
		})
	}
}

func TestCustodyWorkerLimits(t *testing.T) {
	for _, dev := range []bool{false, true} {
		var h *devHealthChecks
		want := 4
		if dev {
			h = &devHealthChecks{}
			want = 6
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		started := make(chan struct{}, 14)
		done := make(chan error, 1)
		go func() {
			done <- runHealthCustodyInspections(ctx, h, 14, func(ctx context.Context, _ int) error {
				started <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			})
		}()
		for range want {
			select {
			case <-started:
			case <-ctx.Done():
				cancel()
				<-done
				t.Fatal("worker limit too low")
			}
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || len(started) != 0 {
			t.Fatalf("unexpected dispatch with limit %d: %v, extra %d", want, err, len(started))
		}
	}
}

func TestCustodyTimingUnavailable(t *testing.T) {
	for _, v := range []any{nil, "", "malformed", "2026-12-01T00:00:00Z"} {
		if custodyElapsed("2026-12-01T00:00:01Z", v) != "unavailable" {
			t.Fatal("bad clock sample reported as latency")
		}
	}
}

func TestCustodyWatchTiming(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ stamp, want string }{
		{"2026-12-01T00:00:03Z", "500 clock=cross_clock"},
		{"2026-12-01T00:00:06Z", "unavailable clock=reversed"},
		{"", "unavailable clock=unavailable"},
		{"invalid", "unavailable clock=unavailable"},
	} {
		w := custodyWatchTiming{started: start}
		if !strings.Contains(w.detail(), "watch_events=0 watch_connect_ms=unavailable") {
			t.Fatal(w.detail())
		}
		w.observe(deploymentplan.Object{}, start.Add(time.Second))
		w.observe(deploymentplan.Object{"status": deploymentplan.Object{"conditions": []any{deploymentplan.Object{"type": "Complete", "status": "True", "lastTransitionTime": tc.stamp}}}}, start.Add(3500*time.Millisecond))
		if w.detail() != " watch_events=2 watch_connect_ms=1000 watch_stream_ms=2500 job_complete_to_observed_ms="+tc.want {
			t.Fatal(w.detail())
		}
	}
}

func TestCustodyTimingPodSyncUnavailable(t *testing.T) {
	const finish = "2026-12-01T00:00:05Z"
	w := custodyWatchTiming{criteria: "2026-12-01T00:00:07Z", complete: "2026-12-01T00:00:08Z"}
	field := deploymentplan.Object{"manager": "kubelet", "subresource": "status", "time": "2026-12-01T00:00:06Z"}
	meta := deploymentplan.Object{}
	status := deploymentplan.Object{"phase": "Succeeded", "conditions": []any{deploymentplan.Object{"type": "PodReadyToStartContainers", "status": "False", "lastTransitionTime": "2026-12-01T00:00:02Z"}}}
	pod := deploymentplan.Object{"metadata": meta, "status": status, "spec": deploymentplan.Object{"nodeName": "bad node\n"}}
	for _, fields := range [][]any{nil, {field, field}, {deploymentplan.Object{"manager": "other", "subresource": "status", "time": field["time"]}}} {
		meta["managedFields"] = fields
		if got := w.podSyncDetail(pod, finish); strings.Count(got, "=unavailable") != 5 {
			t.Fatal(got)
		}
	}
	meta["managedFields"] = []any{field}
	if got := w.podSyncDetail(pod, finish); !strings.Contains(got, "sandbox_not_ready_to_pod_succeeded_ms=unavailable") {
		t.Fatal(got)
	}
	for _, stamp := range []string{"bad", "2026-12-01T00:00:04Z", "2026-12-01T00:00:07.5Z"} {
		field["time"] = stamp
		if got := w.podSyncDetail(pod, finish); strings.Count(got, "=unavailable") != 5 {
			t.Fatal(got)
		}
	}
}

// The initial object has no resource version, so the watch must fail locally.
// Ready must never authorize a proof read.
func TestCustodyWatchReadyCannotAuthorizeProof(t *testing.T) {
	for _, mode := range []string{"ready", "active", "replaced"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := newDevHealthChecks(ctx, 3)
			task := &custodyTask{pool: &custodyPipeline{health: h}}
			status := deploymentplan.Object{"active": float64(1)}
			if mode != "active" {
				status["ready"] = float64(1)
			}
			job := deploymentplan.Object{"status": status}
			verify := func(deploymentplan.Object) error {
				if mode == "replaced" {
					return errors.New("changed UID")
				}
				return nil
			}
			early, join := task.watchUntilProof(ctx, cancel, environmentKubernetesBackend{}, job, verify)
			if join() == nil || early {
				t.Fatal("incorrect admission on nonterminal watch")
			}
		})
	}
}
