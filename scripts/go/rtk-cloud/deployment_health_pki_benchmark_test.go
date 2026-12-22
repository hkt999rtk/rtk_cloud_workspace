package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Exercise native helper create, RPC, UID fences and cleanup against a process
// fixture. Five readers, sixteen distinct paths and eighteen ACK obligations.
// No real credentials, cluster, signature verification or provider calls.
func BenchmarkDevPKIHelpers(b *testing.B) {
	for _, mode := range []string{"upgrade-serial", "serial-account", "pooled", "batched"} {
		b.Run(mode, func(b *testing.B) { benchmarkDevHealthReaders(b, mode) })
	}
}
func benchmarkDevHealthReaders(b *testing.B, mode string) {
	batched := mode == "batched"
	pooled := batched || mode == "pooled"
	root := b.TempDir()
	store, err := newSecretStore(filepath.Join(root, "rtk_cloud"), "dev")
	if err != nil {
		b.Fatal(err)
	}
	if err := store.ensureLayout(); err != nil {
		b.Fatal(err)
	}
	installCustodyInspectionProcessFixture(b, root, "public-pooled")
	for _, name := range []string{"measure", "public.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0600); err != nil {
			b.Fatal(err)
		}
	}
	key := func(owner, i int) crlACKKey {
		return crlACKKey{fmt.Sprintf("11111111-1111-4111-8111-%012d", i), fmt.Sprintf("reader-%d", owner)}
	}
	version := crlACKVersion{"digest", "4"}
	type receipt struct {
		crlACKKey
		crlACKVersion
		Ack bool
	}
	counts := devHealthCRLCounts
	var rows []receipt
	for owner, count := range counts {
		for i := range count {
			rows = append(rows, receipt{key(owner, i), version, true})
		}
	}
	// The old query returns a single digest, number and ACK. The batch
	// returns the identity for every distinct consumer/issuer pair.
	raw, _ := json.Marshal(rows)
	if !pooled {
		raw = []byte(`{"digest":"digest","number":"4","ack":true}`)
	}
	if err := os.WriteFile(filepath.Join(root, "sql-latest.json"), raw, 0600); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		ctx, cancel := context.WithTimeout(b.Context(), time.Minute)
		backend := environmentKubernetesBackend{Store: store, KubeconfigContent: []byte("isolated"), RolloutTimeout: 15 * time.Second}
		h := &devHealthChecks{slots: make(chan struct{}, 6)}
		if pooled {
			h = newDevHealthChecks(ctx, devJobStartLimit)
			backend.custodyJobs = h.jobs
		}
		run := func(owner, index int) error {
			ns, job, args := devHealthHelperFixture(owner, index)
			if batched {
				ns, job, args = devHealthBatchFixture(owner)
			}
			_, err := runEnvironmentCustodyJob(ctx, backend, job, ns, args, nil)
			return err
		}
		rt := newFrozenDeploymentCheckRuntime(ctx, "dev", backend)
		sql := func(owner, i int) error {
			if pooled {
				return h.expectACK(key(owner, i), version)
			}
			return verifySingleCRLRegistryACK("selected", "dev", key(owner, i), version, rt)
		}
		if pooled {
			for _, owner := range []int{4, 0, 1, 2, 3} {
				for i := range counts[owner] {
					h.submitCRL(ctx, fmt.Sprint(owner), func() error {
						if !batched || i == 0 {
							if err := run(owner, i); err != nil {
								return err
							}
						}
						if owner == 4 && i < 2 {
							if err := sql(owner, i); err != nil {
								return err
							}
						}
						return sql(owner, i)
					})
				}
			}
			if problems := h.finish(); len(problems) > 0 {
				b.Fatal(problems)
			}
			if problems := h.finishHelpers(rt, "selected", true); len(problems) > 0 {
				b.Fatal(problems)
			}
		} else if mode == "upgrade-serial" {
			for owner, count := range counts {
				for i := range count {
					if err := run(owner, i); err != nil {
						b.Fatal(err)
					}
					if err := sql(owner, i); err != nil {
						b.Fatal(err)
					}
					if owner == 4 && i < 2 {
						if err := sql(owner, i); err != nil {
							b.Fatal(err)
						}
					}
				}
			}
		} else {
			for owner, count := range counts[:4] {
				for i := range count {
					h.submit(ctx, func() error {
						if err := run(owner, i); err != nil {
							return err
						}
						return sql(owner, i)
					})
				}
			}
			for i := range 2 {
				if err := run(4, i); err != nil {
					b.Fatal(err)
				}
			}
			for i := range 6 {
				h.submit(ctx, func() error {
					if i < 2 {
						if err := run(4, i+2); err != nil {
							return err
						}
					}
					return sql(4, (i+2)%4)
				})
			}
			if problems := h.finish(); len(problems) > 0 {
				b.Fatal(problems)
			}
		}
		cancel()
	}
	b.StopTimer()
	calls, err := os.ReadFile(filepath.Join(root, "calls"))
	if err != nil {
		b.Fatal(err)
	}
	wantJobs, wantSQL := 16, 18
	if pooled {
		wantJobs, wantSQL = 5, 1
	}
	wantExec := 16
	if batched {
		wantExec = 5
	}
	for kind, want := range map[string]int{"create": wantJobs, "exec": wantExec, "psql": wantSQL, "delete": wantJobs} {
		if got := strings.Count(string(calls), kind+"\n"); got != want*b.N {
			b.Fatalf("%s calls=%d, want %d", kind, got, want*b.N)
		}
		b.ReportMetric(float64(strings.Count(string(calls), kind+"\n"))/float64(b.N), kind+"/op")
	}
	b.ReportMetric(float64(strings.Count(string(calls), "\n"))/float64(b.N), "kubectl/op")
}

func devHealthHelperFixture(owner, index int) (string, deploymentplan.Object, []string) {
	ns := "video-cloud-dev-video-cloud"
	if owner == 4 {
		ns = "video-cloud-dev-account-manager"
	}
	pod := deploymentplan.Object{"serviceAccountName": fmt.Sprintf("reader-%d", owner), "restartPolicy": "Never", "containers": []any{deploymentplan.Object{"name": "inspect", "image": "ghcr.io/fixture/native@sha256:" + strings.Repeat("a", 64), "command": []any{"/bin/sh", "-ec", "sleep 60"}}}}
	job := deploymentplan.Object{"apiVersion": "batch/v1", "kind": "Job", "metadata": deploymentplan.Object{"name": "public-custody", "namespace": ns}, "spec": deploymentplan.Object{"activeDeadlineSeconds": float64(15), "template": deploymentplan.Object{"metadata": deploymentplan.Object{"labels": deploymentplan.Object{}}, "spec": pod}}}
	args := []string{"inspect-public-crl", fmt.Sprintf("/memory/%d.json", index), fmt.Sprintf("11111111-1111-4111-8111-%012d", index), strings.Repeat("b", 64)}
	return ns, job, args
}

var devHealthCRLCounts = [...]int{4, 4, 1, 3, 4}

func devHealthBatchFixture(owner int) (string, deploymentplan.Object, []string) {
	ns, job, args := devHealthHelperFixture(owner, 0)
	for j := 1; j < devHealthCRLCounts[owner]; j++ {
		args[0] = "inspect-public-crls"
		_, _, next := devHealthHelperFixture(owner, j)
		args = append(args, next[1:]...)
	}
	return ns, job, args
}
