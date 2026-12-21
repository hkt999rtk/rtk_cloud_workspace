package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func custodyTestClient(t *testing.T, b environmentKubernetesBackend, handler http.Handler) *custodyProofClient {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	b.KubeconfigContent = []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: selected
contexts:
- name: selected
  context: {cluster: test, user: reader}
clusters:
- name: test
  cluster: {server: "%s", certificate-authority-data: "%s"}
users:
- name: reader
  user: {token: synthetic-reader}
`, server.URL, base64.StdEncoding.EncodeToString(ca)))
	c, err := newCustodyProofClient(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.transport.CloseIdleConnections)
	return c
}

func TestCustodyProofTransport(t *testing.T) {
	var hits atomic.Int32
	c := custodyTestClient(t, environmentKubernetesBackend{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/unsafe", http.StatusFound)
		case "/forbidden":
			http.Error(w, "private-marker", http.StatusForbidden)
		case "/retry":
			if hits.Load() == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, "ok")
		case "/large":
			fmt.Fprint(w, "oversized")
		default:
			t.Error("unexpected target")
		}
	}))
	for _, tc := range []struct {
		path, code string
		count      int32
	}{{"/redirect", "KUBE_COMMAND_FAILED", 1}, {"/forbidden", "KUBE_FORBIDDEN", 1}, {"/large", "KUBE_INVALID_RESPONSE", 1}, {"/retry", "", 2}} {
		hits.Store(0)
		raw, err := c.get(t.Context(), tc.path, 2)
		if hits.Load() != tc.count || (err == nil) != (tc.code == "") || (err != nil && (err.(*deploymentRuntimeError).code != tc.code || strings.Contains(err.Error(), "private-marker"))) || (err == nil && string(raw) != "ok") {
			t.Fatalf("path %s requests %d err %v", tc.path, hits.Load(), err)
		}
	}
}

// A loopback API reads the same synthetic per-Job records as the kubectl
// fixture. Post-read checks must start after the watch's terminal event.
func TestCustodyEarlyProof(t *testing.T) {
	for _, mode := range []string{"early-14", "late-14", "early-failed", "early-disconnected", "early-replaced", "early-pod-drift", "early-job-drift", "early-incomplete", "early-exit", "early-running", "early-cancel", "mixed-11-14", "mixed-3-14", "mixed-4-14", "mixed-6-14"} {
		t.Run(mode, func(t *testing.T) {
			b, dir := custodyWorkerFixture(t)
			writeTestFile(t, filepath.Join(dir, "mode"), mode)
			const ns = "video-cloud-dev-video-cloud"
			count := 1
			if strings.HasSuffix(mode, "-14") {
				count = 14
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls, logs, connections atomic.Int32
			var peers sync.Map
			b.custodyProof = custodyTestClient(t, b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if _, used := peers.LoadOrStore(r.RemoteAddr, true); !used {
					connections.Add(1)
				}
				if count == 14 {
					time.Sleep(80 * time.Millisecond)
				}
				if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer synthetic-reader" {
					t.Error("wrong operator identity")
					w.WriteHeader(403)
					return
				}
				const pods = "/api/v1/namespaces/" + ns + "/pods"
				const jobs = "/apis/batch/v1/namespaces/" + ns + "/jobs/"
				path := r.URL.Path
				name := filepath.Base(strings.TrimSuffix(path, "/log"))
				if path == pods {
					name = strings.TrimPrefix(r.URL.Query().Get("labelSelector"), "batch.kubernetes.io/controller-uid=")
				}
				if !strings.HasPrefix(name, "pki-custody-inspect-") || filepath.Base(name) != name {
					t.Error("missing job scope")
					w.WriteHeader(400)
					return
				}
				file := filepath.Join(dir, name)
				var job deploymentplan.Object
				raw, err := os.ReadFile(file)
				if err != nil || json.Unmarshal(raw, &job) != nil {
					t.Error("missing original job")
					w.WriteHeader(404)
					return
				}
				_, after := os.Stat(file + ".logs")
				_, terminal := os.Stat(file + ".terminal")
				if after == nil && terminal != nil {
					t.Error("post-read fence before Complete")
				}
				spec := deploymentplan.Clone(environmentPKIPod(job))
				exit := 0
				phase := "Succeeded"
				if mode == "early-exit" {
					exit = 1
				}
				if mode == "early-running" {
					phase = "Running"
				}
				meta := deploymentplan.Object{"name": name, "uid": "pod-" + name, "namespace": ns, "ownerReferences": []any{deploymentplan.Object{"kind": "Job", "controller": true, "name": name, "uid": name}}}
				status := deploymentplan.Object{"phase": phase, "containerStatuses": []any{deploymentplan.Object{"name": "inspect", "state": deploymentplan.Object{"terminated": deploymentplan.Object{"exitCode": exit, "finishedAt": "2026-12-01T00:00:05.125Z"}}}}}
				spec["nodeName"] = "worker-1.test"
				meta["managedFields"] = []any{deploymentplan.Object{"manager": "kubelet", "subresource": "status", "time": "2026-12-01T00:00:06Z"}}
				status["conditions"] = []any{deploymentplan.Object{"type": "PodReadyToStartContainers", "status": "False", "lastTransitionTime": "2026-12-01T00:00:05.750Z"}}
				pod := deploymentplan.Object{"kind": "Pod", "metadata": meta, "spec": spec, "status": status}
				enc := json.NewEncoder(w)
				switch path {
				case jobs + name:
					if after == nil && mode == "early-job-drift" {
						deploymentplan.Map(job["metadata"])["uid"] = "replacement"
					}
					if terminal == nil && mode != "early-incomplete" {
						job["status"] = deploymentplan.Object{"conditions": []any{deploymentplan.Object{"type": "Complete", "status": "True"}}}
					}
					enc.Encode(job)
				case pods:
					enc.Encode(deploymentplan.Object{"items": []any{pod}})
				case pods + "/" + name:
					if mode == "early-pod-drift" {
						meta["uid"] = "replacement"
					}
					enc.Encode(pod)
				case pods + "/" + name + "/log":
					if r.URL.Query().Get("container") != "inspect" || r.URL.Query().Get("limitBytes") != "65536" {
						t.Error("unbounded logs")
					}
					logs.Add(1)
					if err := os.WriteFile(file+".logs", nil, 0600); err != nil {
						t.Error(err)
					}
					if mode == "early-cancel" {
						cancel()
					}
					fmt.Fprintln(w, spec["serviceAccountName"])
				default:
					t.Error("unexpected API path")
					w.WriteHeader(400)
				}
			}))
			a := &acceptanceCounters{}
			top := context.WithValue(ctx, acceptanceCounterKey{}, a)
			limit := devJobStartLimit
			mixed := strings.HasPrefix(mode, "mixed-")
			if mixed {
				if _, err := fmt.Sscanf(mode, "mixed-%d-14", &limit); err != nil {
					t.Fatal(err)
				}
			}
			h := newDevHealthChecks(top, limit)
			if limit == 11 { // Control: six independent workers plus five unrestricted readers.
				h.crlStarts = make(chan struct{}, 5)
			}
			b.custodyJobs = h.jobs
			ctx, end := h.stage(top, "custody")
			at := time.Now()
			if mixed {
				reader := b
				reader.custodyProof = nil
				for i := range devHealthCRLCounts {
					owner := fmt.Sprintf("reader-%d", i)
					h.submitCRL(top, owner, func() error {
						child, done := h.stage(top, owner)
						defer done()
						ns, job, args := devHealthBatchFixture(i)
						raw, err := runEnvironmentCustodyJob(child, reader, job, ns, args, nil)
						if err != nil {
							return err
						}
						if strings.TrimSpace(string(raw)) != owner {
							return fmt.Errorf("unexpected CRL reader for %s", owner)
						}
						return nil
					})
				}
			}
			err := runHealthCustodyInspections(ctx, h, count, func(ctx context.Context, i int) error {
				account := fmt.Sprintf("account-%02d", i)
				job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"namespace": ns}, "spec": deploymentplan.Object{"template": deploymentplan.Object{"spec": deploymentplan.Object{"serviceAccountName": account}}}}
				raw, err := runEnvironmentCustodyJob(ctx, b, job, ns, nil, nil)
				if err != nil && len(raw) > 0 {
					t.Error("unverified proof released")
				}
				if err == nil && (count != 14 || strings.TrimSpace(string(raw)) != account) {
					t.Error("unexpected proof")
				}
				return err
			})
			end()
			wantKube := int64(56)
			if mixed {
				problems := h.finish()
				cleanupErr := h.closeJobs(top)
				t.Logf("limit=%d peak=%d elapsed_ms=%d kubectl=%d kube_http=%d", limit, h.peakStarts, time.Since(at).Milliseconds(), a.kube.Load(), a.api.Load())
				if cleanupErr != nil || len(problems) != 0 {
					t.Fatalf("readers=%v cleanup=%v", problems, cleanupErr)
				}
				for i := range devHealthCRLCounts {
					reader := h.stages[fmt.Sprintf("reader-%d", i)]
					if reader.jobs.Load() != 1 || reader.helperExec.Load() != 1 || reader.requestedCRLs.Load() != int64(devHealthCRLCounts[i]) || reader.startDetail == "" {
						t.Fatal("missing CRL helper start or exec")
					}
				}
				wantKube += 60
			}
			if h.starting != 0 || len(h.starts) != 0 || len(h.crlStarts) != 0 || h.peakStarts > limit {
				t.Fatal("leaked or exceeded startup slots")
			}
			s := h.stages["custody"]
			t.Logf("elapsed=%s jobs=%d kubectl=%d kube_http=%d connections=%d", time.Since(at), s.jobs.Load(), s.queries.Load(), s.api.Load(), connections.Load())
			if (err == nil) != (count == 14) {
				t.Fatalf("unexpected result %v", err)
			}
			if count == 14 {
				if connections.Load() >= calls.Load() {
					t.Fatal("no TLS connection reuse")
				}
				if s.jobs.Load() != 14 || s.queries.Load() != 56 || s.api.Load() != 70 || calls.Load() != 70 || a.api.Load() != 70 || a.kube.Load() != wantKube {
					t.Fatal("lost query or owner accounting")
				}
				var out strings.Builder
				h.report(newDeploymentCheckReporter(&out))
				for i := 1; i <= 14; i++ {
					start := h.stages[fmt.Sprintf("custody-%02d-start", i)]
					if start == nil || !strings.Contains(start.startDetail, "start_queue_ms=") || !strings.Contains(start.startDetail, "start_held_ms=") {
						t.Fatal("missing start timing", i)
					}
				}
				if mode == "early-14" || mixed {
					for _, field := range []string{"node=worker-1.test", "pod_sync_source=kubelet_managed_fields", "inspect_finished_to_pod_succeeded_ms=875", "pod_succeeded_to_success_criteria_ms=125", "sandbox_not_ready_to_pod_succeeded_ms=250", "proof_early=true", "criteria_to_complete_ms=1000", "inspect_finished_to_criteria_ms=1000", "/0/0/0/0/1/0/criteria", "watch_events=3"} {
						if strings.Count(out.String(), field) != 14 {
							t.Fatal("missing", field)
						}
					}
				} else if strings.Count(out.String(), "proof_early=false") != 14 {
					t.Fatal("missing fallback")
				}
			}
			noLogs := mode == "early-exit" || mode == "early-running"
			if noLogs && logs.Load() != 0 || !noLogs && int(logs.Load()) != count {
				t.Fatalf("logs=%d: %v", logs.Load(), err)
			}
			if left, _ := filepath.Glob(filepath.Join(dir, "pki-custody-inspect-*")); len(left) > 0 {
				t.Fatal("unfinished cleanup", left)
			}
		})
	}
}
