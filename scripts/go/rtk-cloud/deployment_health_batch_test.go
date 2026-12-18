package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDevHealthBatchACK(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	h := &devHealthChecks{}
	for _, consumer := range []string{"a", "b", "a"} {
		if err := h.expectACK(crlACKKey{id, consumer}, crlACKVersion{"digest", "4"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.expectACK(crlACKKey{id, "a"}, crlACKVersion{"new", "5"}); err == nil {
		t.Fatal("conflicting evidence accepted")
	}
	query, err := h.acks.query()
	if err != nil || strings.Count(query, "::uuid") != 2 || !strings.Contains(query, "number DESC") {
		t.Fatal("expected latest version by issuer and distinct ACKs", err)
	}
	for _, bad := range []crlACKKey{{"bad", "a"}, {id, "x';DROP"}, {id, ""}} {
		if _, err := (crlACKBatch{bad: {"digest", "4"}}).query(); err == nil {
			t.Fatal("unvalidated SQL input")
		}
	}
	a := fmt.Sprintf(`{"issuer":"%s","consumer":"a","digest":"digest","number":"4","ack":true}`, id)
	b := strings.Replace(a, `"a"`, `"b"`, 1)
	good := "[" + b + "," + a + "]"
	if err := h.acks.verify([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"null", "", "[]", "[" + a + "]", "[" + b + "," + b + "]", strings.Replace(good, "true", "false", 1), strings.Replace(good, `"b"`, `"foreign"`, 1), strings.Replace(good, id, "other", 1), strings.Replace(good, `"4"`, `"5"`, 1), strings.Replace(good, `"digest","number"`, `"stale","number"`, 1)} {
		if h.acks.verify([]byte(bad)) == nil {
			t.Fatalf("accepted invalid batch %q", bad)
		}
	}
}

func TestDevHealthSchedulesConsumersBeforeRepeatReads(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	h := &devHealthChecks{slots: make(chan struct{}, 6)}
	started := make(chan string, 17)
	release := make(chan struct{})
	// The listener can wait on the same in-flight state as the mounted reader.
	h.submit(ctx, func() error {
		started <- "listener"
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	for i, n := range []int{4, 4, 4, 3, 1} {
		for j := range n {
			h.submitCRL(ctx, fmt.Sprint(i), func() error {
				started <- fmt.Sprintf("%d/%d", i, j)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		}
	}
	seen := map[string]bool{}
	for range 6 {
		select {
		case s := <-started:
			seen[s] = true
		case <-ctx.Done():
			t.Fatal("starved a reader")
		}
	}
	close(release)
	if !seen["listener"] {
		t.Fatal("listener stalled")
	}
	for i := range 5 {
		if !seen[fmt.Sprintf("%d/0", i)] {
			t.Fatal("repeated owner monopolized a slot", seen)
		}
	}
	if errs := h.finish(); len(errs) != 0 || len(started) != 11 {
		t.Fatal("did not join every check", errs, len(started))
	}
}

func TestDevHealthReaderLifecycle(t *testing.T) {
	store := makeIsolatedTestSecretStore(t, "dev")
	f := t.TempDir()
	installCustodyInspectionProcessFixture(t, f, "public-pooled")
	for _, name := range []string{"measure", "public.json"} {
		if err := os.WriteFile(filepath.Join(f, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	h := &devHealthChecks{jobs: &environmentCustodyJobPool{parent: ctx, readOnly: true}, slots: make(chan struct{}, 6)}
	b := environmentKubernetesBackend{Store: store, KubeconfigContent: []byte("fixture-secret"), RolloutTimeout: 10 * time.Second, custodyJobs: h.jobs}
	ns, job, args := devHealthHelperFixture(0, 0)
	if _, err := runEnvironmentCustodyJob(ctx, b, job, ns, args, []byte("invalid")); err == nil {
		t.Fatal("accepted input")
	}
	args[0] = "apply-public-crl"
	if _, err := runEnvironmentCustodyJob(ctx, b, job, ns, args, nil); err == nil {
		t.Fatal("accepted write")
	}
	for _, i := range []int{0, 1, 2, 0} {
		h.submit(ctx, func() error {
			ns, job, args := devHealthHelperFixture(i, 0)
			child, end := h.stage(ctx, "crl-other")
			defer end()
			_, err := runEnvironmentCustodyJob(child, b, job, ns, args, nil)
			return err
		})
	}
	if problems := h.finish(); len(problems) > 0 {
		t.Fatal(problems)
	}
	cancel()
	if err := h.closeJobs(ctx); err != nil {
		t.Fatal(err)
	}
	args[0] = "inspect-public-crl"
	if _, err := runEnvironmentCustodyJob(t.Context(), b, job, ns, args, nil); err == nil {
		t.Fatal("closed pool reused")
	}
	raw, err := os.ReadFile(filepath.Join(f, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "create\n") != 3 || strings.Count(string(raw), "delete\n") != 3 || strings.Count(string(raw), "exec\n") != 4 {
		t.Fatal("job reuse, isolation or cleanup failed", string(raw))
	}
	var out bytes.Buffer
	h.report(newDeploymentCheckReporter(&out))
	if got := h.stages["crl-other"].queries.Load() + h.stages["cleanup"].queries.Load(); got != int64(bytes.Count(raw, []byte("\n"))) {
		t.Fatalf("recorded %d kubectl attempts, actual %d", got, bytes.Count(raw, []byte("\n")))
	}
	if !strings.Contains(out.String(), "calls=4 kubectl=35 jobs=3") || !strings.Contains(out.String(), "stage=cleanup") || strings.Contains(out.String(), "fixture-secret") || strings.Contains(out.String(), args[1]) {
		t.Fatal(out.String())
	}
}
