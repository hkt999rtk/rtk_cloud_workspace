package main

import (
	"context"
	"fmt"
	"sort"
	"sync/atomic"
	"time"

	"rtk-cloud-workspace/scripts/go/rtk-cloud/internal/deploymentplan"
)

// The health tasks overlap. Attribute native attempts to the context of the
// caller, never to whichever parallel stage happened to start most recently.
type devHealthStageKey struct{}
type devHealthStage struct {
	start, end                time.Time
	calls                     int
	queries, jobs, sql        atomic.Int64
	helperExec, requestedCRLs atomic.Int64
	podTiming                 *custodyPodTiming
	watchDetail               string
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
		line := fmt.Sprintf("[PKI] stage=%s duration_ms=%d calls=%d kubectl=%d jobs=%d psql=%d helper_exec=%d requested_crls=%d", name, s.end.Sub(s.start).Milliseconds(), s.calls, s.queries.Load(), s.jobs.Load(), s.sql.Load(), s.helperExec.Load(), s.requestedCRLs.Load())
		line += s.watchDetail
		if p := s.podTiming; p != nil {
			line += fmt.Sprintf(" job_to_pod_ms=%s pod_schedule_ms=%s pod_startup_ms=%s inspect_run_ms=%s inspect_finished_to_job_complete_ms=%s", p.creation, p.schedule, p.startup, p.run, p.terminal)
		}
		line += "\n"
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

// Startup spans creation through the inspect container's start and includes
// scheduling. These are server timestamps, independent of the operator clock.
type custodyPodTiming struct{ creation, schedule, startup, run, terminal string }

func custodyElapsed(start, end any) string {
	from, e1 := time.Parse(time.RFC3339Nano, deploymentplan.String(start))
	to, e2 := time.Parse(time.RFC3339Nano, deploymentplan.String(end))
	if e1 != nil || e2 != nil || from.IsZero() || to.Before(from) {
		return "unavailable"
	}
	return fmt.Sprint(to.Sub(from).Milliseconds())
}

func (t *custodyTask) recordPodTiming(ctx context.Context, job, pod deploymentplan.Object) {
	s, _ := ctx.Value(devHealthStageKey{}).(*devHealthStage)
	if s == nil {
		return
	}
	created := deploymentplan.Map(pod["metadata"])["creationTimestamp"]
	status := deploymentplan.Map(pod["status"])
	var scheduled any
	for _, v := range certIssuerObjectList(status["conditions"]) {
		c := deploymentplan.Map(v)
		if c["type"] == "PodScheduled" && c["status"] == "True" {
			scheduled = c["lastTransitionTime"]
			break
		}
	}
	inspect := managedNamedField(status["containerStatuses"], "inspect")
	terminated := deploymentplan.Map(deploymentplan.Map(inspect["state"])["terminated"])
	timing := &custodyPodTiming{
		terminal: custodyElapsed(terminated["finishedAt"], t.watch.complete),
		creation: custodyElapsed(deploymentplan.Map(job["metadata"])["creationTimestamp"], created),
		schedule: custodyElapsed(created, scheduled),
		startup:  custodyElapsed(created, terminated["startedAt"]),
		run:      custodyElapsed(terminated["startedAt"], terminated["finishedAt"]),
	}
	t.pool.health.mu.Lock()
	s.podTiming = timing
	t.pool.health.mu.Unlock()
}

// First event includes apiserver silence, not just TCP connection time.
// Retain timestamps only, never a Job body or any credential material.
type custodyWatchTiming struct {
	started, first, last time.Time
	events               int
	complete             string
}

func (w *custodyWatchTiming) observe(job deploymentplan.Object, now time.Time) {
	if w.events == 0 {
		w.first = now
	}
	w.events++
	w.last = now
	status := deploymentplan.Map(job["status"])
	for _, v := range certIssuerObjectList(status["conditions"]) {
		c := deploymentplan.Map(v)
		if c["type"] == "Complete" && c["status"] == "True" {
			w.complete = deploymentplan.String(c["lastTransitionTime"])
			break
		}
	}
}

func (w custodyWatchTiming) detail() string {
	first, stream, delay, clock := "unavailable", "unavailable", "unavailable", "unavailable"
	if w.events > 0 {
		first = fmt.Sprint(w.first.Sub(w.started).Milliseconds())
		stream = fmt.Sprint(w.last.Sub(w.first).Milliseconds())
		if at, err := time.Parse(time.RFC3339Nano, w.complete); err == nil && !at.IsZero() {
			clock = "cross_clock"
			if w.last.Before(at) {
				clock = "reversed"
			} else {
				delay = fmt.Sprint(w.last.Sub(at).Milliseconds())
			}
		}
	}
	return fmt.Sprintf(" watch_events=%d watch_connect_ms=%s watch_stream_ms=%s job_complete_to_observed_ms=%s clock=%s", w.events, first, stream, delay, clock)
}

func (t *custodyTask) finishWatchTiming(ctx context.Context, err error) {
	if err != nil {
		t.watch.complete = ""
	}
	s, _ := ctx.Value(devHealthStageKey{}).(*devHealthStage)
	if s != nil {
		t.pool.health.mu.Lock()
		s.watchDetail = t.watch.detail()
		t.pool.health.mu.Unlock()
	}
}
