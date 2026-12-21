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
	queries, jobs, sql, api   atomic.Int64
	helperExec, requestedCRLs atomic.Int64
	podTiming                 *custodyPodTiming
	watchDetail               string
	proofDetail, startDetail  string
}

func (s *devHealthStage) countKube(kind string) {
	if kind == "kube-http" {
		s.api.Add(1)
	} else {
		s.queries.Add(1)
	}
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
		line += fmt.Sprintf(" kube_http=%d", s.api.Load()) + s.watchDetail + s.proofDetail + s.startDetail
		if ack := h.stages["registry-ack"]; name == "cleanup" && ack != nil && !ack.end.IsZero() && !s.end.IsZero() {
			// Both spans are recorded once, on the same monotonic clock.
			start, end := s.start, s.end
			if ack.start.After(start) {
				start = ack.start
			}
			if ack.end.Before(end) {
				end = ack.end
			}
			line += fmt.Sprintf(" ack_cleanup_overlap_ms=%d", max(0, end.Sub(start).Milliseconds()))
		}
		if name == "shared-health" && h.starts != nil {
			line += fmt.Sprintf(" start_limit=%d create_gap_ms=%d peak_starting=%d", cap(h.starts), h.createGap.Milliseconds(), h.peakStarts)
		}
		if p := s.podTiming; p != nil {
			line += fmt.Sprintf(" job_to_pod_ms=%s pod_schedule_ms=%s pod_startup_ms=%s inspect_run_ms=%s inspect_finished_to_job_complete_ms=%s", p.creation, p.schedule, p.startup, p.run, p.terminal)
			line += " inspect_finished_to_criteria_ms=" + p.criteria + p.syncDetail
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
type custodyPodTiming struct{ creation, schedule, startup, run, terminal, criteria, syncDetail string }

func custodyElapsed(start, end any) string {
	from, e1 := time.Parse(time.RFC3339Nano, deploymentplan.String(start))
	to, e2 := time.Parse(time.RFC3339Nano, deploymentplan.String(end))
	if e1 != nil || e2 != nil || from.IsZero() || to.Before(from) {
		return "unavailable"
	}
	return fmt.Sprint(to.Sub(from).Milliseconds())
}

// A successful Pod has no phase transition timestamp. Its last kubelet
// status write is only an estimate. Never use these timings for admission.
func (w *custodyWatchTiming) podSyncDetail(pod deploymentplan.Object, finished any) string {
	node := deploymentplan.String(deploymentplan.Map(pod["spec"])["nodeName"])
	if validateManagedDNSHostname(node) != nil {
		node = "unavailable"
	}
	status := deploymentplan.Map(pod["status"])
	var stamp, sandbox any
	matches := 0
	for _, v := range certIssuerObjectList(deploymentplan.Map(pod["metadata"])["managedFields"]) {
		m := deploymentplan.Map(v)
		if m["manager"] == "kubelet" && m["subresource"] == "status" {
			matches++
			stamp = m["time"]
		}
	}
	source := "unavailable"
	if status["phase"] == "Succeeded" && matches == 1 && custodyElapsed(finished, stamp) != "unavailable" &&
		(w.criteria == "" || custodyElapsed(stamp, w.criteria) != "unavailable") &&
		(w.complete == "" || custodyElapsed(stamp, w.complete) != "unavailable") {
		source = "kubelet_managed_fields"
		for _, v := range certIssuerObjectList(status["conditions"]) {
			c := deploymentplan.Map(v)
			if c["type"] == "PodReadyToStartContainers" && c["status"] == "False" && custodyElapsed(finished, c["lastTransitionTime"]) != "unavailable" {
				sandbox = c["lastTransitionTime"]
			}
		}
	} else {
		stamp = nil
	}
	return fmt.Sprintf(" node=%s pod_sync_source=%s inspect_finished_to_pod_succeeded_ms=%s pod_succeeded_to_success_criteria_ms=%s sandbox_not_ready_to_pod_succeeded_ms=%s", node, source, custodyElapsed(finished, stamp), custodyElapsed(stamp, w.criteria), custodyElapsed(sandbox, stamp))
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
		syncDetail: t.watch.podSyncDetail(pod, terminated["finishedAt"]),
		criteria:   custodyElapsed(terminated["finishedAt"], t.watch.criteria),
		terminal:   custodyElapsed(terminated["finishedAt"], t.watch.complete),
		creation:   custodyElapsed(deploymentplan.Map(job["metadata"])["creationTimestamp"], created),
		schedule:   custodyElapsed(created, scheduled),
		startup:    custodyElapsed(created, terminated["startedAt"]),
		run:        custodyElapsed(terminated["startedAt"], terminated["finishedAt"]),
	}
	t.pool.health.mu.Lock()
	s.podTiming = timing
	t.pool.health.mu.Unlock()
}

// First event includes apiserver silence, not just TCP connection time.
// Retain timing and bounded state counters only, never a Job body or any credential material.
type custodyWatchTiming struct {
	started, first, last time.Time
	events               int
	complete, criteria   string
	transitions          string
	observedCriteria     time.Time
}

// Only numeric counters and fixed condition names are retained. Offsets are
// local receive times, not timestamps for kubelet/finalizer operations.
func (w *custodyWatchTiming) observe(job deploymentplan.Object, now time.Time) {
	if w.events == 0 {
		w.first = now
	}
	w.events++
	w.last = now
	status := deploymentplan.Map(job["status"])
	state := "pending"
	for _, v := range certIssuerObjectList(status["conditions"]) {
		c := deploymentplan.Map(v)
		if c["status"] != "True" {
			continue
		}
		switch c["type"] {
		case "SuccessCriteriaMet":
			if w.observedCriteria.IsZero() {
				w.observedCriteria = now
				w.criteria = deploymentplan.String(c["lastTransitionTime"])
			}
			if state == "pending" {
				state = "criteria"
			}
		case "Complete":
			w.complete = deploymentplan.String(c["lastTransitionTime"])
			state = "complete"
		case "Failed", "FailureTarget":
			state = "failed"
		}
	}
	if w.events <= 32 {
		count := func(key string) int { n, _ := status[key].(float64); return int(n) }
		pending := deploymentplan.Map(status["uncountedTerminatedPods"])
		uncounted := func(key string) int { ids, _ := pending[key].([]any); return len(ids) }
		w.transitions += fmt.Sprintf("%d/%d/%d/%d/%d/%d/%d/%s,", now.Sub(w.started).Milliseconds(), count("active"), count("succeeded"), count("failed"), count("terminating"), uncounted("succeeded"), uncounted("failed"), state)
	}
}

func (t *custodyTask) recordProofOverlap(ctx context.Context, logsDone time.Time, early bool) {
	s, _ := ctx.Value(devHealthStageKey{}).(*devHealthStage)
	if s == nil {
		return
	}
	t.pool.health.mu.Lock()
	defer t.pool.health.mu.Unlock()
	overlap := time.Duration(0)
	if early {
		end := t.watch.last
		if logsDone.Before(end) {
			end = logsDone
		}
		overlap = max(0, end.Sub(s.start))
	}
	s.proofDetail = fmt.Sprintf(" proof_early=%t proof_overlap_ms=%d proof_wait_complete_ms=%d", early, overlap.Milliseconds(), max(0, t.watch.last.Sub(logsDone).Milliseconds()))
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
		w := t.watch
		lead := "unavailable"
		if !w.observedCriteria.IsZero() && err == nil && w.events > 0 {
			lead = fmt.Sprint(w.last.Sub(w.observedCriteria).Milliseconds())
		}
		s.watchDetail = w.detail() + " criteria_to_complete_ms=" + custodyElapsed(w.criteria, w.complete) + " criteria_to_complete_observed_ms=" + lead + " job_events_ms=" + w.transitions
		t.pool.health.mu.Unlock()
	}
}
