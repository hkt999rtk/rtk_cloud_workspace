package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"sync"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// Only dev health admission has a pool. Interactive helpers and standalone
// inspections remain synchronous and keep their own cleanup contracts.
type custodyPipelineKey struct{}
type custodyPipeline struct {
	health  *devHealthChecks
	slots   chan struct{}
	pending sync.WaitGroup
	cancel  context.CancelCauseFunc
}
type custodyTask struct {
	pool  *custodyPipeline
	index int
	watch custodyWatchTiming
}

func runHealthCustodyInspections(ctx context.Context, h *devHealthChecks, count int, inspect func(context.Context, int) error) error {
	if h == nil {
		return runCustodyAdmissionInspections(ctx, count, inspect)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	p := &custodyPipeline{health: h, slots: make(chan struct{}, 4), cancel: cancel}
	err := runLimitedInspections(ctx, count, 6, func(ctx context.Context, i int) error {
		task := &custodyTask{pool: p, index: i}
		return inspect(context.WithValue(ctx, custodyPipelineKey{}, task), i)
	})
	_, done := h.stage(ctx, "custody-drain")
	p.pending.Wait()
	done()
	if err != nil {
		return err
	}
	return context.Cause(ctx)
}

// A full cleanup pool applies backpressure even after cancellation. Never
// discard a cleanup or release the outer verification before all have joined.
func (t *custodyTask) submit(ctx context.Context, cleanup func(context.Context) error) {
	p := t.pool
	p.slots <- struct{}{}
	p.pending.Go(func() {
		defer func() { <-p.slots }()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		ctx, done := t.stage(ctx, "cleanup")
		defer done()
		if err := cleanup(ctx); err != nil {
			p.cancel(fmt.Errorf("custody owner %02d cleanup: %w", t.index+1, err))
		}
	})
}

func (t *custodyTask) stage(ctx context.Context, step string) (context.Context, func()) {
	if t == nil {
		return ctx, func() {}
	}
	return t.pool.health.custodyStep(ctx, fmt.Sprintf("custody-%02d-%s", t.index+1, step))
}

func custodySuccessCriteria(job deploymentplan.Object) bool {
	for _, v := range certIssuerObjectList(deploymentplan.Map(job["status"])["conditions"]) {
		c := deploymentplan.Map(v)
		if c["type"] == "SuccessCriteriaMet" && c["status"] == "True" {
			return true
		}
	}
	return false
}

// Only a verified, nonterminal success criterion can start provisional reads.
// The caller must join the original watcher before the final ownership checks.
func (t *custodyTask) watchUntilProof(ctx context.Context, cancel context.CancelFunc, b environmentKubernetesBackend, actual deploymentplan.Object, verify func(deploymentplan.Object) error, releaseStart func()) (bool, func() error) {
	watchCtx, watched := t.stage(ctx, "watch")
	ready, done := make(chan struct{}), make(chan struct{})
	var watchErr error
	go func() {
		defer close(done)
		defer watched()
		t.watch.started = time.Now()
		signalled := false
		watchErr = b.watchCustodyJob(watchCtx, actual, func(o deploymentplan.Object) error {
			if err := verify(o); err != nil {
				return err
			}
			// Active alone includes unscheduled Pods. Ready only frees a startup
			// slot and never satisfies the proof or terminal watch.
			if deploymentplan.Map(o["status"])["ready"] == float64(1) {
				releaseStart()
			}
			if !signalled && custodySuccessCriteria(o) {
				if complete, err := custodyJobTerminal(o); !complete && err == nil {
					signalled = true
					close(ready)
				}
			}
			return nil
		})
		t.finishWatchTiming(watchCtx, watchErr)
		if watchErr != nil {
			cancel()
		}
	}()
	join := func() error { <-done; return watchErr }
	select {
	case <-ready:
		return true, join
	case <-done:
		return false, join
	}
}

// Watch exactly the original Job from the creation (or reconciliation)
// resourceVersion. A new named kubectl get --watch would start at version 0.
func (b environmentKubernetesBackend) watchCustodyJob(ctx context.Context, initial deploymentplan.Object, verify func(deploymentplan.Object) error) (err error) {
	if err := verify(initial); err != nil {
		return err
	}
	if complete, err := custodyJobTerminal(initial); complete || err != nil {
		return err
	}
	meta := deploymentplan.Map(initial["metadata"])
	rv := deploymentplan.String(meta["resourceVersion"])
	if rv == "" || rv == "0" {
		return errors.New("custody Job watch requires its original version [PKI_CUSTODY_JOB_VERSION_MISSING]")
	}
	query := url.Values{"watch": {"true"}, "resourceVersion": {rv}, "fieldSelector": {"metadata.name=" + deploymentplan.String(meta["name"])}}
	endpoint := "/apis/batch/v1/namespaces/" + url.PathEscape(deploymentplan.String(meta["namespace"])) + "/jobs?" + query.Encode()
	path, remove, err := b.privateKubeconfig()
	if err != nil {
		return err
	}
	defer remove()
	watch, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(watch, lkeKubectl(), "--kubeconfig", path, "--request-timeout="+b.RolloutTimeout.String(), "get", "--raw", endpoint)
	cmd.WaitDelay = time.Second
	var stderr environmentPrivateAPIErrorOutput
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("cannot open custody Job watch")
	}
	finish := beginDeploymentQuery(ctx, "kubectl")
	defer func() { finish(err) }()
	if err := cmd.Start(); err != nil {
		return classifyDeploymentRuntimeError(ctx, nil, err, false)
	}
	if t, ok := ctx.Value(custodyPipelineKey{}).(*custodyTask); ok {
		original := verify
		verify = func(o deploymentplan.Object) error {
			now := time.Now()
			if err := original(o); err != nil {
				return err
			}
			t.watch.observe(o, now)
			return nil
		}
	}
	err = readCustodyJobWatch(out, verify)
	stop()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, errCustodyWatchInvalid) && waitErr != nil && stderr.buffer.Len() != 0 {
		return classifyDeploymentRuntimeError(ctx, stderr.buffer.Bytes(), waitErr, false)
	}
	return err
}

