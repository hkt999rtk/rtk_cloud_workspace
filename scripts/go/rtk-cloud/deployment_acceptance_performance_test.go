package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

func testMountedCRLBatch(t *testing.T, cfg deploymentConfig, store secretStore, parent, pod deploymentplan.Object, first, second crlMaintenanceIssuer) {
	const ns = "video-cloud-dev-video-cloud"
	var entries []livePKICRLManifestEntry
	proofs := map[string]environmentCustodyCRLState{}
	projections := map[string][]byte{}
	for i, item := range []crlMaintenanceIssuer{first, second} {
		e := livePKICRLManifestEntry{Backend: "openbao", StatePath: fmt.Sprintf("/identity/crl/root%d.json", i)}
		e.Issuer.ID, e.Issuer.Environment, e.Issuer.Domain, e.Issuer.Status = item.Issuer.ID, "dev", item.Issuer.Domain, "active"
		e.Issuer.Certificate, e.Issuer.Fingerprint = item.Issuer.Certificate, item.Issuer.RootFingerprint
		entries = append(entries, e)
		proofs[e.Issuer.ID] = environmentCustodyCRLState{IssuerSHA256: e.Issuer.Fingerprint, CRL: item.Snapshot.Prior}
		projections[e.StatePath], _ = json.Marshal(proofs[e.Issuer.ID])
	}
	pod = deploymentplan.Clone(pod)
	pod["status"] = deploymentplan.Object{"containerStatuses": []any{deploymentplan.Object{"name": "app", "ready": true}}}
	for _, mode := range []string{"ok", "pod-replaced", "owner-replaced", "projection", "bad-second", "future-window"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			installCustodyInspectionProcessFixture(t, root, "public-pooled")
			states := map[string]environmentCustodyCRLState{}
			for k, v := range proofs {
				states[k] = v
			}
			if mode == "bad-second" {
				states[second.Issuer.ID] = states[first.Issuer.ID]
			}
			raw, _ := json.Marshal(states)
			if err := os.WriteFile(filepath.Join(root, "public-states.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "measure"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			h := &devHealthChecks{inventory: []deploymentplan.Object{parent, pod}, slots: make(chan struct{}, 6), jobs: &environmentCustodyJobPool{readOnly: true, parent: ctx}}
			b := environmentKubernetesBackend{Store: store, KubeconfigContent: []byte("isolated"), RolloutTimeout: 15 * time.Second, custodyJobs: h.jobs}
			rt := newFrozenDeploymentCheckRuntime(ctx, "dev", b)
			reader := &maintenanceRuntime{backend: b, cfg: cfg, store: store, image: "ghcr.io/fixture/native@sha256:" + strings.Repeat("d", 64)}
			rt.devHealth, rt.custodyReader, rt.custodyRequired = h, reader, true
			var pods, owners, projectionReads atomic.Int32
			reader.readOverride = func(_ context.Context, id string) (deploymentplan.Object, error) {
				switch id {
				case deploymentplan.ID(pod):
					obj := deploymentplan.Clone(pod)
					if pods.Add(1) > 1 && mode == "pod-replaced" {
						deploymentplan.Map(obj["metadata"])["uid"] = "foreign"
					}
					return obj, nil
				case deploymentplan.ID(parent):
					obj := deploymentplan.Clone(parent)
					if owners.Add(1) > 1 && mode == "owner-replaced" {
						deploymentplan.Map(obj["metadata"])["uid"] = "foreign"
					}
					return obj, nil
				}
				return nil, errors.New("unexpected owner")
			}
			reader.commandOverride = func(_ context.Context, input []byte, args ...string) ([]byte, error) {
				want := []string{"--namespace", ns, "exec", "pod/" + fmt.Sprint(deploymentplan.Map(pod["metadata"])["name"]), "--container", "app", "--",
					"/bin/sh", "-ec", readCRLProjectionsScript, "read-projections", entries[0].StatePath, entries[1].StatePath}
				if input != nil || !slices.Equal(args, want) {
					return nil, errors.New("unexpected projection command")
				}
				projectionReads.Add(1)
				var raw bytes.Buffer
				for i, e := range entries {
					if i == 1 && mode == "projection" {
						raw.WriteString("{}")
					} else {
						raw.Write(projections[e.StatePath])
					}
					raw.WriteByte(0)
				}
				return raw.Bytes(), nil
			}
			var pending []mountedCRLCheck
			for i, e := range entries {
				pending = append(pending, mountedCRLCheck{"app", e, func() error {
					until := time.Now()
					if i == 1 && mode == "future-window" {
						until = until.Add(5 * 24 * time.Hour)
					}
					return checkLivePKICRLEvidence("isolated", ns, "dev", "api", "app", e, until, h, rt)
				}})
			}
			rt.scheduleMountedCRLs(ns, "api", append(pending, pending[0]))
			// Registration admission can fail while public evidence is in flight.
			// No invalid mirror may be exempted on the strength of those reads.
			admissionFailure := errors.New("isolated custody failure")
			rt.admitRegistration = func() error { return admissionFailure }
			storeCopy := store
			storeCopy.checkRuntime = rt
			if _, _, err := liveRuntimeSecretReferences(storeCopy); !errors.Is(err, admissionFailure) {
				t.Errorf("custody failure lost: %v", err)
			}
			// A registration observer races the mounted reader for the same proof.
			h.submit(ctx, func() error {
				listener := entries[0]
				listener.Backend = ""
				_, _, err := rt.committedCRLState(ns, "dev", "api", "app", listener)
				return err
			})
			problems := h.finish()
			if err := h.closeJobs(ctx); err != nil {
				t.Fatal(err)
			}
			if (len(problems) == 0) != (mode == "ok") {
				t.Fatalf("unexpected verification result %v", problems)
			}
			if (mode == "ok" || mode == "projection") && projectionReads.Load() != 1 {
				t.Fatalf("projection batches=%d, want one for both files", projectionReads.Load())
			}
			if mode == "ok" {
				stage := h.stages["crl-other"]
				if stage.helperExec.Load() != 1 || stage.requestedCRLs.Load() != 2 {
					t.Fatal("wrong helper or record counts")
				}
			}
			if mode == "ok" && (len(h.acks) != 2 || pods.Load() != 3 || owners.Load() != 3) {
				t.Fatalf("ACKs=%d source=%d/%d", len(h.acks), pods.Load(), owners.Load())
			}
			calls, _ := os.ReadFile(filepath.Join(root, "calls"))
			for _, op := range []string{"create", "exec", "delete"} {
				if bytes.Count(calls, []byte(op+"\n")) != 1 {
					t.Fatalf("expected one %s, calls=%s, problems=%v", op, calls, problems)
				}
			}
		})
	}
}

