package main

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Only retained acceptance enables this trace. Child counters are inclusive
// of their own descendants, never concurrent sibling probes.
type acceptanceCounterKey struct{}
type acceptanceCounters struct {
	parent                   *acceptanceCounters
	out                      io.Writer
	kube, docker, other, api atomic.Int64
	mu                       sync.Mutex
	phase, detail            string
	start                    time.Time
	base                     [4]int64
}

func (a *acceptanceCounters) counts() [4]int64 {
	return [4]int64{a.kube.Load(), a.docker.Load(), a.other.Load(), a.api.Load()}
}
func (a *acceptanceCounters) report(name string, at time.Time, base [4]int64) {
	n := a.counts()
	root := a
	for root.parent != nil {
		root = root.parent
	}
	root.mu.Lock()
	defer root.mu.Unlock()
	fmt.Fprintf(root.out, "[ACCEPTANCE] stage=%s duration_ms=%d kubectl=%d docker=%d other=%d kube_http=%d%s\n", name, time.Since(at).Milliseconds(), n[0]-base[0], n[1]-base[1], n[2]-base[2], n[3]-base[3], a.detail)
}

func acceptanceStage(ctx context.Context, name string) (context.Context, func()) {
	parent, _ := ctx.Value(acceptanceCounterKey{}).(*acceptanceCounters)
	if parent == nil {
		return ctx, func() {}
	}
	a := &acceptanceCounters{parent: parent}
	at := time.Now()
	return context.WithValue(ctx, acceptanceCounterKey{}, a), func() { a.report(name, at, [4]int64{}) }
}

// Plan progress callbacks delimit sequential phases on the same context.
// A repeated recovery phase starts a new measurement after acceptance.
func (a *acceptanceCounters) startPhase(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.phase, a.start, a.base = name, time.Now(), a.counts()
}
func (a *acceptanceCounters) finishPhase(name string) {
	a.mu.Lock()
	phase, at, base := a.phase, a.start, a.base
	a.phase = ""
	a.mu.Unlock()
	if phase == name {
		a.report(name, at, base)
	}
}

func (environmentKubernetesBackend) RetainedStage(ctx context.Context, name string) (context.Context, func()) {
	return acceptanceStage(ctx, name)
}