var errCustodyWatchInvalid = errors.New("custody Job watch ended without proof [PKI_CUSTODY_JOB_WATCH_INVALID]")

func readCustodyJobWatch(stream io.Reader, verify func(deploymentplan.Object) error) error {
	dec := json.NewDecoder(io.LimitReader(stream, 32<<20))
	for {
		var event struct {
			Type   string                `json:"type"`
			Object deploymentplan.Object `json:"object"`
		}
		if dec.Decode(&event) != nil || event.Type != "ADDED" && event.Type != "MODIFIED" {
			return errCustodyWatchInvalid
		}
		if err := verify(event.Object); err != nil {
			return err
		}
		if complete, err := custodyJobTerminal(event.Object); complete || err != nil {
			return err
		}
	}
}

func custodyJobTerminal(job deploymentplan.Object) (bool, error) {
	complete := false
	for _, v := range certIssuerObjectList(deploymentplan.Map(job["status"])["conditions"]) {
		c := deploymentplan.Map(v)
		if c["status"] != "True" {
			continue
		}
		switch c["type"] {
		case "Complete":
			complete = true
		case "Failed", "FailureTarget":
			reason := "PKI_CUSTODY_JOB_FAILED"
			switch c["reason"] {
			case "BackoffLimitExceeded", "DeadlineExceeded", "PodFailurePolicy", "FailedIndexes", "MaxFailedIndexesExceeded":
				reason = deploymentplan.String(c["reason"])
			}
			return false, fmt.Errorf("custody Job reached terminal failure [%s]", reason)
		}
	}
	return complete, nil
}

// Both reads must finish on the same side of the logs call. Keep the original
// deadline, cancel a failed pair and join the sibling before entering cleanup.
func custodyProofPair(ctx context.Context, job, pod func(context.Context) error) error {
	return runBoundedInspections(ctx, 2, func(ctx context.Context, i int) error {
		if i == 0 {
			return job(ctx)
		}
		return pod(ctx)
	})
}
