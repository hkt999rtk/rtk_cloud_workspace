package main

import (
	"context"
	"fmt"
	"sort"
	"sync/atomic"
	"time"
)

// The health tasks overlap. Attribute native attempts to the context of the
// caller, never to whichever parallel stage happened to start most recently.
type devHealthStageKey struct{}
type devHealthStage struct {
	start, end                time.Time
	calls                     int
	queries, jobs, sql        atomic.Int64
	helperExec, requestedCRLs atomic.Int64
}

func (h *devHealthChecks) stage(ctx context.Context, name string) (context.Context, func()) {
	if h == nil {
		return ctx, func() {}
	}
	h.mu.Lock()
	if h.stages == nil {
		h.stages = map[string]*devHealthStage{}
	}
	s := h.stages[name]
	if s == nil {
		s = &devHealthStage{start: time.Now()}
		h.stages[name] = s
	}
	s.calls++
	h.mu.Unlock()
	return context.WithValue(ctx, devHealthStageKey{}, s), func() {
		h.mu.Lock()
		s.end = time.Now()
		h.mu.Unlock()
	}
}

func (h *devHealthChecks) report(r *deploymentCheckReporter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var names []string
	for name := range h.stages {
		names = append(names, name)
	}
	sort.Strings(names)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range names {
		s := h.stages[name]
		// Time spans first start to last completion, including queueing within the scope.
		line := fmt.Sprintf("[PKI] stage=%s duration_ms=%d calls=%d kubectl=%d jobs=%d psql=%d helper_exec=%d requested_crls=%d\n", name, s.end.Sub(s.start).Milliseconds(), s.calls, s.queries.Load(), s.jobs.Load(), s.sql.Load(), s.helperExec.Load(), s.requestedCRLs.Load())
		fmt.Fprint(r.out, line)
		if r.log != nil {
			fmt.Fprint(r.log, line)
		}
	}
}

// Detail counters also roll up into custody, without double counting unrelated
// siblings running concurrently in the same health check.
type custodyParentKey struct{}

func (h *devHealthChecks) custodyStep(ctx context.Context, name string) (context.Context, func()) {
	if parent, ok := ctx.Value(devHealthStageKey{}).(*devHealthStage); ok && h != nil {
		ctx = context.WithValue(ctx, custodyParentKey{}, parent)
	}
	return h.stage(ctx, name)
}