func TestDevHealthReadOnlyBatchProtocol(t *testing.T) {
	_, _, a := devHealthHelperFixture(1, 0)
	_, _, b := devHealthHelperFixture(1, 1)
	args := append([]string{"inspect-public-crls"}, a[1:]...)
	args = append(args, b[1:]...)
	if !validPublicCRLBatch(args) {
		t.Fatal("valid read rejected")
	}
	for _, bad := range [][]string{args[:6], append([]string{"apply-public-crl"}, args[1:]...), append([]string{args[0], "../foreign"}, args[2:]...), append(args[:6:6], "bad")} {
		if validPublicCRLBatch(bad) {
			t.Fatal("invalid batch admitted")
		}
	}
	script := strings.ReplaceAll(inspectPublicCRLsScript, "/app/serviceidentity-bootstrap", "reader")
	for _, fail := range []bool{true, false} {
		stub := "reader() { [ \"$#\" = 4 ] && [ \"$1\" = inspect-public-crl ] || exit 7; printf '%s' \"$2\"; }\n"
		if fail {
			stub = "reader() { [ \"$2\" != /memory/1.json ] || return 3; }\n"
		}
		out, err := exec.CommandContext(t.Context(), "/bin/sh", append([]string{"-ec", stub + script}, args...)...).Output()
		if (err != nil) != fail || !fail && string(out) != "/memory/0.json\n/memory/1.json\n" {
			t.Fatalf("shell protocol %s %v", out, err)
		}
	}
}

