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
func TestCustodyPipeline14(t *testing.T) {
	_, store, _, _ := createStateFixture(t, "dev")
	dir := t.TempDir()
	script := `#!/usr/bin/env python3
import sys,json,time,urllib.parse
from pathlib import Path
a=sys.argv[4:]
root=Path(__file__).parent
ns='video-cloud-dev-video-cloud'
def load(name): return json.loads((root/name).read_text())
def pod(name):
 j=load(name)
 return dict(kind='Pod',metadata=dict(name=name,namespace=ns,uid='pod-'+name,ownerReferences=[dict(kind='Job',name=name,uid=name,controller=True)]),spec=j['spec']['template']['spec'],status=dict(phase='Succeeded'))
if 'create' in a:
 j=json.load(sys.stdin)
 n=j['metadata']['name']
 j['metadata'].update(uid=n,resourceVersion='1')
 (root/n).write_text(json.dumps(j))
 print(json.dumps(j))
elif 'delete' in a:
 n=a[a.index('--raw')+1].split('/')[-1]
 assert json.load(sys.stdin)['preconditions']['uid']==n
 (root/n).unlink()
elif 'wait' in a:
 time.sleep(.3 if '--for=delete' in a else 2.2)
elif 'logs' in a:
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
   time.sleep(2.2)
   j['status']=dict(conditions=[dict(type='Complete',status='True')])
   print(json.dumps(dict(type='MODIFIED',object=j)),flush=True)
   time.sleep(30)
 elif kind.lower()=='job':print(json.dumps(load(n)))
 elif kind=='pods':print(json.dumps(dict(items=[pod(a[a.index('--selector')+1].split('=')[1])])))
 elif kind.lower()=='pod':print(json.dumps(pod(n)))
 else:sys.exit(2)
else:sys.exit(3)
`
	path := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RTK_CLOUD_KUBECTL", path)
	b := environmentKubernetesBackend{Store: store, KubeconfigContent: []byte("isolated"), RolloutTimeout: 15 * time.Second}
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