func testRuntimeImages(n int) runtimeImageChecks {
	var checks runtimeImageChecks
	for i := range n {
		c := runtimeImageCheck{owner: "Deployment/dev/test", image: fmt.Sprintf("registry.local/test@sha256:%064x", i), digest: fmt.Sprintf("sha256:%064x", i)}
		checks = append(checks, c, c)
	}
	return checks
}

func TestDevWorkloadImageBoundAndCounters(t *testing.T) {
	var out bytes.Buffer
	ctx := context.WithValue(t.Context(), acceptanceCounterKey{}, &acceptanceCounters{out: &out})
	var active, peak, calls atomic.Int32
	checks := testRuntimeImages(27)
	resolve := func(ctx context.Context, image string) (map[string]bool, error) {
		n := active.Add(1)
		defer active.Add(-1)
		calls.Add(1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		beginDeploymentQuery(ctx, "docker")(nil)
		time.Sleep(time.Millisecond)
		_, digest, _ := strings.Cut(image, "@")
		return map[string]bool{digest: true}, nil
	}
	if err := checks.verify(ctx, true, resolve); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 27 || peak.Load() < 2 || peak.Load() > 4 || active.Load() != 0 {
		t.Fatal("bounded dedup", peak.Load(), calls.Load())
	}
	if strings.Count(out.String(), "docker=1 other=0") != 27 || !strings.Contains(out.String(), "docker=27 other=0") || strings.Contains(out.String(), "registry.local") {
		t.Fatal(out.String())
	}
	checks[1].digest = checks[2].digest
	if err := checks.verify(ctx, true, resolve); err == nil || active.Load() != 0 {
		t.Fatal("accepted mismatched replica or left workers")
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if !errors.Is(checks.verify(stopped, true, resolve), context.Canceled) {
		t.Fatal("cancel ignored")
	}
}

func BenchmarkDevWorkloadImages(b *testing.B) {
	checks := testRuntimeImages(27)
	for _, parallel := range []bool{false, true} {
		b.Run(fmt.Sprintf("parallel=%v", parallel), func(b *testing.B) {
			var count atomic.Int64
			for range b.N {
				err := checks.verify(b.Context(), parallel, func(ctx context.Context, image string) (map[string]bool, error) {
					count.Add(1)
					time.Sleep(10 * time.Millisecond)
					_, digest, _ := strings.Cut(image, "@")
					return map[string]bool{digest: true}, nil
				})
				if err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(count.Load())/float64(b.N), "images/op")
		})
	}
}

func BenchmarkDevHealthOverlap(b *testing.B) {
	for _, overlap := range []bool{false, true} {
		b.Run(fmt.Sprintf("overlap=%v", overlap), func(b *testing.B) {
			for range b.N {
				h := &devHealthChecks{slots: make(chan struct{}, 6)}
				admit := sync.OnceValue(func() error { time.Sleep(40 * time.Millisecond); return nil })
				h.submit(b.Context(), admit)
				if !overlap {
					_ = admit()
				}
				for i := range 5 {
					h.submitCRL(b.Context(), fmt.Sprint(i), func() error { time.Sleep(40 * time.Millisecond); return nil })
				}
				if err := admit(); err != nil {
					b.Fatal(err)
				}
				if errs := h.finish(); len(errs) > 0 {
					b.Fatal(errs)
				}
			}
		})
	}
}

func TestDevAcceptancePhaseCounters(t *testing.T) {
	var out bytes.Buffer
	ctx := context.WithValue(t.Context(), acceptanceCounterKey{}, &acceptanceCounters{out: &out})
	ctx, finish := acceptanceStage(ctx, "resume")
	backend := environmentKubernetesBackend{parallelRetained: true}
	for i := 1; i <= 2; i++ {
		backend.ExecutionProgress(ctx, "", "recovery")
		for range i {
			beginDeploymentQuery(ctx, "kubectl")(nil)
		}
		backend.ExecutionProgressResult(ctx, "", "recovery", i == 1)
	}
	finish()
	for _, want := range []string{"kubectl=1 ", "kubectl=2 ", "kubectl=3 "} {
		if strings.Count(out.String(), want) != 1 {
			t.Fatal(out.String())
		}
	}
}

func TestDevHealthRejectIncompleteBatch(t *testing.T) {
	item, _, _ := maintenanceFixture(t, "dev", time.Now().UTC().Truncate(time.Second).Add(72*time.Hour))
	e := livePKICRLManifestEntry{}
	e.Issuer.ID, e.Issuer.Environment, e.Issuer.Domain, e.Issuer.Status = item.Issuer.ID, "dev", "service", "active"
	e.Issuer.Certificate, e.Issuer.Fingerprint = item.Issuer.Certificate, item.Issuer.RootFingerprint
	op := preparedCustodyCRL{backend: environmentKubernetesBackend{Store: secretStore{Environment: "dev"}}, ref: &environmentCustodyPublicCRLReference{IssuerSHA256: e.Issuer.Fingerprint}}
	data, _ := json.Marshal(environmentCustodyCRLState{IssuerSHA256: e.Issuer.Fingerprint, CRL: item.Snapshot.Prior})
	for _, n := range []int{0, 1, 2, 3} {
		_, err := decodePublicCRLBatch(bytes.Repeat(data, n), []livePKICRLManifestEntry{e, e}, []preparedCustodyCRL{op, op})
		if (n == 2) != (err == nil) {
			t.Fatalf("records %d: %v", n, err)
		}
	}
	for _, field := range []string{"owner", "account", "generation", "mount", "job", "namespace"} {
		a, b := op, op
		b.ref = &environmentCustodyPublicCRLReference{}
		switch field {
		case "owner":
			b.ref.Owner = "other"
		case "account":
			b.ref.ServiceAccount = "other"
		case "generation":
			b.ref.Generation = "other"
		case "mount":
			b.ref.Mount = "other"
		case "namespace":
			b.ref.Namespace = "other"
		case "job":
			b.job = deploymentplan.Object{"kind": "Job"}
		}
		if samePublicCRLReader(a, b) {
			t.Fatal("mixed", field)
		}
	}
}

func TestDevWorkloadPrivateBuildxScope(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	dir := t.TempDir()
	counter := filepath.Join(dir, "probes")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PROBES", counter)
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
[ "$1" = info ] || exit 1
echo info >> "$PROBES"
echo '[{"Name":"buildx","Path":"/fixture/bin/buildx"}]'
`), 0700); err != nil {
		t.Fatal(err)
	}
	var seen sync.Map
	for range 2 {
		err := testRuntimeImages(5).verify(t.Context(), true, func(ctx context.Context, image string) (map[string]bool, error) {
			path, cleanup, err := environmentPrivateImageAccess(ctx, store)
			if err != nil {
				return nil, err
			}
			defer cleanup()
			if _, duplicate := seen.LoadOrStore(path, true); duplicate {
				return nil, errors.New("reused client directory")
			}
			_, digest, _ := strings.Cut(image, "@")
			return map[string]bool{digest: true}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	hits, err := os.ReadFile(counter)
	if err != nil || string(hits) != "info\ninfo\n" {
		t.Fatal("plugin inventory must run once per attempt", err, string(hits))
	}
	seen.Range(func(key, value any) bool {
		if _, err := os.Stat(key.(string)); !os.IsNotExist(err) {
			t.Error("private client left behind")
		}
		return true
	})
}
